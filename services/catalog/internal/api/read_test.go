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
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/sign"
	"github.com/urakovulugbek2006/earshot/pkg/storage"
)

// publishTrack puts a finished track in the catalogue without going through
// ffmpeg. The transcode is tested elsewhere; these tests are about reading.
func publishTrack(t *testing.T, mux *http.ServeMux, title, artist string) string {
	t.Helper()
	return publishOn(t, mux, title, artist, "")
}

// publishOn is publishTrack with where on an album it goes, in query form.
func publishOn(t *testing.T, mux *http.ServeMux, title, artist, album string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost,
		"/uploads?licence=CC-BY-4.0&title="+url.QueryEscape(title)+"&artist="+url.QueryEscape(artist)+album,
		strings.NewReader("pretend this is a wav"))
	req.Header.Set("X-Earshot-User", uuid.NewString())
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("upload: %d %s", rec.Code, rec.Body)
	}
	var created map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &created)
	uploadID := created["id"].(string)

	post(t, mux, "/internal/work/claim", "")

	trackID := uuid.NewString()
	prefix := "tracks/" + trackID[:2] + "/" + trackID
	body := fmt.Sprintf(`{"trackId":%q,"durationMs":9000,"renditions":[
	  {"bitrateKbps":64,"segmentSeconds":4,"playlistKey":"%s/64/index.m3u8","durationMs":9000},
	  {"bitrateKbps":128,"segmentSeconds":4,"playlistKey":"%s/128/index.m3u8","durationMs":9000},
	  {"bitrateKbps":256,"segmentSeconds":4,"playlistKey":"%s/256/index.m3u8","durationMs":9000}]}`,
		trackID, prefix, prefix, prefix)
	if res := post(t, mux, "/internal/uploads/"+uploadID+"/published", body); res.Code != http.StatusOK {
		t.Fatalf("publish: %d %s", res.Code, res.Body)
	}
	return trackID
}

func get(t *testing.T, mux *http.ServeMux, path string) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
	return rec
}

type trackPage struct {
	Items []struct {
		ID         string `json:"id"`
		Title      string `json:"title"`
		DurationMs int64  `json:"durationMs"`
		Album      struct {
			Title  string `json:"title"`
			Kind   string `json:"kind"`
			Artist struct {
				Name string `json:"name"`
			} `json:"artist"`
		} `json:"album"`
		Artists []struct {
			Name string `json:"name"`
			Role string `json:"role"`
		} `json:"artists"`
	} `json:"items"`
	NextCursor *string `json:"nextCursor"`
}

