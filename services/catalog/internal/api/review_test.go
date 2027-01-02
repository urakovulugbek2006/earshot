package api_test

import (
	"context"
	"html"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/storage"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/api"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/review"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
)

const password = "a-password-of-at-least-32-characters"

// reviewed is a catalogue that trusts nobody, and where its moderators sit.
func reviewed(t *testing.T) (mux *http.ServeMux, desk http.Handler, s *api.Server) {
	t.Helper()
	newServer(t)
	media, err := storage.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s = newAPI(t, media)
	s.Trusted = api.Uploaders{}
	moderators, err := review.ParseModerators("malika:" + password + ", jasur:" + password + "2")
	if err != nil {
		t.Fatal(err)
	}
	h := review.Handler{Store: store.New(pool), Moderators: moderators, Media: s.MediaBase,
		Listen: func(key string) string { return "http://media.test/" + key }}
	return s.Routes(), h.Routes(), s
}

// ask is a moderator's browser. Its address is httptest's example.com.
func ask(t *testing.T, desk http.Handler, method, path string, form url.Values, change ...func(*http.Request)) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(form.Encode()))
	req.SetBasicAuth("malika", password)
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Origin", "http://example.com")
	}
	for _, c := range change {
		c(req)
	}
	rec := httptest.NewRecorder()
	desk.ServeHTTP(rec, req)
	return rec
}

func desktop(t *testing.T, desk http.Handler, query string) string {
	t.Helper()
	res := ask(t, desk, http.MethodGet, "/"+query, nil)
	if res.Code != http.StatusOK || !strings.Contains(res.Body.String(), "</html>") {
		t.Fatalf("the page is %d and ends at %q", res.Code, res.Body.String()[max(0, res.Body.Len()-80):])
	}
	return html.UnescapeString(res.Body.String())
}

var seenIn = regexp.MustCompile(`action="/uploads/([^"]+)"[^>]*>\s*<input type="hidden" name="seen" value="([^"]+)"`)

// verdict gives one the way the page would, with what it says was seen.
func verdict(t *testing.T, desk http.Handler, page, id, what, reason string) int {
	t.Helper()
	for _, m := range seenIn.FindAllStringSubmatch(page, -1) {
		if m[1] == id {
			return ask(t, desk, http.MethodPost, "/uploads/"+id,
				url.Values{"verdict": {what}, "reason": {reason}, "seen": {m[2]}}).Code
		}
	}
	t.Fatalf("there is no form for %s", id)
	return 0
}

func state(t *testing.T, mux http.Handler, user, id string) mine {
	t.Helper()
	all, _, _ := uploadsOf(t, mux, user, "")
	for _, u := range all {
		if u.ID == id {
			return u
		}
	}
	t.Fatalf("%s is not among theirs", id)
	return mine{}
}

func heard(t *testing.T, mux *http.ServeMux, track string) bool {
	t.Helper()
	page, one, play := get(t, mux, "/tracks").Body.String(), get(t, mux, "/tracks/"+track).Code, get(t, mux, "/tracks/"+track+"/playback").Code
	inList := strings.Contains(page, track)
	if inList != (one == http.StatusOK) || inList != (play == http.StatusOK) {
		t.Errorf("listed: %v, by itself: %d, to play: %d", inList, one, play)
	}
	return inList
}

func TestNobodyHearsATrackBeforeAModeratorDoes(t *testing.T) {
	mux, desk, _ := reviewed(t)
	user := uuid.NewString()
	sent := send(t, mux, user, "title=Qurultoy&artist=Nazira&source=https%3A%2F%2Fexample.org%2Fq&credit=N.", true)
	if u := state(t, mux, user, sent.ID); u.Status != "reviewing" || heard(t, mux, *sent.TrackID) {
		t.Fatalf("it is %q", u.Status)
	}
	if got := read[struct{ Reviewed bool }](t, as(t, mux, user, http.MethodGet, "/uploads", ""), http.StatusOK); !got.Reviewed {
		t.Error("its uploader is not told that somebody listens first")
	}

	page := desktop(t, desk, "")
	for _, want := range []string{"Qurultoy", "Nazira", "CC BY 4.0", "https://example.org/q", "credit: N.", "0:09", user,
		"/128/index.m3u8"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page does not say %q", want)
		}
	}
	if code := verdict(t, desk, page, sent.ID, "accept", ""); code != http.StatusSeeOther {
		t.Fatalf("accepting it: %d", code)
	}
	if u := state(t, mux, user, sent.ID); u.Status != "published" || !heard(t, mux, *sent.TrackID) {
		t.Errorf("accepted, it is %q", u.Status)
	}
	if page = desktop(t, desk, ""); strings.Contains(page, "Qurultoy") {
		t.Error("it is still waiting")
	}
	var events int
	if err := pool.QueryRow(context.Background(), `select count(*) from catalog.outbox_events
		where event_type = 'TrackPublished' and aggregate_id = $1`, *sent.TrackID).Scan(&events); err != nil || events != 1 {
		t.Errorf("announced %d times (%v)", events, err)
	}
}

