// Package api is catalog-svc's HTTP surface.
//
// Internal only: the BFF is the single public door. Uploads arrive here
// having already been authenticated there, which is why this handler takes
// the uploader's id from a header rather than a token -- it forwards an
// identity, it does not establish one (docs/09-threat-model.md, boundary 3).
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/sign"
	"github.com/urakovulugbek2006/earshot/pkg/storage"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/search"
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

	// Signing a playback URL needs the same secret mediad verifies with,
	// and the origin those URLs point at. catalog-svc mints the ticket
	// because it owns the rendition keys -- ADR-0021 says why, and what
	// would move the job elsewhere.
	Signing   []byte
	MediaBase string

	// Nil without a search engine, and then searching says so.
	Search *search.Finder

	// How old the list of genres may be. Counting them is the dearest thing there
	// is to read here, and everybody who opens the catalogue asks for it.
	GenresFor time.Duration
	genresMu  sync.Mutex
	genresAt  time.Time
	genresAre []genreJSON

	// Nobody, until it is said who.
	Uploaders Uploaders
	// Those whose uploads are heard without a moderator listening first.
	Trusted Uploaders

	PartSize int64
}

// Uploaders is who may put music here. A list and not an account's own flag:
// this service is the one that has to refuse, and a BFF or an identity-svc that
// said "this one may" would be deciding it instead (docs/09, boundary 3).
type Uploaders struct {
	everyone bool
	among    map[uuid.UUID]bool
}

// ParseUploaders reads user ids with commas between them, or `*` for anybody
// with an account.
func ParseUploaders(s string) (Uploaders, error) {
	if strings.TrimSpace(s) == "*" {
		return Uploaders{everyone: true}, nil
	}
	among := map[uuid.UUID]bool{}
	for _, one := range strings.Split(s, ",") {
		id, err := uuid.Parse(strings.TrimSpace(one))
		if err != nil {
			return Uploaders{}, fmt.Errorf("%q is not the id of a user", one)
		}
		among[id] = true
	}
	return Uploaders{among: among}, nil
}

// Everyone is whether it is anybody with an account.
func (u Uploaders) Everyone() bool { return u.everyone }

func (u Uploaders) Has(user uuid.UUID) bool { return u.everyone || u.among[user] }

func New(s *store.Store, media storage.Store) *Server {
	return &Server{store: s, media: media, Now: time.Now, PartSize: PartSize}
}