func TestTheListingShowsAPublishedTrackWholeAndHidesTheRest(t *testing.T) {
	mux, _ := newServer(t)
	publishTrack(t, mux, "Qurultoy", "Nazira")

	// An upload that never finished must not appear. The whole point of
	// published_at is that a half-made track is invisible, not special-cased
	// on every screen.
	req := httptest.NewRequest(http.MethodPost, "/uploads?licence=CC-BY-4.0&title=Unfinished&artist=Nobody",
		strings.NewReader("x"))
	req.Header.Set("X-Earshot-User", uuid.NewString())
	mux.ServeHTTP(httptest.NewRecorder(), req)

	res := get(t, mux, "/tracks")
	if res.Code != http.StatusOK {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	var page trackPage
	if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != 1 {
		t.Fatalf("%d tracks, want only the published one", len(page.Items))
	}
	got := page.Items[0]
	if got.Title != "Qurultoy" || got.DurationMs != 9000 {
		t.Errorf("track = %q, %dms", got.Title, got.DurationMs)
	}
	if got.Album.Title != "Qurultoy" || got.Album.Kind != "single" || got.Album.Artist.Name != "Nazira" {
		t.Errorf("album = %q (%s) by %q", got.Album.Title, got.Album.Kind, got.Album.Artist.Name)
	}
	if len(got.Artists) != 1 || got.Artists[0].Name != "Nazira" || got.Artists[0].Role != "primary" {
		t.Errorf("performers = %v", got.Artists)
	}
	if page.NextCursor != nil {
		t.Errorf("nextCursor = %q on the only page", *page.NextCursor)
	}
}

// A storage key in a response is a permanent URL in waiting. The whole point
// of ADR-0017 is that clients get signed URLs, never keys.
func TestTheListingNeverCarriesAStorageKey(t *testing.T) {
	mux, _ := newServer(t)
	publishTrack(t, mux, "Qurultoy", "Nazira")

	for _, path := range []string{"/tracks", "/tracks/"} {
		body := get(t, mux, path).Body.String()
		if strings.Contains(body, "tracks/") || strings.Contains(body, ".m3u8") {
			t.Errorf("%s leaks a key: %s", path, body)
		}
	}
}

// Paging is where off-by-one lives: a duplicate at the boundary, or a row
// nobody ever sees. Five tracks, two at a time, and every id exactly once.
func TestPagingSeesEveryTrackExactlyOnce(t *testing.T) {
	mux, _ := newServer(t)
	want := map[string]bool{}
	for i := range 5 {
		want[publishTrack(t, mux, fmt.Sprintf("Track %d", i), "Nazira")] = false
		// published_at is the sort key, so two tracks inside the same clock
		// tick would make the order arbitrary. The cursor breaks the tie on
		// id, which is exactly what the next test checks.
		time.Sleep(2 * time.Millisecond)
	}

	seen := 0
	path := "/tracks?limit=2"
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("paging did not end")
		}
		var page trackPage
		res := get(t, mux, path)
		if res.Code != http.StatusOK {
			t.Fatalf("page %d: %d %s", pages, res.Code, res.Body)
		}
		if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if done, known := want[item.ID]; !known || done {
				t.Fatalf("%s came back twice or was never published", item.ID)
			}
			want[item.ID] = true
			seen++
		}
		if page.NextCursor == nil {
			break
		}
		path = "/tracks?limit=2&cursor=" + url.QueryEscape(*page.NextCursor)
	}
	if seen != 5 {
		t.Errorf("saw %d of 5", seen)
	}
}

