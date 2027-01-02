package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/services/social/internal/metricstest"
	"github.com/urakovulugbek2006/earshot/services/social/internal/rooms"
)

// A real client over a real socket. Everything below is the actual server:
// the protocol is only true if something speaks it.
type client struct {
	t    *testing.T
	ws   *websocket.Conn
	ctx  context.Context
	stop context.CancelFunc
}

type frame struct {
	Type        string `json:"type"`
	State       *state `json:"state"`
	Members     []string
	Away        []string
	Messages    []chatLine
	Ref         string
	Host        string
	You         string
	T0          float64
	T1          int64
	ServerNowMs int64
	Code        string
	Detail      string
	Resumed     bool
}

type chatLine struct {
	ID, Author, Body string
	AtMs             int64
	Removed          bool
}

type state struct {
	Version     int64
	TrackID     string
	Status      string
	PositionMs  int64
	StartedAtMs int64
}

func dial(t *testing.T, srv *httptest.Server, roomID, token string) *client {
	t.Helper()
	return dialResuming(t, srv, roomID, token, "")
}

// dialResuming is dial plus the version a returning client says it last saw.
func dialResuming(t *testing.T, srv *httptest.Server, roomID, token, lastVersion string) *client {
	t.Helper()
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/rooms/" + roomID + "/socket?ticket=" + token
	if lastVersion != "" {
		url += "&last_version=" + lastVersion
	}
	ws, res, err := websocket.Dial(ctx, url, nil)
	if err != nil {
		stop()
		status := 0
		if res != nil {
			status = res.StatusCode
		}
		t.Fatalf("dial: %v (http %d)", err, status)
	}
	c := &client{t: t, ws: ws, ctx: ctx, stop: stop}
	t.Cleanup(func() { _ = ws.CloseNow(); stop() })
	return c
}

func (c *client) send(v any) {
	c.t.Helper()
	data, _ := json.Marshal(v)
	if err := c.ws.Write(c.ctx, websocket.MessageText, data); err != nil {
		c.t.Fatal(err)
	}
}

// await reads until a frame of this type arrives, so a test is not thrown
// off by a presence announcement landing between what it sent and what it
// is waiting for.
func (c *client) await(kind string) frame {
	c.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
		_, data, err := c.ws.Read(ctx)
		cancel()
		if err != nil {
			c.t.Fatalf("waiting for %s: %v", kind, err)
		}
		var f frame
		if err := json.Unmarshal(data, &f); err != nil {
			c.t.Fatal(err)
		}
		if f.Type == kind {
			return f
		}
	}
	c.t.Fatalf("no %s arrived", kind)
	return frame{}
}

// socketRoom opens a room and returns a live server plus a joiner.
func socketRoom(t *testing.T, permission string) (*httptest.Server, map[string]any, func(user string) string) {
	t.Helper()
	srv, _, room, join := socketRoomWithHub(t, permission)
	return srv, room, join
}

// socketRoomWithHub also returns the hub, for a test that needs to shorten a
// grace period it would otherwise have to wait out.
func socketRoomWithHub(t *testing.T, permission string) (*httptest.Server, *rooms.Hub, map[string]any, func(user string) string) {
	t.Helper()
	s, hub, _ := newServerWithMetrics(t)
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)

	host := uuid.NewString()
	room := open(t, s, host, permission)
	room["hostUser"] = host

	join := func(user string) string {
		body := `{"inviteCode":"` + room["inviteCode"].(string) + `"}`
		res := do(t, s, http.MethodPost, "/rooms/join", user, body)
		if res.Code != http.StatusOK {
			t.Fatalf("join: %d %s", res.Code, res.Body)
		}
		var ticket map[string]any
		_ = json.Unmarshal(res.Body.Bytes(), &ticket)
		return ticket["socketToken"].(string)
	}
	return srv, hub, room, join
}

func TestTheSocketRefusesEveryoneWithoutAValidTicket(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id := room["id"].(string)
	good := join(uuid.NewString())

	ctx := context.Background()
	for what, token := range map[string]string{
		"no ticket":      "",
		"nonsense":       "not-a-ticket",
		"tampered":       good[:len(good)-2] + "xx",
		"another room's": good,
	} {
		url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/rooms/"
		if what == "another room's" {
			url += uuid.NewString()
		} else {
			url += id
		}
		url += "/socket?ticket=" + token
		dialCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		ws, _, err := websocket.Dial(dialCtx, url, nil)
		cancel()
		if err == nil {
			_ = ws.CloseNow()
			t.Errorf("%s was let in", what)
		}
	}
}

