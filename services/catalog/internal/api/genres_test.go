package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/services/catalog/internal/api"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
)

// genresOf is what there is to choose from, in the order it is offered, and
// the id of each.
func genresOf(t *testing.T, mux *http.ServeMux) (names []string, id map[string]string) {
	t.Helper()
	res := get(t, mux, "/genres")
	var page struct{ Items []struct{ ID, Name string } }
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || res.Code != http.StatusOK || page.Items == nil {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	id = map[string]string{}
	for _, g := range page.Items {
		names, id[g.Name] = append(names, g.Name), g.ID
	}
	return names, id
}

// publishAs is publishTrack with its genres.
func publishAs(t *testing.T, mux *http.ServeMux, title, artist string, genres ...string) string {
	t.Helper()
	return publishOn(t, mux, title, artist, "&"+url.Values{"genre": genres}.Encode())
}

func listed(t *testing.T, mux *http.ServeMux, path string) (ids []string, next string) {
	t.Helper()
	res := get(t, mux, path)
	var page trackPage
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || res.Code != http.StatusOK {
		t.Fatalf("%s: %d %s", path, res.Code, res.Body)
	}
	for _, tr := range page.Items {
		ids = append(ids, tr.ID)
	}
	if page.NextCursor != nil {
		next = *page.NextCursor
	}
	return ids, next
}

func TestAGenreHasItsTracksAndNoOthers(t *testing.T) {
	mux, _ := newServer(t)
	if names, _ := genresOf(t, mux); names != nil {
		t.Fatalf("an empty catalogue has %v", names)
	}
	first := publishAs(t, mux, "Bir", "Nazira", "Folk", "Pop")
	// The same two genres, as somebody else would type them, and one twice.
	second := publishAs(t, mux, "Ikki", "Bobur", " pop ", "POP", "Hip   hop")
	publishAs(t, mux, "Uch", "Nazira", "Folk")
	third := publishAs(t, mux, "Toʻrt", "Nazira", "Pop")
	publishTrack(t, mux, "Besh", "Nazira")

	names, id := genresOf(t, mux)
	if want := []string{"Pop", "Folk", "Hip hop"}; !slices.Equal(names, want) {
		t.Fatalf("%q, want %q", names, want)
	}
	got, next := listed(t, mux, "/tracks?limit=2&genre="+id["Pop"])
	rest, end := listed(t, mux, "/tracks?limit=2&genre="+id["Pop"]+"&cursor="+next)
	if want := []string{third, second, first}; !slices.Equal(append(got, rest...), want) || end != "" {
		t.Errorf("%v and %v, want %v", got, rest, want)
	}
	if got, _ := listed(t, mux, "/tracks?genre="+uuid.NewString()); got != nil {
		t.Errorf("a genre there is not has %v", got)
	}

	// There is nothing to choose once there is nothing to hear.
	sql(t, `update catalog.tracks set withdrawn_at = now() where id = $1`, second)
	if names, _ := genresOf(t, mux); !slices.Equal(names, []string{"Folk", "Pop"}) {
		t.Errorf("with the only hip hop withdrawn: %q", names)
	}
	// A mood is a tag as well, and is not a genre.
	sql(t, `with mood as (insert into catalog.tags (kind, name) values ('mood', 'Calm') returning id)
		insert into catalog.track_tags select $1, id from mood`, first)
	if names, _ := genresOf(t, mux); slices.Contains(names, "Calm") {
		t.Errorf("offered %q", names)
	}
}

func TestAGenreThatMakesNoSenseIsRefused(t *testing.T) {
	mux, _ := newServer(t)
	up := func(genres string) int {
		req := httptest.NewRequest(http.MethodPost, "/uploads?licence=CC-BY-4.0&title=T&artist=A"+genres, strings.NewReader("x"))
		req.Header.Set("X-Earshot-User", uuid.NewString())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code
	}
	for _, bad := range []string{"&genre=", "&genre=Pop&genre=+", "&genre=" + strings.Repeat("p", 61),
		strings.Repeat("&genre=Pop", 6)} {
		if got := up(bad); got != http.StatusUnprocessableEntity {
			t.Errorf("%q got %d", bad, got)
		}
	}
	// Sixty letters, whatever alphabet they are in.
	if got := up("&genre=" + url.QueryEscape(strings.Repeat("ж", 60))); got != http.StatusAccepted {
		t.Errorf("a long one got %d", got)
	}
	for _, path := range []string{"/tracks?genre=Pop", "/search?q=x&genre=Pop"} {
		if res := get(t, mux, path); res.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s: got %d", path, res.Code)
		}
	}
}

