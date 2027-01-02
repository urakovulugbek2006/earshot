package queue

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/urakovulugbek2006/earshot/pkg/pgtest"
)

var (
	pool *pgxpool.Pool
	mux  = http.NewServeMux()
	ctx  = context.Background()
)

func TestMain(m *testing.M) {
	var drop func()
	pool, drop = pgtest.Fresh("queue", "../../migrations")
	New(pool).Mount(mux)
	code := m.Run()
	drop()
	os.Exit(code)
}

type user string

func newUser() user { return user(uuid.NewString()) }

func (u user) send(method, path string, body any) *httptest.ResponseRecorder {
	raw, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, strings.NewReader(string(raw)))
	req.Header.Set("X-Earshot-User", string(u))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func (u user) do(t *testing.T, want int, method, path string, body, into any) {
	t.Helper()
	rec := u.send(method, path, body)
	if rec.Code != want {
		t.Fatalf("%s %s %v: %d, want %d: %s", method, path, body, rec.Code, want, rec.Body)
	}
	if into != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
}

type obj = map[string]any

func tracks(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = uuid.NewString()
	}
	return ids
}

func (u user) fill(t *testing.T, ids ...string) []itemJSON {
	t.Helper()
	var q queueJSON
	u.do(t, 200, "PUT", "/queue", obj{"trackIds": ids}, &q)
	return q.Items
}

func (u user) items(t *testing.T) []itemJSON {
	t.Helper()
	var q queueJSON
	u.do(t, 200, "GET", "/queue", nil, &q)
	return q.Items
}

func (u user) queued(t *testing.T) []string {
	t.Helper()
	ids := []string{}
	for _, i := range u.items(t) {
		ids = append(ids, i.TrackID)
	}
	return ids
}

func (u user) state(t *testing.T) stateJSON {
	t.Helper()
	var s stateJSON
	u.do(t, 200, "GET", "/state", nil, &s)
	return s
}

func (u user) recent(t *testing.T) []string {
	t.Helper()
	var r struct{ TrackIDs []string }
	u.do(t, 200, "GET", "/recently-played?limit=100", nil, &r)
	return r.TrackIDs
}

func same(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("got  %v\nwant %v", got, want)
	}
}

func TestTheOrderIsWhatWasAskedFor(t *testing.T) {
	u, id := newUser(), tracks(5)
	if u.items(t) == nil {
		t.Fatal("an empty queue has to be a list")
	}
	q := u.fill(t, id[0], id[1], id[2])
	same(t, u.queued(t), id[0], id[1], id[2])

	u.do(t, 201, "POST", "/queue/items", obj{"trackId": id[3]}, nil)
	u.do(t, 201, "POST", "/queue/items", obj{"trackId": id[4], "after": q[0].ID}, nil)
	same(t, u.queued(t), id[0], id[4], id[1], id[2], id[3])

	u.do(t, 200, "PATCH", "/queue/items/"+q[2].ID, obj{"after": nil, "before": q[0].ID}, nil)
	same(t, u.queued(t), id[2], id[0], id[4], id[1], id[3])

	u.do(t, 204, "DELETE", "/queue/items/"+q[0].ID, nil, nil)
	u.do(t, 404, "DELETE", "/queue/items/"+q[0].ID, nil, nil)
	same(t, u.queued(t), id[2], id[4], id[1], id[3])

	// The same track twice is two items.
	u.fill(t, id[0], id[0])
	same(t, u.queued(t), id[0], id[0])
}

func TestAQueueIsNobodyElsesBusiness(t *testing.T) {
	u, other, id := newUser(), newUser(), tracks(2)
	mine := u.fill(t, id...)[0].ID
	theirs := other.fill(t, id...)[0].ID
	device := uuid.NewString()

	other.do(t, 404, "DELETE", "/queue/items/"+mine, nil, nil)
	other.do(t, 404, "PATCH", "/queue/items/"+mine, obj{"after": theirs}, nil)
	other.do(t, 404, "PATCH", "/queue/items/"+theirs, obj{"after": mine}, nil)
	other.do(t, 404, "POST", "/queue/items", obj{"trackId": id[0], "after": mine}, nil)
	other.do(t, 404, "PUT", "/state", obj{"deviceId": device, "itemId": mine, "take": true}, nil)
	same(t, u.queued(t), id...)
	if u.send("GET", "/queue", nil).Code != 200 || user("").send("GET", "/queue", nil).Code != 401 {
		t.Fatal("somebody without a name was let in")
	}
}

