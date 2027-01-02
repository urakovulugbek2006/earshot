package plays

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/plays"
)

// A real ClickHouse: that the same play twice is one is its doing and not ours.
func newServer(t *testing.T) *http.ServeMux {
	t.Helper()
	at := os.Getenv("CLICKHOUSE_URL")
	if at == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("CLICKHOUSE_URL is not set, and a suite that skips in CI tests nothing")
		}
		t.Skip("CLICKHOUSE_URL is not set; see docs/10-local-setup.md")
	}
	ctx := context.Background()
	store := NewStore(at, os.Getenv("CLICKHOUSE_USER"), os.Getenv("CLICKHOUSE_PASSWORD"),
		"test_"+strings.ReplaceAll(uuid.NewString(), "-", ""))
	// As often as the service starts.
	for range 2 {
		if err := store.Prepare(ctx); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if _, err := store.run(ctx, `drop database `+store.db, nil, nil); err != nil {
			t.Error(err)
		}
	})
	mux := http.NewServeMux()
	New(store).Mount(mux)
	return mux
}

func send(mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	return rec
}

func play(track string) plays.Event {
	return plays.Event{ID: uuid.NewString(), UserID: uuid.NewString(), TrackID: track, HeardAt: time.Now()}
}

func add(t *testing.T, mux *http.ServeMux, events ...plays.Event) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"plays": events})
	if rec := send(mux, "POST", "/plays", string(body)); rec.Code != 204 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
}

func counted(t *testing.T, mux *http.ServeMux, tracks ...string) map[string]int {
	t.Helper()
	rec := send(mux, "GET", "/plays?tracks="+strings.Join(tracks, ","), "")
	var body struct{ Plays map[string]int }
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != 200 || body.Plays == nil {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	return body.Plays
}

func TestAPlayArrivingTwiceIsOnePlay(t *testing.T) {
	mux := newServer(t)
	a, b, never := uuid.NewString(), uuid.NewString(), uuid.NewString()
	first, inRoom := play(a), play(a)
	inRoom.RoomID = uuid.NewString()
	add(t, mux, first, inRoom, play(b))
	add(t, mux, first, play(a)) // sent again with one more, after an answer that got lost
	if got := counted(t, mux, a, b, never); len(got) != 2 || got[a] != 3 || got[b] != 1 {
		t.Errorf("counted %v, want 3 and 1", got)
	}
	if got := counted(t, mux, never); len(got) != 0 {
		t.Errorf("nobody played it: %v", got)
	}

	// Two senders at once, each with the other's plays as well.
	c := uuid.NewString()
	all := make([]plays.Event, 100)
	for i := range all {
		all[i] = play(c)
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			add(t, mux, all...)
		}()
	}
	wg.Wait()
	if got := counted(t, mux, c); got[c] != 100 {
		t.Errorf("counted %d, want 100", got[c])
	}
}

func TestWhatIsNotAPlay(t *testing.T) {
	mux := newServer(t)
	id := uuid.NewString()
	event := func(id, user, track, room, at string) string {
		return fmt.Sprintf(`{"plays":[{"id":%q,"userId":%q,"trackId":%q,"roomId":%q,"heardAt":%q}]}`, id, user, track, room, at)
	}
	const at = "2027-01-01T00:00:00Z"
	tooMany := make([]plays.Event, 101)
	for i := range tooMany {
		tooMany[i] = play(id)
	}
	many, _ := json.Marshal(map[string]any{"plays": tooMany})
	for what, body := range map[string]string{
		"nothing": ``, "none": `{"plays":[]}`, "too many": string(many),
		"no id": event("", id, id, "", at), "no track": event(id, id, "x", "", at), "nobody": event(id, "", id, "", at),
		"a room that is not": event(id, id, id, "x", at),
		"never":              `{"plays":[{"id":"` + id + `","userId":"` + id + `","trackId":"` + id + `"}]}`,
	} {
		if rec := send(mux, "POST", "/plays", body); rec.Code != 422 {
			t.Errorf("%s: %d %s", what, rec.Code, rec.Body)
		}
	}
	for _, q := range []string{"", id + ",", "x')", strings.Repeat(id+",", 100) + id} {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/plays", nil)
		req.URL.RawQuery = "tracks=" + q
		mux.ServeHTTP(rec, req)
		if rec.Code != 422 {
			t.Errorf("%.50q: %d", q, rec.Code)
		}
	}
	if got := counted(t, mux, id); len(got) != 0 {
		t.Errorf("one of them was counted: %v", got)
	}
}

func TestNoClickHouseIsNotNoPlays(t *testing.T) {
	mux := http.NewServeMux()
	New(NewStore("http://127.0.0.1:1", "", "", "x")).Mount(mux)
	if rec := send(mux, "GET", "/plays?tracks="+uuid.NewString(), ""); rec.Code != 503 {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	body, _ := json.Marshal(map[string]any{"plays": []plays.Event{play(uuid.NewString())}})
	if rec := send(mux, "POST", "/plays", string(body)); rec.Code != 503 {
		t.Errorf("taken, and kept nowhere: %d", rec.Code)
	}
}