func TestWhatIsRefusedLeavesItsPlaceOnTheAlbum(t *testing.T) {
	mux, desk, _ := reviewed(t)
	user := uuid.NewString()
	const on = "artist=Bobur&album=Yozgi+tun&position=1&title="
	first := send(t, mux, user, on+"Shabada", true)
	page := desktop(t, desk, "")
	if code := verdict(t, desk, page, first.ID, "refuse", "  "); code != http.StatusUnprocessableEntity {
		t.Errorf("refused without a reason: %d", code)
	}
	if code := verdict(t, desk, page, first.ID, "refuse", "It is not music"); code != http.StatusSeeOther {
		t.Fatalf("refusing it: %d", code)
	}
	u := state(t, mux, user, first.ID)
	if u.Status != "rejected" || u.FailureReason == nil || *u.FailureReason != "It is not music" || u.TrackID != nil {
		t.Errorf("its uploader sees %+v", u)
	}
	// Renaming it is not a way back in.
	if code := as(t, mux, user, http.MethodPatch, "/uploads/"+first.ID, `{"title":"Music"}`).Code; code != http.StatusConflict {
		t.Errorf("changing it afterwards: %d", code)
	}
	again := send(t, mux, user, on+"Shabada", true)
	if u := state(t, mux, user, again.ID); u.Status != "reviewing" {
		t.Errorf("the next one for that place is %q", u.Status)
	}
	if page := desktop(t, desk, ""); !strings.Contains(page, "0 accepted and 1 refused") {
		t.Error("the page does not say how its uploader has done")
	}
}

func TestWhatIsTakenDownStaysDown(t *testing.T) {
	mux, desk, _ := reviewed(t)
	user := uuid.NewString()
	sent := send(t, mux, user, "title=Qurultoy&artist=Nazira", true)
	path := "/uploads/" + sent.ID
	verdict(t, desk, desktop(t, desk, ""), sent.ID, "accept", "")

	// By what somebody who complains would say, in whatever case.
	if code := verdict(t, desk, desktop(t, desk, "?q=qurul"), sent.ID, "refuse", "It is somebody else's"); code != http.StatusSeeOther {
		t.Fatalf("taking it down: %d", code)
	}
	if u := state(t, mux, user, sent.ID); u.Status != "taken_down" || u.FailureReason == nil || heard(t, mux, *sent.TrackID) {
		t.Errorf("its uploader sees %+v", u)
	}
	for _, try := range []string{`{"withdrawn":false}`, `{"title":"Another"}`} {
		if code := as(t, mux, user, http.MethodPatch, path, try).Code; code != http.StatusConflict {
			t.Errorf("its uploader says %s and gets %d", try, code)
		}
	}
	if heard(t, mux, *sent.TrackID) {
		t.Fatal("its uploader put it back")
	}
	verdict(t, desk, desktop(t, desk, "?q=NAZIRA"), sent.ID, "accept", "")
	if u := state(t, mux, user, sent.ID); u.Status != "published" || u.FailureReason != nil || !heard(t, mux, *sent.TrackID) {
		t.Errorf("put back, it is %+v", u)
	}

	// What its uploader had hidden is not put in front of people by us.
	read[mine](t, as(t, mux, user, http.MethodPatch, path, `{"withdrawn":true}`), http.StatusOK)
	verdict(t, desk, desktop(t, desk, "?q=qurul"), sent.ID, "refuse", "Again")
	verdict(t, desk, desktop(t, desk, "?q=qurul"), sent.ID, "accept", "")
	if u := state(t, mux, user, sent.ID); u.Status != "published" || !u.Withdrawn || heard(t, mux, *sent.TrackID) {
		t.Errorf("hidden before it was taken down and put back: %+v", u)
	}

	page := desktop(t, desk, "?q=qurul")
	if strings.Count(page, "malika accepted it") != 3 || !strings.Contains(page, "malika refused it: It is somebody else's") {
		t.Error("the page does not say who decided what")
	}
}

