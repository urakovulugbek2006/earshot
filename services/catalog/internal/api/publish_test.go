package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
)

func post(t *testing.T, mux *http.ServeMux, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	var r *http.Request
	if body == "" {
		r = httptest.NewRequest(http.MethodPost, path, nil)
	} else {
		r = httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, r)
	return rec
}

func TestClaimingGivesEachUploadToExactlyOneWorker(t *testing.T) {
	// The reason `for update skip locked` is in the query. Without it two
	// workers either block on each other or -- with a naive select-then-
	// update -- both transcode the same file and both try to publish it.
	mux, _ := newServer(t)
	const uploads = 5
	for i := 0; i < uploads; i++ {
		if code := upload(t, mux, uuid.NewString(), "x").Code; code != http.StatusAccepted {
			t.Fatalf("seeding upload %d: %d", i, code)
		}
	}

	const workers = 8
	var mu sync.Mutex
	seen := map[string]int{}
	empty := 0

	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := post(t, mux, "/internal/work/claim", "")
			mu.Lock()
			defer mu.Unlock()
			switch res.Code {
			case http.StatusNoContent:
				empty++
			case http.StatusOK:
				var got map[string]string
				_ = json.Unmarshal(res.Body.Bytes(), &got)
				seen[got["uploadId"]]++
			default:
				t.Errorf("claim answered %d", res.Code)
			}
		}()
	}
	wg.Wait()

	if len(seen) != uploads {
		t.Errorf("%d distinct uploads claimed, want %d", len(seen), uploads)
	}
	for id, n := range seen {
		if n != 1 {
			t.Errorf("upload %s was claimed %d times", id, n)
		}
	}
	if empty != workers-uploads {
		t.Errorf("%d workers found nothing, want %d", empty, workers-uploads)
	}
}

func TestClaimingMarksTheEventDelivered(t *testing.T) {
	// Until there is a broker, claiming IS the delivery. If the two came
	// apart the outbox would grow forever with events nobody will ever send.
	mux, _ := newServer(t)
	res := upload(t, mux, uuid.NewString(), "x")
	var created map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &created)

	if code := post(t, mux, "/internal/work/claim", "").Code; code != http.StatusOK {
		t.Fatalf("claim: %d", code)
	}
	var unsent int
	if err := pool.QueryRow(context.Background(),
		`select count(*) from catalog.outbox_events
		  where aggregate_id = $1 and published_at is null`, created["id"]).Scan(&unsent); err != nil {
		t.Fatal(err)
	}
	if unsent != 0 {
		t.Errorf("%d events still unsent after the claim", unsent)
	}
}

func TestPublishingBuildsTheWholeTrack(t *testing.T) {
	mux, _ := newServer(t)
	res := upload(t, mux, uuid.NewString(), "x")
	var created map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &created)
	id := created["id"].(string)

	claimed := post(t, mux, "/internal/work/claim", "")
	var work map[string]string
	_ = json.Unmarshal(claimed.Body.Bytes(), &work)
	if work["title"] != "Qurultoy" || work["artistName"] != "Nazira" {
		t.Fatalf("the worker was told %q by %q", work["title"], work["artistName"])
	}

	// The worker already stored the media under this id, so it is the id
	// the row has to take.
	minted := uuid.NewString()
	prefix := "tracks/" + minted[:2] + "/" + minted
	body := fmt.Sprintf(`{"trackId":%q,"durationMs":120021,"renditions":[
	  {"bitrateKbps":64,"segmentSeconds":4,"playlistKey":"%s/64/index.m3u8","durationMs":120021},
	  {"bitrateKbps":128,"segmentSeconds":4,"playlistKey":"%s/128/index.m3u8","durationMs":120021},
	  {"bitrateKbps":256,"segmentSeconds":4,"playlistKey":"%s/256/index.m3u8","durationMs":120021}]}`,
		minted, prefix, prefix, prefix)
	done := post(t, mux, "/internal/uploads/"+id+"/published", body)
	if done.Code != http.StatusOK {
		t.Fatalf("publish: %d %s", done.Code, done.Body)
	}
	var out map[string]string
	_ = json.Unmarshal(done.Body.Bytes(), &out)
	trackID := out["trackId"]
	if trackID != minted {
		t.Fatalf("published as %s, but the media is stored under %s", trackID, minted)
	}

	ctx := context.Background()
	var title, artist, kind string
	var durationMs int64
	var published bool
	if err := pool.QueryRow(ctx,
		`select t.title, ar.name, al.kind, t.duration_ms, t.published_at is not null
		   from catalog.tracks t
		   join catalog.albums al on al.id = t.album_id
		   join catalog.track_artists ta on ta.track_id = t.id and ta.role = 'primary'
		   join catalog.artists ar on ar.id = ta.artist_id
		  where t.id = $1`, trackID).Scan(&title, &artist, &kind, &durationMs, &published); err != nil {
		t.Fatalf("the track was not fully built: %v", err)
	}
	if title != "Qurultoy" || artist != "Nazira" || kind != "single" || durationMs != 120021 || !published {
		t.Errorf("track = %q by %q, %s, %dms, published %v", title, artist, kind, durationMs, published)
	}

	var renditions int
	_ = pool.QueryRow(ctx, `select count(*) from catalog.renditions where track_id = $1`, trackID).Scan(&renditions)
	if renditions != 3 {
		t.Errorf("%d renditions, want 3", renditions)
	}

	// And the upload now points at what it became.
	u, err := store.New(pool).GetUpload(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if u.Status != store.StatusPublished || u.TrackID == nil || *u.TrackID != trackID {
		t.Errorf("upload is %s pointing at %v", u.Status, u.TrackID)
	}
}

