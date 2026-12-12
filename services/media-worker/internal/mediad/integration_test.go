package mediad_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/mediad"
	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/sign"
	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/storage"
	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/transcode"
)

// A real file, transcoded, served, and fetched the way a player fetches it.
//
// The unit tests above use a hand-written manifest, which is fine for the
// rewriting rules and useless for the question that matters: does what the
// worker produced actually come back when something asks for it?
func TestATranscodedTrackIsFetchableEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}

	src := toneFile(t, 9)
	store, err := storage.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const trackID = "7f3a9c1e-5b7d-4e8a-9c21-7d4e5f6a8b90"

	renditions, err := transcode.Run(context.Background(), src, trackID, store)
	if err != nil {
		t.Fatalf("transcode: %v", err)
	}

	srv := httptest.NewServer(mediad.New(store, secret))
	defer srv.Close()

	key := renditions[1].PlaylistKey // 128k
	link := srv.URL + mediad.Prefix + key + "?" + sign.Sign(secret, key, sign.ExpiryFor(time.Now()))

	res, err := http.Get(link)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		t.Fatalf("playlist: %d", res.StatusCode)
	}
	body := make([]byte, 64*1024)
	n, _ := res.Body.Read(body)
	manifest := string(body[:n])

	// Every segment the manifest names must come back. A playlist pointing
	// at something unfetchable plays for four seconds and stops, with
	// nothing in any log.
	dir := srv.URL + mediad.Prefix + key[:strings.LastIndex(key, "/")+1]
	segments := 0
	for _, line := range strings.Split(manifest, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		segments++
		got, err := http.Get(dir + line)
		if err != nil {
			t.Fatal(err)
		}
		got.Body.Close()
		if got.StatusCode != http.StatusOK {
			t.Errorf("%s came back %d", strings.SplitN(line, "?", 2)[0], got.StatusCode)
		}
	}
	if segments != 3 {
		t.Errorf("manifest named %d segments, want 3 for 9s at 4s", segments)
	}

	// And the same segment without its signature must not.
	bare := strings.SplitN(manifest[strings.Index(manifest, "s0000.ts"):], "\n", 2)[0]
	unsigned, err := http.Get(dir + strings.SplitN(bare, "?", 2)[0])
	if err != nil {
		t.Fatal(err)
	}
	unsigned.Body.Close()
	if unsigned.StatusCode != http.StatusForbidden {
		t.Errorf("an unsigned segment came back %d, want 403", unsigned.StatusCode)
	}
}

func toneFile(t *testing.T, secs int) string {
	t.Helper()
	path := t.TempDir() + "/source.wav"
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi",
		"-i", "aevalsrc=0.2*sin(2*PI*440*t):d="+strconv.Itoa(secs)+":s=48000:c=stereo",
		"-c:a", "pcm_s16le", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("could not make a test file: %v: %s", err, out)
	}
	return path
}
