package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/urakovulugbek2006/earshot/pkg/meili"
	"github.com/urakovulugbek2006/earshot/services/social/internal/web"
)

// Handler is the library over HTTP, for the BFF. It deals in track ids and
// never in tracks: what a track is called is catalog-svc's to say, and the
// BFF puts the two together.
type Handler struct {
	store *Store
	// Search is nil without a search engine, and then searching says so.
	Search *meili.Client
}

func New(pool *pgxpool.Pool) *Handler { return &Handler{store: NewStore(pool)} }

func (h *Handler) Mount(mux *http.ServeMux) {
	route := func(pattern string, fn func(w http.ResponseWriter, r *http.Request, user string) error) {
		mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
			user, ok := web.Caller(r)
			if !ok {
				web.Fail(w, http.StatusUnauthorized, "session_expired", "Whose library?")
				return
			}
			// Every id in every path here is a uuid, and one that is not names
			// nothing.
			for _, name := range []string{"id", "item", "track"} {
				if v := r.PathValue(name); v != "" && !isUUID(v) {
					web.Fail(w, http.StatusNotFound, "not_found", "No such thing")
					return
				}
			}
			if err := fn(w, r, user); err != nil {
				answer(w, err)
			}
		})
	}
	route("GET /playlists", h.mine)
	route("POST /playlists", h.create)
	route("GET /playlists/search", h.search)
	route("GET /playlists/{id}", h.get)
	route("PATCH /playlists/{id}", h.update)
	route("DELETE /playlists/{id}", h.remove)
	route("POST /playlists/{id}/items", h.addItem)
	route("PATCH /playlists/{id}/items/{item}", h.moveItem)
	route("DELETE /playlists/{id}/items/{item}", h.removeItem)

	route("GET /likes", h.likes)
	route("GET /likes/among", h.likedAmong)
	route("PUT /likes/{track}", h.like)
	route("DELETE /likes/{track}", h.unlike)
}

// invalid is a mistake in the request, in words for whoever made it.
type invalid string

func (e invalid) Error() string { return string(e) }

func answer(w http.ResponseWriter, err error) {
	var bad invalid
	switch {
	case errors.As(err, &bad):
		web.Fail(w, http.StatusUnprocessableEntity, "validation_failed", string(bad))
	case errors.Is(err, ErrFull):
		web.Fail(w, http.StatusUnprocessableEntity, "validation_failed",
			fmt.Sprintf("That playlist is full. It holds %d tracks.", MaxItems))
	case errors.Is(err, ErrBadCursor):
		web.Fail(w, http.StatusUnprocessableEntity, "validation_failed", "That cursor is not one of ours")
	case errors.Is(err, ErrNotFound):
		web.Fail(w, http.StatusNotFound, "not_found", "No such playlist, or no such track in it")
	case errors.Is(err, ErrForbidden):
		web.Fail(w, http.StatusForbidden, "forbidden", "Only its owner can change a playlist")
	case errors.Is(err, meili.ErrUnavailable):
		web.Fail(w, http.StatusServiceUnavailable, "search_unavailable", "Search is not answering")
	default:
		web.Fail(w, http.StatusInternalServerError, "internal", "The library did not answer")
	}
}

type playlistJSON struct {
	ID          string  `json:"id"`
	OwnerID     string  `json:"ownerId"`
	Title       string  `json:"title"`
	Description *string `json:"description"`
	Visibility  string  `json:"visibility"`
	TrackCount  int     `json:"trackCount"`
	UpdatedAt   string  `json:"updatedAt"`
}

type itemJSON struct {
	ID      string `json:"id"`
	SortKey string `json:"sortKey"`
	TrackID string `json:"trackId"`
	AddedAt string `json:"addedAt"`
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339Nano) }

func toPlaylist(p Playlist) playlistJSON {
	return playlistJSON{p.ID, p.OwnerID, p.Title, p.Description, p.Visibility, p.TrackCount, stamp(p.UpdatedAt)}
}

func toItem(i Item) itemJSON { return itemJSON{i.ID, i.SortKey, i.TrackID, stamp(i.AddedAt)} }

