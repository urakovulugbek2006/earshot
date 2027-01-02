package library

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

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/urakovulugbek2006/earshot/pkg/order"
	"github.com/urakovulugbek2006/earshot/pkg/pgtest"
)

var (
	pool    *pgxpool.Pool
	handler *Handler
	mux     = http.NewServeMux()
	ctx     = context.Background()
)

// The rooms' tests run at the same time as these, and truncate.
func TestMain(m *testing.M) {
	var drop func()
	pool, drop = pgtest.Fresh("library", "../../migrations")
	handler = New(pool)
	handler.Mount(mux)
	code := m.Run()
	drop()
	os.Exit(code)
}

type user string

func newUser() user { return user(uuid.NewString()) }

func (u user) do(t *testing.T, want int, method, path, body string, into any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Earshot-User", string(u))
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != want {
		t.Fatalf("%s %s %s: %d, want %d: %s", method, path, body, rec.Code, want, rec.Body)
	}
	if into != nil {
		if err := json.Unmarshal(rec.Body.Bytes(), into); err != nil {
			t.Fatal(err)
		}
	}
}

type detail struct {
	playlistJSON
	Items []itemJSON
}

func (u user) playlist(t *testing.T, body string) string {
	t.Helper()
	var p playlistJSON
	u.do(t, 201, "POST", "/playlists", body, &p)
	return p.ID
}

func (u user) read(t *testing.T, id string) detail {
	t.Helper()
	var d detail
	u.do(t, 200, "GET", "/playlists/"+id, "", &d)
	return d
}

func (u user) add(t *testing.T, id, track string) itemJSON {
	t.Helper()
	var i itemJSON
	u.do(t, 201, "POST", "/playlists/"+id+"/items", `{"trackId":"`+track+`"}`, &i)
	return i
}

func arranged(items []itemJSON) string {
	ids := make([]string, len(items))
	for i, it := range items {
		ids[i] = it.ID
	}
	return strings.Join(ids, " ")
}

func TestAPlaylistIsMadeChangedAndDeleted(t *testing.T) {
	u := newUser()
	id := u.playlist(t, `{"title":"  Tun  ","description":"late"}`)
	if p := u.read(t, id); p.Title != "Tun" || *p.Description != "late" || p.Visibility != "private" ||
		p.OwnerID != string(u) || p.Items == nil {
		t.Fatalf("made %+v", p)
	}
	// Renaming says nothing about the description, so it stays.
	u.do(t, 200, "PATCH", "/playlists/"+id, `{"title":"Tong"}`, nil)
	if p := u.read(t, id); p.Title != "Tong" || p.Description == nil {
		t.Fatalf("after renaming: %+v", p)
	}
	u.do(t, 200, "PATCH", "/playlists/"+id, `{"description":null}`, nil)
	if p := u.read(t, id); p.Title != "Tong" || p.Description != nil {
		t.Fatalf("after clearing the description: %+v", p)
	}
	for _, bad := range []string{`{}`, `{"title":" "}`, `{"title":"` + strings.Repeat("я", 201) + `"}`,
		`{"title":"a\u0000b"}`, `{"title":"x","visibility":"secret"}`, `{"title":"x","description":7}`, `nonsense`} {
		u.do(t, 422, "POST", "/playlists", bad, nil)
	}
	u.do(t, 201, "POST", "/playlists", `{"title":"`+strings.Repeat("я", 200)+`"}`, nil)
	u.do(t, 204, "DELETE", "/playlists/"+id, "", nil)
	u.do(t, 404, "GET", "/playlists/"+id, "", nil)
	u.do(t, 404, "GET", "/playlists/not-an-id", "", nil)
}

func TestWhoMaySeeAPlaylistAndWhoMayChangeIt(t *testing.T) {
	owner, other := newUser(), newUser()
	id := owner.playlist(t, `{"title":"mine"}`)
	item := owner.add(t, id, uuid.NewString())
	at := "/playlists/" + id
	attempts := func(want int) {
		t.Helper()
		other.do(t, want, "PATCH", at, `{"title":"theirs"}`, nil)
		other.do(t, want, "DELETE", at, "", nil)
		other.do(t, want, "POST", at+"/items", `{"trackId":"`+uuid.NewString()+`"}`, nil)
		other.do(t, want, "PATCH", at+"/items/"+item.ID, `{"after":"`+uuid.NewString()+`"}`, nil)
		other.do(t, want, "DELETE", at+"/items/"+item.ID, "", nil)
	}
	// Private: not even that it exists.
	other.do(t, 404, "GET", at, "", nil)
	attempts(404)
	owner.do(t, 200, "PATCH", at, `{"visibility":"unlisted"}`, nil)
	if got := other.read(t, id); len(got.Items) != 1 {
		t.Fatalf("shared, and seen as %+v", got)
	}
	attempts(403)
	if got := owner.read(t, id); got.Title != "mine" || len(got.Items) != 1 {
		t.Fatalf("somebody else changed it: %+v", got)
	}
}