func TestANewArrivalIsToldEverythingAtOnce(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	host := room["hostUser"].(string)
	c := dial(t, srv, room["id"].(string), join(host))

	snap := c.await("snapshot")
	if snap.You != host {
		t.Errorf("the snapshot says I am %s", snap.You)
	}
	if snap.State == nil || snap.State.Status != "paused" || snap.State.PositionMs != 0 {
		t.Errorf("a fresh room is %+v, want paused at zero", snap.State)
	}
	if len(snap.Members) != 1 || snap.Members[0] != host {
		t.Errorf("members = %v", snap.Members)
	}
	if snap.ServerNowMs <= 0 {
		t.Errorf("the snapshot carries no server time")
	}
}

// The clock handshake. Without it every client guesses the server's time,
// and a room in sync is luck.
func TestThePingHandshakeHandsBackBothTimestamps(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	c := dial(t, srv, room["id"].(string), join(uuid.NewString()))
	c.await("snapshot")

	c.send(map[string]any{"type": "ping", "t0": 1234.5})
	pong := c.await("pong")
	if pong.T0 != 1234.5 {
		t.Errorf("t0 came back as %v, want 1234.5 -- the client needs its own number to compute rtt", pong.T0)
	}
	if pong.T1 <= 0 {
		t.Errorf("t1 = %d", pong.T1)
	}

	// And the server's clock moves forward at roughly real speed, which is
	// the other half of what the handshake assumes.
	time.Sleep(120 * time.Millisecond)
	c.send(map[string]any{"type": "ping", "t0": 1.0})
	second := c.await("pong")
	if moved := second.T1 - pong.T1; moved < 80 || moved > 400 {
		t.Errorf("the server clock moved %dms while ~120ms passed", moved)
	}
}

// The point of the whole feature: one person presses play and everybody
// else is told, by the server, in the same message.
func TestACommandReachesEverybodyInTheRoom(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id := room["id"].(string)
	host := room["hostUser"].(string)
	guest := uuid.NewString()

	a := dial(t, srv, id, join(host))
	a.await("snapshot")
	b := dial(t, srv, id, join(guest))
	b.await("snapshot")

	track := uuid.NewString()
	a.send(map[string]any{"type": "load", "trackId": track})
	for _, c := range []*client{a, b} {
		got := c.await("state")
		if got.State.TrackID != track || got.State.Status != "paused" {
			t.Errorf("after load: %+v", got.State)
		}
	}

	a.send(map[string]any{"type": "play"})
	first := a.await("state")
	second := b.await("state")
	// Byte for byte the same state, which is what makes the clients agree
	// without talking to each other.
	if *first.State != *second.State {
		t.Errorf("the two clients were told different things:\n  %+v\n  %+v", first.State, second.State)
	}
	if first.State.Status != "playing" {
		t.Errorf("status = %s", first.State.Status)
	}
	// The start is in the future by the lead, so both have time to buffer.
	if lead := first.State.StartedAtMs - first.ServerNowMs; lead < rooms.LeadMs-200 || lead > rooms.LeadMs+200 {
		t.Errorf("the room starts in %dms, want about %d", lead, rooms.LeadMs)
	}
}

// The authorisation test that matters, over the wire this time: hiding the
// button is user interface, not security.
func TestAGuestIsRefusedOverTheSocketToo(t *testing.T) {
	srv, room, join := socketRoom(t, "host_only")
	id := room["id"].(string)
	host := room["hostUser"].(string)

	a := dial(t, srv, id, join(host))
	a.await("snapshot")
	a.send(map[string]any{"type": "load", "trackId": uuid.NewString()})
	a.await("state")

	b := dial(t, srv, id, join(uuid.NewString()))
	b.await("snapshot")
	b.send(map[string]any{"type": "play"})

	refused := b.await("error")
	if refused.Code != "forbidden" {
		t.Errorf("a guest's play got %q", refused.Code)
	}
	// Every control, not just the first one.
	b.send(map[string]any{"type": "seek", "positionMs": 60000})
	if again := b.await("error"); again.Code != "forbidden" {
		t.Errorf("a guest's seek got %q", again.Code)
	}
}

func TestPresenceArrivesAndLeaves(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id := room["id"].(string)
	host := room["hostUser"].(string)
	guest := uuid.NewString()

	a := dial(t, srv, id, join(host))
	a.await("snapshot")

	b := dial(t, srv, id, join(guest))
	b.await("snapshot")

	// The one already inside is told somebody arrived.
	for {
		f := a.await("members")
		if len(f.Members) == 2 {
			break
		}
	}

	// Saying goodbye is believed at once. A bare CloseNow is not goodbye -- it
	// is what a dead network looks like from here -- and is the next test.
	_ = b.ws.Close(websocket.StatusNormalClosure, "")
	for {
		f := a.await("members")
		if len(f.Members) == 1 && f.Members[0] == host {
			return
		}
	}
}