func (h *Handler) mine(w http.ResponseWriter, r *http.Request, user string) error {
	limit, err := limitOf(r)
	if err != nil {
		return err
	}
	found, next, err := h.store.Mine(r.Context(), user, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		return err
	}
	items := make([]playlistJSON, len(found))
	for i, p := range found {
		items[i] = toPlaylist(p)
	}
	writePage(w, items, next)
	return nil
}

// search is for public playlists. That they are public is asked of the table
// and not of the index, which hears a moment later that one no longer is.
func (h *Handler) search(w http.ResponseWriter, r *http.Request, _ string) error {
	limit, err := limitOf(r)
	if err != nil {
		return err
	}
	text := r.URL.Query().Get("q")
	if strings.TrimSpace(text) == "" || len(text) > 1000 {
		return invalid("Search for what?")
	}
	if h.Search == nil {
		return meili.ErrUnavailable
	}
	ids, err := h.Search.Search(r.Context(), meili.Query{Index: playlistIndex, Text: text, Limit: limit})
	if err != nil {
		return err
	}
	found, err := h.store.Public(r.Context(), ids[0])
	if err != nil {
		return err
	}
	items := make([]playlistJSON, len(found))
	for i, p := range found {
		items[i] = toPlaylist(p)
	}
	writePage(w, items, "")
	return nil
}

type playlistBody struct {
	Title *string `json:"title"`
	// Raw, because a description left out and one set to null are different
	// requests.
	Description json.RawMessage `json:"description"`
	Visibility  *string         `json:"visibility"`
}

func (b playlistBody) change() (Change, error) {
	c := Change{Visibility: b.Visibility, Describe: b.Description != nil}
	if b.Title != nil {
		title := strings.TrimSpace(*b.Title)
		if title == "" || utf8.RuneCountInString(title) > 200 || strings.ContainsRune(title, 0) {
			return Change{}, invalid("A title is 1 to 200 characters")
		}
		c.Title = &title
	}
	if c.Describe {
		var text *string
		if err := json.Unmarshal(b.Description, &text); err != nil {
			return Change{}, invalid("A description is text")
		}
		if text != nil {
			trimmed := strings.TrimSpace(*text)
			if utf8.RuneCountInString(trimmed) > 2000 || strings.ContainsRune(trimmed, 0) {
				return Change{}, invalid("A description is at most 2000 characters")
			}
			if trimmed != "" {
				c.Description = &trimmed
			}
		}
	}
	if b.Visibility != nil && !slices.Contains([]string{"private", "unlisted", "public"}, *b.Visibility) {
		return Change{}, invalid("A playlist is private, unlisted or public")
	}
	return c, nil
}

func (h *Handler) create(w http.ResponseWriter, r *http.Request, user string) error {
	var body playlistBody
	if err := read(w, r, &body); err != nil {
		return err
	}
	c, err := body.change()
	if err != nil {
		return err
	}
	if c.Title == nil {
		return invalid("A playlist needs a title")
	}
	visibility := "private"
	if c.Visibility != nil {
		visibility = *c.Visibility
	}
	p, err := h.store.Create(r.Context(), user, *c.Title, c.Description, visibility)
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusCreated, toPlaylist(p))
	return nil
}

func (h *Handler) get(w http.ResponseWriter, r *http.Request, user string) error {
	p, found, err := h.store.Get(r.Context(), r.PathValue("id"), user)
	if err != nil {
		return err
	}
	items := make([]itemJSON, len(found))
	for i, it := range found {
		items[i] = toItem(it)
	}
	web.JSON(w, http.StatusOK, struct {
		playlistJSON
		Items []itemJSON `json:"items"`
	}{toPlaylist(p), items})
	return nil
}

func (h *Handler) update(w http.ResponseWriter, r *http.Request, user string) error {
	var body playlistBody
	if err := read(w, r, &body); err != nil {
		return err
	}
	c, err := body.change()
	if err != nil {
		return err
	}
	p, err := h.store.Update(r.Context(), r.PathValue("id"), user, c)
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusOK, toPlaylist(p))
	return nil
}