func TestAnItemOfOnePlaylistCannotBeReachedThroughAnother(t *testing.T) {
	victim, thief := newUser(), newUser()
	a, b := victim.playlist(t, `{"title":"a"}`), thief.playlist(t, `{"title":"b"}`)
	item, own := victim.add(t, a, uuid.NewString()), thief.add(t, b, uuid.NewString())
	thief.do(t, 404, "DELETE", "/playlists/"+b+"/items/"+item.ID, "", nil)
	thief.do(t, 404, "PATCH", "/playlists/"+b+"/items/"+item.ID, `{"after":"`+own.ID+`"}`, nil)
	if len(victim.read(t, a).Items) != 1 {
		t.Fatal("it is gone")
	}
}

func TestATrackLandsWhereItWasPut(t *testing.T) {
	u := newUser()
	id := u.playlist(t, `{"title":"order"}`)
	at := "/playlists/" + id + "/items"
	var it []itemJSON
	for range 4 {
		it = append(it, u.add(t, id, uuid.NewString()))
	}
	a, b, c, d := it[0].ID, it[1].ID, it[2].ID, it[3].ID
	expect := func(what string, want ...string) {
		t.Helper()
		if got := arranged(u.read(t, id).Items); got != strings.Join(want, " ") {
			t.Fatalf("%s: %s, want %s", what, got, strings.Join(want, " "))
		}
	}
	expect("added", a, b, c, d)
	u.do(t, 200, "PATCH", at+"/"+d, `{"after":"`+a+`","before":"`+b+`"}`, nil)
	expect("between two", a, d, b, c)
	u.do(t, 200, "PATCH", at+"/"+c, `{"after":null,"before":"`+a+`"}`, nil)
	expect("to the top", c, a, d, b)
	u.do(t, 200, "PATCH", at+"/"+c, `{"after":"`+b+`","before":null}`, nil)
	expect("to the end", a, d, b, c)
	u.do(t, 200, "PATCH", at+"/"+d, `{"after":"`+a+`","before":"`+b+`"}`, nil)
	expect("to where it already is", a, d, b, c)

	// Another tab has taken away the neighbour above; the one below will do.
	u.do(t, 204, "DELETE", at+"/"+d, "", nil)
	u.do(t, 200, "PATCH", at+"/"+c, `{"after":"`+d+`","before":"`+b+`"}`, nil)
	expect("next to one that has gone", a, c, b)
	u.do(t, 404, "PATCH", at+"/"+c, `{"after":"`+d+`"}`, nil)
	u.do(t, 422, "PATCH", at+"/"+c, `{}`, nil)
	u.do(t, 422, "PATCH", at+"/"+c, `{"after":"`+c+`"}`, nil)
	expect("after three refusals", a, c, b)

	var e itemJSON
	u.do(t, 201, "POST", at, `{"trackId":"`+uuid.NewString()+`","after":"`+a+`"}`, &e)
	expect("added after the first", a, e.ID, c, b)
}

// Always into the same gap, which is what makes a key grow. The two at the
// ends are swapped in and out of the middle until there is no short key left.
func TestAPlaylistRearrangedForeverKeepsItsOrder(t *testing.T) {
	u := newUser()
	id := u.playlist(t, `{"title":"restless"}`)
	var want []string
	for range 5 {
		want = append(want, u.add(t, id, uuid.NewString()).ID)
	}
	respaced, longest := false, 0
	for range 400 {
		moving := want[4]
		var moved itemJSON
		u.do(t, 200, "PATCH", "/playlists/"+id+"/items/"+moving,
			`{"after":"`+want[0]+`","before":"`+want[1]+`"}`, &moved)
		want = slices.Insert(want[:4], 1, moving)
		if len(moved.SortKey) < longest-10 {
			respaced = true
		}
		longest = max(longest, len(moved.SortKey))
		if got := arranged(u.read(t, id).Items); got != strings.Join(want, " ") {
			t.Fatalf("with keys of %d: %s, want %s", len(moved.SortKey), got, strings.Join(want, " "))
		}
	}
	if !respaced || longest > order.MaxKeyLength {
		t.Fatalf("keys reached %d digits, respaced: %v", longest, respaced)
	}
}

