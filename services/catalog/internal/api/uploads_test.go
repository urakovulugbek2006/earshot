package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/storage"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/api"
	"github.com/urakovulugbek2006/earshot/services/media-worker/consume"
)

type mine struct {
	ID, Title, Artist, Status string
	Album                     *string
	Position                  *int
	Genres                    []string
	FailureReason, TrackID    *string
	Withdrawn                 bool
}

func as(t *testing.T, mux http.Handler, user, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("X-Earshot-User", user)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func read[T any](t *testing.T, res *httptest.ResponseRecorder, want int) (v T) {
	t.Helper()
	if res.Code != want {
		t.Fatalf("got %d, want %d: %s", res.Code, want, res.Body)
	}
	if err := json.Unmarshal(res.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func uploadsOf(t *testing.T, mux http.Handler, user, query string) (items []mine, next string, may bool) {
	t.Helper()
	got := read[struct {
		Items      []mine
		NextCursor *string
		MayUpload  bool
	}](t, as(t, mux, user, http.MethodGet, "/uploads"+query, ""), http.StatusOK)
	if got.NextCursor != nil {
		next = *got.NextCursor
	}
	return got.Items, next, got.MayUpload
}

// send uploads and, if it is to be published, sees it through.
func send(t *testing.T, mux *http.ServeMux, user, query string, publish bool) mine {
	t.Helper()
	if !strings.Contains(query, "licence=") {
		query += "&licence=CC-BY-4.0"
	}
	sent := read[mine](t, as(t, mux, user, http.MethodPost, "/uploads?"+query, "x"), http.StatusAccepted)
	if !publish {
		return sent
	}
	if res := post(t, mux, "/internal/work/claim", ""); res.Code != http.StatusOK {
		t.Fatalf("claim: %d", res.Code)
	}
	id := uuid.NewString()
	sent.TrackID = &id
	if res := post(t, mux, "/internal/uploads/"+sent.ID+"/published", fmt.Sprintf(
		`{"trackId":%q,"durationMs":9000,"renditions":[{"bitrateKbps":128,"segmentSeconds":4,"playlistKey":"tracks/%s/128/index.m3u8","durationMs":9000}]}`,
		id, id)); res.Code != http.StatusOK {
		t.Fatalf("publish: %d %s", res.Code, res.Body)
	}
	return sent
}

func TestPeopleSeeWhatTheyUploadedAndNothingOfAnybodyElse(t *testing.T) {
	mux, _ := newServer(t)
	nazira, bobur := uuid.NewString(), uuid.NewString()
	first := send(t, mux, nazira, "title=Qurultoy&artist=Nazira&genre=Pop", true)
	second := send(t, mux, nazira, "title=Yulduzlar&artist=Nazira&album=Yozgi+tun&position=2", false)
	send(t, mux, bobur, "title=Shabada&artist=Bobur", false)
	if code := post(t, mux, "/internal/uploads/"+second.ID+"/failed", `{"reason":"That is shorter than a second"}`).Code; code != http.StatusNoContent {
		t.Fatalf("failing it: %d", code)
	}

	// A page at a time, since that is where one gets lost or said twice.
	page, next, _ := uploadsOf(t, mux, nazira, "?limit=1")
	rest, end, _ := uploadsOf(t, mux, nazira, "?limit=1&cursor="+next)
	got := append(page, rest...)
	if len(got) != 2 || got[0].ID != second.ID || got[1].ID != first.ID || end != "" {
		t.Fatalf("got %+v and then %q, want the second and then the first", got, end)
	}
	if u := got[0]; u.Status != "failed" || u.FailureReason == nil || *u.FailureReason != "That is shorter than a second" ||
		u.Album == nil || *u.Album != "Yozgi tun" || u.Position == nil || *u.Position != 2 || u.Artist != "Nazira" {
		t.Errorf("the failed one is %+v", u)
	}
	if u := got[1]; u.Status != "published" || *u.TrackID != *first.TrackID || u.Album != nil || !slices.Equal(u.Genres, []string{"Pop"}) {
		t.Errorf("the published one is %+v", u)
	}
}

func TestWhatAnUploaderChangesIsChangedEverywhere(t *testing.T) {
	mux, relay := newSearch(t)
	user := uuid.NewString()
	sent := send(t, mux, user, "title=final_mix_v3&artist=Nazira&genre=Pop&genre=Folk", true)
	path := "/uploads/" + sent.ID
	// Before, or the index is filled for the first time with what it is now.
	caughtUp(t, relay)
	if f := titles(find(t, mux, "final_mix_v3", "")); len(f) != 1 {
		t.Fatalf("by its first name search finds %v", f)
	}

	got := read[mine](t, as(t, mux, user, http.MethodPatch, path, `{"title":"  Қурултой ","genres":["Shashmaqom","folk"]}`), http.StatusOK)
	// "Folk" was there first, so that is how it is written.
	if got.Title != "Қурултой" || !slices.Equal(got.Genres, []string{"Folk", "Shashmaqom"}) {
		t.Errorf("the answer is %+v", got)
	}
	track := read[struct {
		Title string
		Album struct{ Title string }
	}](t, get(t, mux, "/tracks/"+*sent.TrackID), http.StatusOK)
	if track.Title != "Қурултой" || track.Album.Title != "Қурултой" {
		t.Errorf("it is called %q, on a single called %q", track.Title, track.Album.Title)
	}
	caughtUp(t, relay)
	if f := titles(find(t, mux, "қурултой", "")); !slices.Equal(f, []string{"Қурултой"}) {
		t.Errorf("by its new name search finds %v", f)
	}
	if f := titles(find(t, mux, "final_mix_v3", "")); len(f) != 0 {
		t.Errorf("by its old name search finds %v", f)
	}
	if names, _ := genresOf(t, mux); slices.Contains(names, "Pop") {
		t.Errorf("there is still something of a genre that was taken off: %v", names)
	}

	// Each on its own, and the rest stays.
	got = read[mine](t, as(t, mux, user, http.MethodPatch, path, `{"genres":[]}`), http.StatusOK)
	if got.Title != "Қурултой" || len(got.Genres) != 0 {
		t.Errorf("taking the genres off left %+v", got)
	}
}

func TestAnAlbumKeepsItsNameWhenATrackOnItIsRenamed(t *testing.T) {
	mux, _ := newServer(t)
	user := uuid.NewString()
	sent := send(t, mux, user, "title=Yulduzlar&artist=Bobur&album=Yozgi+tun&position=2", true)
	read[mine](t, as(t, mux, user, http.MethodPatch, "/uploads/"+sent.ID, `{"title":"Yulduz"}`), http.StatusOK)
	if a, tracks := album(t, mux, albumOf(t, *sent.TrackID)); a.Title != "Yozgi tun" || !slices.Equal(tracks, []string{*sent.TrackID}) {
		t.Errorf("the album is %q with %v", a.Title, tracks)
	}
}

func TestATrackTakenOutIsGoneUntilItIsPutBack(t *testing.T) {
	mux, _ := newServer(t)
	user := uuid.NewString()
	sent := send(t, mux, user, "title=Qurultoy&artist=Nazira", true)
	newer := send(t, mux, user, "title=Shabada&artist=Nazira", true)
	path, track := "/uploads/"+sent.ID, "/tracks/"+*sent.TrackID

	// Twice, as an impatient finger does it.
	for range 2 {
		if got := read[mine](t, as(t, mux, user, http.MethodPatch, path, `{"withdrawn":true}`), http.StatusOK); !got.Withdrawn || got.Title != "Qurultoy" {
			t.Errorf("taken out, it is %+v", got)
		}
	}
	// The ticket above all: whoever has its id in a playlist can ask for one,
	// whatever the lists say.
	for _, p := range []string{track, track + "/playback"} {
		if code := get(t, mux, p).Code; code != http.StatusNotFound {
			t.Errorf("%s answers %d for a track that was taken out", p, code)
		}
	}
	if got, _, _ := uploadsOf(t, mux, user, ""); len(got) != 2 || !got[1].Withdrawn || got[0].Withdrawn {
		t.Errorf("its uploader sees %+v", got)
	}

	read[mine](t, as(t, mux, user, http.MethodPatch, path, `{"withdrawn":false}`), http.StatusOK)
	if code := get(t, mux, track+"/playback").Code; code != http.StatusOK {
		t.Errorf("put back, it answers %d", code)
	}
	// Where it was. Hiding a track and showing it is not a way to the top.
	if ids, _ := listed(t, mux, "/tracks"); !slices.Equal(ids, []string{*newer.TrackID, *sent.TrackID}) {
		t.Errorf("the list is %v", ids)
	}
}

func TestOnlyItsUploaderChangesATrack(t *testing.T) {
	mux, _ := newServer(t)
	user := uuid.NewString()
	sent := send(t, mux, user, "title=Qurultoy&artist=Nazira", true)
	waiting := send(t, mux, user, "title=Shabada&artist=Nazira", false)

	for name, c := range map[string]struct {
		user, id, body string
		want           int
	}{
		"somebody else's":              {uuid.NewString(), sent.ID, `{"title":"Mine now"}`, http.StatusNotFound},
		"one that never was":           {user, uuid.NewString(), `{"title":"x"}`, http.StatusNotFound},
		"not an id":                    {user, "1", `{"title":"x"}`, http.StatusNotFound},
		"nobody's":                     {"", sent.ID, `{"title":"x"}`, http.StatusUnauthorized},
		"not a track yet":              {user, waiting.ID, `{"title":"x"}`, http.StatusConflict},
		"no title":                     {user, sent.ID, `{"title":"  "}`, http.StatusUnprocessableEntity},
		"a title that is too long":     {user, sent.ID, `{"title":"` + strings.Repeat("я", 301) + `"}`, http.StatusUnprocessableEntity},
		"a title Postgres cannot hold": {user, sent.ID, `{"title":"a\u0000b"}`, http.StatusUnprocessableEntity},
		"too many genres":              {user, sent.ID, `{"genres":["1","2","3","4","5","6"]}`, http.StatusUnprocessableEntity},
		"a genre with no name":         {user, sent.ID, `{"genres":["Folk"," "]}`, http.StatusUnprocessableEntity},
	} {
		if res := as(t, mux, c.user, http.MethodPatch, "/uploads/"+c.id, c.body); res.Code != c.want {
			t.Errorf("%s: got %d, want %d: %s", name, res.Code, c.want, res.Body)
		}
	}
	if res := get(t, mux, "/tracks/"+*sent.TrackID); !strings.Contains(res.Body.String(), `"title":"Qurultoy"`) {
		t.Errorf("it is now %s", res.Body)
	}
	// Counted in letters. In bytes this one is twice too long.
	long := strings.Repeat("я", 300)
	read[mine](t, as(t, mux, user, http.MethodPatch, "/uploads/"+sent.ID, `{"title":"`+long+`"}`), http.StatusOK)
	read[mine](t, as(t, mux, user, http.MethodPost, "/uploads?licence=CC-BY-4.0&artist=Nazira&title="+url.QueryEscape(long), "x"), http.StatusAccepted)
}

func TestUploadingIsByInvitation(t *testing.T) {
	newServer(t)
	root := t.TempDir()
	media, err := storage.NewFilesystem(root)
	if err != nil {
		t.Fatal(err)
	}
	s := newAPI(t, media)
	invited, other := uuid.NewString(), uuid.NewString()
	if s.Uploaders, err = api.ParseUploaders(uuid.NewString() + ", " + invited); err != nil {
		t.Fatal(err)
	}
	mux := s.Routes()

	send(t, mux, invited, "title=Qurultoy&artist=Nazira", false)
	if code := as(t, mux, other, http.MethodPost, "/uploads?licence=CC-BY-4.0&title=Shabada&artist=Bobur", "x").Code; code != http.StatusForbidden {
		t.Errorf("somebody who was not invited got %d", code)
	}
	if stored, _ := filepath.Glob(filepath.Join(root, "uploads", "*", "*")); len(stored) != 1 {
		t.Errorf("%d files were kept, want the one", len(stored))
	}
	_, _, may := uploadsOf(t, mux, invited, "")
	_, _, mayNot := uploadsOf(t, mux, other, "")
	if !may || mayNot {
		t.Errorf("the invited are told %v and the others %v", may, mayNot)
	}

	s.Uploaders = api.Uploaders{}
	if code := as(t, mux, invited, http.MethodPost, "/uploads?licence=CC-BY-4.0&title=Shabada&artist=Bobur", "x").Code; code != http.StatusForbidden {
		t.Errorf("with nobody invited, it got %d", code)
	}
	for _, bad := range []string{"", "nazira", invited + ",", "*," + invited} {
		if _, err := api.ParseUploaders(bad); err == nil {
			t.Errorf("%q was taken for a list of people", bad)
		}
	}
}

func TestAnUploadSlowerThanTheServersPatienceIsStillAnswered(t *testing.T) {
	// The deadline for answering starts with the request. A phone that takes
	// longer than that to send a file had it taken and was told nothing.
	_, media := newServer(t)
	srv := httptest.NewUnstartedServer(newAPI(t, media).Routes())
	srv.Config.WriteTimeout = 200 * time.Millisecond
	srv.Start()
	defer srv.Close()

	body, phone := io.Pipe()
	go func() {
		_, _ = io.WriteString(phone, "half of it")
		time.Sleep(500 * time.Millisecond)
		_, _ = io.WriteString(phone, " and the other")
		phone.Close()
	}()
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/uploads?licence=CC-BY-4.0&title=Qurultoy&artist=Nazira", body)
	req.Header.Set("X-Earshot-User", uuid.NewString())
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("no answer: %v", err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Errorf("got %d", res.StatusCode)
	}
}

func TestAnUploadItsWorkerLeftIsTakenUpAgain(t *testing.T) {
	mux, _ := newServer(t)
	sent := send(t, mux, uuid.NewString(), "title=Qurultoy&artist=Nazira", false)
	claim := func() int { return post(t, mux, "/internal/work/claim", "").Code }
	if code := claim(); code != http.StatusOK {
		t.Fatalf("claim: %d", code)
	}
	sql(t, `update catalog.uploads set updated_at = now() - interval '14 minutes' where id = $1`, sent.ID)
	if code := claim(); code != http.StatusNoContent {
		t.Errorf("one still being worked on was given to another worker (%d)", code)
	}
	sql(t, `update catalog.uploads set updated_at = now() - interval '16 minutes' where id = $1`, sent.ID)
	if code := claim(); code != http.StatusOK {
		t.Errorf("one that was left is never finished (%d)", code)
	}
	if code := claim(); code != http.StatusNoContent {
		t.Errorf("and was then given out twice (%d)", code)
	}
}

func TestAnUploaderIsToldWhatIsWrongWithTheFileAndNotWithUs(t *testing.T) {
	mux, media := newServer(t)
	catalog := httptest.NewServer(mux)
	defer catalog.Close()
	w := consume.New(catalog.URL, media)
	w.Log = func(string, ...any) {}
	user := uuid.NewString()
	work := func() {
		t.Helper()
		claimed, ok, err := claimOne(t, catalog.URL)
		if err != nil || !ok {
			t.Fatalf("claim: %v %v", ok, err)
		}
		_ = w.Do(context.Background(), claimed)
	}
	reason := func() string {
		t.Helper()
		got, _, _ := uploadsOf(t, mux, user, "?limit=1")
		if got[0].FailureReason == nil {
			t.Fatalf("it did not fail: %+v", got[0])
		}
		return *got[0].FailureReason
	}

	send(t, mux, user, "title=Words&artist=Nazira", false)
	work()
	if got := reason(); got != "That is not an MP3, FLAC, WAV or M4A file we can read" {
		t.Errorf("for a file of words: %q", got)
	}

	tune, err := os.ReadFile(tone(t, 2))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		read[mine](t, as(t, mux, user, http.MethodPost, "/uploads?licence=CC-BY-4.0&title=Shabada&artist=Bobur&album=Yozgi+tun&position=1", string(tune)), http.StatusAccepted)
		work()
	}
	if got := reason(); got != "That album already has a track with that number" {
		t.Errorf("for a number that is taken: %q", got)
	}

	// And a file that is not there any more is our doing. Where we keep it is in
	// the error, and is not to be in this.
	send(t, mux, user, "title=Gone&artist=Nazira", false)
	var key string
	if err := pool.QueryRow(context.Background(),
		`select original_key from catalog.uploads where title = 'Gone'`).Scan(&key); err != nil {
		t.Fatal(err)
	}
	if err := media.Delete(context.Background(), key); err != nil {
		t.Fatal(err)
	}
	work()
	if got := reason(); !strings.HasPrefix(got, "Something went wrong") {
		t.Errorf("for a file we lost: %q", got)
	}
}
