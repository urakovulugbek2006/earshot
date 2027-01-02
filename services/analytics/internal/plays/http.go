package plays

import (
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"

	"github.com/urakovulugbek2006/earshot/pkg/outbox"
	"github.com/urakovulugbek2006/earshot/pkg/plays"
	"github.com/urakovulugbek2006/earshot/pkg/web"
)

// The longest page of tracks the BFF shows.
const maxTracks = 100

type Handler struct{ store *Store }

func New(store *Store) *Handler { return &Handler{store} }

func (h *Handler) Mount(mux *http.ServeMux) {
	route := func(pattern string, fn func(w http.ResponseWriter, r *http.Request) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			err := fn(w, r)
			var bad web.Invalid
			switch {
			case err == nil:
			case errors.As(err, &bad):
				web.Fail(w, http.StatusUnprocessableEntity, "validation_failed", string(bad))
			default:
				fmt.Fprintln(os.Stderr, "analyticsd:", err)
				web.Fail(w, http.StatusServiceUnavailable, "unavailable", "The plays cannot be reached")
			}
		})
	}
	route("POST /plays", h.add)
	route("GET /plays", h.count)
}

// add takes plays from the services that saw them. Answered only once they are
// kept, because whoever sent them forgets them then.
func (h *Handler) add(w http.ResponseWriter, r *http.Request) error {
	var body struct {
		Plays []plays.Event `json:"plays"`
	}
	if err := web.Read(w, r, &body); err != nil {
		return err
	}
	if len(body.Plays) == 0 || len(body.Plays) > outbox.Batch {
		return web.Invalid(fmt.Sprintf("1 to %d plays at once", outbox.Batch))
	}
	for _, e := range body.Plays {
		if !web.IsUUID(e.ID) || !web.IsUUID(e.UserID) || !web.IsUUID(e.TrackID) ||
			(e.RoomID != "" && !web.IsUUID(e.RoomID)) || e.HeardAt.IsZero() {
			return web.Invalid("Who played what, and when?")
		}
	}
	return web.Done(w, h.store.Add(r.Context(), body.Plays))
}

func (h *Handler) count(w http.ResponseWriter, r *http.Request) error {
	tracks := strings.Split(r.URL.Query().Get("tracks"), ",")
	if len(tracks) > maxTracks {
		return web.Invalid(fmt.Sprintf("At most %d tracks at once", maxTracks))
	}
	for _, id := range tracks {
		if !web.IsUUID(id) {
			return web.Invalid("Which tracks?")
		}
	}
	counts, err := h.store.Count(r.Context(), tracks)
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusOK, map[string]any{"plays": counts})
	return nil
}
