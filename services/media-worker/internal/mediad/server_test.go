package mediad_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/mediad"
	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/sign"
	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/storage"
)

var (
	secret      = []byte("a-development-signing-secret-32+-chars")
	now         = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	playlistKey = "tracks/7f/7f3a9c1e/128/index.m3u8"
	segmentKey  = "tracks/7f/7f3a9c1e/128/s0000.ts"
	manifest    = "#EXTM3U\n#EXT-X-TARGETDURATION:4\n#EXTINF:4.000000,\ns0000.ts\n#EXT-X-ENDLIST\n"
)

func newServer(t *testing.T) *mediad.Server {
	t.Helper()
	store, err := storage.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := store.Put(ctx, playlistKey, "application/vnd.apple.mpegurl", strings.NewReader(manifest)); err != nil {
		t.Fatal(err)
	}
	if err := store.Put(ctx, segmentKey, "video/mp2t", strings.NewReader("0123456789")); err != nil {
		t.Fatal(err)
	}
	s := mediad.New(store, secret)
	s.Now = func() time.Time { return now }
	return s
}

func get(t *testing.T, s *mediad.Server, key, query string) *httptest.ResponseRecorder {
	t.Helper()
	u := mediad.Prefix + key
	if query != "" {
		u += "?" + query
	}
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, u, nil))
	return rec
}

func signed(key string) string { return sign.Sign(secret, key, sign.ExpiryFor(now)) }

func TestAnUnsignedRequestIsRefused(t *testing.T) {
	s := newServer(t)
	if got := get(t, s, segmentKey, "").Code; got != http.StatusForbidden {
		t.Errorf("unsigned segment got %d, want 403", got)
	}
	if got := get(t, s, playlistKey, "").Code; got != http.StatusForbidden {
		t.Errorf("unsigned playlist got %d, want 403", got)
	}
}

func TestASignedSegmentIsServedWithItsRealType(t *testing.T) {
	s := newServer(t)
	res := get(t, s, segmentKey, signed(segmentKey))
	if res.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", res.Code)
	}
	if body := res.Body.String(); body != "0123456789" {
		t.Errorf("body = %q", body)
	}
	if ct := res.Header().Get("Content-Type"); ct != "video/mp2t" {
		t.Errorf("content-type = %q, want video/mp2t", ct)
	}
	if cc := res.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") {
		t.Errorf("cache-control = %q, want it cacheable", cc)
	}
}

func TestASignatureDoesNotOpenAnotherKey(t *testing.T) {
	// Take a link you were given, point it at a neighbour.
	s := newServer(t)
	if got := get(t, s, playlistKey, signed(segmentKey)).Code; got != http.StatusForbidden {
		t.Errorf("a segment's signature opened the playlist: %d", got)
	}
}

func TestAnExpiredLinkSaysSoWithoutSayingMore(t *testing.T) {
	s := newServer(t)
	old := sign.Sign(secret, segmentKey, now.Add(-time.Minute))
	res := get(t, s, segmentKey, old)
	if res.Code != http.StatusForbidden {
		t.Fatalf("got %d, want 403", res.Code)
	}
	// A player can tell "this aged" from "you may not have this" and fetch a
	// fresh playlist instead of stopping.
	if res.Header().Get("X-Earshot-Reason") != "expired" {
		t.Error("an expired link is indistinguishable from a forbidden one")
	}
}

func TestTheServerNeverSaysWhetherSomethingExists(t *testing.T) {
	// Without a valid signature, a missing object and a present one must
	// look identical. Otherwise this is a way to ask which tracks exist.
	s := newServer(t)
	present := get(t, s, segmentKey, "exp=99999999999&sig=wrong").Code
	missing := get(t, s, "tracks/zz/nothing/128/s0000.ts", "exp=99999999999&sig=wrong").Code
	if present != missing {
		t.Errorf("present key answered %d, missing key %d", present, missing)
	}
}

func TestThePlaylistComesBackWithEverySegmentSigned(t *testing.T) {
	s := newServer(t)
	res := get(t, s, playlistKey, signed(playlistKey))
	if res.Code != http.StatusOK {
		t.Fatalf("got %d, want 200", res.Code)
	}
	body := res.Body.String()

	if !strings.Contains(body, "#EXT-X-ENDLIST") {
		t.Error("the rewrite lost a directive")
	}
	// A shared cache must not hold a manifest full of signatures.
	if cc := res.Header().Get("Cache-Control"); !strings.Contains(cc, "no-store") {
		t.Errorf("cache-control = %q, want no-store", cc)
	}

	var line string
	for _, l := range strings.Split(body, "\n") {
		if strings.HasPrefix(l, "s0000.ts?") {
			line = l
		}
	}
	if line == "" {
		t.Fatalf("the segment came back unsigned:\n%s", body)
	}

	// And the signature it was given actually works on this server.
	q := strings.SplitN(line, "?", 2)[1]
	if got := get(t, s, segmentKey, q).Code; got != http.StatusOK {
		t.Errorf("a segment URL from our own playlist was refused: %d", got)
	}
	// Segments must not outlive the playlist that named them: a segment URL
	// that stays valid after its manifest has expired is a quieter version
	// of no expiry at all.
	inner, _ := url.ParseQuery(q)
	outer, _ := url.ParseQuery(signed(playlistKey))
	if inner.Get("exp") != outer.Get("exp") {
		t.Errorf("segment expires at %s, playlist at %s", inner.Get("exp"), outer.Get("exp"))
	}
}

func TestRangeRequestsWork(t *testing.T) {
	// Players seek by asking for byte ranges. Without this they re-download
	// whole segments, or fail.
	s := newServer(t)
	req := httptest.NewRequest(http.MethodGet, mediad.Prefix+segmentKey+"?"+signed(segmentKey), nil)
	req.Header.Set("Range", "bytes=2-5")
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, req)

	if rec.Code != http.StatusPartialContent {
		t.Fatalf("got %d, want 206", rec.Code)
	}
	if got, _ := io.ReadAll(rec.Body); string(got) != "2345" {
		t.Errorf("range body = %q, want %q", got, "2345")
	}
}

func TestOnlyReadsAreAllowed(t *testing.T) {
	s := newServer(t)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, mediad.Prefix+segmentKey+"?"+signed(segmentKey), nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("DELETE got %d, want 405", rec.Code)
	}
}

func TestMediaIsReadableFromAnotherOrigin(t *testing.T) {
	// The app and the media live on different hosts -- a separate domain in
	// production, a CDN later -- so every fetch is cross-origin. Without
	// these headers the browser refuses to hand the bytes to the player, and
	// the failure looks like a network error rather than a policy one.
	s := newServer(t)
	res := get(t, s, segmentKey, signed(segmentKey))
	if got := res.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Errorf("Access-Control-Allow-Origin = %q, want *", got)
	}
	if got := res.Header().Get("Access-Control-Expose-Headers"); !strings.Contains(got, "Content-Range") {
		t.Errorf("Content-Range is not exposed, so ranged playback cannot read it: %q", got)
	}
}

func TestPreflightIsAnswered(t *testing.T) {
	s := newServer(t)
	rec := httptest.NewRecorder()
	s.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, mediad.Prefix+segmentKey, nil))
	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS got %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Headers"); !strings.Contains(got, "Range") {
		t.Errorf("Range is not allowed in preflight: %q", got)
	}
}