func TestWhatIsNotARequest(t *testing.T) {
	u, id := newUser(), tracks(1)
	item := u.fill(t, id...)[0].ID
	device := uuid.NewString()
	for _, c := range []struct {
		method, path string
		body         obj
	}{
		{"PUT", "/queue", obj{"trackIds": []string{}}},
		{"PUT", "/queue", obj{"trackIds": []string{"x"}}},
		{"PUT", "/queue", obj{"trackIds": tracks(MaxItems + 1)}},
		{"PUT", "/queue", obj{"trackIds": tracks(2), "first": 2}},
		{"PUT", "/queue", obj{"trackIds": tracks(2), "first": -1}},
		{"PATCH", "/queue", obj{}},
		{"PATCH", "/queue", obj{"repeat": "twice"}},
		{"POST", "/queue/items", obj{"trackId": "x"}},
		{"POST", "/queue/items", obj{"trackId": id[0], "after": "x"}},
		{"PATCH", "/queue/items/" + item, obj{}},
		{"PATCH", "/queue/items/" + item, obj{"after": item}},
		{"PUT", "/state", obj{"deviceId": device}},
		{"PUT", "/state", obj{"itemId": item}},
		{"PUT", "/state", obj{"deviceId": device, "itemId": item, "positionMs": -1}},
		{"PUT", "/state", obj{"deviceId": device, "itemId": item, "positionMs": 1 << 40}},
	} {
		u.do(t, 422, c.method, c.path, c.body, nil)
	}
	same(t, u.queued(t), id...)
}

func TestTwoDevicesAddingAtOnceLoseNothing(t *testing.T) {
	for range 20 {
		// Somebody new, so that the queue itself is made by all of them at once.
		u := newUser()
		var wg sync.WaitGroup
		for range 8 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if rec := u.send("POST", "/queue/items", obj{"trackId": uuid.NewString()}); rec.Code != 201 {
					t.Errorf("%d %s", rec.Code, rec.Body)
				}
			}()
		}
		wg.Wait()
		if n := len(u.items(t)); n != 8 {
			t.Fatalf("%d of 8", n)
		}
	}
}

func TestAFullQueueForgetsWhatWasPlayedAndNothingElse(t *testing.T) {
	u, id := newUser(), tracks(MaxItems)
	q := u.fill(t, id...)
	u.do(t, 422, "POST", "/queue/items", obj{"trackId": id[0]}, nil)

	u.do(t, 204, "PUT", "/state", obj{"deviceId": uuid.NewString(), "itemId": q[1].ID, "take": true}, nil)
	u.do(t, 201, "POST", "/queue/items", obj{"trackId": id[0]}, nil)
	same(t, u.queued(t), append(slices.Clone(id[1:]), id[0])...)
	// What is playing is not the past yet.
	u.do(t, 422, "POST", "/queue/items", obj{"trackId": id[0]}, nil)
}

func (u user) queue(t *testing.T, method string, body any) (q queueJSON, ids []string) {
	t.Helper()
	u.do(t, 200, method, "/queue", body, &q)
	for _, i := range q.Items {
		ids = append(ids, i.TrackID)
	}
	return q, ids
}

func TestShuffleIsAnOrderBesideTheOneThingsWereLinedUpIn(t *testing.T) {
	u, id := newUser(), tracks(20)
	was := u.fill(t, id...)
	byArtist := [][]string{id[:10], id[10:]}
	q, now := u.queue(t, "PATCH", obj{"shuffled": true, "first": was[7].ID, "byArtist": byArtist})
	if !q.Shuffled || now[0] != id[7] || slices.Equal(now, id) {
		t.Fatalf("shuffled: %v, and it starts %v", q.Shuffled, now[:3])
	}
	for i := 1; i < len(now); i++ {
		if slices.Contains(id[:10], now[i]) == slices.Contains(id[:10], now[i-1]) {
			t.Fatalf("two by one artist at %d, and there are as many by the other", i)
		}
	}
	same(t, u.queued(t), now...)
	// The other device asks for what it already is.
	_, again := u.queue(t, "PATCH", obj{"shuffled": true, "first": was[3].ID})
	same(t, again, now...)

	// Moved here, added to both, taken out of both.
	u.do(t, 200, "PATCH", "/queue/items/"+q.Items[19].ID, obj{"before": q.Items[0].ID}, nil)
	u.do(t, 204, "DELETE", "/queue/items/"+q.Items[5].ID, nil, nil)
	next, last := tracks(1)[0], tracks(1)[0]
	u.do(t, 201, "POST", "/queue/items", obj{"trackId": next, "after": was[7].ID}, nil)
	u.do(t, 201, "POST", "/queue/items", obj{"trackId": last}, nil)
	want := append([]string{now[19], now[0], next}, now[1:19]...)
	want = append(slices.DeleteFunc(want, func(t string) bool { return t == now[5] }), last)
	same(t, u.queued(t), want...)

	q, lined := u.queue(t, "PATCH", obj{"shuffled": false})
	want = append(slices.Insert(slices.Clone(id), 8, next), last)
	want = slices.DeleteFunc(want, func(t string) bool { return t == now[5] })
	same(t, lined, want...)
	if q.Shuffled {
		t.Error("still shuffled")
	}
}

