package queue

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/urakovulugbek2006/earshot/pkg/web"
)

// Handler is the queue over HTTP, for the BFF. As in the library, it deals in
// track ids and the BFF adds what they are (ADR-0026).
type Handler struct{ store *Store }

func New(pool *pgxpool.Pool) *Handler { return &Handler{store: NewStore(pool)} }

func (h *Handler) Mount(mux *http.ServeMux) {
	route := func(pattern string, fn func(w http.ResponseWriter, r *http.Request, user string) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			user, ok := web.Caller(r)
			if !ok {
				web.Fail(w, http.StatusUnauthorized, "session_expired", "Whose queue?")
				return
			}
			if v := r.PathValue("item"); v != "" && !web.IsUUID(v) {
				answer(w, ErrNotFound)
				return
			}
			if err := fn(w, r, user); err != nil {
				answer(w, err)
			}
		})
	}
	route("GET /queue", h.get)
	route("PUT /queue", h.replace)
	route("PATCH /queue", h.setMode)
	route("DELETE /queue", h.clear)
	route("POST /queue/items", h.add)
	route("PATCH /queue/items/{item}", h.move)
	route("DELETE /queue/items/{item}", h.remove)
	route("GET /state", h.state)
	route("PUT /state", h.report)
	route("GET /recently-played", h.recent)
}

func answer(w http.ResponseWriter, err error) {
	var bad web.Invalid
	switch {
	case errors.As(err, &bad):
		web.Fail(w, http.StatusUnprocessableEntity, "validation_failed", string(bad))
	case errors.Is(err, ErrFull):
		web.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
			fmt.Sprintf("The queue is full. It holds %d tracks.", MaxItems))
	case errors.Is(err, ErrNotFound):
		web.Fail(w, http.StatusNotFound, "not_found", "That is not in the queue")
	case errors.Is(err, ErrElsewhere):
		web.Fail(w, http.StatusConflict, "playing_elsewhere", "Another device is playing now")
	default:
		web.Fail(w, http.StatusInternalServerError, "internal", "The queue did not answer")
	}
}

type itemJSON struct {
	ID      string `json:"id"`
	SortKey string `json:"sortKey"`
	TrackID string `json:"trackId"`
	AddedBy string `json:"addedBy"`
	AddedAt string `json:"addedAt"`
}

type queueJSON struct {
	ID       string     `json:"id"`
	Shuffled bool       `json:"shuffled"`
	Repeat   string     `json:"repeat"`
	Items    []itemJSON `json:"items"`
}

type stateJSON struct {
	Item       *itemJSON `json:"item"`
	PositionMs int64     `json:"positionMs"`
	IsPlaying  bool      `json:"isPlaying"`
	DeviceID   *string   `json:"deviceId"`
	UpdatedAt  string    `json:"updatedAt"`
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func toItem(i Item) itemJSON {
	return itemJSON{i.ID, i.SortKey, i.TrackID, i.AddedBy, stamp(i.AddedAt)}
}

func toQueue(q Queue) queueJSON {
	out := queueJSON{q.ID, q.Mode.Shuffled, q.Mode.Repeat, make([]itemJSON, len(q.Items))}
	for i, it := range q.Items {
		out.Items[i] = toItem(it)
	}
	return out
}

func toState(s State) stateJSON {
	out := stateJSON{PositionMs: s.PositionMs, IsPlaying: s.Playing, DeviceID: s.DeviceID, UpdatedAt: stamp(s.UpdatedAt)}
	if s.Item != nil {
		item := toItem(*s.Item)
		out.Item = &item
	}
	return out
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request, user string) error {
	q, err := h.store.Get(r.Context(), user)
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusOK, toQueue(q))
	return nil
}

// byArtist is tracks in groups, each group one artist's.
type byArtist [][]string

func (groups byArtist) artists() Artists {
	by := Artists{}
	for _, tracks := range groups {
		for _, track := range tracks {
			by[track] = tracks[0]
		}
	}
	return by
}