func TestAnAcceptedTrackIsLookedAtAgainWhenItIsChanged(t *testing.T) {
	mux, desk, s := reviewed(t)
	user := uuid.NewString()
	sent := send(t, mux, user, "title=Qurultoy&artist=Nazira&genre=Folk", true)
	path := "/uploads/" + sent.ID
	before := desktop(t, desk, "")
	read[mine](t, as(t, mux, user, http.MethodPatch, path, `{"title":"Buy my pills"}`), http.StatusOK)
	// What they saw is not what would be published.
	if code := verdict(t, desk, before, sent.ID, "accept", ""); code != http.StatusConflict || heard(t, mux, *sent.TrackID) {
		t.Errorf("a verdict on what it was before: %d", code)
	}
	read[mine](t, as(t, mux, user, http.MethodPatch, path, `{"title":"Qurultoy"}`), http.StatusOK)
	verdict(t, desk, desktop(t, desk, ""), sent.ID, "accept", "")

	// Saved as it was, or hidden and shown, is nothing to look at.
	for _, same := range []string{`{"title":"Qurultoy","genres":["Folk"],"rights":{"licence":"CC-BY-4.0"}}`, `{"withdrawn":true}`, `{"withdrawn":false}`} {
		read[mine](t, as(t, mux, user, http.MethodPatch, path, same), http.StatusOK)
	}
	if page := desktop(t, desk, ""); strings.Contains(page, "Qurultoy") {
		t.Error("nothing was changed, and it waits")
	}
	for _, change := range []string{`{"title":"Buy my pills"}`, `{"genres":["Pop"]}`, `{"rights":{"licence":"CC0-1.0"}}`} {
		read[mine](t, as(t, mux, user, http.MethodPatch, path, change), http.StatusOK)
		page := desktop(t, desk, "")
		if !strings.Contains(page, sent.ID) || !strings.Contains(page, "It was: ") || !heard(t, mux, *sent.TrackID) {
			t.Errorf("after %s it does not wait, being heard and with what it was", change)
		}
		if verdict(t, desk, page, sent.ID, "accept", ""); strings.Contains(desktop(t, desk, ""), sent.ID) {
			t.Errorf("after %s it cannot be left as it is", change)
		}
	}

	s.Trusted, _ = api.ParseUploaders(user)
	read[mine](t, as(t, mux, user, http.MethodPatch, path, `{"title":"Qurultoy 2"}`), http.StatusOK)
	trusted := send(t, mux, user, "title=Shabada&artist=Nazira", true)
	if page := desktop(t, desk, ""); strings.Contains(page, sent.ID) || strings.Contains(page, trusted.ID) || !heard(t, mux, *trusted.TrackID) {
		t.Error("somebody who is trusted waits")
	}
}

func TestSomebodyElsesPageIsPointedOut(t *testing.T) {
	mux, desk, _ := reviewed(t)
	nazira, other := uuid.NewString(), uuid.NewString()
	first := send(t, mux, nazira, "title=Qurultoy&artist=Nazira", true)
	page := desktop(t, desk, "")
	if strings.Contains(page, "Other uploaders have") {
		t.Error("there is nobody else yet")
	}
	verdict(t, desk, page, first.ID, "accept", "")
	send(t, mux, nazira, "title=Shabada&artist=Nazira", true)
	if strings.Contains(desktop(t, desk, ""), "Other uploaders have") {
		t.Error("it is their own page")
	}
	send(t, mux, other, "title=Yulduzlar&artist=nazira", true)
	if !strings.Contains(desktop(t, desk, ""), "Other uploaders have 1 under this artist’s name") {
		t.Error("nothing is said of somebody else's page")
	}
}

