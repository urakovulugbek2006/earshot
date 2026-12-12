// Package sign makes a storage key into a URL that stops working.
//
// ADR-0017: the playlist request is authenticated, and every segment URL
// inside the playlist carries the same signature and expiry. A link someone
// pastes elsewhere is dead by evening, and it cannot be edited into a link
// for a different track.
package sign

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var (
	ErrMissing = errors.New("sign: no signature")
	ErrBad     = errors.New("sign: signature does not match")
	ErrExpired = errors.New("sign: expired")
)

// TTL is six hours: long enough to finish an album without the playlist
// going stale mid-listen, short enough that a pasted link dies the same day.
const TTL = 6 * time.Hour

// Window is the granularity expiries are rounded to.
//
// This is the whole reason ExpiryFor exists, and it is easy to get wrong in a
// way nothing reports. A signature covers the expiry, so if every request
// signs `now + TTL`, every listener gets a different URL for the same
// segment -- and a CDN keyed on the URL caches nothing. The capacity model in
// docs/03-capacity-and-cost.md assumes 80-90% of segment requests never
// reach us; with per-request expiries that number is zero and the first
// anyone hears of it is the bandwidth bill.
const Window = time.Hour

// ExpiryFor returns the expiry to sign with: at least TTL away, rounded up to
// the next Window so that everyone asking within the same hour gets a
// byte-identical URL.
//
// The cost is that a link lives between six and seven hours rather than
// exactly six. That is a price worth paying for a cache that works.
func ExpiryFor(now time.Time) time.Time {
	return now.Add(TTL).Truncate(Window).Add(Window)
}

// Sign returns the query string to append to key's URL.
//
// The expiry is signed together with the key, not beside it. Signing the key
// alone would leave the expiry as a number anyone could edit.
func Sign(secret []byte, key string, expires time.Time) string {
	exp := strconv.FormatInt(expires.Unix(), 10)
	return "exp=" + exp + "&sig=" + mac(secret, key, exp)
}

// Verify checks a request's parameters against the key it claims to be for.
func Verify(secret []byte, key string, q url.Values, now time.Time) error {
	exp, sig := q.Get("exp"), q.Get("sig")
	if exp == "" || sig == "" {
		return ErrMissing
	}

	// Compare before parsing the expiry. An unsigned request must not be able
	// to tell the difference between "expired" and "wrong key" by watching
	// which error comes back faster.
	if !hmac.Equal([]byte(sig), []byte(mac(secret, key, exp))) {
		return ErrBad
	}

	seconds, err := strconv.ParseInt(exp, 10, 64)
	if err != nil {
		// Signed, so it came from us, but unreadable. Treat it as a bad
		// signature rather than trusting it.
		return ErrBad
	}
	if now.After(time.Unix(seconds, 0)) {
		return ErrExpired
	}
	return nil
}

// mac covers the key and the expiry, with a separator that cannot appear in
// either. Without one, ("a/b", "1") and ("a", "/b1") would sign identically.
func mac(secret []byte, key, exp string) string {
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(key))
	h.Write([]byte{0})
	h.Write([]byte(exp))
	return base64.RawURLEncoding.EncodeToString(h.Sum(nil))
}

// Playlist rewrites a stored .m3u8 so every segment it names carries its own
// signature.
//
// The stored file holds bare names (`s0000.ts`). They are relative to the
// playlist, so the rewrite only has to append a query string -- which keeps
// the playlist valid behind any host, CDN included.
func Playlist(secret []byte, body, playlistKey string, expires time.Time) string {
	dir := playlistKey[:strings.LastIndex(playlistKey, "/")+1]
	lines := strings.Split(body, "\n")
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		lines[i] = trimmed + "?" + Sign(secret, dir+trimmed, expires)
	}
	return strings.Join(lines, "\n")
}
