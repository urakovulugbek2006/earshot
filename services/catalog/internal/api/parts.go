package api

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
)

// PartSize is what a connection that breaks can cost: on a megabit, 42 seconds
// of sending. It is also the least that S3 takes as a part of anything but the
// end, so that a bucket can have the same parts.
const PartSize = 5 << 20

// Unwanted is how long an unfinished upload is kept with nothing coming. Long
// enough for somebody to come back to it after a weekend.
const Unwanted = 7 * 24 * time.Hour

// addPart takes one part of a file. Any of them, in any order, and again: a
// sender who was cut off before the answer cannot know that it arrived.
func (s *Server) addPart(w http.ResponseWriter, r *http.Request) {
	user, ok := who(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if isBadUUID(id) {
		noSuchUpload(w, store.ErrNotFound)
		return
	}
	upload, err := s.store.Unfinished(r.Context(), id, user.String())
	if err != nil {
		noSuchUpload(w, err)
		return
	}
	number, err := strconv.Atoi(r.PathValue("number"))
	if err != nil || number < 1 || number > upload.Sending.Parts() {
		fail(w, http.StatusNotFound, "not_found", "No such part",
			fmt.Sprintf("there are %d", upload.Sending.Parts()))
		return
	}
	want := upload.Sending.Length(number)
	wrong := func() {
		fail(w, http.StatusUnprocessableEntity, "validation_failed",
			"That is not the size of that part", fmt.Sprintf("it has %d bytes", want))
	}
	if r.ContentLength >= 0 && r.ContentLength != want {
		wrong()
		return
	}

	// One more than it should have is enough to see that it has too many.
	sum, count := sha256.New(), new(counter)
	body := io.TeeReader(io.LimitReader(r.Body, want+1), io.MultiWriter(sum, count))
	key := fmt.Sprintf("uploads/%s/%s/%05d-%s", id[:2], id, number, uuid.NewString()[:8])
	err = s.media.Put(r.Context(), key, "application/octet-stream", body)
	answerable(w)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not store that")
		return
	}
	if int64(*count) != want {
		s.forget(r.Context(), key)
		wrong()
		return
	}
	upload, replaced, err := s.store.AddPart(r.Context(), id, user.String(), number, key, sum.Sum(nil))
	if err != nil {
		s.forget(r.Context(), key)
		noSuchUpload(w, err)
		return
	}
	if replaced != "" {
		s.forget(r.Context(), replaced)
	}
	writeJSON(w, http.StatusOK, view(upload))
}

type counter int64

func (c *counter) Write(p []byte) (int, error) {
	*c += counter(len(p))
	return len(p), nil
}

func (s *Server) discardUpload(w http.ResponseWriter, r *http.Request) {
	user, ok := who(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if isBadUUID(id) {
		noSuchUpload(w, store.ErrNotFound)
		return
	}
	keys, err := s.store.Discard(r.Context(), id, user.String())
	if err != nil {
		noSuchUpload(w, err)
		return
	}
	s.forget(r.Context(), keys...)
	w.WriteHeader(http.StatusNoContent)
}

// Sweep discards what was begun and left, until the context ends.
func (s *Server) Sweep(ctx context.Context, every time.Duration, log func(error)) {
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if err := s.SweepOnce(ctx); err != nil && ctx.Err() == nil {
			log(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

// SweepOnce is one round of it. Two pods can be at it at once: whoever is second
// finds the upload gone.
func (s *Server) SweepOnce(ctx context.Context) error {
	ids, users, err := s.store.Forgotten(ctx, Unwanted)
	if err != nil {
		return err
	}
	for i, id := range ids {
		keys, err := s.store.Discard(ctx, id, users[i])
		if errors.Is(err, store.ErrNotFound) || errors.Is(err, store.ErrSent) {
			continue
		}
		if err != nil {
			return err
		}
		s.forget(ctx, keys...)
	}
	return nil
}

// forget deletes what no row names any more. Also when whoever asked has hung
// up, and without a word if it fails: what is left is only rubbish.
func (s *Server) forget(ctx context.Context, keys ...string) {
	for _, key := range keys {
		_ = s.media.Delete(context.WithoutCancel(ctx), key)
	}
}

func noSuchUpload(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		fail(w, http.StatusNotFound, "not_found", "No such upload")
	case errors.Is(err, store.ErrSent):
		fail(w, http.StatusConflict, "already_sent", "All of that file is here already")
	default:
		fail(w, http.StatusInternalServerError, "internal", "Could not do that")
	}
}

// beginning reads how big a file is going to be. Without a size the file itself
// is in the request.
func beginning(w http.ResponseWriter, r *http.Request) (size int64, inParts, ok bool) {
	said := strings.TrimSpace(r.URL.Query().Get("size"))
	if said == "" {
		return 0, false, true
	}
	size, err := strconv.ParseInt(said, 10, 64)
	if err != nil || size < 1 {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "That is not the size of a file")
		return 0, true, false
	}
	if size > MaxUpload {
		tooLarge(w)
		return 0, true, false
	}
	return size, true, true
}