func TestOnlyAModeratorDecides(t *testing.T) {
	mux, desk, _ := reviewed(t)
	user := uuid.NewString()
	sent := send(t, mux, user, `title=%3Cscript%3Ealert(1)%3C/script%3E&artist=Nazira`, true)
	page := desktop(t, desk, "")
	seen := seenIn.FindStringSubmatch(page)[2]
	form := url.Values{"verdict": {"accept"}, "seen": {seen}}

	for what, change := range map[string]func(*http.Request){
		"nobody":                 func(r *http.Request) { r.Header.Del("Authorization") },
		"a wrong password":       func(r *http.Request) { r.SetBasicAuth("malika", password+"2") },
		"a name that is not one": func(r *http.Request) { r.SetBasicAuth("nobody", "") },
		"no name":                func(r *http.Request) { r.SetBasicAuth("", password) },
	} {
		for _, try := range [][2]string{{"GET", "/"}, {"GET", "/style.css"}, {"POST", "/uploads/" + sent.ID}} {
			res := ask(t, desk, try[0], try[1], form, change)
			if res.Code != http.StatusUnauthorized || strings.Contains(res.Body.String(), "Nazira") {
				t.Errorf("%s: %s %s is %d", what, try[0], try[1], res.Code)
			}
		}
	}
	for _, from := range []string{"", "null", "http://evil.example", "https://example.com.evil.example"} {
		if code := ask(t, desk, http.MethodPost, "/uploads/"+sent.ID, form, func(r *http.Request) { r.Header.Set("Origin", from) }).Code; code != http.StatusForbidden {
			t.Errorf("a form on %q: %d", from, code)
		}
	}
	for what, wrong := range map[string]url.Values{
		"no verdict": {"seen": {seen}}, "another": {"verdict": {"delete"}, "seen": {seen}}, "not seen": {"verdict": {"accept"}},
	} {
		if code := ask(t, desk, http.MethodPost, "/uploads/"+sent.ID, wrong).Code; code != http.StatusUnprocessableEntity {
			t.Errorf("%s: %d", what, code)
		}
	}
	if u := state(t, mux, user, sent.ID); u.Status != "reviewing" {
		t.Fatalf("and it is %q", u.Status)
	}

	raw := ask(t, desk, http.MethodGet, "/", nil)
	if strings.Contains(raw.Body.String(), "<script") || !strings.Contains(raw.Header().Get("Content-Security-Policy"), "default-src 'none'") {
		t.Error("a title can be a script")
	}
	for _, path := range []string{"/review", "/internal/reviews", "/style.css"} {
		if code := get(t, mux, path).Code; code != http.StatusNotFound {
			t.Errorf("the BFF's side of catalogd answers %s with %d", path, code)
		}
	}
	// The second of two who decide at once.
	if code := ask(t, desk, http.MethodPost, "/uploads/"+sent.ID, form).Code; code != http.StatusSeeOther {
		t.Fatalf("the first: %d", code)
	}
	if code := ask(t, desk, http.MethodPost, "/uploads/"+sent.ID, url.Values{"verdict": {"refuse"}, "reason": {"No"}, "seen": {seen}}).Code; code != http.StatusConflict {
		t.Errorf("the second: %d", code)
	}
}

func TestModeratorsHaveLongPasswords(t *testing.T) {
	for _, bad := range []string{"", "malika", "malika:", "malika:short", ":" + password, "malika:" + password + ",",
		"malika:" + password + ",malika:" + password} {
		if _, err := review.ParseModerators(bad); err == nil {
			t.Errorf("%q is a list of moderators", bad)
		} else if strings.Contains(err.Error(), "short") || strings.Contains(err.Error(), password) {
			t.Errorf("the log would have the password: %v", err)
		}
	}
}

func TestTheReviewPageHasOurColours(t *testing.T) {
	css, err := os.ReadFile("../review/style.css")
	if err != nil {
		t.Fatal(err)
	}
	tokens, err := os.ReadFile("../../../../design/tokens.json")
	if err != nil {
		t.Fatal(err)
	}
	used := regexp.MustCompile(`#[0-9A-Fa-f]{3,8}\b`).FindAllString(string(css), -1)
	if len(used) != 16 {
		t.Errorf("it has %d colours", len(used))
	}
	for _, c := range used {
		if !strings.Contains(string(tokens), c) {
			t.Errorf("%s is nobody's", c)
		}
	}
}
