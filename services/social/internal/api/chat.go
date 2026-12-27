package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/services/social/internal/rooms"
	"github.com/urakovulugbek2006/earshot/services/social/internal/store"
)

const (
	// The column's own check constraint; refusing it here is what turns a
	// database error into a sentence.
	chatMaxLength = 2000
	// How much of the conversation somebody arriving is shown. Sent again on
	// every reconnect, which is how a client learns what it missed: it already
	// has most of it, and drops what it has by id.
	chatHistory = 50
)

type chatLine struct {
	ID     string `json:"id"`
	Author string `json:"author"`
	Body   string `json:"body"`
	AtMs   int64  `json:"atMs"`
	// The words are gone and this is what is left of the line.
	Removed bool `json:"removed,omitempty"`
}

func chatFrame(messages ...store.Message) outbound {
	out := outbound{Type: "chat"}
	for _, m := range messages {
		out.Messages = append(out.Messages, chatLine{
			ID: m.ID, Author: m.Author, Body: m.Body, AtMs: m.At.UnixMilli(), Removed: m.Removed,
		})
	}
	return out
}

// chat is one connection's half of the conversation: it sends the history,
// then stores and passes on what arrives, in the order it arrived.
//
// It has a goroutine of its own because the read loop also answers clock
// pings, and a ping that waits behind an insert comes back with a round trip
// that is not the network's. Somebody typing must not cost the room its sync.
//
// It outlives the connection by whatever is still queued: a person who says
// "gotta go" and closes the tab has said it.
func (s *Server) chat(roomID, userID string, conn *rooms.Conn, in <-chan inbound) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	recent, err := s.store.RecentMessages(ctx, roomID, chatHistory)
	cancel()
	switch {
	case err != nil:
		s.tell(conn, outbound{Type: "error", Code: "unavailable", Detail: "The earlier chat could not be loaded."})
	case len(recent) > 0:
		s.tell(conn, chatFrame(recent...))
	}
	for msg := range in {
		if msg.Type == "unsay" {
			s.unsay(roomID, userID, conn, msg)
			continue
		}
		s.say(roomID, userID, conn, msg)
	}
}

// unsay takes a line back, for everybody. It goes through the same queue as
// saying one, so a line and its removal cannot overtake each other.
func (s *Server) unsay(roomID, userID string, conn *rooms.Conn, msg inbound) {
	id, err := uuid.Parse(msg.ID)
	if err != nil {
		s.refuseChat(conn, msg.ID, "bad_command", "which message?")
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	gone, err := s.store.RemoveMessage(ctx, roomID, id.String(), userID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		s.refuseChat(conn, msg.ID, "forbidden", "That message is not yours to remove.")
	case err != nil:
		s.refuseChat(conn, msg.ID, "unavailable", "That could not be removed.")
	default:
		s.hub.Metrics().Chat.WithLabelValues("removed").Inc()
		s.sayToRoom(roomID, gone)
	}
}

func (s *Server) sayToRoom(roomID string, m store.Message) {
	frame := chatFrame(m)
	frame.ServerNowMs = s.hub.NowMs()
	if data, err := json.Marshal(frame); err == nil {
		s.hub.Broadcast(roomID, data)
	}
}

func (s *Server) say(roomID, userID string, conn *rooms.Conn, msg inbound) {
	count := s.hub.Metrics().Chat
	refuse := func(outcome, code, detail string) {
		count.WithLabelValues(outcome).Inc()
		s.refuseChat(conn, msg.ID, code, detail)
	}

	body := strings.TrimSpace(msg.Body)
	switch id, err := uuid.Parse(msg.ID); {
	case err != nil:
		refuse("refused", "bad_command", "a chat message needs a uuid")
		return
	case body == "" || strings.ContainsRune(body, 0): // Postgres text cannot hold a NUL
		refuse("refused", "chat_invalid", "There is nothing in that message.")
		return
	case utf8.RuneCountInString(body) > chatMaxLength:
		refuse("refused", "chat_invalid", fmt.Sprintf("That is over %d characters.", chatMaxLength))
		return
	default:
		// In the one spelling the database will hand back.
		msg.ID = id.String()
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stored, fresh, err := s.store.AddMessage(ctx, roomID, msg.ID, userID, body)
	switch {
	case errors.Is(err, store.ErrTooFast):
		refuse("too_fast", "chat_too_fast", chatTooFast)
	case errors.Is(err, store.ErrTaken):
		refuse("refused", "bad_command", "that message id is taken")
	case errors.Is(err, store.ErrNotFound):
		refuse("refused", "room_closed", "That room is no longer open.")
	case errors.Is(err, store.ErrRemoved):
		refuse("refused", "forbidden", removedFromRoom)
	case err != nil:
		refuse("failed", "unavailable", "That could not be saved.")
	case !fresh:
		// Only the sender: the room heard it the first time, and repeating it
		// to everybody on request would be a way round the rate limit.
		count.WithLabelValues("repeated").Inc()
		s.tell(conn, chatFrame(stored))
	default:
		count.WithLabelValues("sent").Inc()
		// Stored first, then said. The other way round, a message everybody
		// read could be missing for the next person to arrive.
		s.sayToRoom(roomID, stored)
	}
}

var chatTooFast = fmt.Sprintf("That is more than %d messages in a minute.", store.ChatLimit)

func (s *Server) refuseChat(conn *rooms.Conn, id, code, detail string) {
	s.tell(conn, outbound{Type: "error", Code: code, Detail: detail, Ref: id})
}
