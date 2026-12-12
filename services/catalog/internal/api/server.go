// Package api is catalog-svc's HTTP surface.
//
// Internal only: the BFF is the single public door. Uploads arrive here
// having already been authenticated there, which is why this handler takes
// the uploader's id from a header rather than a token -- it forwards an
// identity, it does not establish one (docs/09-threat-model.md, boundary 3).
package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/storage"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
)

// MaxUpload is the hard cap, enforced while reading rather than after.
// Thirty minutes of lossless stereo is about 300 MB; this leaves room and
// still refuses a disk-filling body.
const MaxUpload = 512 << 20 // 512 MiB

type Server struct {
	store *store.Store
	media storage.Store
	Now   func() time.Time
}

func New(s *store.Store, media storage.Store) *Server {
	return &Server{store: s, media: media, Now: time.Now}
}

func (s *Server) Routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /uploads", s.createUpload)
	mux.HandleFunc("GET /uploads/{id}", s.getUpload)

	// The worker's side. Pull rather than push: catalog does not know where
	// workers are or how many there are, and a worker that is busy simply
	// does not ask. When there is a broker these three go away and the
	// worker's processing stays exactly as it is.
	mux.HandleFunc("POST /internal/work/claim", s.claim)
	mux.HandleFunc("POST /internal/uploads/{id}/published", s.published)
	mux.HandleFunc("POST /internal/uploads/{id}/failed", s.failed)
	return mux
}

type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

func fail(w http.ResponseWriter, status int, code, title string, detail ...string) {
	p := problem{
		Type:   "https://earshot.app/problems/" + strings.ReplaceAll(code, "_", "-"),
		Title:  title,
		Status: status,
		Code:   code,
	}
	if len(detail) > 0 {
		p.Detail = detail[0]
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// createUpload stores the bytes, then records them as work.
//
// That order matters and it is not arbitrary. Storing first can leave an
// object nobody references, which is rubbish a sweep can collect. Recording
// first can leave a row pointing at nothing, which is a worker that fails
// forever on a file that was never there.
func (s *Server) createUpload(w http.ResponseWriter, r *http.Request) {
	uploader := r.Header.Get("X-Earshot-User")
	if _, err := uuid.Parse(uploader); err != nil {
		fail(w, http.StatusUnauthorized, "session_expired", "Who is uploading this?")
		return
	}

	// Asked for now, not guessed later. Deriving a title from a filename
	// gives you tracks called "final_mix_v3 (1)" and no way to tell which
	// were meant.
	title := strings.TrimSpace(r.URL.Query().Get("title"))
	artist := strings.TrimSpace(r.URL.Query().Get("artist"))
	if title == "" || len(title) > 300 || artist == "" || len(artist) > 200 {
		fail(w, http.StatusUnprocessableEntity, "validation_failed",
			"A track needs a title and an artist", "pass ?title=…&artist=…")
		return
	}

	// Cap before reading, not after. A body is only as large as you let it
	// be, and Content-Length is a claim rather than a fact.
	body := http.MaxBytesReader(w, r.Body, MaxUpload)
	defer body.Close()

	uploadID := uuid.NewString()
	key := fmt.Sprintf("uploads/%s/%s/source", uploadID[:2], uploadID)

	if err := s.media.Put(r.Context(), key, "application/octet-stream", body); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			fail(w, http.StatusRequestEntityTooLarge, "validation_failed",
				"That file is too large", fmt.Sprintf("the limit is %d MiB", MaxUpload>>20))
			return
		}
		fail(w, http.StatusInternalServerError, "internal", "Could not store that")
		return
	}

	upload, err := s.store.CreateUpload(r.Context(), uploadID, uploader, key, title, artist)
	if err != nil {
		// The row is what makes the object findable. Without it the bytes
		// are unreachable, so take them back out rather than leave them.
		_ = s.media.Delete(r.Context(), key)
		fail(w, http.StatusInternalServerError, "internal", "Could not record that")
		return
	}

	// 202, not 201: nothing is playable yet. The client polls, or waits for
	// the event when there is one to wait for.
	w.Header().Set("Location", "/uploads/"+upload.ID)
	writeJSON(w, http.StatusAccepted, view(upload))
}

func (s *Server) getUpload(w http.ResponseWriter, r *http.Request) {
	upload, err := s.store.GetUpload(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "not_found", "No such upload")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not read that")
		return
	}
	writeJSON(w, http.StatusOK, view(upload))
}

type claimView struct {
	UploadID    string `json:"uploadId"`
	OriginalKey string `json:"originalKey"`
	Title       string `json:"title"`
	ArtistName  string `json:"artistName"`
}

func (s *Server) claim(w http.ResponseWriter, r *http.Request) {
	upload, err := s.store.Claim(r.Context())
	if errors.Is(err, store.ErrNotFound) {
		// Nothing to do is the normal answer, not an error. A worker polling
		// an empty queue should not be reading error logs about it.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not claim work")
		return
	}
	writeJSON(w, http.StatusOK, claimView{
		UploadID:    upload.ID,
		OriginalKey: upload.OriginalKey,
		Title:       upload.Title,
		ArtistName:  upload.ArtistName,
	})
}

func (s *Server) published(w http.ResponseWriter, r *http.Request) {
	var body store.Published
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "That is not a result")
		return
	}
	if body.DurationMs <= 0 || len(body.Renditions) == 0 {
		fail(w, http.StatusUnprocessableEntity, "validation_failed",
			"A published track needs a duration and at least one rendition")
		return
	}
	// The media is already stored under this id, so a missing or malformed
	// one means the rows would describe a track whose audio is elsewhere.
	if _, err := uuid.Parse(body.TrackID); err != nil {
		fail(w, http.StatusUnprocessableEntity, "validation_failed",
			"A published track needs the id its media is stored under")
		return
	}

	trackID, err := s.store.Publish(r.Context(), r.PathValue("id"), body)
	if errors.Is(err, store.ErrNotFound) {
		// Either it does not exist or it is not being worked on. Publishing
		// twice would make a second track from one set of bytes.
		fail(w, http.StatusConflict, "not_found", "That upload is not in progress")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not publish that")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"trackId": trackID})
}

func (s *Server) failed(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil ||
		strings.TrimSpace(body.Reason) == "" {
		// The column has a check constraint saying the same thing. Refusing
		// here as well means the worker gets a readable answer instead of a
		// constraint violation.
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "A failure needs a reason")
		return
	}
	if err := s.store.MarkFailed(r.Context(), r.PathValue("id"), body.Reason); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			fail(w, http.StatusNotFound, "not_found", "No such upload")
			return
		}
		fail(w, http.StatusInternalServerError, "internal", "Could not record that")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type uploadView struct {
	ID            string  `json:"id"`
	Status        string  `json:"status"`
	FailureReason *string `json:"failureReason,omitempty"`
	TrackID       *string `json:"trackId,omitempty"`
	CreatedAt     string  `json:"createdAt"`
}

// view is deliberately narrower than the row. originalKey is a storage
// location, and a client has no business learning where bytes live.
func view(u store.Upload) uploadView {
	return uploadView{
		ID:            u.ID,
		Status:        string(u.Status),
		FailureReason: u.FailureReason,
		TrackID:       u.TrackID,
		CreatedAt:     u.CreatedAt.UTC().Format(time.RFC3339),
	}
}
