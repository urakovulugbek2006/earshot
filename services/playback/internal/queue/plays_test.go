package queue

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/plays"
)

// played is how often each of these tracks has been noted as played.
func (u user) played(t *testing.T, ids ...string) []int {
	t.Helper()
	counts := make([]int, len(ids))
	for i, id := range ids {
		if err := pool.QueryRow(ctx, `select count(*) from playback.outbox_events
			where aggregate_type = 'play' and aggregate_id = $1 and payload->>'userId' = $2`, id, string(u)).Scan(&counts[i]); err != nil {
			t.Fatal(err)
		}
	}
	return counts
}

func TestAPlayIsThirtySecondsHeard(t *testing.T) {
	type step struct {
		// How long after the one before, and what was said then.
		after time.Duration
		item  int
		over  obj
	}
	const s = time.Second
	take, paused, over := obj{"take": true}, obj{"isPlaying": false}, obj{"finished": true, "isPlaying": false}
	for what, c := range map[string]struct {
		steps []step
		want  [2]int
	}{
		"not quite":                  {[]step{{0, 0, take}, {10 * s, 0, nil}, {10 * s, 0, nil}, {9 * s, 0, nil}}, [2]int{0, 0}},
		"enough, and on":             {[]step{{0, 0, take}, {10 * s, 0, nil}, {10 * s, 0, nil}, {10 * s, 0, nil}, {10 * s, 0, nil}, {29 * s, 0, nil}}, [2]int{1, 0}},
		"a position is only claimed": {[]step{{0, 0, take}, {s, 0, obj{"positionMs": 200_000}}, {s, 0, over}}, [2]int{0, 0}},
		"paused is not heard":        {[]step{{0, 0, take}, {20 * s, 0, paused}, {25 * s, 0, take}, {9 * s, 0, nil}}, [2]int{0, 0}},
		"but it is not forgotten":    {[]step{{0, 0, take}, {20 * s, 0, paused}, {time.Hour, 0, take}, {11 * s, 0, nil}}, [2]int{1, 0}},
		"a closed lid is silence":    {[]step{{0, 0, take}, {20 * s, 0, nil}, {time.Hour, 0, take}}, [2]int{0, 0}},
		"carried on with elsewhere":  {[]step{{0, 0, take}, {20 * s, 0, obj{"take": true, "deviceId": uuid.NewString()}}, {11 * s, 0, take}}, [2]int{1, 0}},
		"up to the next one":         {[]step{{0, 0, take}, {25 * s, 0, nil}, {6 * s, 1, take}, {25 * s, 1, nil}}, [2]int{1, 0}},
		"the end is a report too":    {[]step{{0, 0, take}, {25 * s, 0, nil}, {6 * s, 0, over}}, [2]int{1, 0}},
		"again from the start":       {[]step{{0, 0, take}, {29 * s, 0, nil}, {2 * s, 0, over}, {0, 0, nil}, {29 * s, 0, nil}, {2 * s, 0, over}}, [2]int{2, 0}},
		"over, and not yet again":    {[]step{{0, 0, take}, {29 * s, 0, over}, {0, 0, nil}, {29 * s, 0, nil}}, [2]int{0, 0}},
		"left and come back to":      {[]step{{0, 0, take}, {20 * s, 1, take}, {20 * s, 0, take}, {20 * s, 0, nil}}, [2]int{0, 0}},
	} {
		t.Run(what, func(t *testing.T) {
			u, device, id := newUser(), uuid.NewString(), tracks(2)
			q := u.fill(t, id...)
			for _, step := range c.steps {
				u.ago(t, step.after)
				body := obj{"deviceId": device, "itemId": q[step.item].ID, "isPlaying": true}
				for k, v := range step.over {
					body[k] = v
				}
				u.do(t, 204, "PUT", "/state", body, nil)
			}
			if got := u.played(t, id...); [2]int(got) != c.want {
				t.Errorf("played %v times, want %v", got, c.want)
			}
		})
	}
}

func TestWhatWasHeardOutlivesTheQueueItWasIn(t *testing.T) {
	u, device, id := newUser(), uuid.NewString(), tracks(2)
	report := func(item itemJSON, want int, over obj) {
		t.Helper()
		body := obj{"deviceId": device, "itemId": item.ID, "isPlaying": true}
		for k, v := range over {
			body[k] = v
		}
		u.do(t, want, "PUT", "/state", body, nil)
	}
	report(u.fill(t, id[0])[0], 204, obj{"take": true})
	u.ago(t, 29*time.Second)
	// Another queue, started while the first was still playing.
	next := u.fill(t, id[1])[0]
	u.ago(t, time.Second)
	report(next, 204, obj{"take": true})
	if got := u.played(t, id...); [2]int(got) != [2]int{0, 0} {
		t.Errorf("silent for thirty seconds and played %v", got)
	}

	report(next, 204, nil)
	u.ago(t, 20*time.Second)
	report(next, 204, nil)
	next = u.fill(t, id[0])[0]
	u.ago(t, 11*time.Second)
	// Somebody else's report neither adds to it nor ends it.
	u.do(t, 409, "PUT", "/state", obj{"deviceId": uuid.NewString(), "itemId": next.ID, "isPlaying": true}, nil)
	if got := u.played(t, id...); [2]int(got) != [2]int{0, 0} {
		t.Errorf("a refused report played %v", got)
	}
	report(next, 204, obj{"take": true})
	if got := u.played(t, id...); [2]int(got) != [2]int{0, 1} {
		t.Errorf("played %v, and the second was heard", got)
	}
}

func TestPlaysWaitForAnalytics(t *testing.T) {
	if _, err := pool.Exec(ctx, `delete from playback.outbox_events`); err != nil {
		t.Fatal(err)
	}
	status := http.StatusServiceUnavailable
	var got []plays.Event
	analytics := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct{ Plays []plays.Event }
		_ = json.NewDecoder(r.Body).Decode(&body)
		got = body.Plays
		w.WriteHeader(status)
	}))
	defer analytics.Close()
	relay := &plays.Relay{Pool: pool, Table: Outbox, URL: analytics.URL}

	u, track := newUser(), uuid.NewString()
	e := plays.Event{ID: uuid.NewString(), UserID: string(u), TrackID: track, HeardAt: time.Now().UTC().Truncate(time.Millisecond)}
	for range 2 {
		if err := plays.Note(ctx, pool, Outbox, e); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := relay.Step(ctx); err == nil || n != 0 {
		t.Fatalf("not taken, and %d were sent, %v", n, err)
	}
	status = http.StatusNoContent
	if n, err := relay.Step(ctx); err != nil || n != 1 || len(got) != 1 || got[0] != e {
		t.Fatalf("sent %d, %v: %+v, want %+v", n, err, got, e)
	}
	if n, err := relay.Step(ctx); err != nil || n != 0 {
		t.Fatalf("sent %d again, %v", n, err)
	}
}
