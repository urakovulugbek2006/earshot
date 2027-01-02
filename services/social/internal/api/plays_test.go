package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Over two pods, because a reconnect may land on the other one and that must
// not make a second play of it.
func TestWhatIsHeardInARoomIsPlayedOncePerPerson(t *testing.T) {
	servers, apis, _ := replicas(t, 2)
	for _, s := range apis {
		s.PlayAfter = 200 * time.Millisecond
	}
	host, guest, silent := uuid.NewString(), uuid.NewString(), uuid.NewString()
	room := open(t, apis[0], host, "host_only")
	id := room["id"].(string)
	dialIn := func(pod int, user string) *client {
		t.Helper()
		res := do(t, apis[pod], http.MethodPost, "/rooms/join", user, `{"inviteCode":"`+room["inviteCode"].(string)+`"}`)
		var ticket struct{ SocketToken string }
		if err := json.Unmarshal(res.Body.Bytes(), &ticket); err != nil || res.Code != http.StatusOK {
			t.Fatalf("join: %d %s", res.Code, res.Body)
		}
		c := dial(t, servers[pod], id, ticket.SocketToken)
		c.await("snapshot")
		return c
	}
	plays := func(track string) map[string]int {
		t.Helper()
		rows, err := pool.Query(context.Background(), `select payload->>'userId', count(*) from social.outbox_events
			where aggregate_type = 'play' and aggregate_id = $1 and payload->>'roomId' = $2 group by 1`, track, id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		got := map[string]int{}
		for rows.Next() {
			var user string
			var n int
			if err := rows.Scan(&user, &n); err != nil {
				t.Fatal(err)
			}
			got[user] = n
		}
		return got
	}
	// Three heartbeats, which is time enough, and an answer after the last one
	// has been dealt with.
	hear := func(c *client, measured bool) {
		t.Helper()
		beat := map[string]any{"type": "heartbeat"}
		if measured {
			beat["driftMs"], beat["rttMs"], beat["action"] = 3, 20, "none"
		}
		for range 3 {
			c.send(beat)
			time.Sleep(110 * time.Millisecond)
		}
		c.send(beat)
		c.send(map[string]any{"type": "ping", "t0": 1})
		c.await("pong")
	}
	only := func(what string, got map[string]int, want map[string]int) {
		t.Helper()
		if len(got) != len(want) || got[host] != want[host] || got[guest] != want[guest] {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}

	h, g, s := dialIn(0, host), dialIn(1, guest), dialIn(0, silent)
	track, other := uuid.NewString(), uuid.NewString()
	h.send(map[string]any{"type": "load", "trackId": track})
	h.await("state")
	h.send(map[string]any{"type": "play"})
	h.await("state")
	hear(h, true)
	hear(g, true)
	hear(s, false)
	only("one each, and none for whoever heard nothing", plays(track), map[string]int{host: 1, guest: 1})

	// Cut, and back on the other pod.
	_ = g.ws.CloseNow()
	g = dialIn(0, guest)
	hear(g, true)
	hear(dialIn(1, guest), true) // and a second tab
	h.send(map[string]any{"type": "pause"})
	h.await("state")
	h.send(map[string]any{"type": "play"})
	h.await("state")
	hear(h, true)
	only("a reconnect, a tab and a pause", plays(track), map[string]int{host: 1, guest: 1})

	h.send(map[string]any{"type": "load", "trackId": other})
	h.await("state")
	h.send(map[string]any{"type": "load", "trackId": track})
	h.await("state")
	hear(h, true)
	only("put on again", plays(track), map[string]int{host: 2, guest: 1})
	only("put on and never heard", plays(other), nil)

	// What a browser is told to load is the host's word for it.
	h.send(map[string]any{"type": "load", "trackId": "nonsense"})
	h.await("state")
	hear(h, true)
}
