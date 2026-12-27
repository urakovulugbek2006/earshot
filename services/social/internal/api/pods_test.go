package api_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/services/social/internal/api"
	"github.com/urakovulugbek2006/earshot/services/social/internal/rooms"
	"github.com/urakovulugbek2006/earshot/services/social/internal/store"
)

// replicas starts n separate social services: their own hubs, their own HTTP
// servers, their own sockets -- sharing nothing but Postgres and Redis, which
// is all that two pods in a cluster share.
func replicas(t *testing.T, n int) ([]*httptest.Server, []*api.Server, []*rooms.RedisBackplane) {
	t.Helper()
	url := os.Getenv("REDIS_URL")
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("REDIS_URL is not set in CI: the multi-pod tests would silently not run")
		}
		t.Skip("REDIS_URL is not set; see docs/10-local-setup.md")
	}
	prefix := "test-" + uuid.NewString() + ":"
	var servers []*httptest.Server
	var apis []*api.Server
	var bps []*rooms.RedisBackplane
	for range n {
		// A short alive-TTL, so a pod that "crashes" in a test is forgotten in
		// a fraction of a second rather than fifteen.
		bp, err := rooms.NewRedisBackplane(rooms.RedisConfig{URL: url, Prefix: prefix, AliveTTL: 300 * time.Millisecond})
		if err != nil {
			t.Fatal(err)
		}
		hub := rooms.NewHubWith(rooms.NewClock(), nil, bp)
		hub.PresenceGrace = time.Second
		t.Cleanup(func() { _ = hub.Close() })
		s := api.New(store.New(pool), hub)
		s.Ticket = []byte(testSecret)
		s.SocketURL = "ws://social.test"
		srv := httptest.NewServer(s.Routes())
		t.Cleanup(srv.Close)
		servers = append(servers, srv)
		apis = append(apis, s)
		bps = append(bps, bp)
	}
	return servers, apis, bps
}

// The whole feature, through the surface a browser uses: a host on one pod, a
// guest on another, in one room.
func TestAHostAndAGuestOnDifferentPodsShareOneRoom(t *testing.T) {
	servers, apis, _ := replicas(t, 2)
	host, guest := uuid.NewString(), uuid.NewString()
	room := open(t, apis[0], host, "host_only")
	id := room["id"].(string)

	ticket := func(s *api.Server, user string) string {
		body := `{"inviteCode":"` + room["inviteCode"].(string) + `"}`
		res := do(t, s, http.MethodPost, "/rooms/join", user, body)
		if res.Code != http.StatusOK {
			t.Fatalf("join: %d %s", res.Code, res.Body)
		}
		return jsonField(res.Body.Bytes(), "socketToken")
	}

	a := dial(t, servers[0], id, ticket(apis[0], host))
	if snap := a.await("snapshot"); snap.Host != host {
		t.Fatalf("on pod a the controls are with %q", snap.Host)
	}
	b := dial(t, servers[1], id, ticket(apis[1], guest))
	snap := b.await("snapshot")
	if snap.Host != host || len(snap.Members) != 2 || snap.Members[0] != host {
		t.Fatalf("on pod b: host %q, members %v -- want the host (on the other pod) first and both listed",
			snap.Host, snap.Members)
	}

	// The host, on pod a, puts something on; the guest, on pod b, is told.
	a.send(map[string]any{"type": "load", "trackId": "t1"})
	if f := b.await("state"); f.State == nil || f.State.TrackID != "t1" || f.State.Version != 2 {
		t.Fatalf("the guest on the other pod was told %+v", f.State)
	}
	a.send(map[string]any{"type": "play"})
	got := b.await("state")
	if got.State.Status != "playing" {
		t.Fatalf("play did not cross pods: %+v", got.State)
	}
	// Two pods, one clock: the start the host's pod chose is a moment the
	// guest's pod's clients can wait for, not one from another timeline.
	if lead := got.State.StartedAtMs - got.ServerNowMs; lead < rooms.LeadMs-200 || lead > rooms.LeadMs+200 {
		t.Fatalf("the start is %d ms ahead as the other pod sees it, want about %d", lead, rooms.LeadMs)
	}

	b.say(uuid.NewString(), "hello from over here")
	if got := bodies(a.await("chat")); len(got) != 1 || got[0] != "hello from over here" {
		t.Fatalf("chat did not cross pods: %q", got)
	}

	// Authorisation is the same everywhere: the guest may not steer, whichever
	// pod they happen to have landed on.
	b.send(map[string]any{"type": "pause"})
	if e := b.await("error"); e.Code != "forbidden" {
		t.Fatalf("a guest on pod b steered: %q", e.Code)
	}

	// The host leaves for good. The guest, on the other pod, is handed the
	// room by whichever pod notices -- and can then actually steer.
	_ = a.ws.Close(websocket.StatusNormalClosure, "")
	for {
		if f := b.await("members"); f.Host == guest {
			break
		}
	}
	b.send(map[string]any{"type": "pause"})
	if f := b.await("state"); f.State.Status != "paused" {
		t.Fatalf("the new controller's pause did not take effect: %+v", f.State)
	}
}