// A blink is not a departure. The guest's connection dies with no close frame
// and comes back; the host must never be shown a list without them. Written
// from the flap: before the presence grace, the host saw "1 here" in between.
func TestAConnectionThatDropsAndReturnsIsNeverListedAsGone(t *testing.T) {
	srv, hub, room, join := socketRoomWithHub(t, "open")
	hub.PresenceGrace = 400 * time.Millisecond
	id := room["id"].(string)
	host := room["hostUser"].(string)
	guest := uuid.NewString()

	a := dial(t, srv, id, join(host))
	a.await("snapshot")
	b := dial(t, srv, id, join(guest))
	b.await("snapshot")
	for len(a.await("members").Members) != 2 {
	}

	_ = b.ws.CloseNow()
	// The host is told at once that something is wrong with the guest's
	// connection -- still in the room, not in touch -- rather than being shown
	// somebody who is there and hears nothing.
	if f := a.await("members"); len(f.Members) != 2 || !slices.Equal(f.Away, []string{guest}) {
		t.Fatalf("after the drop: members %v, away %v; want both listed and the guest away", f.Members, f.Away)
	}
	back := dialResuming(t, srv, id, join(guest), "1")
	if f := back.await("snapshot"); len(f.Members) != 2 || len(f.Away) != 0 {
		t.Fatalf("on returning: members %v, away %v", f.Members, f.Away)
	}
	if f := a.await("members"); len(f.Members) != 2 || len(f.Away) != 0 {
		t.Fatalf("after the return the host was told members %v, away %v", f.Members, f.Away)
	}

	// And it is not forever: dropped for good, the guest is listed as gone
	// once the grace has run out, and not before.
	dropped := time.Now()
	_ = back.ws.CloseNow()
	for {
		f := a.await("members")
		if len(f.Members) == 1 && f.Members[0] == host {
			break
		}
	}
	if waited := time.Since(dropped); waited < 300*time.Millisecond {
		t.Fatalf("the guest was listed as gone after %v, inside the grace period", waited)
	}
}

// Everybody comes in when the link is posted. Each arrival used to be a list for
// everybody, and a room of a hundred cut its own people off.
func TestACrowdArrivingAtOnceIsAnnouncedAFewTimesAndInFull(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id := room["id"].(string)
	a := dial(t, srv, id, join(room["hostUser"].(string)))
	a.await("snapshot")

	const crowd = 60
	tokens := make([]string, crowd)
	for i := range tokens {
		tokens[i] = join(uuid.NewString())
	}
	guests := make([]*client, crowd)
	var wg sync.WaitGroup
	for i, token := range tokens {
		wg.Add(1)
		go func() {
			defer wg.Done()
			guests[i] = dial(t, srv, id, token)
		}()
	}
	wg.Wait()

	for who, c := range map[string]*client{"the host": a, "the first": guests[0], "the last": guests[crowd-1]} {
		lists := 1
		for len(c.await("members").Members) != crowd+1 {
			lists++
		}
		if lists > crowd/4 {
			t.Errorf("%s was sent %d lists for %d arrivals", who, lists, crowd)
		}
	}
}

func TestNonsenseOnTheSocketIsAnsweredNotFatal(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	c := dial(t, srv, room["id"].(string), join(uuid.NewString()))
	c.await("snapshot")

	c.send("not an object")
	if got := c.await("error"); got.Code != "malformed" {
		t.Errorf("garbage got %q", got.Code)
	}
	c.send(map[string]any{"type": "self-destruct"})
	if got := c.await("error"); got.Code != "unknown_command" {
		t.Errorf("an invented command got %q", got.Code)
	}
	// Still usable afterwards: a bad frame is not a reason to drop someone
	// out of the room.
	c.send(map[string]any{"type": "ping", "t0": 7})
	if got := c.await("pong"); got.T0 != 7 {
		t.Errorf("the connection did not survive")
	}
}

