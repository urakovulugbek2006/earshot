package library

import (
	"net/url"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/meili"
)

func TestOnlyPublicPlaylistsAreFound(t *testing.T) {
	at := os.Getenv("MEILI_URL")
	if at == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("MEILI_URL is not set, and a suite that skips in CI tests nothing")
		}
		t.Skip("MEILI_URL is not set; see docs/10-local-setup.md")
	}
	client := meili.New(at, os.Getenv("MEILI_MASTER_KEY"))
	client.Prefix = "test_" + uuid.NewString()[:8] + "_"
	relay := Relay(pool, client)
	handler.Search = client
	t.Cleanup(func() {
		handler.Search = nil
		_ = client.Drop(ctx, playlistIndex)
	})
	caughtUp := func() {
		t.Helper()
		for {
			if n, err := relay.Step(ctx); err != nil {
				t.Fatal(err)
			} else if n == 0 {
				return
			}
		}
	}
	owner, other := newUser(), newUser()
	find := func(q string) int {
		t.Helper()
		var page struct{ Items []playlistJSON }
		other.do(t, 200, "GET", "/playlists/search?q="+url.QueryEscape(q), "", &page)
		return len(page.Items)
	}
	indexed := func(q string) int {
		t.Helper()
		ids, err := client.Search(ctx, meili.Query{Index: playlistIndex, Text: q, Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		return len(ids[0])
	}

	owner.playlist(t, `{"title":"Sirli kunlar"}`)
	owner.playlist(t, `{"title":"Sirli havola","visibility":"unlisted"}`)
	id := owner.playlist(t, `{"title":"Oʻzbek kechasi","visibility":"public","description":"yumshoq"}`)
	caughtUp()
	if find("o'zbek") != 1 || find("yumshoq") != 1 {
		t.Fatal("a public one is not found by its title or by its description")
	}
	// Not in the answer, and not in the index either.
	if find("sirli") != 0 || indexed("sirli") != 0 {
		t.Fatal("one that is not public has got out")
	}

	owner.do(t, 200, "PATCH", "/playlists/"+id, `{"visibility":"private"}`, nil)
	if indexed("kechasi") != 1 {
		t.Fatal("the index knew already, so this shows nothing")
	}
	if find("kechasi") != 0 {
		t.Fatal("private, and still found until the index hears of it")
	}
	caughtUp()
	if indexed("kechasi") != 0 {
		t.Fatal("private, and still in the index")
	}

	owner.do(t, 200, "PATCH", "/playlists/"+id, `{"visibility":"public","title":"Tonggi"}`, nil)
	caughtUp()
	if find("tonggi") != 1 {
		t.Fatal("public again, and not found by its new name")
	}
	owner.do(t, 204, "DELETE", "/playlists/"+id, "", nil)
	caughtUp()
	if indexed("tonggi") != 0 {
		t.Fatal("deleted, and still in the index")
	}
}

func TestSearchingPlaylistsWithoutAnEngine(t *testing.T) {
	u := newUser()
	u.do(t, 503, "GET", "/playlists/search?q=x", "", nil)
	u.do(t, 422, "GET", "/playlists/search?q=+", "", nil)
}