// "Kill a pod mid-playback: clients reconnect, sync holds" -- the chaos case
// docs/04 has listed since before any of this existed, and one that is only
// worth running now. With the room in one process's memory, killing that
// process is the end of the room. With it in Redis, the room is somewhere
// else and the client only has to find it.
func TestARoomSurvivesTheDeathOfThePodItWasOn(t *testing.T) {
	servers, apis, bps := replicas(t, 2)
	host, guest := uuid.NewString(), uuid.NewString()
	room := open(t, apis[0], host, "host_only")
	id := room["id"].(string)
	ticket := func(s *api.Server, user string) string {
		body := `{"inviteCode":"` + room["inviteCode"].(string) + `"}`
		return jsonField(do(t, s, http.MethodPost, "/rooms/join", user, body).Body.Bytes(), "socketToken")
	}

	a := dial(t, servers[0], id, ticket(apis[0], host))
	a.await("snapshot")
	b := dial(t, servers[1], id, ticket(apis[1], guest))
	b.await("snapshot")
	ghost := uuid.NewString()
	g := dial(t, servers[0], id, ticket(apis[0], ghost))
	g.await("snapshot")
	a.send(map[string]any{"type": "load", "trackId": "t1"})
	b.await("state")
	a.send(map[string]any{"type": "play"})
	playing := b.await("state").State
	if playing.Status != "playing" || playing.Version != 3 {
		t.Fatalf("setup: %+v", playing)
	}

	// The pod dies: no goodbye to Redis, no close frames, connections cut.
	bps[0].Abandon()
	servers[0].CloseClientConnections()
	servers[0].Close()

	// The host's client does what the browser one does: asks again, saying
	// what it last saw, and this time reaches the other pod.
	back := dialResuming(t, servers[1], id, ticket(apis[1], host), "3")
	snap := back.await("snapshot")
	if !snap.Resumed {
		t.Fatal("the room was not found as it was left: the reconnect was not resumed")
	}
	if snap.State == nil || *snap.State != *playing {
		t.Fatalf("the room came back as %+v, was %+v", snap.State, playing)
	}
	if snap.Host != host {
		t.Fatalf("the controls are with %q after the owner came back", snap.Host)
	}

	// The ghost was connected only to the pod that died, and does not come
	// back. Nobody arrives, nobody leaves, nobody touches anything: the guest
	// still has to be told, by a pod that worked it out, because the one that
	// would have said so is the one that died. The host is first in the list
	// again -- their seniority was not lost with the pod either.
	//
	// First that the ghost is out of touch, then that they have gone.
	want, sawAway := []string{host, guest}, false
	for deadline := time.Now().Add(5 * time.Second); ; {
		f := b.await("members")
		sawAway = sawAway || slices.Contains(f.Away, ghost) && slices.Contains(f.Members, ghost)
		if got := f.Members; slices.Equal(got, want) {
			break
		} else if time.Now().After(deadline) {
			t.Fatalf("the last list the guest was sent is %v, want %v with the ghost %s gone", got, want, ghost)
		}
	}
	if !sawAway {
		t.Fatal("the ghost went from connected to gone without ever being shown as reconnecting")
	}
}
