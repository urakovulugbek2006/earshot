// Package mediad serves transcoded audio, and only to a signed URL.
//
// This is the media origin. In production it sits behind Caddy and, later, a
// CDN; the signature check happens here so that moving the cache around does
// not move the access control.
package mediad

import (
	"errors"
	"io"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/sign"
	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/storage"
)

const Prefix = "/media/"

type Server struct {
	store  storage.Store
	secret []byte
	// Injected so expiry is testable at an exact instant rather than with
	// sleeps -- the same reason identity-svc takes a Clock.
	Now func() time.Time
}

func New(store storage.Store, secret []byte) *Server {
	return &Server{store: store, secret: secret, Now: time.Now}
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	// Media lives on its own origin -- a separate host in production, a CDN
	// later -- so every request from the app is cross-origin and the browser
	// will not hand the response to a script without these.
	//
	// `*` rather than reflecting the Origin, for two reasons. The signed URL
	// is already the capability: anyone holding one can fetch it with curl,
	// so narrowing CORS protects nothing. And reflecting an origin means
	// `Vary: Origin`, which splits one cached segment into one copy per
	// site and undoes the caching the capacity model depends on.
	h := w.Header()
	h.Set("Access-Control-Allow-Origin", "*")
	h.Set("Access-Control-Expose-Headers", "Content-Length, Content-Range, Accept-Ranges")

	if r.Method == http.MethodOptions {
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Range")
		h.Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		w.Header().Set("Allow", "GET, HEAD, OPTIONS")
		http.Error(w, "", http.StatusMethodNotAllowed)
		return
	}
	if !strings.HasPrefix(r.URL.Path, Prefix) {
		http.NotFound(w, r)
		return
	}
	key := strings.TrimPrefix(path.Clean(r.URL.Path), Prefix)
	if key == "" || key == "." || strings.HasPrefix(key, "..") {
		forbid(w)
		return
	}

	// The signature is checked BEFORE the object is looked up, and every
	// failure gets the same answer. Checking existence first would turn this
	// into a way to ask which tracks exist, which is the catalogue's job to
	// answer and not an unauthenticated stranger's to discover.
	if err := sign.Verify(s.secret, key, r.URL.Query(), s.Now()); err != nil {
		if errors.Is(err, sign.ErrExpired) {
			// Worth distinguishing from the rest: a player that knows the
			// link merely aged can fetch a new playlist and carry on, where
			// a flat 403 reads as "you may not have this" and ends playback.
			w.Header().Set("X-Earshot-Reason", "expired")
		}
		forbid(w)
		return
	}

	if strings.HasSuffix(key, ".m3u8") {
		s.playlist(w, r, key)
		return
	}
	s.object(w, r, key)
}

// playlist rewrites the stored manifest so each segment carries its own
// signature, sharing this request's expiry.
//
// Sharing it matters: segments that outlived their playlist would be a
// quieter version of no expiry at all.
func (s *Server) playlist(w http.ResponseWriter, r *http.Request, key string) {
	rc, err := s.store.Get(r.Context(), key)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer rc.Close()

	body, err := io.ReadAll(rc)
	if err != nil {
		http.Error(w, "", http.StatusInternalServerError)
		return
	}

	expires, err := expiryOf(r)
	if err != nil {
		forbid(w)
		return
	}
	out := sign.Playlist(s.secret, string(body), key, expires)

	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Header().Set("Content-Length", strconv.Itoa(len(out)))
	// Generated per request and carrying signatures. A shared cache holding
	// one would hand it to someone else.
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.WriteString(w, out)
}

func (s *Server) object(w http.ResponseWriter, r *http.Request, key string) {
	rc, err := s.store.Get(r.Context(), key)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer rc.Close()

	w.Header().Set("Content-Type", contentType(key))
	// Segments never change, and the URL stops working on its own. Caching
	// until then is what makes a CDN worth having -- see sign.Window for why
	// the expiry is rounded so that two listeners share one URL.
	if expires, err := expiryOf(r); err == nil {
		if secs := int(time.Until(expires).Seconds()); secs > 0 {
			w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(secs)+", immutable")
		}
	}

	// ServeContent gives Range support, which players use to seek, but it
	// needs to be able to seek the source. The filesystem store can; a
	// future bucket may not, and then this falls back to streaming whole.
	if rs, ok := rc.(io.ReadSeeker); ok {
		http.ServeContent(w, r, path.Base(key), time.Time{}, rs)
		return
	}
	if r.Method == http.MethodHead {
		return
	}
	_, _ = io.Copy(w, rc)
}

func expiryOf(r *http.Request) (time.Time, error) {
	seconds, err := strconv.ParseInt(r.URL.Query().Get("exp"), 10, 64)
	if err != nil {
		return time.Time{}, err
	}
	return time.Unix(seconds, 0), nil
}

func contentType(key string) string {
	switch path.Ext(key) {
	case ".m3u8":
		return "application/vnd.apple.mpegurl"
	case ".ts":
		return "video/mp2t"
	case ".aac":
		return "audio/aac"
	case ".m4s", ".mp4":
		return "audio/mp4"
	default:
		// Never guess. A browser handed a wrong type either refuses to play
		// it or, worse, tries to render it.
		return "application/octet-stream"
	}
}

// forbid answers every refusal the same way. Saying which part was wrong
// would help someone work out the other part.
func forbid(w http.ResponseWriter) {
	http.Error(w, "forbidden", http.StatusForbidden)
}