// A reconnect is only cheap if the client can tell nothing happened while it
// was away. Otherwise every dropped socket costs a re-seek, which is audible.
func TestAReconnectThatMissedNothingIsToldSo(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id := room["id"].(string)
	user := room["hostUser"].(string)

	first := dial(t, srv, id, join(user))
	first.send(map[string]any{"type": "load", "trackId": uuid.NewString()})
	loaded := first.await("state")
	version := loaded.State.Version
	_ = first.ws.CloseNow()

	// Back with the version it had: nothing moved, so it is told to carry on.
	same := dialResuming(t, srv, id, join(user), strconv.FormatInt(version, 10))
	snap := same.await("snapshot")
	if !snap.Resumed {
		t.Error("a client that is up to date was not told so")
	}
	if snap.State.Version != version || snap.State.TrackID != loaded.State.TrackID {
		t.Errorf("the room changed under a reconnect: %+v", snap.State)
	}
	_ = same.ws.CloseNow()

	// Back with a stale version: it missed something and must apply the
	// snapshot in full.
	stale := dialResuming(t, srv, id, join(user), strconv.FormatInt(version-1, 10))
	if stale.await("snapshot").Resumed {
		t.Error("a client that missed a command was told it was up to date")
	}
	_ = stale.ws.CloseNow()

	// And a first-time arrival claims nothing at all.
	fresh := dial(t, srv, id, join(uuid.NewString()))
	if fresh.await("snapshot").Resumed {
		t.Error("a brand new client was told it had resumed")
	}
}

// The failure this is written from: one listener, one hiccup, and the room
// they come back to has forgotten the track and is paused at zero.
func TestTheRoomSurvivesEverybodyDroppingOut(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id := room["id"].(string)
	user := room["hostUser"].(string)
	track := uuid.NewString()

	c := dial(t, srv, id, join(user))
	c.send(map[string]any{"type": "load", "trackId": track})
	c.await("state")
	c.send(map[string]any{"type": "play"})
	playing := c.await("state")

	// Gone, with no close frame -- a laptop lid, not a Leave button.
	_ = c.ws.CloseNow()
	time.Sleep(200 * time.Millisecond)

	back := dial(t, srv, id, join(user))
	snap := back.await("snapshot")
	if snap.State.Version != playing.State.Version {
		t.Errorf("version %d after reconnecting, was %d before",
			snap.State.Version, playing.State.Version)
	}
	if snap.State.TrackID != track {
		t.Errorf("the room forgot what was on: %q", snap.State.TrackID)
	}
	if snap.State.Status != "playing" {
		t.Errorf("the room stopped itself when the last socket went: %q", snap.State.Status)
	}
}

// The server cannot measure whether two people hear the same second. The
// clients can, and they say so in the heartbeat they already send.
func TestTheHeartbeatCarriesTheClientsOwnNumbers(t *testing.T) {
	s, hub, reg := newServerWithMetrics(t)
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)
	host := uuid.NewString()
	room := open(t, s, host, "open")
	id := room["id"].(string)

	body := `{"inviteCode":"` + room["inviteCode"].(string) + `"}`
	res := do(t, s, http.MethodPost, "/rooms/join", host, body)
	var ticket map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &ticket)

	c := dial(t, srv, id, ticket["socketToken"].(string))
	c.await("snapshot")

	// A bare heartbeat says only "still here" and must record nothing: a
	// zero folded in here would make the drift histogram look better the
	// quieter the clients are.
	c.send(map[string]any{"type": "heartbeat"})
	c.send(map[string]any{"type": "ping", "t0": 1})
	c.await("pong")
	if n := metricstest.HistogramCount(t, reg, "earshot_room_sync_drift_seconds"); n != 0 {
		t.Fatalf("a bare heartbeat recorded %d drift samples", n)
	}
	if n := metricstest.HistogramCount(t, reg, "earshot_room_ready_seconds"); n != 0 {
		t.Fatalf("a bare heartbeat recorded %d ready samples", n)
	}

	// A track loaded while paused has a ready time and no drift to report, so
	// the two must be independent: a ready time that rode on a drift report
	// would never be recorded for exactly the case it exists to measure.
	c.send(map[string]any{"type": "heartbeat", "readyMs": 900.0})
	c.send(map[string]any{"type": "ping", "t0": 3})
	c.await("pong")
	if n := metricstest.HistogramCount(t, reg, "earshot_room_ready_seconds"); n != 1 {
		t.Fatalf("ready samples = %d, want 1", n)
	}
	if n := metricstest.HistogramCount(t, reg, "earshot_room_sync_drift_seconds"); n != 0 {
		t.Fatalf("a ready report recorded %d drift samples", n)
	}

	c.send(map[string]any{"type": "heartbeat", "driftMs": -180.0, "rttMs": 24.0, "action": "nudge"})
	c.send(map[string]any{"type": "ping", "t0": 2})
	c.await("pong") // the server handles messages in order, so this one lands after
	if n := metricstest.HistogramCount(t, reg, "earshot_room_sync_drift_seconds"); n != 1 {
		t.Fatalf("drift samples = %d, want 1", n)
	}
	if got := metricstest.HistogramSum(t, reg, "earshot_room_sync_drift_seconds"); got < 0.17 || got > 0.19 {
		t.Errorf("drift sum = %v, want 0.18 (the absolute value, in seconds)", got)
	}
	if got := metricstest.Counter(t, reg, "earshot_room_corrections_total", "nudge"); got != 1 {
		t.Errorf("nudge corrections = %v, want 1", got)
	}
	if got := metricstest.Gauge(t, reg, "earshot_room_connections_active"); got != 1 {
		t.Errorf("connections = %v, want 1", got)
	}
	if hub.RoomCount() != 1 {
		t.Errorf("rooms = %d, want 1", hub.RoomCount())
	}
}

