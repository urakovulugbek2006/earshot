// Package api is social-svc's HTTP surface: rooms over REST, and the sync
// socket.
//
// The REST half is internal, like catalog's -- the BFF authenticates and
// forwards the user's id in a header. The socket half is not: the browser
// connects to it directly, carrying a ticket this service minted
// (ADR-0022). That is the one place in Earshot where something other than
// the BFF faces the public, and the ticket is why it is safe.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/ticket"
	"github.com/urakovulugbek2006/earshot/services/social/internal/rooms"
	"github.com/urakovulugbek2006/earshot/services/social/internal/store"
)

type Server struct {
	store *store.Store
	hub   *rooms.Hub
	Now   func() time.Time

	// Signs socket tickets. Only this service holds it: the BFF forwards
	// an identity and this service decides what that identity may open.
	Ticket []byte
	// What to put in the ticket so a browser can find the socket.
	SocketURL string
	// Origins the browser may connect from. Empty means same-origin only,
	// which is right for tests and wrong for a browser on another host.
	AllowedOrigins []string
}

func New(s *store.Store, hub *rooms.Hub) *Server {
	server := &Server{store: s, hub: hub, Now: time.Now}
	hub.OnPeerPresence(func(roomID string) {
		if msg := server.membersMessage(roomID); msg != nil {
			hub.Tell(roomID, msg)
		}
	})
	return server
}

func (s *Server) Routes() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"ok": true, "rooms": s.hub.RoomCount()})
	})
	mux.HandleFunc("POST /rooms", s.createRoom)
	mux.HandleFunc("GET /rooms/{id}", s.getRoom)
	mux.HandleFunc("DELETE /rooms/{id}", s.closeRoom)
	mux.HandleFunc("POST /rooms/{id}/invite-code", s.rotateInviteCode)
	mux.HandleFunc("GET /rooms/{id}/removed", s.removedPeople)
	mux.HandleFunc("PUT /rooms/{id}/removed/{user}", s.removePerson)
	mux.HandleFunc("DELETE /rooms/{id}/removed/{user}", s.readmitPerson)
	mux.HandleFunc("POST /rooms/join", s.join)

	// The only public door that is not the BFF's.
	mux.HandleFunc("GET /rooms/{id}/socket", s.socket)
	return mux
}

/* ── plumbing ─────────────────────────────────────────────────────────── */

type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Code   string `json:"code"`
	Detail string `json:"detail,omitempty"`
}