func (s *Server) Routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /uploads", s.createUpload)
	mux.HandleFunc("GET /uploads", s.myUploads)
	mux.HandleFunc("GET /uploads/{id}", s.getUpload)
	mux.HandleFunc("PATCH /uploads/{id}", s.editUpload)
	mux.HandleFunc("PUT /uploads/{id}/parts/{number}", s.addPart)
	mux.HandleFunc("DELETE /uploads/{id}", s.discardUpload)

	// The read path. Nothing here is per-user: the BFF authenticates and
	// shapes, catalog answers what the catalogue contains.
	mux.HandleFunc("GET /tracks", s.listTracks)
	mux.HandleFunc("GET /genres", s.genres)
	mux.HandleFunc("GET /search", s.find)
	mux.HandleFunc("GET /tracks/{id}", s.getTrack)
	mux.HandleFunc("GET /artists", s.artistsByID)
	mux.HandleFunc("GET /artists/{id}", s.getArtist)
	mux.HandleFunc("GET /artists/{id}/tracks", s.artistTracks)
	mux.HandleFunc("GET /artists/{id}/albums", s.artistAlbums)
	mux.HandleFunc("GET /albums/{id}", s.getAlbum)
	mux.HandleFunc("GET /tracks/{id}/playback", s.playbackTicket)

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
//
// Everything that can be refused is refused before the body is read.
//
// With a `size` there is no body: the file is going to come in parts, and that is
// how the BFF sends every one. In one piece is for a terminal (docs/10).
func (s *Server) createUpload(w http.ResponseWriter, r *http.Request) {
	uploader, ok := who(w, r)
	if !ok {
		return
	}
	if !s.Uploaders.Has(uploader) {
		fail(w, http.StatusForbidden, "forbidden", "Uploading is by invitation")
		return
	}

	// Asked for now, not guessed later. Deriving a title from a filename
	// gives you tracks called "final_mix_v3 (1)" and no way to tell which
	// were meant.
	title, titled := named(r.URL.Query().Get("title"), 300)
	artist, credited := named(r.URL.Query().Get("artist"), 200)
	if !titled || !credited {
		fail(w, http.StatusUnprocessableEntity, "validation_failed",
			"A track needs a title and an artist", "pass ?title=…&artist=…")
		return
	}

	// Half of it is refused and not guessed at. A track on an album with no
	// number would get one from whichever worker finished first.
	var on *store.AlbumTrack
	if q := r.URL.Query(); q.Get("album") != "" || q.Get("position") != "" {
		album, ok := named(q.Get("album"), 300)
		position, err := strconv.Atoi(q.Get("position"))
		if err != nil || position < 1 || position > store.MostOnAlbum || !ok {
			fail(w, http.StatusUnprocessableEntity, "validation_failed",
				"A track on an album needs the album's title and its own number there",
				fmt.Sprintf("pass ?album=…&position=…, from 1 to %d", store.MostOnAlbum))
			return
		}
		on = &store.AlbumTrack{Title: album, Position: position}
	}

	genres, ok := genresSaid(w, r.URL.Query()["genre"])
	if !ok {
		return
	}

	q := r.URL.Query()
	rights, ok := rightsSaid(w, rightsBody{q.Get("licence"), q.Get("source"), q.Get("credit")})
	if !ok {
		return
	}
	about := store.About{Title: title, ArtistName: artist, On: on, Genres: genres, Rights: rights}

	size, inParts, ok := beginning(w, r)
	if !ok {
		return
	}
	if inParts {
		upload, err := s.store.BeginUpload(r.Context(), uuid.NewString(), uploader.String(), about, size, s.PartSize)
		if err != nil {
			fail(w, http.StatusInternalServerError, "internal", "Could not record that")
			return
		}
		writeJSON(w, http.StatusCreated, view(upload))
		return
	}

	// What it claims to be is enough to refuse it on, and not enough to let it
	// in on: the cap is on what is read as well.
	if r.ContentLength > MaxUpload {
		tooLarge(w)
		return
	}
	body := http.MaxBytesReader(w, r.Body, MaxUpload)
	defer body.Close()

	uploadID := uuid.NewString()
	key := fmt.Sprintf("uploads/%s/%s/source", uploadID[:2], uploadID)

	err := s.media.Put(r.Context(), key, "application/octet-stream", body)
	answerable(w)
	if err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			tooLarge(w)
			return
		}
		fail(w, http.StatusInternalServerError, "internal", "Could not store that")
		return
	}

	upload, err := s.store.CreateUpload(r.Context(), uploadID, uploader.String(), key, about)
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

// answerable moves the server's deadline for answering on. It counts from when
// the request began, and a phone is still sending by then: without this its bytes
// are taken and it is told nothing, and so sends them again. A recorder in a test
// has no deadline.
func answerable(w http.ResponseWriter) {
	_ = http.NewResponseController(w).SetWriteDeadline(time.Now().Add(10 * time.Second))
}

func tooLarge(w http.ResponseWriter) {
	fail(w, http.StatusRequestEntityTooLarge, "validation_failed",
		"That file is too large", fmt.Sprintf("the limit is %d MiB", MaxUpload>>20))
}

// who is the user the BFF says is asking.
func who(w http.ResponseWriter, r *http.Request) (user uuid.UUID, ok bool) {
	user, err := uuid.Parse(r.Header.Get("X-Earshot-User"))
	if err != nil {
		fail(w, http.StatusUnauthorized, "session_expired", "Who is asking?")
	}
	return user, err == nil
}