func (h *Handler) replace(w http.ResponseWriter, r *http.Request, user string) error {
	var body struct {
		TrackIDs []string `json:"trackIds"`
		First    *int     `json:"first"`
		ByArtist byArtist `json:"byArtist"`
	}
	if err := web.Read(w, r, &body); err != nil {
		return err
	}
	if len(body.TrackIDs) == 0 || len(body.TrackIDs) > MaxItems ||
		slices.ContainsFunc(body.TrackIDs, func(id string) bool { return !web.IsUUID(id) }) {
		return web.Invalid(fmt.Sprintf("A queue is 1 to %d tracks", MaxItems))
	}
	first := -1
	if body.First != nil {
		if first = *body.First; first < 0 || first >= len(body.TrackIDs) {
			return web.Invalid("The first is one of them")
		}
	}
	now, err := h.store.Replace(r.Context(), user, body.TrackIDs, first, body.ByArtist.artists())
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusOK, toQueue(now))
	return nil
}

func (h *Handler) setMode(w http.ResponseWriter, r *http.Request, user string) error {
	var body struct {
		Shuffled *bool    `json:"shuffled"`
		Repeat   *string  `json:"repeat"`
		First    string   `json:"first"`
		ByArtist byArtist `json:"byArtist"`
	}
	if err := web.Read(w, r, &body); err != nil {
		return err
	}
	if body.Shuffled == nil && body.Repeat == nil {
		return web.Invalid("Shuffled, or repeated?")
	}
	if body.Repeat != nil {
		if !slices.Contains([]string{"off", "all", "one"}, *body.Repeat) {
			return web.Invalid("Repeat is off, all or one")
		}
		if err := h.store.SetRepeat(r.Context(), user, *body.Repeat); err != nil {
			return err
		}
	}
	if body.Shuffled != nil {
		if err := h.store.SetShuffled(r.Context(), user, *body.Shuffled, body.First, body.ByArtist.artists()); err != nil {
			return err
		}
	}
	return h.get(w, r, user)
}

func (h *Handler) clear(w http.ResponseWriter, r *http.Request, user string) error {
	return web.Done(w, h.store.Clear(r.Context(), user))
}

func (h *Handler) add(w http.ResponseWriter, r *http.Request, user string) error {
	var body struct {
		TrackID string  `json:"trackId"`
		After   *string `json:"after"`
	}
	if err := web.Read(w, r, &body); err != nil {
		return err
	}
	if !web.IsUUID(body.TrackID) || (body.After != nil && !web.IsUUID(*body.After)) {
		return web.Invalid("Which track, and after which?")
	}
	item, err := h.store.Add(r.Context(), user, body.TrackID, body.After)
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusCreated, toItem(item))
	return nil
}

func (h *Handler) move(w http.ResponseWriter, r *http.Request, user string) error {
	var body struct {
		After  *string `json:"after"`
		Before *string `json:"before"`
	}
	if err := web.Read(w, r, &body); err != nil {
		return err
	}
	if body.After == nil && body.Before == nil {
		return web.Invalid("Between which two?")
	}
	item := r.PathValue("item")
	for _, neighbour := range []*string{body.After, body.Before} {
		if neighbour != nil && (!web.IsUUID(*neighbour) || *neighbour == item) {
			return web.Invalid("A track is moved next to another one")
		}
	}
	moved, err := h.store.Move(r.Context(), user, item, body.After, body.Before)
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusOK, toItem(moved))
	return nil
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request, user string) error {
	return web.Done(w, h.store.Remove(r.Context(), user, r.PathValue("item")))
}

func (h *Handler) state(w http.ResponseWriter, r *http.Request, user string) error {
	s, err := h.store.State(r.Context(), user)
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusOK, toState(s))
	return nil
}

func (h *Handler) report(w http.ResponseWriter, r *http.Request, user string) error {
	var body struct {
		DeviceID   string `json:"deviceId"`
		ItemID     string `json:"itemId"`
		PositionMs int64  `json:"positionMs"`
		Playing    bool   `json:"isPlaying"`
		Finished   bool   `json:"finished"`
		Take       bool   `json:"take"`
	}
	if err := web.Read(w, r, &body); err != nil {
		return err
	}
	const day = 24 * 60 * 60 * 1000 // the column is an integer
	if !web.IsUUID(body.DeviceID) || !web.IsUUID(body.ItemID) || body.PositionMs < 0 || body.PositionMs > day {
		return web.Invalid("Which device, playing what, and where in it?")
	}
	return web.Done(w, h.store.Report(r.Context(), user, Report(body)))
}

func (h *Handler) recent(w http.ResponseWriter, r *http.Request, user string) error {
	limit, err := web.Limit(r)
	if err != nil {
		return err
	}
	ids, err := h.store.Recent(r.Context(), user, limit)
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusOK, map[string]any{"trackIds": ids})
	return nil
}
