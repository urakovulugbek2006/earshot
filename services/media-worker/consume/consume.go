// Package consume is the worker's loop: ask catalog for work, do it, report.
//
// Pull rather than push. Catalog does not know where workers are or how many
// there are, and a worker that is busy simply does not ask -- which is
// back-pressure for free, where pushing would need a queue depth nobody
// watches.
//
// When there is a broker (ADR-0007) the claim call goes away and a consumer
// takes its place. Everything below `process` stays exactly as it is, which
// is why the transport lives at the edge of this package.
package consume

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"github.com/urakovulugbek2006/earshot/pkg/storage"
	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/transcode"
)

type Work struct {
	UploadID string `json:"uploadId"`
	// Where the file is, in as many pieces as it was sent in.
	OriginalKeys []string `json:"originalKeys"`
	Title        string   `json:"title"`
	ArtistName   string   `json:"artistName"`
}

type rendition struct {
	BitrateKbps    int    `json:"bitrateKbps"`
	SegmentSeconds int    `json:"segmentSeconds"`
	PlaylistKey    string `json:"playlistKey"`
	DurationMs     int64  `json:"durationMs"`
}

type Worker struct {
	CatalogURL string
	Store      storage.Store
	HTTP       *http.Client
	Idle       time.Duration
	Log        func(string, ...any)
}

func New(catalogURL string, store storage.Store) *Worker {
	return &Worker{
		CatalogURL: catalogURL,
		Store:      store,
		HTTP:       &http.Client{Timeout: 30 * time.Second},
		Idle:       2 * time.Second,
		Log:        func(f string, a ...any) { fmt.Printf(f+"\n", a...) },
	}
}

// Run works until the context is cancelled.
func (w *Worker) Run(ctx context.Context) error {
	for {
		if ctx.Err() != nil {
			return ctx.Err()
		}

		work, ok, err := w.claim(ctx)
		if err != nil {
			// Catalog being down is not this worker's problem to solve, and
			// a tight retry loop would make it worse.
			w.Log("claim failed: %v", err)
			if !sleep(ctx, w.Idle) {
				return ctx.Err()
			}
			continue
		}
		if !ok {
			if !sleep(ctx, w.Idle) {
				return ctx.Err()
			}
			continue
		}

		w.Log("claimed %s (%s by %s)", work.UploadID, work.Title, work.ArtistName)
		if err := w.Do(ctx, work); err != nil {
			w.Log("upload %s failed: %v", work.UploadID, err)
		}
	}
}

// Longest is how long one file may take. ffmpeg on a hostile one can run for
// ever, and catalog hands a file to somebody else after fifteen minutes.
const Longest = 10 * time.Minute

// Do processes one piece of work and reports the outcome either way.
//
// Exported so a test can run exactly one, with no loop and no clock.
func (w *Worker) Do(ctx context.Context, work Work) error {
	bounded, cancel := context.WithTimeout(ctx, Longest)
	defer cancel()
	trackID, err := w.process(bounded, work)
	if err != nil {
		// Say so, rather than leaving the upload in `transcoding` forever.
		// An upload that never finishes and never fails is the worst
		// outcome available: nothing is wrong, and nothing happens.
		//
		// The reason is for whoever sent the file. What went wrong here is in
		// this worker's log, and no business of theirs.
		reason := "Something went wrong while it was being processed. Send it again, or send another file."
		var refused transcode.Refused
		if errors.As(err, &refused) {
			reason = refused.Error()
		}
		if reportErr := w.report(ctx, "failed", work.UploadID,
			map[string]string{"reason": reason}); reportErr != nil {
			return fmt.Errorf("%w (reporting it also failed: %v)", err, reportErr)
		}
		return err
	}
	w.Log("published %s as track %s", work.UploadID, trackID)
	return nil
}