func fail(w http.ResponseWriter, status int, code, title string, detail ...string) {
	p := problem{
		Type:  "https://earshot.app/problems/" + strings.ReplaceAll(code, "_", "-"),
		Title: title, Status: status, Code: code,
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

// caller is the user the BFF says this is. No token is verified here: the
// BFF established the identity and this service is not reachable from a
// browser (docs/09-threat-model.md, boundary 3).
func caller(r *http.Request) (string, bool) {
	id := r.Header.Get("X-Earshot-User")
	_, err := uuid.Parse(id)
	return id, err == nil
}

type roomJSON struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	HostID          string `json:"hostId"`
	QueuePermission string `json:"queuePermission"`
	CreatedAt       string `json:"createdAt"`
	Closed          bool   `json:"closed"`
	// Only ever filled in for the host: it is the whole access control.
	InviteCode string `json:"inviteCode,omitempty"`
}

func toJSON(r store.Room, forHost bool) roomJSON {
	out := roomJSON{
		ID: r.ID, Name: r.Name, HostID: r.HostUserID,
		QueuePermission: r.QueuePermission,
		CreatedAt:       r.CreatedAt.UTC().Format(time.RFC3339),
		Closed:          r.Closed(),
	}
	if forHost {
		out.InviteCode = r.InviteCode
	}
	return out
}

/* ── rooms ────────────────────────────────────────────────────────────── */

func (s *Server) createRoom(w http.ResponseWriter, r *http.Request) {
	user, ok := caller(r)
	if !ok {
		fail(w, http.StatusUnauthorized, "session_expired", "Who is opening this room?")
		return
	}
	var body struct {
		Name            string `json:"name"`
		QueuePermission string `json:"queuePermission"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "That is not a room")
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" || len(name) > 80 {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "A room needs a name")
		return
	}
	permission := body.QueuePermission
	if permission == "" {
		// The safe default. Opening control to everyone is a choice, and a
		// choice somebody has to make on purpose.
		permission = "host_only"
	}
	if permission != "host_only" && permission != "open" {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "Unknown permission mode")
		return
	}

	room, err := s.store.CreateRoom(r.Context(), user, name, permission)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not open that room")
		return
	}
	w.Header().Set("Location", "/rooms/"+room.ID)
	writeJSON(w, http.StatusCreated, toJSON(room, true))
}

func (s *Server) getRoom(w http.ResponseWriter, r *http.Request) {
	user, _ := caller(r)
	room, err := s.load(w, r)
	if err != nil {
		return
	}
	// Presence is deliberately not here: who is in the room changes every
	// few seconds and is worthless by morning. It arrives on the socket.
	writeJSON(w, http.StatusOK, toJSON(room, room.HostUserID == user))
}

func (s *Server) closeRoom(w http.ResponseWriter, r *http.Request) {
	user, ok := caller(r)
	if !ok {
		fail(w, http.StatusUnauthorized, "session_expired", "Who is closing this room?")
		return
	}
	room, err := s.load(w, r)
	if err != nil {
		return
	}
	if room.HostUserID != user {
		fail(w, http.StatusForbidden, "forbidden", "Only the host can close a room")
		return
	}
	if err := s.store.CloseRoom(r.Context(), room.ID, user); err != nil {
		// Already closed. Closing twice is not an error worth a page.
		w.WriteHeader(http.StatusNoContent)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) rotateInviteCode(w http.ResponseWriter, r *http.Request) {
	user, ok := caller(r)
	if !ok {
		fail(w, http.StatusUnauthorized, "session_expired", "Who is rotating this?")
		return
	}
	room, err := s.load(w, r)
	if err != nil {
		return
	}
	if room.HostUserID != user {
		fail(w, http.StatusForbidden, "forbidden", "Only the host can rotate the code")
		return
	}
	inside, err := s.hub.Present(room.ID)
	if err != nil {
		// Changed without knowing who is here, it would shut them all out.
		fail(w, http.StatusServiceUnavailable, "internal", "Could not change the code. Try again.")
		return
	}
	rotated, err := s.store.RotateInviteCode(r.Context(), room.ID, user, inside)
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "not_found", "No such room")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not rotate it")
		return
	}
	writeJSON(w, http.StatusOK, toJSON(rotated, true))
}

// admit finds the room somebody is asking for, by its code or, for those who
// may return without one, by its id. A client that has both sends both: it
// cannot know whether the code it came in with has been changed since.
func (s *Server) admit(ctx context.Context, user, code, roomID string) (store.Room, error) {
	if code != "" {
		room, err := s.store.RoomByInviteCode(ctx, code)
		if !errors.Is(err, store.ErrNotFound) || roomID == "" {
			return room, err
		}
	}
	if _, err := uuid.Parse(roomID); err != nil {
		return store.Room{}, store.ErrNotFound
	}
	room, err := s.store.Room(ctx, roomID)
	if err != nil {
		return store.Room{}, err
	}
	if may, err := s.store.MayReturn(ctx, room, user); err != nil {
		return store.Room{}, err
	} else if !may || room.Closed() {
		return store.Room{}, store.ErrNotFound
	}
	return room, nil
}

// join trades an invite code for a ticket to the socket.
//
// This is the only thing that mints a ticket, and it is the only place
// membership is decided. Everything live -- the clock, the position,
// presence -- happens on the connection it points at, not here.
func (s *Server) join(w http.ResponseWriter, r *http.Request) {
	user, ok := caller(r)
	if !ok {
		fail(w, http.StatusUnauthorized, "session_expired", "Who is joining?")
		return
	}
	var body struct {
		InviteCode string `json:"inviteCode"`
		RoomID     string `json:"roomId"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<10)).Decode(&body); err != nil {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "That is not a join")
		return
	}

	if body.InviteCode == "" && body.RoomID == "" {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "An invite code, please")
		return
	}
	room, err := s.admit(r.Context(), user, body.InviteCode, body.RoomID)
	if errors.Is(err, store.ErrNotFound) {
		// A wrong code and a closed room are the same answer. Telling them
		// apart tells a stranger which codes are real.
		fail(w, http.StatusNotFound, "not_found", "No room with that code")
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not join")
		return
	}
	removed, err := s.store.Removed(r.Context(), room.ID, user)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not join")
		return
	}
	if removed {
		// Unlike a wrong code this is said plainly: they hold a real one, so
		// there is nothing to give away, and "no such room" would read as a bug.
		fail(w, http.StatusForbidden, "forbidden", removedFromRoom)
		return
	}
	if len(s.Ticket) == 0 {
		fail(w, http.StatusInternalServerError, "internal", "Rooms are not configured")
		return
	}

	now := s.Now()
	writeJSON(w, http.StatusOK, map[string]any{
		"room":        toJSON(room, room.HostUserID == user),
		"socketUrl":   strings.TrimRight(s.SocketURL, "/") + "/rooms/" + room.ID + "/socket",
		"socketToken": ticket.Mint(s.Ticket, room.ID, user, now),
		"expiresAt":   now.Add(ticket.TTL).UTC().Format(time.RFC3339),
	})
}

// load fetches the room named in the path, answering 404 itself.
func (s *Server) load(w http.ResponseWriter, r *http.Request) (store.Room, error) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		fail(w, http.StatusNotFound, "not_found", "No such room")
		return store.Room{}, store.ErrNotFound
	}
	room, err := s.store.Room(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "not_found", "No such room")
		return store.Room{}, err
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not read that room")
		return store.Room{}, err
	}
	return room, nil
}