func TestAnUploadCannotBePublishedTwice(t *testing.T) {
	// Two tracks from one set of bytes is the failure this prevents, and it
	// is exactly what a retried report would cause.
	mux, _ := newServer(t)
	res := upload(t, mux, uuid.NewString(), "x")
	var created map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &created)
	id := created["id"].(string)
	post(t, mux, "/internal/work/claim", "")

	body := fmt.Sprintf(`{"trackId":%q,"durationMs":1000,"renditions":[{"bitrateKbps":128,"segmentSeconds":4,"playlistKey":"k","durationMs":1000}]}`, uuid.NewString())
	if code := post(t, mux, "/internal/uploads/"+id+"/published", body).Code; code != http.StatusOK {
		t.Fatalf("first publish: %d", code)
	}
	if code := post(t, mux, "/internal/uploads/"+id+"/published", body).Code; code != http.StatusConflict {
		t.Errorf("second publish got %d, want 409", code)
	}

	var tracks int
	_ = pool.QueryRow(context.Background(), `select count(*) from catalog.tracks`).Scan(&tracks)
	if tracks != 1 {
		t.Errorf("%d tracks from one upload", tracks)
	}
}

// Without the id the worker used, the rows would describe a track whose
// audio sits under a different prefix -- playable nowhere.
func TestPublishingWithoutTheStoredIDIsRejected(t *testing.T) {
	mux, _ := newServer(t)
	res := upload(t, mux, uuid.NewString(), "x")
	var created map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &created)
	id := created["id"].(string)
	post(t, mux, "/internal/work/claim", "")

	rendition := `"renditions":[{"bitrateKbps":128,"segmentSeconds":4,"playlistKey":"k","durationMs":1000}]`
	for _, body := range []string{
		`{"durationMs":1000,` + rendition + `}`,
		`{"trackId":"","durationMs":1000,` + rendition + `}`,
		`{"trackId":"not-a-uuid","durationMs":1000,` + rendition + `}`,
	} {
		if code := post(t, mux, "/internal/uploads/"+id+"/published", body).Code; code != http.StatusUnprocessableEntity {
			t.Errorf("%s got %d, want 422", body, code)
		}
	}
}

func TestAFailureNeedsAReasonAtTheEndpointToo(t *testing.T) {
	mux, _ := newServer(t)
	res := upload(t, mux, uuid.NewString(), "x")
	var created map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &created)
	id := created["id"].(string)

	if code := post(t, mux, "/internal/uploads/"+id+"/failed", `{"reason":""}`).Code; code != http.StatusUnprocessableEntity {
		t.Errorf("an empty reason got %d, want 422", code)
	}
	if code := post(t, mux, "/internal/uploads/"+id+"/failed", `{"reason":"no audio in that file"}`).Code; code != http.StatusNoContent {
		t.Errorf("a real reason got %d, want 204", code)
	}
	u, _ := store.New(pool).GetUpload(context.Background(), id)
	if u.Status != store.StatusFailed || u.FailureReason == nil {
		t.Errorf("upload is %s, reason %v", u.Status, u.FailureReason)
	}
}