func TestCommandsAreCountedByOutcome(t *testing.T) {
	s, _, reg := newServerWithMetrics(t)
	srv := httptest.NewServer(s.Routes())
	t.Cleanup(srv.Close)
	host := uuid.NewString()
	room := open(t, s, host, "host_only")
	id := room["id"].(string)

	tok := func(user string) string {
		body := `{"inviteCode":"` + room["inviteCode"].(string) + `"}`
		res := do(t, s, http.MethodPost, "/rooms/join", user, body)
		var ticket map[string]any
		_ = json.Unmarshal(res.Body.Bytes(), &ticket)
		return ticket["socketToken"].(string)
	}

	h := dial(t, srv, id, tok(host))
	h.await("snapshot")
	h.send(map[string]any{"type": "load", "trackId": uuid.NewString()})
	h.await("state")

	// A guest in a host-only room: refused, and the refusal is the number
	// worth having. A room where this is climbing is a room with a confusing
	// interface, not an attack.
	g := dial(t, srv, id, tok(uuid.NewString()))
	g.await("snapshot")
	g.send(map[string]any{"type": "play"})
	g.await("error")

	if got := metricstest.Counter(t, reg, "earshot_room_commands_total", "accepted"); got != 1 {
		t.Errorf("accepted = %v, want 1", got)
	}
	if got := metricstest.Counter(t, reg, "earshot_room_commands_total", "rejected"); got != 1 {
		t.Errorf("rejected = %v, want 1", got)
	}
	if got := metricstest.Counter(t, reg, "earshot_room_joins_total", "fresh"); got != 2 {
		t.Errorf("fresh joins = %v, want 2", got)
	}
}

// The failure: the host's laptop closes and the room is left with a
// disabled play button for everybody, until somebody opens a new room. Over a
// real socket, the guest is told it is now in charge and then actually is.
func TestWhenTheHostLeavesTheLongestPresentTakesTheControls(t *testing.T) {
	srv, room, join := socketRoom(t, "host_only")
	id := room["id"].(string)
	host := room["hostUser"].(string)
	guest := uuid.NewString()

	a := dial(t, srv, id, join(host))
	if snap := a.await("snapshot"); snap.Host != host {
		t.Fatalf("a fresh room is controlled by %q, want its owner", snap.Host)
	}
	b := dial(t, srv, id, join(guest))
	if snap := b.await("snapshot"); snap.Host != host {
		t.Fatalf("the guest was told %q holds the controls, want the host", snap.Host)
	}

	// Still the host's: the guest is refused, as it always was.
	b.send(map[string]any{"type": "load", "trackId": "t1"})
	if e := b.await("error"); e.Code != "forbidden" {
		t.Fatalf("a guest steered while the host was present: %q", e.Code)
	}

	_ = a.ws.Close(websocket.StatusNormalClosure, "")
	for {
		f := b.await("members")
		if f.Host == guest {
			break
		}
		if len(f.Members) == 1 && f.Host == host {
			t.Fatal("the host left and the list says the controls are still with them")
		}
	}
	b.send(map[string]any{"type": "load", "trackId": "t1"})
	if f := b.await("state"); f.State == nil || f.State.TrackID != "t1" {
		t.Fatalf("the new controller's load did not take effect: %+v", f.State)
	}

	// The owner comes back and takes the room back.
	a2 := dial(t, srv, id, join(host))
	if snap := a2.await("snapshot"); snap.Host != host {
		t.Fatalf("the owner returned and is told %q holds the controls", snap.Host)
	}
}

// jsonField reads one string field out of a JSON object.
func jsonField(data []byte, name string) string {
	var m map[string]any
	_ = json.Unmarshal(data, &m)
	v, _ := m[name].(string)
	return v
}
