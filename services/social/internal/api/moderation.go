package api

import (
	"net/http"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/services/social/internal/store"
)

const removedFromRoom = "The host removed you from this room."

// owned is the room in the path, if the caller is its owner. The stored owner
// and not whoever holds the controls: a stand-in is chosen by having been there
// longest, which is no reason to let them put people out.
func (s *Server) owned(w http.ResponseWriter, r *http.Request) (store.Room, bool) {
	user, ok := caller(r)
	if !ok {
		fail(w, http.StatusUnauthorized, "session_expired", "Who is asking?")
		return store.Room{}, false
	}
	room, err := s.load(w, r)
	if err != nil {
		return store.Room{}, false
	}
	if room.HostUserID != user {
		fail(w, http.StatusForbidden, "forbidden", "Only the host decides who may be here")
		return store.Room{}, false
	}
	return room, true
}

// removePerson puts somebody out and keeps them out. Written down first: the
// other way round, a client that reconnects at once is back before the row is.
func (s *Server) removePerson(w http.ResponseWriter, r *http.Request) {
	room, ok := s.owned(w, r)
	if !ok {
		return
	}
	person, err := uuid.Parse(r.PathValue("user"))
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", "No such person")
		return
	}
	if person.String() == room.HostUserID {
		fail(w, http.StatusUnprocessableEntity, "validation_failed", "That is you. Close the room instead")
		return
	}
	if err := s.store.RemovePerson(r.Context(), room.ID, person.String()); err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not remove them")
		return
	}
	s.hub.Expel(room.ID, person.String())
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) readmitPerson(w http.ResponseWriter, r *http.Request) {
	room, ok := s.owned(w, r)
	if !ok {
		return
	}
	person, err := uuid.Parse(r.PathValue("user"))
	if err != nil {
		fail(w, http.StatusNotFound, "not_found", "No such person")
		return
	}
	if err := s.store.ReadmitPerson(r.Context(), room.ID, person.String()); err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not let them back in")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) removedPeople(w http.ResponseWriter, r *http.Request) {
	room, ok := s.owned(w, r)
	if !ok {
		return
	}
	people, err := s.store.RemovedPeople(r.Context(), room.ID)
	if err != nil {
		fail(w, http.StatusInternalServerError, "internal", "Could not read that list")
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"userIds": people})
}