// Another worker has made one genre and is about to make a second. This one has
// the same two, said the other way round: if it made its first and then waited,
// each would be waiting for the other.
func TestTracksFinishedAtOnceCanMakeTheSameGenres(t *testing.T) {
	mux, _ := newServer(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	other, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(ctx) //nolint:errcheck // no-op after a commit
	makes := func(name string) {
		if _, err := other.Exec(ctx, `insert into catalog.tags (kind, name) values ('genre', $1)`, name); err != nil {
			t.Fatalf("making %s: %v", name, err)
		}
	}
	makes("Folk")

	id := uuid.NewString()
	sql(t, `insert into catalog.uploads (id, uploaded_by, original_key, status, title, artist_name, genres)
		values ($1, $1, 'k', 'transcoding', 'T', 'A', '{pop,folk}')`, id)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/uploads/"+id+"/published",
			strings.NewReader(fmt.Sprintf(`{"trackId":%q,"durationMs":9000,"renditions":[
				{"bitrateKbps":128,"segmentSeconds":4,"playlistKey":"k","durationMs":9000}]}`, uuid.NewString()))))
		done <- rec
	}()
	for waiting := false; !waiting; time.Sleep(5 * time.Millisecond) {
		if err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock' and query like '%catalog.tags%')`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	makes("Pop")
	if err := other.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if rec := <-done; rec.Code != http.StatusOK {
		t.Fatalf("publish: %d %s", rec.Code, rec.Body)
	}
	if names, _ := genresOf(t, mux); !slices.Equal(names, []string{"Folk", "Pop"}) {
		t.Errorf("%q", names)
	}
}

func TestSearchKeepsToAGenre(t *testing.T) {
	mux, relay := newSearch(t)
	publishAs(t, mux, "Tun", "Nazira", "Folk")
	gone := publishAs(t, mux, "Tun sokin", "Nazira", "Jazz")
	publishAs(t, mux, "Tun boʻyi", "Tunda", "Pop", "Folk")
	publishOn(t, mux, "Tun va kun", "Tundagi", "&album=Tunlar&position=1&genre=Pop")
	caughtUp(t, relay)
	_, id := genresOf(t, mux)

	shape := func(genre string) string {
		f := find(t, mux, "tun", "&genre="+genre)
		return fmt.Sprintf("%d %d %d", len(f.Tracks), len(f.Artists), len(f.Albums))
	}
	for genre, want := range map[string]string{
		"": "4 2 1", id["Folk"]: "2 1 0", id["Pop"]: "2 2 1", id["Jazz"]: "1 0 0", uuid.NewString(): "0 0 0",
	} {
		if got := shape(genre); got != want {
			t.Errorf("genre %q found %s, want %s", genre, got, want)
		}
	}
	if f := find(t, mux, "nazira", "&genre="+id["Jazz"]); len(f.Artists) != 1 {
		t.Errorf("who made the only jazz: %+v", f)
	}
	// By its name it is not found: that is what the filter is for.
	if f := find(t, mux, "folk", ""); len(f.Tracks) != 0 {
		t.Errorf("%+v", f)
	}

	// Somebody whose jazz is gone is not who made it any more.
	sql(t, `update catalog.tracks set withdrawn_at = now() where id = $1`, gone)
	sql(t, `insert into catalog.outbox_events (aggregate_type, aggregate_id, event_type, payload)
	        values ('track', $1, 'TrackWithdrawn', '{}')`, gone)
	caughtUp(t, relay)
	if f := find(t, mux, "nazira", "&genre="+id["Jazz"]); len(f.Artists) != 0 {
		t.Errorf("still %+v", f)
	}
}

func TestGenresAreNotCountedForEverybodyAnew(t *testing.T) {
	mux, _ := newServer(t)
	publishAs(t, mux, "Bir", "Nazira", "Folk")

	now := time.Now()
	s := api.New(store.New(pool), nil)
	s.Now, s.GenresFor = func() time.Time { return now }, 10*time.Second
	kept := s.Routes()
	if names, _ := genresOf(t, kept); !slices.Equal(names, []string{"Folk"}) {
		t.Fatalf("%q", names)
	}
	publishAs(t, mux, "Ikki", "Nazira", "Pop")
	if names, _ := genresOf(t, kept); !slices.Equal(names, []string{"Folk"}) {
		t.Errorf("counted again at once: %q", names)
	}
	now = now.Add(11 * time.Second)
	if names, _ := genresOf(t, kept); len(names) != 2 {
		t.Errorf("and not when it was time to: %q", names)
	}
}

// One plan for all genres is made for a middling one. For a small one it reads
// the whole catalogue, and Postgres goes over to it after five.
func TestEveryGenreAndArtistIsPlannedFor(t *testing.T) {
	mux, _ := newServer(t)
	publishAs(t, mux, "Bir", "Nazira", "Folk")
	for range 8 {
		listed(t, mux, "/tracks?genre="+uuid.NewString())
		if _, _, err := store.New(pool).ListTracks(t.Context(), store.Among{ArtistID: uuid.NewString()}, "", 20); err != nil {
			t.Fatal(err)
		}
	}
	for _, conn := range pool.AcquireAllIdle(t.Context()) {
		defer conn.Release()
		var shared int
		if err := conn.QueryRow(t.Context(), `select coalesce(sum(generic_plans), 0) from pg_prepared_statements
			where statement ~ '^\s*with page' and statement ~ 'track_tags g|track_artists m'`).Scan(&shared); err != nil {
			t.Fatal(err)
		}
		if shared > 0 {
			t.Errorf("%d were looked for by a plan made for no one of them", shared)
		}
	}
}
