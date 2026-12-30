package library

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	pool    *pgxpool.Pool
	handler *Handler
	mux     = http.NewServeMux()
	ctx     = context.Background()
)

// A database of its own, made afresh. The rooms' tests run at the same time as
// these and truncate; and one that sorts text the way people do, because that
// is what the postgres image gives and what a sort key must not depend on.
func TestMain(m *testing.M) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		println("DATABASE_URL is not set; see docs/10-local-setup.md")
		os.Exit(0)
	}
	must := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	admin, err := pgxpool.New(ctx, url)
	must(err)
	name := admin.Config().ConnConfig.Database + "_library_test"
	_, err = admin.Exec(ctx, `drop database if exists `+name+` with (force)`)
	must(err)
	_, err = admin.Exec(ctx, `create database `+name+
		` template template0 locale_provider icu icu_locale 'en-US' locale 'C.UTF-8'`)
	must(err)

	cfg, err := pgxpool.ParseConfig(url)
	must(err)
	cfg.ConnConfig.Database = name
	pool, err = pgxpool.NewWithConfig(ctx, cfg)
	must(err)
	files, _ := filepath.Glob("../../migrations/*.sql")
	for _, f := range files {
		sql, err := os.ReadFile(f)
		must(err)
		if _, err := pool.Exec(ctx, string(sql)); err != nil {
			panic(fmt.Sprintf("%s: %v", f, err))
		}
	}
	handler = New(pool)
	handler.Mount(mux)

	code := m.Run()
	pool.Close()
	_, _ = admin.Exec(ctx, `drop database if exists `+name+` with (force)`)
	admin.Close()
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

func order(items []itemJSON) string {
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
		if got := order(u.read(t, id).Items); got != strings.Join(want, " ") {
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
		if got := order(u.read(t, id).Items); got != strings.Join(want, " ") {
			t.Fatalf("with keys of %d: %s, want %s", len(moved.SortKey), got, strings.Join(want, " "))
		}
	}
	if !respaced || longest > maxKeyLength {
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
		select $1, gen_random_uuid(), k from unnest($2::text[]) k`, id, Spread(MaxItems)); err != nil {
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

func TestLikingTwiceIsLikingOnce(t *testing.T) {
	u, other := newUser(), newUser()
	first, second := uuid.NewString(), uuid.NewString()
	for _, track := range []string{first, second, first} {
		u.do(t, 204, "PUT", "/likes/"+track, "", nil)
	}
	other.do(t, 204, "PUT", "/likes/"+first, "", nil)
	list := func(u user) []string {
		var page struct{ Items []string }
		u.do(t, 200, "GET", "/likes", "", &page)
		return page.Items
	}
	if got := list(u); !slices.Equal(got, []string{second, first}) {
		t.Fatalf("liked: %v", got)
	}
	var among struct{ TrackIDs []string }
	u.do(t, 200, "GET", "/likes/among?ids="+first+","+uuid.NewString(), "", &among)
	if !slices.Equal(among.TrackIDs, []string{first}) {
		t.Fatalf("among: %v", among.TrackIDs)
	}
	for range 2 {
		u.do(t, 204, "DELETE", "/likes/"+first, "", nil)
	}
	if got := list(u); !slices.Equal(got, []string{second}) {
		t.Fatalf("after unliking: %v", got)
	}
	if got := list(other); !slices.Equal(got, []string{first}) {
		t.Fatalf("somebody else's like went too: %v", got)
	}
	u.do(t, 404, "PUT", "/likes/7", "", nil)
}