// named is what something is called, if it can be called that. Counted in
// letters and not in bytes, of which a Cyrillic one has two.
func named(s string, most int) (string, bool) {
	s = strings.TrimSpace(s)
	n := utf8.RuneCountInString(s)
	return s, n > 0 && n <= most && utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

func genresSaid(w http.ResponseWriter, said []string) (genres []string, ok bool) {
	genres, ok = make([]string, 0, len(said)), len(said) <= store.MostGenres
	for _, g := range said {
		g, fits := named(strings.Join(strings.Fields(g), " "), 60)
		genres, ok = append(genres, g), ok && fits
	}
	if !ok {
		fail(w, http.StatusUnprocessableEntity, "validation_failed",
			fmt.Sprintf("A track has up to %d genres, each with a name", store.MostGenres))
	}
	return genres, ok
}

type rightsBody struct {
	Licence string `json:"licence"`
	Source  string `json:"source"`
	Credit  string `json:"credit"`
}

// rightsSaid is on what terms somebody says a track may be here.
func rightsSaid(w http.ResponseWriter, said rightsBody) (*store.Rights, bool) {
	no := func(title string) (*store.Rights, bool) {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", title)
		return nil, false
	}
	if _, known := store.Licences[said.Licence]; !known {
		return no("A track needs one of the licences it can have here")
	}
	rights := &store.Rights{Licence: said.Licence}
	if said.Source == "" {
		if said.Credit != "" {
			return no("Somebody to credit, and no page that the track is from")
		}
		return rights, true
	}
	if said.Licence == store.AllRightsReserved {
		return no("Somebody else's music needs a licence that lets it be shared")
	}
	// It is going to be a link that others follow.
	source, err := url.Parse(said.Source)
	if err != nil || (source.Scheme != "https" && source.Scheme != "http") || source.Hostname() == "" ||
		source.User != nil || len(said.Source) > 2000 {
		return no("Where a track is from is the address of a page")
	}
	clean := source.String()
	rights.Source = &clean
	if said.Credit != "" {
		credit, ok := named(said.Credit, 300)
		if !ok {
			return no("A credit is up to 300 letters")
		}
		rights.Credit = &credit
	}
	return rights, true
}

func (s *Server) myUploads(w http.ResponseWriter, r *http.Request) {
	user, ok := who(w, r)
	if !ok {
		return
	}
	// Said with the list, so that nobody fills in a form and sends a file to
	// find out. What they sent while they could is still theirs to change.
	page(w, r, view, func(cursor string, limit int) ([]store.Upload, string, error) {
		return s.store.UploadsBy(r.Context(), user.String(), cursor, limit)
	}, map[string]any{"mayUpload": s.Uploaders.Has(user), "reviewed": !s.Trusted.Has(user)})
}

func (s *Server) editUpload(w http.ResponseWriter, r *http.Request) {
	user, ok := who(w, r)
	if !ok {
		return
	}
	if isBadUUID(r.PathValue("id")) {
		fail(w, http.StatusNotFound, "not_found", "No such upload")
		return
	}
	var body struct {
		Title     *string     `json:"title"`
		Genres    *[]string   `json:"genres"`
		Rights    *rightsBody `json:"rights"`
		Withdrawn *bool       `json:"withdrawn"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&body); err != nil {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "That is not a change")
		return
	}
	edit := store.Edit{Withdrawn: body.Withdrawn}
	if body.Title != nil {
		title, ok := named(*body.Title, 300)
		if !ok {
			fail(w, http.StatusUnprocessableEntity, "validation_failed", "A track needs a title")
			return
		}
		edit.Title = &title
	}
	if body.Genres != nil {
		genres, ok := genresSaid(w, *body.Genres)
		if !ok {
			return
		}
		edit.Genres = &genres
	}
	if body.Rights != nil {
		if edit.Rights, ok = rightsSaid(w, *body.Rights); !ok {
			return
		}
	}

	upload, err := s.store.EditTrack(r.Context(), r.PathValue("id"), user.String(), s.Trusted.Has(user), edit)
	switch {
	case errors.Is(err, store.ErrNotFound):
		fail(w, http.StatusNotFound, "not_found", "No such upload")
	case errors.Is(err, store.ErrNotPublished):
		fail(w, http.StatusConflict, "not_published", "There is no track to change")
	case err != nil:
		fail(w, http.StatusInternalServerError, "internal", "Could not change that")
	default:
		writeJSON(w, http.StatusOK, view(upload))
	}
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
	UploadID string `json:"uploadId"`
	// One after the other they are the file.
	OriginalKeys []string `json:"originalKeys"`
	Title        string   `json:"title"`
	ArtistName   string   `json:"artistName"`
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
	keys := []string{upload.OriginalKey}
	if upload.OriginalKey == "" {
		// Nobody is told that it was claimed if this fails, and it is given out
		// again when it looks abandoned.
		if keys, err = s.store.PartKeys(r.Context(), upload.ID); err != nil {
			fail(w, http.StatusInternalServerError, "internal", "Could not claim work")
			return
		}
	}
	writeJSON(w, http.StatusOK, claimView{
		UploadID:     upload.ID,
		OriginalKeys: keys,
		Title:        upload.Title,
		ArtistName:   upload.ArtistName,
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

	trackID, err := s.store.Publish(r.Context(), r.PathValue("id"), body, func(user string) bool {
		id, err := uuid.Parse(user)
		return err == nil && s.Trusted.Has(id)
	})
	if errors.Is(err, store.ErrNotFound) {
		// Either it does not exist or it is not being worked on. Publishing
		// twice would make a second track from one set of bytes.
		fail(w, http.StatusConflict, "not_found", "That upload is not in progress")
		return
	}
	if errors.Is(err, store.ErrTaken) {
		// The worker passes this on as the reason the upload failed.
		fail(w, http.StatusConflict, "position_taken", "That album already has a track with that number")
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
	ID            string   `json:"id"`
	Title         string   `json:"title"`
	Artist        string   `json:"artist"`
	Album         *string  `json:"album,omitempty"`
	Position      *int     `json:"position,omitempty"`
	Genres        []string `json:"genres"`
	Status        string   `json:"status"`
	FailureReason *string  `json:"failureReason,omitempty"`
	TrackID       *string  `json:"trackId,omitempty"`
	Withdrawn     bool     `json:"withdrawn"`
	CreatedAt     string   `json:"createdAt"`

	Rights  *rightsJSON  `json:"rights,omitempty"`
	Sending *sendingView `json:"sending,omitempty"`
}

// The name and the address come with it, so that whoever shows a track does not
// need to have heard of the licence.
type rightsJSON struct {
	Licence string  `json:"licence"`
	Name    string  `json:"name"`
	URL     string  `json:"url,omitempty"`
	Source  *string `json:"source,omitempty"`
	Credit  *string `json:"credit,omitempty"`
}

func rightsToJSON(r *store.Rights) *rightsJSON {
	if r == nil {
		return nil
	}
	l := store.Licences[r.Licence]
	return &rightsJSON{Licence: r.Licence, Name: l.Name, URL: l.URL, Source: r.Source, Credit: r.Credit}
}

type sendingView struct {
	Size     int64        `json:"size"`
	PartSize int64        `json:"partSize"`
	Arrived  []store.Part `json:"arrived"`
}

// view is deliberately narrower than the row. originalKey is a storage
// location, and a client has no business learning where bytes live.
func view(u store.Upload) uploadView {
	v := uploadView{
		ID: u.ID, Title: u.Title, Artist: u.ArtistName, Genres: u.Genres,
		Status: string(u.Status), FailureReason: u.FailureReason, TrackID: u.TrackID, Withdrawn: u.Withdrawn,
		CreatedAt: u.CreatedAt.UTC().Format(time.RFC3339), Rights: rightsToJSON(u.Rights),
	}
	if u.On != nil {
		v.Album, v.Position = &u.On.Title, &u.On.Position
	}
	if u.Sending != nil {
		v.Sending = (*sendingView)(u.Sending)
	}
	return v
}

// ── the read path ────────────────────────────────────────────────────────

type artistJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type genreJSON struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type trackArtistJSON struct {
	artistJSON
	Role string `json:"role"`
}

type albumJSON struct {
	ID     string     `json:"id"`
	Title  string     `json:"title"`
	Kind   string     `json:"kind"`
	Artist artistJSON `json:"artist"`
}

type trackJSON struct {
	ID         string            `json:"id"`
	Title      string            `json:"title"`
	Position   int               `json:"position"`
	DurationMs int64             `json:"durationMs"`
	Album      albumJSON         `json:"album"`
	Artists    []trackArtistJSON `json:"artists"`
	Rights     *rightsJSON       `json:"rights,omitempty"`
}

// The wire shape is written out rather than tagged onto the store struct, so
// that adding a column cannot leak it. `published_at` and `withdrawn_at` are
// the catalogue's business, and a storage key must never reach a browser.
func trackToJSON(t store.Track) trackJSON {
	performers := make([]trackArtistJSON, 0, len(t.Artists))
	for _, a := range t.Artists {
		performers = append(performers, trackArtistJSON{
			artistJSON: artistJSON{ID: a.ID, Name: a.Name}, Role: a.Role,
		})
	}
	return trackJSON{
		ID: t.ID, Title: t.Title, Position: t.Position, DurationMs: t.DurationMs,
		Album: albumToJSON(t.Album), Artists: performers, Rights: rightsToJSON(t.Rights),
	}
}

func albumToJSON(a store.Album) albumJSON {
	return albumJSON{ID: a.ID, Title: a.Title, Kind: a.Kind,
		Artist: artistJSON{ID: a.Artist.ID, Name: a.Artist.Name}}
}

func (s *Server) listTracks(w http.ResponseWriter, r *http.Request) {
	if ids := r.URL.Query().Get("ids"); ids != "" {
		s.tracksByID(w, r, strings.Split(ids, ","))
		return
	}
	genre, ok := genreAsked(w, r)
	if !ok {
		return
	}
	among := store.Among{}
	if genre != uuid.Nil {
		among.GenreID = genre.String()
	}
	s.pageOfTracks(w, r, among)
}

func (s *Server) artistTracks(w http.ResponseWriter, r *http.Request) {
	if s.artist(w, r) != nil {
		s.pageOfTracks(w, r, store.Among{ArtistID: r.PathValue("id")})
	}
}

func (s *Server) pageOfTracks(w http.ResponseWriter, r *http.Request, among store.Among) {
	page(w, r, trackToJSON, func(cursor string, limit int) ([]store.Track, string, error) {
		return s.store.ListTracks(r.Context(), among, cursor, limit)
	})
}

func (s *Server) artistAlbums(w http.ResponseWriter, r *http.Request) {
	if s.artist(w, r) != nil {
		page(w, r, albumToJSON, func(cursor string, limit int) ([]store.Album, string, error) {
			return s.store.ListAlbums(r.Context(), r.PathValue("id"), cursor, limit)
		})
	}
}

// page answers with one page of whatever read gives, and whatever else there is
// to say beside it.
func page[T, J any](w http.ResponseWriter, r *http.Request, toJSON func(T) J,
	read func(cursor string, limit int) ([]T, string, error), beside ...map[string]any) {
	limit := 20
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > 100 {
			fail(w, http.StatusUnprocessableEntity, "validation_failed",
				"limit is a number between 1 and 100")
			return
		}
		limit = n
	}

	found, next, err := read(r.URL.Query().Get("cursor"), limit)
	if errors.Is(err, store.ErrBadCursor) {
		// A cursor the client mangled is its mistake, not a server fault.
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "That cursor is not one of ours")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not read that list")
		return
	}

	items := make([]J, 0, len(found))
	for _, f := range found {
		items = append(items, toJSON(f))
	}
	// nextCursor is required by the contract and null on the last page, so
	// the client has one thing to check rather than two.
	var cursor *string
	if next != "" {
		cursor = &next
	}
	out := map[string]any{"items": items, "nextCursor": cursor}
	for _, b := range beside {
		maps.Copy(out, b)
	}
	writeJSON(w, http.StatusOK, out)
}

// genreAsked is the one to keep to, or nothing if none was said.
func genreAsked(w http.ResponseWriter, r *http.Request) (genre uuid.UUID, ok bool) {
	said := r.URL.Query().Get("genre")
	if said == "" {
		return uuid.Nil, true
	}
	genre, err := uuid.Parse(said)
	if err != nil {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "genre is the id of one")
		return uuid.Nil, false
	}
	return genre, true
}

func (s *Server) genres(w http.ResponseWriter, r *http.Request) {
	items, err := s.genresNow(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not read the genres")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items})
}

func (s *Server) genresNow(ctx context.Context) ([]genreJSON, error) {
	// Held while they are counted, so that a hundred who come together have them
	// counted once.
	s.genresMu.Lock()
	defer s.genresMu.Unlock()
	if s.genresAre != nil && s.Now().Sub(s.genresAt) < s.GenresFor {
		return s.genresAre, nil
	}
	found, err := s.store.Genres(ctx)
	if err != nil {
		return nil, err
	}
	s.genresAre, s.genresAt = make([]genreJSON, 0, len(found)), s.Now()
	for _, g := range found {
		s.genresAre = append(s.genresAre, genreJSON(g))
	}
	return s.genresAre, nil
}

func (s *Server) find(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, text, kind := 20, q.Get("q"), q.Get("kind")
	if v := q.Get("limit"); v != "" {
		limit, _ = strconv.Atoi(v)
	}
	if strings.TrimSpace(text) == "" || len(text) > 1000 || limit < 1 || limit > 100 ||
		!slices.Contains([]string{"", "track", "artist", "album"}, kind) {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "Search for what?")
		return
	}
	genre, ok := genreAsked(w, r)
	if !ok {
		return
	}
	if s.Search == nil {
		fail(w, http.StatusServiceUnavailable, "search_unavailable", "Search is not running here")
		return
	}
	found, err := s.Search.Find(r.Context(), text, kind, genre, limit)
	if err != nil {
		fail(w, http.StatusServiceUnavailable, "search_unavailable", "Search is not answering")
		return
	}
	out := struct {
		Tracks  []trackJSON  `json:"tracks"`
		Artists []artistJSON `json:"artists"`
		Albums  []albumJSON  `json:"albums"`
	}{[]trackJSON{}, []artistJSON{}, []albumJSON{}}
	for _, t := range found.Tracks {
		out.Tracks = append(out.Tracks, trackToJSON(t))
	}
	for _, a := range found.Artists {
		out.Artists = append(out.Artists, artistJSON(a))
	}
	for _, a := range found.Albums {
		out.Albums = append(out.Albums, albumToJSON(a))
	}
	writeJSON(w, http.StatusOK, out)
}

// tracksByID is for the BFF, which has ids from somebody's library and needs
// what they are called. One question for a hundred, not a hundred questions.
func (s *Server) tracksByID(w http.ResponseWriter, r *http.Request, ids []string) {
	if len(ids) > 100 || slices.ContainsFunc(ids, isBadUUID) {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "ids is up to 100 track ids")
		return
	}
	tracks, err := s.store.TracksByID(r.Context(), ids)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not read those tracks")
		return
	}
	items := make([]trackJSON, 0, len(tracks))
	for _, t := range tracks {
		items = append(items, trackToJSON(t))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": nil})
}

// artistsByID is tracksByID's twin, for the artists somebody follows.
func (s *Server) artistsByID(w http.ResponseWriter, r *http.Request) {
	ids := strings.Split(r.URL.Query().Get("ids"), ",")
	if len(ids) > 100 || slices.ContainsFunc(ids, isBadUUID) {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "ids is up to 100 artist ids")
		return
	}
	artists, err := s.store.ArtistsByID(r.Context(), ids)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not read those artists")
		return
	}
	items := make([]artistJSON, 0, len(artists))
	for _, a := range artists {
		items = append(items, artistJSON(a))
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": items, "nextCursor": nil})
}

// artist is the one in the path, or nil once the caller has been told why not.
func (s *Server) artist(w http.ResponseWriter, r *http.Request) *store.Artist {
	id := r.PathValue("id")
	if isBadUUID(id) {
		fail(w, http.StatusNotFound, "not_found", "No such artist")
		return nil
	}
	found, err := s.store.ArtistsByID(r.Context(), []string{id})
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not read that artist")
		return nil
	}
	if len(found) == 0 {
		fail(w, http.StatusNotFound, "not_found", "No such artist")
		return nil
	}
	return &found[0]
}

func (s *Server) getArtist(w http.ResponseWriter, r *http.Request) {
	if a := s.artist(w, r); a != nil {
		writeJSON(w, http.StatusOK, artistJSON(*a))
	}
}

func (s *Server) getAlbum(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if isBadUUID(id) {
		fail(w, http.StatusNotFound, "not_found", "No such album")
		return
	}
	found, err := s.store.AlbumsByID(r.Context(), []string{id})
	if err == nil && len(found) == 0 {
		fail(w, http.StatusNotFound, "not_found", "No such album")
		return
	}
	var tracks []store.Track
	if err == nil {
		tracks, err = s.store.AlbumTracks(r.Context(), id)
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not read that album")
		return
	}
	out := struct {
		albumJSON
		Tracks []trackJSON `json:"tracks"`
	}{albumToJSON(found[0]), make([]trackJSON, 0, len(tracks))}
	for _, t := range tracks {
		out.Tracks = append(out.Tracks, trackToJSON(t))
	}
	writeJSON(w, http.StatusOK, out)
}

func (s *Server) getTrack(w http.ResponseWriter, r *http.Request) {
	t, err := s.store.GetTrack(r.Context(), r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) || isBadUUID(r.PathValue("id")) {
		fail(w, http.StatusNotFound, "not_found", "No such track")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not read that track")
		return
	}
	writeJSON(w, http.StatusOK, trackToJSON(t))
}

// playbackTicket hands back a signed playlist URL and when it dies.
//
// It is not an authorisation decision and must not read like one: it says
// "these bytes, until this time", nothing about who is asking. The gate is
// one layer up, at the BFF (ADR-0021).
func (s *Server) playbackTicket(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if isBadUUID(id) {
		fail(w, http.StatusNotFound, "not_found", "No such track")
		return
	}
	if len(s.Signing) == 0 || s.MediaBase == "" {
		// Better a loud 500 than a URL nothing can verify.
		fail(w, http.StatusInternalServerError, "internal", "Playback is not configured")
		return
	}

	renditions, err := s.store.Renditions(r.Context(), id)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not read that track")
		return
	}
	if len(renditions) == 0 {
		// Either there is no such track or it has no audio yet. From here
		// the two are the same thing: nothing to play.
		fail(w, http.StatusNotFound, "not_found", "Nothing to play there")
		return
	}

	// The player picks a rendition, so the ticket points at the middle of
	// the ladder and lists the rest. 128k is the one a cold start should
	// get: good enough to keep, cheap enough to abandon.
	chosen := renditions[0]
	for _, rr := range renditions {
		if rr.BitrateKbps == 128 {
			chosen = rr
		}
	}

	// Rounded up to the hour, so two listeners starting the same track in
	// the same hour get byte-identical URLs and a CDN can cache them.
	expires := sign.ExpiryFor(s.Now())
	shape := make([]map[string]int, 0, len(renditions))
	for _, rr := range renditions {
		shape = append(shape, map[string]int{
			"bitrateKbps": rr.BitrateKbps, "segmentSeconds": rr.SegmentSeconds,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"trackId":     id,
		"playlistUrl": s.PlaylistURL(chosen.PlaylistKey, expires),
		"expiresAt":   expires.UTC().Format(time.RFC3339),
		"renditions":  shape,
	})
}

// PlaylistURL is where a playlist can be had until then.
func (s *Server) PlaylistURL(key string, expires time.Time) string {
	return fmt.Sprintf("%s/media/%s?%s", strings.TrimRight(s.MediaBase, "/"), key, sign.Sign(s.Signing, key, expires))
}

func isBadUUID(id string) bool {
	_, err := uuid.Parse(id)
	return err != nil
}