func (w *Worker) process(ctx context.Context, work Work) (string, error) {
	// ffmpeg reads files, not readers, so the source comes down to disk
	// first. It goes away whatever happens next.
	local, cleanup, err := w.fetch(ctx, work.OriginalKeys)
	if err != nil {
		return "", fmt.Errorf("fetching the upload: %w", err)
	}
	defer cleanup()

	// The id is minted here because the storage layout needs it before any
	// row exists. The alternative -- publish first, then transcode -- would
	// leave a playable-looking track with no audio under it if ffmpeg
	// failed. Media under a key nobody recorded is only rubbish.
	trackID := newID()

	renditions, err := transcode.Run(ctx, local, trackID, w.Store)
	if err != nil {
		return "", err
	}

	out := make([]rendition, 0, len(renditions))
	for _, r := range renditions {
		out = append(out, rendition{
			BitrateKbps:    r.BitrateKbps,
			SegmentSeconds: r.SegmentSeconds,
			PlaylistKey:    r.PlaylistKey,
			DurationMs:     r.DurationMs,
		})
	}

	var answer struct {
		TrackID string `json:"trackId"`
	}
	if err := w.reportInto(ctx, "published", work.UploadID, map[string]any{
		"trackId":    trackID,
		"durationMs": renditions[0].DurationMs,
		"renditions": out,
	}, &answer); err != nil {
		return "", fmt.Errorf("publishing: %w", err)
	}
	// The catalogue echoes the id back. If it ever differs, the rows and the
	// media have parted ways and saying so loudly beats carrying on.
	if answer.TrackID != trackID {
		return "", fmt.Errorf("stored media as %s but the catalogue published %s", trackID, answer.TrackID)
	}
	return trackID, nil
}

func (w *Worker) fetch(ctx context.Context, keys []string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "earshot-source-*")
	if err != nil {
		return "", nil, err
	}
	cleanup := func() { _ = os.RemoveAll(dir) }

	path := filepath.Join(dir, "source")
	f, err := os.Create(path)
	if err != nil {
		cleanup()
		return "", nil, err
	}
	for _, key := range keys {
		if err := w.append(ctx, f, key); err != nil {
			_ = f.Close()
			cleanup()
			return "", nil, err
		}
	}
	if err := f.Close(); err != nil {
		cleanup()
		return "", nil, err
	}
	return path, cleanup, nil
}

func (w *Worker) append(ctx context.Context, to io.Writer, key string) error {
	rc, err := w.Store.Get(ctx, key)
	if err != nil {
		return err
	}
	defer rc.Close()
	_, err = io.Copy(to, rc)
	return err
}

func (w *Worker) claim(ctx context.Context) (Work, bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, w.CatalogURL+"/internal/work/claim", nil)
	if err != nil {
		return Work{}, false, err
	}
	res, err := w.HTTP.Do(req)
	if err != nil {
		return Work{}, false, err
	}
	defer res.Body.Close()

	switch res.StatusCode {
	case http.StatusNoContent:
		// Nothing to do is the normal answer, not an error.
		return Work{}, false, nil
	case http.StatusOK:
		var work Work
		if err := json.NewDecoder(res.Body).Decode(&work); err != nil {
			return Work{}, false, err
		}
		return work, true, nil
	default:
		return Work{}, false, fmt.Errorf("catalog answered %d", res.StatusCode)
	}
}

func (w *Worker) report(ctx context.Context, kind, uploadID string, body any) error {
	return w.reportInto(ctx, kind, uploadID, body, nil)
}

func (w *Worker) reportInto(ctx context.Context, kind, uploadID string, body, into any) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	url := fmt.Sprintf("%s/internal/uploads/%s/%s", w.CatalogURL, uploadID, kind)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	res, err := w.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode >= 300 {
		detail, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		// The one answer that is the uploader's to put right and not ours.
		var problem struct{ Code, Title string }
		if json.Unmarshal(detail, &problem) == nil && problem.Code == "position_taken" {
			return transcode.Refused(problem.Title)
		}
		return fmt.Errorf("catalog answered %d: %s", res.StatusCode, bytes.TrimSpace(detail))
	}
	if into != nil {
		return json.NewDecoder(res.Body).Decode(into)
	}
	return nil
}

// newID is a uuid v4 without a dependency: this package needs one value and
// the worker has no other reason to pull a library in.
func newID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // crypto/rand failing means the machine is not usable
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	h := hex.EncodeToString(b[:])
	return h[0:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}