func TestManyTabsAddingAtOnceLoseNothing(t *testing.T) {
	u := newUser()
	id := u.playlist(t, `{"title":"busy"}`)
	first := u.add(t, id, uuid.NewString())
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			req := httptest.NewRequest("POST", "/playlists/"+id+"/items",
				strings.NewReader(`{"trackId":"`+uuid.NewString()+`","after":"`+first.ID+`"}`))
			req.Header.Set("X-Earshot-User", string(u))
			rec := httptest.NewRecorder()
			if mux.ServeHTTP(rec, req); rec.Code != 201 {
				t.Errorf("%d %s", rec.Code, rec.Body)
			}
		}()
	}
	wg.Wait()
	if got := u.read(t, id); len(got.Items) != 21 || got.TrackCount != 21 || got.Items[0].ID != first.ID {
		t.Fatalf("%d items", len(got.Items))
	}
}

func TestAPlaylistHasALimit(t *testing.T) {
	u := newUser()
	id := u.playlist(t, `{"title":"long"}`)
	if _, err := pool.Exec(ctx, `insert into social.playlist_items (playlist_id, track_id, sort_key)
		select $1, gen_random_uuid(), k from unnest($2::text[]) k`, id, order.Spread(MaxItems)); err != nil {
		t.Fatal(err)
	}
	u.do(t, 422, "POST", "/playlists/"+id+"/items", `{"trackId":"`+uuid.NewString()+`"}`, nil)
}

func TestMyPlaylistsAreMineLastTouchedFirstAPageAtATime(t *testing.T) {
	u := newUser()
	newUser().playlist(t, `{"title":"not mine","visibility":"public"}`)
	var ids []string
	for i := range 5 {
		ids = append(ids, u.playlist(t, fmt.Sprintf(`{"title":"%d"}`, i)))
	}
	u.add(t, ids[1], uuid.NewString())
	want := []string{ids[1], ids[4], ids[3], ids[2], ids[0]}

	var got []string
	cursor := ""
	for range 3 {
		var page struct {
			Items      []playlistJSON
			NextCursor *string
		}
		u.do(t, 200, "GET", "/playlists?limit=2&cursor="+cursor, "", &page)
		for _, p := range page.Items {
			got = append(got, p.ID)
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	u.do(t, 422, "GET", "/playlists?cursor=rubbish", "", nil)
	u.do(t, 422, "GET", "/playlists?limit=1000", "", nil)
}

func TestKeepingTwiceIsKeepingOnce(t *testing.T) {
	t.Run("likes", func(t *testing.T) { keepingTwice(t, "/likes", "trackIds") })
	t.Run("follows", func(t *testing.T) { keepingTwice(t, "/follows", "artistIds") })
}

// Two tables behind the same code. An id kept in one must not turn up in the
// other.
func TestALikeIsNotAFollow(t *testing.T) {
	u, id := newUser(), uuid.NewString()
	u.do(t, 204, "PUT", "/likes/"+id, "", nil)
	var page struct{ Items []string }
	u.do(t, 200, "GET", "/follows", "", &page)
	if len(page.Items) != 0 {
		t.Fatalf("follows: %v", page.Items)
	}
}

func TestWhatIsKeptComesAPageAtATimeLatestFirst(t *testing.T) {
	u := newUser()
	var want, got []string
	for range 5 {
		id := uuid.NewString()
		u.do(t, 204, "PUT", "/follows/"+id, "", nil)
		want = slices.Insert(want, 0, id)
	}
	// Kept in the same instant, as an import would do it.
	if _, err := pool.Exec(context.Background(),
		`update social.artist_follows set created_at = now() where user_id = $1`, string(u)); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(want, func(a, b string) int { return strings.Compare(b, a) })
	for cursor := ""; ; {
		var page struct {
			Items      []string
			NextCursor *string
		}
		u.do(t, 200, "GET", "/follows?limit=2&cursor="+cursor, "", &page)
		got = append(got, page.Items...)
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func keepingTwice(t *testing.T, path, field string) {
	u, other := newUser(), newUser()
	first, second := uuid.NewString(), uuid.NewString()
	for _, track := range []string{first, second, first} {
		u.do(t, 204, "PUT", path+"/"+track, "", nil)
	}
	other.do(t, 204, "PUT", path+"/"+first, "", nil)
	list := func(u user) []string {
		var page struct{ Items []string }
		u.do(t, 200, "GET", path, "", &page)
		return page.Items
	}
	if got := list(u); !slices.Equal(got, []string{second, first}) {
		t.Fatalf("kept: %v", got)
	}
	var among map[string][]string
	u.do(t, 200, "GET", path+"/among?ids="+first+","+uuid.NewString(), "", &among)
	if !slices.Equal(among[field], []string{first}) {
		t.Fatalf("among: %v", among[field])
	}
	for range 2 {
		u.do(t, 204, "DELETE", path+"/"+first, "", nil)
	}
	if got := list(u); !slices.Equal(got, []string{second}) {
		t.Fatalf("after letting one go: %v", got)
	}
	if got := list(other); !slices.Equal(got, []string{first}) {
		t.Fatalf("somebody else's went too: %v", got)
	}
	u.do(t, 404, "PUT", path+"/7", "", nil)
}
