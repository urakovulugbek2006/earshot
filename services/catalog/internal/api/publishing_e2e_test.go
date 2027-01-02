package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/google/uuid"

	catalogstore "github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
	"github.com/urakovulugbek2006/earshot/services/media-worker/consume"
)

// The whole publishing path, with nothing stubbed: a real file, real ffmpeg,
// a real catalog over HTTP and a real database.
//
// Each half is already tested on its own. This is the only test that can say
// they fit together -- which is the thing that actually breaks.
func TestAnUploadBecomesAPlayableTrack(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	ctx := context.Background()

	// The worker speaks HTTP, so the handler needs a real socket rather
	// than httptest.NewRecorder.
	mux, store := newServer(t)
	catalog := httptest.NewServer(mux)
	defer catalog.Close()

	// 1. Somebody uploads a real file.
	source := tone(t, 9)
	body, err := os.Open(source)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()

	req, _ := http.NewRequest(http.MethodPost,
		catalog.URL+"/uploads?licence=CC-BY-4.0&title=Qurultoy&artist=Nazira", body)
	req.Header.Set("X-Earshot-User", uuid.NewString())
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusAccepted {
		t.Fatalf("upload: %d", res.StatusCode)
	}
	var created struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(res.Body).Decode(&created)

	// 2. The worker takes it and does one piece of work.
	w := consume.New(catalog.URL, store)
	w.Log = func(string, ...any) {}

	claimed, ok, err := claimOne(t, catalog.URL)
	if err != nil || !ok {
		t.Fatalf("claim: %v (found work: %v)", err, ok)
	}
	if claimed.UploadID != created.ID {
		t.Fatalf("claimed %s, uploaded %s", claimed.UploadID, created.ID)
	}
	if err := w.Do(ctx, claimed); err != nil {
		t.Fatalf("the worker could not finish: %v", err)
	}

	// 3. The catalogue now holds a playable track.
	var trackID, title, artist string
	var durationMs int64
	if err := pool.QueryRow(ctx,
		`select t.id, t.title, ar.name, t.duration_ms
		   from catalog.tracks t
		   join catalog.track_artists ta on ta.track_id = t.id and ta.role = 'primary'
		   join catalog.artists ar on ar.id = ta.artist_id
		  where t.published_at is not null`).Scan(&trackID, &title, &artist, &durationMs); err != nil {
		t.Fatalf("no published track: %v", err)
	}
	if title != "Qurultoy" || artist != "Nazira" {
		t.Errorf("track is %q by %q", title, artist)
	}
	if durationMs < 8500 || durationMs > 9500 {
		t.Errorf("duration %dms, want about 9000", durationMs)
	}

	// 4. And every rendition it claims is actually in storage. A row saying
	//    a playlist exists is worth nothing if the playlist does not.
	rows, err := pool.Query(ctx,
		`select bitrate_kbps, segment_seconds, playlist_key
		   from catalog.renditions where track_id = $1 order by bitrate_kbps`, trackID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()

	var bitrates []int
	for rows.Next() {
		var kbps, seconds int
		var key string
		if err := rows.Scan(&kbps, &seconds, &key); err != nil {
			t.Fatal(err)
		}
		bitrates = append(bitrates, kbps)
		if seconds != 4 {
			t.Errorf("%dk: segments are %ds, want 4 (ADR-0016)", kbps, seconds)
		}
		if !strings.Contains(key, trackID) {
			t.Errorf("%dk: the playlist key %s does not name its track", kbps, key)
		}
		present, err := store.Exists(ctx, key)
		if err != nil || !present {
			t.Errorf("%dk: the row names %s but nothing is stored there", kbps, key)
		}
	}
	if len(bitrates) != 3 {
		t.Fatalf("renditions = %v, want three", bitrates)
	}

	// 5. The upload says what it became, and the outbox has the news.
	u, err := catalogstore.New(pool).GetUpload(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if u.Status != catalogstore.StatusPublished || u.TrackID == nil || *u.TrackID != trackID {
		t.Errorf("upload is %s pointing at %v, want published pointing at %s", u.Status, u.TrackID, trackID)
	}
	var announced int
	_ = pool.QueryRow(ctx,
		`select count(*) from catalog.outbox_events
		  where event_type = 'TrackPublished' and aggregate_id = $1`, trackID).Scan(&announced)
	if announced != 1 {
		t.Errorf("%d TrackPublished events, want 1", announced)
	}
}

func claimOne(t *testing.T, catalogURL string) (consume.Work, bool, error) {
	t.Helper()
	res, err := http.Post(catalogURL+"/internal/work/claim", "", nil)
	if err != nil {
		return consume.Work{}, false, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNoContent {
		return consume.Work{}, false, nil
	}
	var work consume.Work
	err = json.NewDecoder(res.Body).Decode(&work)
	return work, true, err
}

func tone(t *testing.T, secs int) string {
	t.Helper()
	path := t.TempDir() + "/source.wav"
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi",
		"-i", "aevalsrc=0.2*sin(2*PI*440*t):d=9:s=48000:c=stereo",
		"-c:a", "pcm_s16le", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("could not make a test file: %v: %s", err, out)
	}
	return path
}
