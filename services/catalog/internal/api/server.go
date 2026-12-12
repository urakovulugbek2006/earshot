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

	upload, err := s.store.CreateUpload(r.Context(), uploadID, uploader, key)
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
