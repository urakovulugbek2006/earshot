package transcode_test

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/urakovulugbek2006/earshot/pkg/storage"
	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/transcode"
)

// Real ffmpeg, real files, real HLS. A mocked ffmpeg would prove that we can
// build a command line, which is not the part that goes wrong.
func TestMain(m *testing.M) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		println("ffmpeg is not installed; these tests need it")
		os.Exit(1)
	}
	os.Exit(m.Run())
}

// tone writes a wav of the given length. ffmpeg's evaluator has no '<', which
// is why the click uses lt().
func tone(t *testing.T, secs float64) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "source.wav")
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi",
		"-i", "aevalsrc=0.2*sin(2*PI*440*t):d="+seconds(secs)+":s=48000:c=stereo",
		"-c:a", "pcm_s16le", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("could not make a test file: %v: %s", err, out)
	}
	return path
}

func seconds(f float64) string {
	return strconv.FormatFloat(f, 'f', -1, 64)
}

func TestProbeAcceptsAudio(t *testing.T) {
	info, err := transcode.Probe(context.Background(), tone(t, 5))
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if info.Channels != 2 {
		t.Errorf("channels = %d, want 2", info.Channels)
	}
	if info.SampleRate != 48000 {
		t.Errorf("sample rate = %d, want 48000", info.SampleRate)
	}
	if d := info.Duration; d < 4900*time.Millisecond || d > 5100*time.Millisecond {
		t.Errorf("duration = %v, want about 5s", d)
	}
}

func TestProbeRefusesWhatIsNotAudio(t *testing.T) {
	// The upload path's first line of defence. A file that is not audio must
	// be rejected before anything expensive happens to it.
	path := filepath.Join(t.TempDir(), "notes.txt")
	if err := os.WriteFile(path, []byte("this is not a song"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := transcode.Probe(context.Background(), path); err == nil {
		t.Fatal("a text file was accepted as audio")
	}
}

func TestEverythingThatCanBeUploadedCanBeRead(t *testing.T) {
	// What is let in is a list of ffmpeg's names, and a wrong one on it refuses
	// every file of its kind.
	wav := tone(t, 2)
	for ext, codec := range map[string]string{"mp3": "libmp3lame", "flac": "flac", "m4a": "aac", "wav": "pcm_s16le"} {
		file := filepath.Join(t.TempDir(), "song."+ext)
		if out, err := exec.Command("ffmpeg", "-v", "error", "-i", wav, "-c:a", codec, file).CombinedOutput(); err != nil {
			t.Fatalf("making an %s: %v: %s", ext, err, out)
		}
		if _, err := transcode.Probe(context.Background(), file); err != nil {
			t.Errorf("an %s was refused: %v", ext, err)
		}
	}
}

func TestNothingElseIsOpened(t *testing.T) {
	// Good audio, every one of them, and what is refused is the format. ffmpeg
	// has three hundred, some of which are lists of other files to open.
	wav := tone(t, 2)
	for ext, codec := range map[string]string{"ogg": "flac", "ts": "aac", "aiff": "pcm_s16be"} {
		file := filepath.Join(t.TempDir(), "song."+ext)
		if out, err := exec.Command("ffmpeg", "-v", "error", "-i", wav, "-c:a", codec, file).CombinedOutput(); err != nil {
			t.Fatalf("making an %s: %v: %s", ext, err, out)
		}
		if info, err := transcode.Probe(context.Background(), file); err == nil {
			t.Errorf("an %s was let in: %+v", ext, info)
		}
	}
}

func TestWhatIsSaidAboutARefusedFileIsForItsUploader(t *testing.T) {
	file := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(file, []byte("just some words"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := transcode.Probe(context.Background(), file)
	var refused transcode.Refused
	if !errors.As(err, &refused) {
		t.Errorf("a file that is not audio was not said to be the trouble: %v", err)
	}

	// And a worker that is being stopped has not found anything out about it.
	// Stopped at different moments, since ffprobe may be anywhere by then.
	good := tone(t, 2)
	for ms := range 12 {
		stopped, cancel := context.WithTimeout(context.Background(), time.Duration(ms)*time.Millisecond)
		if _, err := transcode.Probe(stopped, good); errors.As(err, &refused) {
			t.Errorf("a good file was refused because the worker was stopping: %v", err)
		}
		cancel()
	}
}

func TestProbeRefusesSomethingTooShort(t *testing.T) {
	if _, err := transcode.Probe(context.Background(), tone(t, 0.3)); err == nil {
		t.Fatal("a third of a second was accepted")
	}
}

func TestRunProducesTheWholeLadder(t *testing.T) {
	store, err := storage.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const trackID = "7f3a9c1e-5b7d-4e8a-9c21-7d4e5f6a8b90"

	// 10 seconds at 4-second segments: three segments, the last one short.
	rs, err := transcode.Run(context.Background(), tone(t, 10), trackID, store)
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if len(rs) != 3 {
		t.Fatalf("got %d renditions, want 3", len(rs))
	}

	for i, want := range []int{64, 128, 256} {
		r := rs[i]
		if r.BitrateKbps != want {
			t.Errorf("rendition %d is %dk, want %dk", i, r.BitrateKbps, want)
		}
		if r.SegmentSeconds != 4 {
			t.Errorf("%dk: segments are %ds, want 4 (ADR-0016)", want, r.SegmentSeconds)
		}
		if r.SegmentCount != 3 {
			t.Errorf("%dk: %d segments, want 3 for 10s at 4s", want, r.SegmentCount)
		}
		if r.DurationMs < 9500 || r.DurationMs > 10500 {
			t.Errorf("%dk: duration %dms, want about 10000", want, r.DurationMs)
		}

		// The playlist must be where the rendition says it is, or nothing can
		// play it.
		ok, err := store.Exists(context.Background(), r.PlaylistKey)
		if err != nil || !ok {
			t.Fatalf("%dk: no playlist at %s (err %v)", want, r.PlaylistKey, err)
		}
	}

	// Higher bitrate, more bytes. This is the cheapest possible check that
	// the -b:a flag did anything at all: without it ffmpeg would emit three
	// identical ladders and every assertion above would still pass.
	if !(rs[0].Bytes < rs[1].Bytes && rs[1].Bytes < rs[2].Bytes) {
		t.Errorf("bytes do not grow with bitrate: %d, %d, %d",
			rs[0].Bytes, rs[1].Bytes, rs[2].Bytes)
	}
}

func TestPlaylistIsPlayableHls(t *testing.T) {
	store, err := storage.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rs, err := transcode.Run(context.Background(), tone(t, 9), "abc123", store)
	if err != nil {
		t.Fatal(err)
	}

	rc, err := store.Get(context.Background(), rs[1].PlaylistKey)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	body, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	text := string(body)

	for _, want := range []string{"#EXTM3U", "#EXT-X-PLAYLIST-TYPE:VOD", "#EXT-X-ENDLIST", "s0000.ts"} {
		if !strings.Contains(text, want) {
			t.Errorf("playlist has no %q:\n%s", want, text)
		}
	}
	// Every segment the playlist names must actually be stored. A playlist
	// pointing at a segment that was never uploaded plays for four seconds
	// and then stops, with nothing in any log.
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key := strings.TrimSuffix(rs[1].PlaylistKey, "index.m3u8") + line
		ok, err := store.Exists(context.Background(), key)
		if err != nil || !ok {
			t.Errorf("the playlist names %s but it is not stored", key)
		}
	}
}
