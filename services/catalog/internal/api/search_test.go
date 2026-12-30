package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/meili"
	"github.com/urakovulugbek2006/earshot/pkg/storage"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/search"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
)

// A real engine, because what is being asked is what it finds.
func newSearch(t *testing.T) (*http.ServeMux, *meili.Relay) {
	t.Helper()
	at := os.Getenv("MEILI_URL")
	if at == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("MEILI_URL is not set, and a suite that skips in CI tests nothing")
		}
		t.Skip("MEILI_URL is not set; see docs/10-local-setup.md")
	}
	newServer(t) // empties the catalogue
	media, err := storage.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	client := meili.New(at, os.Getenv("MEILI_MASTER_KEY"))
	client.Prefix = "test_" + uuid.NewString()[:8] + "_"
	relay := search.Relay(pool, client)
	t.Cleanup(func() {
		for name := range relay.Indexes {
			_ = client.Drop(context.Background(), name)
		}
	})
	server := newAPI(t, media)
	server.Search = &search.Finder{Store: store.New(pool), Client: client}
	return server.Routes(), relay
}

// caughtUp runs the relay until there is nothing left for it to do.
func caughtUp(t *testing.T, relay *meili.Relay) {
	t.Helper()
	for {
		n, err := relay.Step(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if n == 0 {
			return
		}
	}
}

type found struct {
	Tracks  []struct{ ID, Title string }
	Artists []struct{ ID, Name string }
	Albums  []struct{ ID, Title string }
}

func find(t *testing.T, mux *http.ServeMux, q, more string) (f found) {
	t.Helper()
	res := get(t, mux, "/search?q="+url.QueryEscape(q)+more)
	if res.Code != http.StatusOK {
		t.Fatalf("searching for %q: %d %s", q, res.Code, res.Body)
	}
	if err := json.Unmarshal(res.Body.Bytes(), &f); err != nil {
		t.Fatal(err)
	}
	if f.Tracks == nil || f.Artists == nil || f.Albums == nil {
		t.Fatalf("a list with nothing in it is still a list: %s", res.Body)
	}
	return f
}

func titles(f found) (out []string) {
	for _, tr := range f.Tracks {
		out = append(out, tr.Title)
	}
	return out
}

func sql(t *testing.T, q string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), q, args...); err != nil {
		t.Fatal(err)
	}
}

func TestATrackIsFoundTheWayPeopleTypeIt(t *testing.T) {
	mux, relay := newSearch(t)
	for title, artist := range map[string]string{
		"Qurultoy": "Nazira", "O‘zbegim": "Севара", "Uzoq kecha": "Nazira", "Ёлка": "Beyoncé",
	} {
		publishTrack(t, mux, title, artist)
	}
	caughtUp(t, relay)
	for q, want := range map[string]string{
		"Qurultoy":  "Qurultoy",
		"qurult":    "Qurultoy", // not finished typing
		"qurltoi":   "Qurultoy", // two mistakes
		"Oʻzbegim":  "O‘zbegim", // the right letter
		"o'zbegim":  "O‘zbegim", // the one on the keyboard
		"ozbegim":   "O‘zbegim",
		"uzok keca": "Uzoq kecha",
		"елка":      "Ёлка",
		"севара":    "O‘zbegim", // by who made it
		"beyonce":   "Ёлка",
		`"kecha`:    "Uzoq kecha",
	} {
		if got := titles(find(t, mux, q, "")); len(got) == 0 || got[0] != want {
			t.Errorf("%q found %v, want %q first", q, got, want)
		}
	}
	// Nothing to look for is not everything.
	if got := titles(find(t, mux, "?!", "")); len(got) != 0 {
		t.Errorf("punctuation found %v", got)
	}
	if got := find(t, mux, "nazira", ""); len(got.Artists) != 1 || len(got.Tracks) != 2 {
		t.Errorf("an artist with two tracks: %+v", got)
	}
	if got := find(t, mux, "nazira", "&kind=artist"); len(got.Artists) != 1 || len(got.Tracks) != 0 {
		t.Errorf("only artists were asked for: %+v", got)
	}
	// A title counts for more than a name.
	publishTrack(t, mux, "Nazira", "Somebody")
	caughtUp(t, relay)
	if got := titles(find(t, mux, "nazira", "&limit=1")); !slices.Equal(got, []string{"Nazira"}) {
		t.Errorf("found %v", got)
	}
}

func TestAlbumsAreFoundAndSinglesAreNotFoundTwice(t *testing.T) {
	mux, relay := newSearch(t)
	track := publishTrack(t, mux, "Tong", "Nazira")
	publishTrack(t, mux, "Tong", "Nazira")
	sql(t, `update catalog.albums set title = 'Tong otguncha', kind = 'album'
	         where id = (select album_id from catalog.tracks where id = $1)`, track)
	caughtUp(t, relay)
	if got := find(t, mux, "tong", ""); len(got.Tracks) != 2 || len(got.Albums) != 1 || got.Albums[0].Title != "Tong otguncha" {
		t.Fatalf("%+v", got)
	}
}