// Two tracks published in one transaction share published_at to the
// microsecond. Without the id in the cursor the second page starts in an
// arbitrary place and one of them is lost.
func TestPagingHandlesTracksPublishedAtTheSameInstant(t *testing.T) {
	mux, _ := newServer(t)
	ctx := context.Background()
	var artistID string
	if err := pool.QueryRow(ctx,
		`insert into catalog.artists (name, source) values ('Simultaneous', 'upload') returning id`).
		Scan(&artistID); err != nil {
		t.Fatal(err)
	}
	var albumID string
	if err := pool.QueryRow(ctx,
		`insert into catalog.albums (artist_id, title, kind) values ($1, 'Same Instant', 'album') returning id`,
		artistID).Scan(&albumID); err != nil {
		t.Fatal(err)
	}
	// One statement, so one `now()`: every row gets the same timestamp.
	ids := make([]string, 4)
	rows, err := pool.Query(ctx,
		`insert into catalog.tracks (album_id, title, position, duration_ms, published_at)
		      select $1, 'T' || g, g, 9000, now() from generate_series(1, 4) g
		   returning id`, albumID)
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	for rows.Next() {
		if err := rows.Scan(&ids[i]); err != nil {
			t.Fatal(err)
		}
		i++
	}
	rows.Close()
	for _, id := range ids {
		if _, err := pool.Exec(ctx,
			`insert into catalog.track_artists (track_id, artist_id, role) values ($1, $2, 'primary')`,
			id, artistID); err != nil {
			t.Fatal(err)
		}
	}

	seen := map[string]bool{}
	path := "/tracks?limit=1"
	for range 6 {
		var page trackPage
		if err := json.Unmarshal(get(t, mux, path).Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		for _, item := range page.Items {
			if seen[item.ID] {
				t.Fatalf("%s came back twice", item.ID)
			}
			seen[item.ID] = true
		}
		if page.NextCursor == nil {
			break
		}
		path = "/tracks?limit=1&cursor=" + url.QueryEscape(*page.NextCursor)
	}
	if len(seen) != 4 {
		t.Errorf("saw %d of 4 tracks published in the same instant", len(seen))
	}
}

func TestABadCursorOrLimitIsTheClientsMistake(t *testing.T) {
	mux, _ := newServer(t)
	for _, path := range []string{
		"/tracks?cursor=not-base64!!",
		"/tracks?cursor=" + url.QueryEscape("bm90LWEtY3Vyc29y"), // valid base64, wrong inside
		"/tracks?limit=0",
		"/tracks?limit=101",
		"/tracks?limit=many",
	} {
		if code := get(t, mux, path).Code; code != http.StatusUnprocessableEntity {
			t.Errorf("%s got %d, want 422", path, code)
		}
	}
}

func TestOneTrackByID(t *testing.T) {
	mux, _ := newServer(t)
	id := publishTrack(t, mux, "Qurultoy", "Nazira")

	res := get(t, mux, "/tracks/"+id)
	if res.Code != http.StatusOK {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	var got map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &got)
	if got["id"] != id || got["title"] != "Qurultoy" {
		t.Errorf("track = %v", got)
	}

	// An unknown id and a malformed one are both "no such track": telling
	// them apart tells a stranger which ids exist.
	for _, path := range []string{"/tracks/" + uuid.NewString(), "/tracks/not-a-uuid"} {
		if code := get(t, mux, path).Code; code != http.StatusNotFound {
			t.Errorf("%s got %d, want 404", path, code)
		}
	}
}

// The ticket is the whole point of the read path: a URL mediad will actually
// serve. Signing it here and verifying it with mediad's own verifier is the
// only check that proves the two agree.
func TestThePlaybackTicketIsAcceptedByTheVerifier(t *testing.T) {
	mux, _ := newServer(t)
	id := publishTrack(t, mux, "Qurultoy", "Nazira")

	res := get(t, mux, "/tracks/"+id+"/playback")
	if res.Code != http.StatusOK {
		t.Fatalf("got %d: %s", res.Code, res.Body)
	}
	var ticket struct {
		TrackID     string `json:"trackId"`
		PlaylistURL string `json:"playlistUrl"`
		ExpiresAt   string `json:"expiresAt"`
		Renditions  []struct {
			BitrateKbps    int `json:"bitrateKbps"`
			SegmentSeconds int `json:"segmentSeconds"`
		} `json:"renditions"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &ticket); err != nil {
		t.Fatal(err)
	}
	if ticket.TrackID != id {
		t.Errorf("ticket is for %s, asked about %s", ticket.TrackID, id)
	}
	if len(ticket.Renditions) != 3 {
		t.Errorf("renditions = %v, want all three", ticket.Renditions)
	}

	u, err := url.Parse(ticket.PlaylistURL)
	if err != nil {
		t.Fatal(err)
	}
	// 128k: good enough to keep, cheap enough to abandon.
	if !strings.HasSuffix(u.Path, "/128/index.m3u8") {
		t.Errorf("playlist is %s, want the 128k ladder", u.Path)
	}
	key := strings.TrimPrefix(u.Path, "/media/")
	if err := sign.Verify([]byte(testSecret), key, u.Query(), time.Now()); err != nil {
		t.Errorf("mediad would refuse this URL: %v", err)
	}
	// A different track's key must not pass with this signature.
	if err := sign.Verify([]byte(testSecret), "tracks/zz/other/128/index.m3u8", u.Query(), time.Now()); err == nil {
		t.Error("the signature is not bound to its key")
	}

	expires, err := time.Parse(time.RFC3339, ticket.ExpiresAt)
	if err != nil {
		t.Fatal(err)
	}
	// Rounded up to the hour, so two listeners in the same hour share a
	// cache key (ADR-0021).
	if expires.Minute() != 0 || expires.Second() != 0 {
		t.Errorf("expiry %s is not on the hour, so every listener gets their own cache key", ticket.ExpiresAt)
	}
	if d := time.Until(expires); d < sign.TTL || d > sign.TTL+sign.Window {
		t.Errorf("expiry is %v away, want between %v and %v", d, sign.TTL, sign.TTL+sign.Window)
	}
}

func TestATrackWithNoAudioHasNothingToPlay(t *testing.T) {
	mux, _ := newServer(t)
	for _, path := range []string{
		"/tracks/" + uuid.NewString() + "/playback",
		"/tracks/not-a-uuid/playback",
	} {
		if code := get(t, mux, path).Code; code != http.StatusNotFound {
			t.Errorf("%s got %d, want 404", path, code)
		}
	}
}

// A server with no secret must refuse loudly rather than hand out a URL
// nothing can verify.
func TestAnUnconfiguredServerRefusesToMintTickets(t *testing.T) {
	mux, _ := newServer(t)
	id := publishTrack(t, mux, "Qurultoy", "Nazira")

	media, err := storage.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bare := newAPI(t, media)
	bare.Signing = nil
	rec := httptest.NewRecorder()
	bare.Routes().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/tracks/"+id+"/playback", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Errorf("got %d, want 500", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "m3u8") {
		t.Errorf("it handed out a URL anyway: %s", rec.Body)
	}
}

func TestTracksCanBeAskedForByIDAndTheMissingAreLeftOut(t *testing.T) {
	mux, _ := newServer(t)
	kept, other, gone := publishTrack(t, mux, "Kept", "A"), publishTrack(t, mux, "Other", "A"), publishTrack(t, mux, "Gone", "B")
	if _, err := pool.Exec(context.Background(),
		`update catalog.tracks set withdrawn_at = now() where id = $1`, gone); err != nil {
		t.Fatal(err)
	}
	res := get(t, mux, "/tracks?ids="+strings.Join([]string{kept, gone, uuid.NewString()}, ","))
	var page trackPage
	_ = json.Unmarshal(res.Body.Bytes(), &page)
	if res.Code != http.StatusOK || len(page.Items) != 1 || page.Items[0].ID != kept || page.Items[0].ID == other {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	for _, bad := range []string{"nonsense", strings.Repeat(kept+",", 100) + kept} {
		if res := get(t, mux, "/tracks?ids="+bad); res.Code != http.StatusUnprocessableEntity {
			t.Errorf("got %d", res.Code)
		}
	}
}

type artistView struct{ ID, Name string }

// performer is the id of whoever a published track says made it.
func performer(t *testing.T, trackID string) (id string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(),
		`select artist_id from catalog.track_artists where track_id = $1 and role = 'primary'`, trackID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAnArtistsTracksAreTheirsNewestFirstAPageAtATime(t *testing.T) {
	mux, _ := newServer(t)
	old := publishTrack(t, mux, "Old", "Nazira")
	featured := publishTrack(t, mux, "Somebody else's", "Bobur")
	publishTrack(t, mux, "Not hers", "Bobur")
	recent := publishTrack(t, mux, "Recent", "nazira")
	gone := publishTrack(t, mux, "Gone", "Nazira")
	nazira := performer(t, old)
	sql(t, `insert into catalog.track_artists (track_id, artist_id, role) values ($1, $2, 'featured')`, featured, nazira)
	sql(t, `update catalog.tracks set withdrawn_at = now() where id = $1`, gone)

	var got []string
	for cursor := ""; ; {
		res := get(t, mux, "/artists/"+nazira+"/tracks?limit=1&cursor="+cursor)
		var page trackPage
		_ = json.Unmarshal(res.Body.Bytes(), &page)
		if res.Code != http.StatusOK || len(page.Items) != 1 {
			t.Fatalf("%d %s", res.Code, res.Body)
		}
		got = append(got, page.Items[0].ID)
		if page.Items[0].ID == featured && len(page.Items[0].Artists) != 2 {
			t.Errorf("the one she is featured on forgot whose it is: %v", page.Items[0].Artists)
		}
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if want := []string{recent, featured, old}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestAnArtistIsThereForAsLongAsSomethingOfTheirsIs(t *testing.T) {
	mux, _ := newServer(t)
	track := publishTrack(t, mux, "Qurultoy", "Nazira")
	id := performer(t, track)
	other := performer(t, publishTrack(t, mux, "Other", "Bobur"))

	res := get(t, mux, "/artists/"+id)
	var a artistView
	_ = json.Unmarshal(res.Body.Bytes(), &a)
	if res.Code != http.StatusOK || a != (artistView{id, "Nazira"}) {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	among := func() (names []string) {
		res := get(t, mux, "/artists?ids="+strings.Join([]string{id, other, uuid.NewString()}, ","))
		var page struct{ Items []artistView }
		if err := json.Unmarshal(res.Body.Bytes(), &page); err != nil || res.Code != http.StatusOK {
			t.Fatalf("%d %s", res.Code, res.Body)
		}
		for _, a := range page.Items {
			names = append(names, a.Name)
		}
		slices.Sort(names)
		return names
	}
	if got := among(); !slices.Equal(got, []string{"Bobur", "Nazira"}) {
		t.Fatalf("among: %v", got)
	}

	sql(t, `update catalog.tracks set withdrawn_at = now() where id = $1`, track)
	if got := among(); !slices.Equal(got, []string{"Bobur"}) {
		t.Errorf("among, once her only track is withdrawn: %v", got)
	}
	for _, path := range []string{id, id + "/tracks", uuid.NewString(), uuid.NewString() + "/tracks", "nonsense", "nonsense/tracks"} {
		if res := get(t, mux, "/artists/"+path); res.Code != http.StatusNotFound {
			t.Errorf("%s: got %d", path, res.Code)
		}
	}
	for _, bad := range []string{"", "?ids=", "?ids=nonsense", "?ids=" + strings.Repeat(id+",", 100) + id} {
		if res := get(t, mux, "/artists"+bad); res.Code != http.StatusUnprocessableEntity {
			t.Errorf("%.20s: got %d", bad, res.Code)
		}
	}
}

type albumView struct {
	ID, Title, Kind string
	Artist          artistView
	Tracks          []struct {
		ID       string
		Position int
	}
}

func album(t *testing.T, mux *http.ServeMux, id string) (a albumView, tracks []string) {
	t.Helper()
	res := get(t, mux, "/albums/"+id)
	if err := json.Unmarshal(res.Body.Bytes(), &a); err != nil || res.Code != http.StatusOK {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	for _, tr := range a.Tracks {
		tracks = append(tracks, tr.ID)
	}
	return a, tracks
}

func albumOf(t *testing.T, trackID string) (id string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(),
		`select album_id from catalog.tracks where id = $1`, trackID).Scan(&id); err != nil {
		t.Fatal(err)
	}
	return id
}

func TestAnAlbumIsInItsOwnOrderAndNotTheOneItArrivedIn(t *testing.T) {
	mux, _ := newServer(t)
	// None of these three is on it: a single of the same name, somebody else's
	// album of the same name, and another of hers.
	single := publishTrack(t, mux, "Yozgi tun", "Nazira")
	third := publishOn(t, mux, "Oxiri", "Nazira", "&album=Yozgi+tun&position=3")
	first := publishOn(t, mux, "Boshi", "nazira", "&album=yozgi+tun&position=1")
	second := publishOn(t, mux, "Oʻrtasi", "Nazira", "&album=Yozgi+tun&position=2")
	publishOn(t, mux, "Boshqa", "Bobur", "&album=Yozgi+tun&position=1")
	other := publishOn(t, mux, "Qishki", "Nazira", "&album=Qish&position=1")

	id := albumOf(t, first)
	a, got := album(t, mux, id)
	if want := []string{first, second, third}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if a.Title != "Yozgi tun" || a.Kind != "album" || a.Artist.Name != "Nazira" || a.Tracks[2].Position != 3 {
		t.Errorf("%+v", a)
	}
	if a, got := album(t, mux, albumOf(t, single)); a.Kind != "single" || !slices.Equal(got, []string{single}) {
		t.Errorf("a single is an album of one: %+v", a)
	}

	nazira := performer(t, first)
	var albums []string
	for cursor := ""; ; {
		res := get(t, mux, "/artists/"+nazira+"/albums?limit=1&cursor="+cursor)
		var page struct {
			Items      []albumView
			NextCursor *string
		}
		_ = json.Unmarshal(res.Body.Bytes(), &page)
		if res.Code != http.StatusOK || len(page.Items) != 1 {
			t.Fatalf("%d %s", res.Code, res.Body)
		}
		albums = append(albums, page.Items[0].ID)
		if page.NextCursor == nil {
			break
		}
		cursor = *page.NextCursor
	}
	if want := []string{albumOf(t, other), id}; !slices.Equal(albums, want) {
		t.Errorf("her albums: %v, want %v", albums, want)
	}

	// It is there for as long as something on it is.
	sql(t, `update catalog.tracks set withdrawn_at = now() where id = $1`, second)
	if _, got := album(t, mux, id); !slices.Equal(got, []string{first, third}) {
		t.Errorf("with one withdrawn: %v", got)
	}
	sql(t, `update catalog.tracks set withdrawn_at = now() where album_id = $1`, id)
	for _, path := range []string{"/albums/" + id, "/albums/" + uuid.NewString(), "/albums/nonsense",
		"/artists/" + uuid.NewString() + "/albums", "/artists/nonsense/albums"} {
		if res := get(t, mux, path); res.Code != http.StatusNotFound {
			t.Errorf("%s: got %d", path, res.Code)
		}
	}
	if res := get(t, mux, "/artists/"+nazira+"/albums"); strings.Contains(res.Body.String(), id) {
		t.Errorf("still listed: %s", res.Body)
	}
	if res := get(t, mux, "/artists/"+nazira+"/albums?cursor=nonsense"); res.Code != http.StatusUnprocessableEntity {
		t.Errorf("a bad cursor: got %d", res.Code)
	}
}

func TestTwoTracksCannotHaveOnePlaceOnAnAlbum(t *testing.T) {
	mux, _ := newServer(t)
	first := publishOn(t, mux, "Boshi", "Nazira", "&album=Yozgi+tun&position=1")
	id := uuid.NewString()
	sql(t, `insert into catalog.uploads (id, uploaded_by, original_key, status, title, artist_name, album_title, album_position)
		values ($1, $1, 'k', 'transcoding', 'Yana boshi', 'Nazira', 'Yozgi tun', 1)`, id)
	res := post(t, mux, "/internal/uploads/"+id+"/published", fmt.Sprintf(`{"trackId":%q,"durationMs":9000,"renditions":[
		{"bitrateKbps":128,"segmentSeconds":4,"playlistKey":"k","durationMs":9000}]}`, uuid.NewString()))
	// The worker says why it failed in the words of this answer.
	if res.Code != http.StatusConflict || !strings.Contains(res.Body.String(), "already has a track") {
		t.Fatalf("%d %s", res.Code, res.Body)
	}
	if _, got := album(t, mux, albumOf(t, first)); !slices.Equal(got, []string{first}) {
		t.Errorf("the album has %v", got)
	}
}

// Two workers finishing two tracks by somebody new. Made twice, an artist has
// two pages with half of everything on each, and so does an album.
func TestTracksFinishedAtOnceShareOneArtistAndOneAlbum(t *testing.T) {
	mux, _ := newServer(t)
	for round := range 10 {
		name := fmt.Sprintf("Somebody new %d", round)
		var wg sync.WaitGroup
		for i := range 6 {
			id := uuid.NewString()
			sql(t, `insert into catalog.uploads (id, uploaded_by, original_key, status, title, artist_name, album_title, album_position)
				values ($1, $1, 'k', 'transcoding', $2, $3, 'First', $4)`, id, fmt.Sprintf("Track %d", i), name, i+1)
			body := fmt.Sprintf(`{"trackId":%q,"durationMs":9000,"renditions":[
				{"bitrateKbps":128,"segmentSeconds":4,"playlistKey":"k","durationMs":9000}]}`, uuid.NewString())
			wg.Add(1)
			go func() {
				defer wg.Done()
				rec := httptest.NewRecorder()
				mux.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/internal/uploads/"+id+"/published", strings.NewReader(body)))
				if rec.Code != http.StatusOK {
					t.Errorf("publish: %d %s", rec.Code, rec.Body)
				}
			}()
		}
		wg.Wait()
		var artists, albums int
		if err := pool.QueryRow(context.Background(),
			`select count(distinct ar.id), count(al.id) from catalog.artists ar
			   join catalog.albums al on al.artist_id = ar.id where ar.name = $1`, name).Scan(&artists, &albums); err != nil {
			t.Fatal(err)
		}
		if artists != 1 || albums != 1 {
			t.Fatalf("%s was made %d times and the album %d", name, artists, albums)
		}
	}
}
