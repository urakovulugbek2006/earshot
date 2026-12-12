package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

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
	You         string
	T0          float64
	T1          int64
	ServerNowMs int64
	Code        string
	Detail      string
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
	ctx, stop := context.WithTimeout(context.Background(), 20*time.Second)
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/rooms/" + roomID + "/socket?ticket=" + token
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
	s := newServer(t)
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
	return srv, room, join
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

	_ = b.ws.CloseNow()
	for {
		f := a.await("members")
		if len(f.Members) == 1 && f.Members[0] == host {
			return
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