func TestAQueueMadeWhileShuffledIsShuffled(t *testing.T) {
	u, id := newUser(), tracks(30)
	if q, _ := u.queue(t, "PATCH", obj{"shuffled": true}); !q.Shuffled || q.Repeat != "off" {
		t.Fatalf("an empty one is %+v", q)
	}
	q, now := u.queue(t, "PUT", obj{"trackIds": id, "first": 12, "byArtist": [][]string{id[:15], id[15:]}})
	if !q.Shuffled || now[0] != id[12] || slices.Equal(now[1:5], id[:4]) {
		t.Fatalf("%v, %v", q.Shuffled, now)
	}
	for i := 1; i < len(now); i++ {
		if slices.Contains(id[:15], now[i]) == slices.Contains(id[:15], now[i-1]) {
			t.Fatalf("two by one artist at %d", i)
		}
	}
	_, lined := u.queue(t, "PATCH", obj{"shuffled": false})
	same(t, lined, id...)
	// The order it is played in is the one asked for, if it is not shuffled.
	_, now = u.queue(t, "PUT", obj{"trackIds": id, "first": 12})
	same(t, now, id...)
}

func TestRepeatAndShuffleAreKeptApart(t *testing.T) {
	u := newUser()
	u.queue(t, "PATCH", obj{"repeat": "all"})
	u.queue(t, "PATCH", obj{"shuffled": true})
	if q, _ := u.queue(t, "GET", nil); q.Repeat != "all" || !q.Shuffled {
		t.Errorf("%+v", q)
	}
	u.queue(t, "PATCH", obj{"repeat": "one"})
	// Neither goes with what was in the queue.
	u.fill(t, tracks(2)...)
	u.do(t, 204, "DELETE", "/queue", nil, nil)
	if q, _ := u.queue(t, "GET", nil); q.Repeat != "one" || !q.Shuffled {
		t.Errorf("%+v", q)
	}
	if q, _ := newUser().queue(t, "GET", nil); q.Repeat != "off" || q.Shuffled {
		t.Errorf("somebody new has %+v", q)
	}
}

func TestAFullShuffledQueueForgetsWhatWasPlayedFirst(t *testing.T) {
	u, id := newUser(), tracks(MaxItems)
	u.queue(t, "PATCH", obj{"shuffled": true})
	// As much as anybody can ask for at once has to fit in one request.
	q, now := u.queue(t, "PUT", obj{"trackIds": id, "first": MaxItems - 1, "byArtist": [][]string{id[:250], id[250:]}})
	u.do(t, 422, "POST", "/queue/items", obj{"trackId": id[0]}, nil)
	u.do(t, 204, "PUT", "/state", obj{"deviceId": uuid.NewString(), "itemId": q.Items[2].ID, "take": true}, nil)
	u.do(t, 201, "POST", "/queue/items", obj{"trackId": id[0]}, nil)
	same(t, u.queued(t), append(now[1:], id[0])...)
}

func TestClearingLeavesWhatIsPlaying(t *testing.T) {
	u, id := newUser(), tracks(3)
	q := u.fill(t, id...)
	u.do(t, 204, "PUT", "/state", obj{"deviceId": uuid.NewString(), "itemId": q[1].ID, "take": true}, nil)
	u.do(t, 204, "DELETE", "/queue", nil, nil)
	same(t, u.queued(t), id[1])
}

// ago makes the last report older than it is.
func (u user) ago(t *testing.T, d time.Duration) {
	t.Helper()
	if _, err := pool.Exec(ctx, `update playback.play_states set updated_at = updated_at - $2::interval
		where user_id = $1`, string(u), d); err != nil {
		t.Fatal(err)
	}
}