func (h *Handler) remove(w http.ResponseWriter, r *http.Request, user string) error {
	return done(w, h.store.Delete(r.Context(), r.PathValue("id"), user))
}

func (h *Handler) addItem(w http.ResponseWriter, r *http.Request, user string) error {
	var body struct {
		TrackID string  `json:"trackId"`
		After   *string `json:"after"`
	}
	if err := read(w, r, &body); err != nil {
		return err
	}
	if !isUUID(body.TrackID) || (body.After != nil && !isUUID(*body.After)) {
		return invalid("Which track, and after which?")
	}
	item, err := h.store.Add(r.Context(), r.PathValue("id"), user, body.TrackID, body.After)
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusCreated, toItem(item))
	return nil
}

func (h *Handler) moveItem(w http.ResponseWriter, r *http.Request, user string) error {
	var body struct {
		After  *string `json:"after"`
		Before *string `json:"before"`
	}
	if err := read(w, r, &body); err != nil {
		return err
	}
	if body.After == nil && body.Before == nil {
		return invalid("Between which two?")
	}
	item := r.PathValue("item")
	for _, neighbour := range []*string{body.After, body.Before} {
		if neighbour != nil && (!isUUID(*neighbour) || *neighbour == item) {
			return invalid("A track is moved next to another one")
		}
	}
	moved, err := h.store.Move(r.Context(), r.PathValue("id"), user, item, body.After, body.Before)
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusOK, toItem(moved))
	return nil
}

func (h *Handler) removeItem(w http.ResponseWriter, r *http.Request, user string) error {
	return done(w, h.store.Remove(r.Context(), r.PathValue("id"), user, r.PathValue("item")))
}

func (h *Handler) like(w http.ResponseWriter, r *http.Request, user string) error {
	return done(w, h.store.Like(r.Context(), user, r.PathValue("track")))
}

func (h *Handler) unlike(w http.ResponseWriter, r *http.Request, user string) error {
	return done(w, h.store.Unlike(r.Context(), user, r.PathValue("track")))
}

func (h *Handler) likes(w http.ResponseWriter, r *http.Request, user string) error {
	limit, err := limitOf(r)
	if err != nil {
		return err
	}
	found, next, err := h.store.Likes(r.Context(), user, r.URL.Query().Get("cursor"), limit)
	if err != nil {
		return err
	}
	ids := make([]string, len(found))
	for i, l := range found {
		ids[i] = l.TrackID
	}
	writePage(w, ids, next)
	return nil
}

func (h *Handler) likedAmong(w http.ResponseWriter, r *http.Request, user string) error {
	ids := strings.Split(r.URL.Query().Get("ids"), ",")
	if len(ids) > 100 || slices.ContainsFunc(ids, func(id string) bool { return !isUUID(id) }) {
		return invalid("ids is up to 100 track ids")
	}
	liked, err := h.store.LikedAmong(r.Context(), user, ids)
	if err != nil {
		return err
	}
	web.JSON(w, http.StatusOK, map[string]any{"trackIds": liked})
	return nil
}

/* ── plumbing ─────────────────────────────────────────────────────────── */

func isUUID(s string) bool {
	// Length too: uuid.Parse also takes the braced and the urn: spellings,
	// which would then not equal the one the database hands back.
	_, err := uuid.Parse(s)
	return err == nil && len(s) == 36
}

func read(w http.ResponseWriter, r *http.Request, into any) error {
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<10)).Decode(into) != nil {
		return invalid("That could not be read")
	}
	return nil
}

func done(w http.ResponseWriter, err error) error {
	if err == nil {
		w.WriteHeader(http.StatusNoContent)
	}
	return err
}

func limitOf(r *http.Request) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return 20, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > 100 {
		return 0, invalid("limit is a number between 1 and 100")
	}
	return n, nil
}

func writePage[T any](w http.ResponseWriter, items []T, next string) {
	var cursor *string
	if next != "" {
		cursor = &next
	}
	web.JSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": cursor})
}