// The index is late by nature, so what matters is what happens meanwhile.
func TestAWithdrawnTrackIsGoneBeforeTheIndexHears(t *testing.T) {
	mux, relay := newSearch(t)
	track := publishTrack(t, mux, "Kechki", "Yulduz")
	caughtUp(t, relay)
	sql(t, `update catalog.tracks set withdrawn_at = now() where id = $1`, track)
	if got := find(t, mux, "kechki", ""); len(got.Tracks)+len(got.Artists) != 0 {
		t.Fatalf("found %+v", got)
	}
	if got := find(t, mux, "yulduz", ""); len(got.Artists) != 0 {
		t.Fatalf("an artist with nothing to hear: %+v", got)
	}

	// And once it does hear, it forgets, rather than answering with ids of
	// things that are then left out.
	sql(t, `insert into catalog.outbox_events (aggregate_type, aggregate_id, event_type, payload)
	        values ('track', $1, 'TrackWithdrawn', '{}')`, track)
	caughtUp(t, relay)
	ids, err := relay.Client.Search(context.Background(),
		meili.Query{Index: "tracks_v1", Text: "kechki", Limit: 5}, meili.Query{Index: "artists_v1", Text: "yulduz", Limit: 5})
	if err != nil || len(ids[0])+len(ids[1]) != 0 {
		t.Fatalf("the index still has %v (%v)", ids, err)
	}
}

func TestAnIndexThatVanishedIsFilledAgain(t *testing.T) {
	mux, relay := newSearch(t)
	for _, title := range []string{"Bir", "Ikki", "Uch"} {
		publishTrack(t, mux, title, "Nazira")
	}
	caughtUp(t, relay)
	for name := range relay.Indexes {
		if err := relay.Client.Drop(context.Background(), name); err != nil {
			t.Fatal(err)
		}
	}
	if res := get(t, mux, "/search?q=ikki"); res.Code != http.StatusServiceUnavailable {
		t.Fatalf("an index that is not there answered %d %s", res.Code, res.Body)
	}
	caughtUp(t, relay)
	if got := find(t, mux, "nazira", ""); len(got.Tracks) != 3 || len(got.Artists) != 1 {
		t.Fatalf("%+v", got)
	}
}

// ADR-0007 asks for this one by name: what was committed arrives, however the
// first attempt to deliver it ended.
func TestAnEventIsNotLostWhenTheEngineIsDown(t *testing.T) {
	mux, relay := newSearch(t)
	publishTrack(t, mux, "Avval", "Nazira")
	caughtUp(t, relay)
	publishTrack(t, mux, "Keyin", "Nazira")

	working := relay.Client
	relay.Client = meili.New("http://127.0.0.1:1", "")
	relay.Client.Prefix = working.Prefix
	for range 3 {
		if _, err := relay.Step(context.Background()); err == nil {
			t.Fatal("nobody answered, and nothing was said about it")
		}
	}
	relay.Client = working
	if n, err := relay.Step(context.Background()); n != 1 || err != nil {
		t.Fatalf("%d events, %v", n, err)
	}
	if got := titles(find(t, mux, "keyin", "")); !slices.Equal(got, []string{"Keyin"}) {
		t.Fatalf("found %v", got)
	}
}

// A refusal is only ever mentioned in the task, some time after the request
// was accepted.
func TestAnEventWaitsUntilTheEngineHasReallyTakenIt(t *testing.T) {
	mux, relay := newSearch(t)
	publishTrack(t, mux, "Bir marta", "Nazira")
	project := relay.Project
	relay.Project = func(context.Context, []string) ([]meili.Change, error) {
		return []meili.Change{{Index: "tracks_v1", Put: []meili.Doc{{"id": "not allowed!"}}}}, nil
	}
	if _, err := relay.Step(context.Background()); err == nil || !strings.Contains(err.Error(), "not allowed!") {
		t.Fatalf("the engine refused a document and it was reported as %v", err)
	}
	relay.Project = project
	caughtUp(t, relay)
	if got := titles(find(t, mux, "bir marta", "")); len(got) != 1 {
		t.Fatalf("found %v", got)
	}
}

func TestSearchingWithoutAnEngine(t *testing.T) {
	mux, _ := newServer(t)
	if res := get(t, mux, "/search?q=x"); res.Code != http.StatusServiceUnavailable {
		t.Errorf("got %d", res.Code)
	}
	for _, bad := range []string{"", "?q=", "?q=+", "?q=x&limit=0", "?q=x&limit=many", "?q=x&kind=song"} {
		if res := get(t, mux, "/search"+bad); res.Code != http.StatusUnprocessableEntity {
			t.Errorf("%q: got %d", bad, res.Code)
		}
	}
	_, err := meili.New("http://127.0.0.1:1", "").Search(context.Background(), meili.Query{Index: "a", Text: "b"})
	if !errors.Is(err, meili.ErrUnavailable) {
		t.Errorf("got %v", err)
	}
}