func TestAnotherDeviceLandsOnTheSameSecond(t *testing.T) {
	u, laptop, phone := newUser(), uuid.NewString(), uuid.NewString()
	if s := u.state(t); s.Item != nil || s.IsPlaying || s.PositionMs != 0 {
		t.Fatalf("somebody who never played anything: %+v", s)
	}
	q := u.fill(t, tracks(2)...)
	report := func(want int, device string, over obj) {
		t.Helper()
		body := obj{"deviceId": device, "itemId": q[0].ID, "positionMs": 60_000, "isPlaying": true}
		for k, v := range over {
			body[k] = v
		}
		u.do(t, want, "PUT", "/state", body, nil)
	}
	at := func(what string, ms int64, playing bool, device string) {
		t.Helper()
		s := u.state(t)
		if s.Item == nil || s.Item.ID != q[0].ID || s.PositionMs < ms || s.PositionMs > ms+900 ||
			s.IsPlaying != playing || *s.DeviceID != device {
			t.Fatalf("%s: %+v", what, s)
		}
	}
	report(204, laptop, obj{"take": true})
	u.ago(t, 7*time.Second)
	at("playing, and said so 7 s ago", 67_000, true, laptop)

	// A closed lid says nothing. It is where it last said, not where it
	// would have got to.
	u.ago(t, time.Hour)
	at("not heard of for an hour", 60_000, false, laptop)

	report(204, laptop, obj{"isPlaying": false, "positionMs": 80_000})
	u.ago(t, 7*time.Second)
	at("paused", 80_000, false, laptop)

	report(409, phone, nil)
	at("the phone did not press play", 80_000, false, laptop)
	report(204, phone, obj{"take": true, "positionMs": 80_000})
	report(409, laptop, obj{"positionMs": 5})
	at("the phone did", 80_000, true, phone)

	u.do(t, 204, "DELETE", "/queue/items/"+q[0].ID, nil, nil)
	if s := u.state(t); s.Item != nil || s.IsPlaying || s.PositionMs != 0 {
		t.Fatalf("a position in nothing: %+v", s)
	}
}

func TestWhatCountsAsPlayed(t *testing.T) {
	u, device, id := newUser(), uuid.NewString(), tracks(4)
	q := u.fill(t, id...)
	report := func(i int, over obj) {
		t.Helper()
		body := obj{"deviceId": device, "itemId": q[i].ID, "isPlaying": true}
		for k, v := range over {
			body[k] = v
		}
		u.do(t, 204, "PUT", "/state", body, nil)
	}
	if got := u.recent(t); got == nil || len(got) != 0 {
		t.Fatalf("somebody who played nothing: %v", got)
	}
	report(0, obj{"take": true})
	report(0, obj{"positionMs": 4_999})
	report(1, obj{"take": true, "positionMs": 50_000}) // picked up half way, nothing heard yet
	same(t, u.recent(t))
	report(1, obj{"positionMs": 5_000})
	same(t, u.recent(t), id[1])
	report(2, obj{"finished": true, "positionMs": 4_000}) // shorter than that, and over
	same(t, u.recent(t), id[2], id[1])
	if s := u.state(t); s.PositionMs != 0 || s.IsPlaying {
		t.Fatalf("finished, and at %+v", s)
	}
	// Again is not twice.
	report(1, obj{"finished": true})
	same(t, u.recent(t), id[1], id[2])
	// Taking a track out of the queue does not unplay it.
	u.do(t, 204, "DELETE", "/queue", nil, nil)
	same(t, u.recent(t), id[1], id[2])
}

func TestTheHistoryDoesNotGrowForever(t *testing.T) {
	u, last := newUser(), uuid.NewString()
	if _, err := pool.Exec(ctx, `insert into playback.recently_played (user_id, track_id, played_at)
		select $1, gen_random_uuid(), now() - n * interval '1 minute' from generate_series(1, $2) n`,
		string(u), maxRecent); err != nil {
		t.Fatal(err)
	}
	q := u.fill(t, last)
	u.do(t, 204, "PUT", "/state",
		obj{"deviceId": uuid.NewString(), "itemId": q[0].ID, "take": true, "finished": true}, nil)
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from playback.recently_played where user_id = $1`,
		string(u)).Scan(&n); err != nil || n != maxRecent {
		t.Fatal(n, err)
	}
	if got := u.recent(t); got[0] != last {
		t.Fatal("the one just finished is not at the top")
	}
}

func TestTwoDevicesReportingWhileTheQueueChanges(t *testing.T) {
	u := newUser()
	var wg sync.WaitGroup
	u.fill(t, tracks(10)...)
	for w := range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			device := uuid.NewString()
			for i := range 25 {
				var rec *httptest.ResponseRecorder
				switch w {
				case 0:
					rec = u.send("PUT", "/queue", obj{"trackIds": tracks(10)})
				case 1:
					rec = u.send("PATCH", "/queue", obj{"shuffled": i%2 == 0})
				default:
					var q queueJSON
					_ = json.Unmarshal(u.send("GET", "/queue", nil).Body.Bytes(), &q)
					rec = u.send("PUT", "/state", obj{"deviceId": device, "itemId": q.Items[i%10].ID,
						"positionMs": 20_000, "take": true})
				}
				if rec.Code >= 500 {
					t.Error(fmt.Sprint(rec.Code, rec.Body))
				}
			}
		}()
	}
	wg.Wait()
	// Either all of it has a place in the shuffled order or none of it has.
	var half int
	if err := pool.QueryRow(ctx, `select count(*) from playback.queue_items i
		join playback.queues q on q.id = i.queue_id
		where q.user_id = $1 and q.shuffled <> (i.play_key is not null)`, string(u)).Scan(&half); err != nil || half > 0 {
		t.Errorf("%d items are in the wrong order, %v", half, err)
	}
}
