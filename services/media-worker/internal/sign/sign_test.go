package sign_test

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/sign"
)

var (
	secret = []byte("a-development-signing-secret-32+-chars")
	other  = []byte("a-completely-different-secret-here----")
	now    = time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	key    = "tracks/7f/7f3a9c1e/128/s0000.ts"
)

func params(t *testing.T, qs string) url.Values {
	t.Helper()
	v, err := url.ParseQuery(qs)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestASignedKeyVerifies(t *testing.T) {
	q := params(t, sign.Sign(secret, key, now.Add(time.Hour)))
	if err := sign.Verify(secret, key, q, now); err != nil {
		t.Fatalf("a freshly signed key did not verify: %v", err)
	}
}

func TestASignatureIsForOneKeyOnly(t *testing.T) {
	// The attack this exists to stop: take a link you were legitimately
	// given and point it at a track you were not.
	q := params(t, sign.Sign(secret, key, now.Add(time.Hour)))
	if err := sign.Verify(secret, "tracks/aa/other/128/s0000.ts", q, now); !errors.Is(err, sign.ErrBad) {
		t.Fatalf("a signature for one key accepted another: %v", err)
	}
}

func TestTheExpiryCannotBeEdited(t *testing.T) {
	// Signing the key alone would leave the expiry as a number in the URL
	// that anyone could raise.
	q := params(t, sign.Sign(secret, key, now.Add(time.Hour)))
	q.Set("exp", "99999999999")
	if err := sign.Verify(secret, key, q, now); !errors.Is(err, sign.ErrBad) {
		t.Fatalf("a rewritten expiry was accepted: %v", err)
	}
}

func TestExpiryIsEnforced(t *testing.T) {
	q := params(t, sign.Sign(secret, key, now.Add(time.Hour)))
	if err := sign.Verify(secret, key, q, now.Add(2*time.Hour)); !errors.Is(err, sign.ErrExpired) {
		t.Fatalf("an expired signature was accepted: %v", err)
	}
	// And the instant itself is still inside: a boundary nobody checks is a
	// boundary that is wrong half the time.
	exact := now.Add(time.Hour)
	if err := sign.Verify(secret, key, params(t, sign.Sign(secret, key, exact)), exact); err != nil {
		t.Errorf("the expiry instant itself was rejected: %v", err)
	}
}

func TestAnotherSecretDoesNotWork(t *testing.T) {
	q := params(t, sign.Sign(other, key, now.Add(time.Hour)))
	if err := sign.Verify(secret, key, q, now); !errors.Is(err, sign.ErrBad) {
		t.Fatalf("a signature from another secret was accepted: %v", err)
	}
}

func TestMissingParametersAreRefused(t *testing.T) {
	for _, qs := range []string{"", "exp=99999999999", "sig=abc", "exp=&sig="} {
		if err := sign.Verify(secret, key, params(t, qs), now); err == nil {
			t.Errorf("%q was accepted", qs)
		}
	}
}

func TestTheSeparatorMatters(t *testing.T) {
	// Without a separator between key and expiry, ("a/b", "1") and
	// ("a", "/b1") would hash identically, and one signature would open two
	// different keys.
	a := sign.Sign(secret, "a/b", time.Unix(1, 0))
	b := sign.Sign(secret, "a", time.Unix(0, 0))
	if strings.Split(a, "sig=")[1] == strings.Split(b, "sig=")[1] {
		t.Fatal("two different (key, expiry) pairs produced one signature")
	}
}

func TestPlaylistSignsEverySegmentAndNothingElse(t *testing.T) {
	const playlistKey = "tracks/7f/7f3a9c1e/128/index.m3u8"
	body := strings.Join([]string{
		"#EXTM3U",
		"#EXT-X-VERSION:3",
		"#EXT-X-TARGETDURATION:4",
		"#EXTINF:4.000000,",
		"s0000.ts",
		"#EXTINF:3.520000,",
		"s0001.ts",
		"#EXT-X-ENDLIST",
		"",
	}, "\n")

	out := sign.Playlist(secret, body, playlistKey, now.Add(sign.TTL))

	// Directives must come through untouched, or no player will read it.
	for _, want := range []string{"#EXTM3U", "#EXT-X-TARGETDURATION:4", "#EXT-X-ENDLIST"} {
		if !strings.Contains(out, want) {
			t.Errorf("the rewrite lost %q", want)
		}
	}
	if strings.Contains(out, "#EXTINF:4.000000,?") {
		t.Error("a signature was appended to a directive")
	}

	// Every segment is signed, and signed for its own key -- not the
	// playlist's, and not each other's.
	for _, seg := range []string{"s0000.ts", "s0001.ts"} {
		line := ""
		for _, l := range strings.Split(out, "\n") {
			if strings.HasPrefix(l, seg+"?") {
				line = l
			}
		}
		if line == "" {
			t.Fatalf("%s came out unsigned:\n%s", seg, out)
		}
		q := params(t, strings.SplitN(line, "?", 2)[1])
		full := "tracks/7f/7f3a9c1e/128/" + seg
		if err := sign.Verify(secret, full, q, now); err != nil {
			t.Errorf("%s does not verify against its own key: %v", seg, err)
		}
	}
}

func TestExpiriesAreSharedWithinAWindow(t *testing.T) {
	// Two listeners, a few minutes apart, must get the same URL for the same
	// segment -- otherwise a CDN keyed on the URL caches nothing and the
	// capacity model's 80-90% offload is zero.
	early := sign.Sign(secret, key, sign.ExpiryFor(now.Add(2*time.Minute)))
	late := sign.Sign(secret, key, sign.ExpiryFor(now.Add(47*time.Minute)))
	if early != late {
		t.Errorf("two requests in one hour produced different URLs:\n  %s\n  %s", early, late)
	}
}

func TestTheWindowStillGivesAtLeastTheFullTtl(t *testing.T) {
	// Rounding must only ever extend the life of a link. Rounding down would
	// mean a link minted at the end of a window dies almost immediately.
	for _, offset := range []time.Duration{0, time.Second, 31 * time.Minute, 59*time.Minute + 59*time.Second} {
		at := now.Add(offset)
		if got := sign.ExpiryFor(at).Sub(at); got < sign.TTL {
			t.Errorf("at +%v the link lives %v, less than the %v promised", offset, got, sign.TTL)
		}
	}
}

func TestTheWindowDoesNotStretchLinksTooFar(t *testing.T) {
	for _, offset := range []time.Duration{0, 17 * time.Minute, 59 * time.Minute} {
		at := now.Add(offset)
		if got := sign.ExpiryFor(at).Sub(at); got > sign.TTL+sign.Window {
			t.Errorf("at +%v the link lives %v, more than TTL plus one window", offset, got)
		}
	}
}
