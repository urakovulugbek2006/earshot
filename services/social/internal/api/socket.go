package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/coder/websocket"

	"github.com/urakovulugbek2006/earshot/pkg/plays"
	"github.com/urakovulugbek2006/earshot/pkg/ticket"
	"github.com/urakovulugbek2006/earshot/pkg/web"
	"github.com/urakovulugbek2006/earshot/services/social/internal/rooms"
	"github.com/urakovulugbek2006/earshot/services/social/internal/store"
)

// What the server sends. One envelope with a type, because a client that
// has to guess what arrived is a client that will guess wrong.
type outbound struct {
	Type    string       `json:"type"`
	State   *rooms.State `json:"state,omitempty"`
	Members []string     `json:"members,omitempty"`
	// Those of Members whose connection dropped and who have not been given up
	// on yet. A subset, not a list of its own: a client that ignores this
	// still shows the right people.
	Away []string `json:"away,omitempty"`
	// Who may steer right now. It is the owner until they are gone, then the
	// longest-present member (Hub.Reconcile). Sent with every member list so
	// that a client which missed one change is put right by the next
	// announcement, rather than needing a message type of its own to be lost.
	Host string `json:"host,omitempty"`
	You  string `json:"you,omitempty"`
	// Clock handshake: the client's own t0 handed back, and the server's
	// time at the moment of the reply.
	T0 float64 `json:"t0,omitempty"`
	T1 int64   `json:"t1,omitempty"`
	// Sent with every message, so a client can sanity-check its offset
	// without a round trip.
	ServerNowMs int64  `json:"serverNowMs,omitempty"`
	Code        string `json:"code,omitempty"`
	Detail      string `json:"detail,omitempty"`
	// On a snapshot: this client arrived knowing the version it is being
	// sent, so nothing happened while it was away. It can carry on playing
	// instead of re-running the buffer barrier.
	Resumed bool `json:"resumed,omitempty"`
	// Chat, oldest first: one line as it is said, or the recent ones on
	// arrival.
	Messages []chatLine `json:"messages,omitempty"`
	// On an error about a chat message: which one.
	Ref string `json:"ref,omitempty"`
}

type inbound struct {
	Type       string  `json:"type"`
	TrackID    string  `json:"trackId,omitempty"`
	PositionMs int64   `json:"positionMs,omitempty"`
	T0         float64 `json:"t0,omitempty"`
	// Folded into the heartbeat the client already sends: how far out it
	// measured itself, how long its round trip is, and what it did about it.
	// Pointers because a heartbeat without a report must not be recorded as
	// a report of zero drift -- that would be a histogram that improves the
	// worse the clients behave.
	DriftMs *float64 `json:"driftMs,omitempty"`
	RTTMs   *float64 `json:"rttMs,omitempty"`
	Action  string   `json:"action,omitempty"`
	// How long this client took to get a new track playable. Its own pointer
	// for the same reason as DriftMs: absent is not zero.
	ReadyMs *float64 `json:"readyMs,omitempty"`
	// A chat message: the client's own id for it, and what it says. With
	// "unsay", the id of the one to take back.
	ID   string `json:"id,omitempty"`
	Body string `json:"body,omitempty"`
}

// socket is the live half of a room.
//
// The ticket is checked before anything else happens, and it is checked
// against the room in the path -- a valid ticket for another room opens
// nothing here.
func (s *Server) socket(w http.ResponseWriter, r *http.Request) {
	roomID := r.PathValue("id")
	if len(s.Ticket) == 0 {
		http.Error(w, "rooms are not configured", http.StatusInternalServerError)
		return
	}
	userID, err := ticket.Check(s.Ticket, roomID, r.URL.Query().Get("ticket"), s.Now())
	if err != nil {
		// Before the upgrade, so the browser sees a status rather than a
		// socket that opens and immediately closes.
		http.Error(w, "no", http.StatusUnauthorized)
		return
	}
	stored, err := s.store.Room(r.Context(), roomID)
	if err != nil || stored.Closed() {
		http.Error(w, "no such room", http.StatusNotFound)
		return
	}

	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// The browser connects from the app's origin, which in production
		// is a different host from this service. The ticket is what
		// authorises the connection, not the Origin header -- but the
		// check is still named here rather than silently disabled.
		OriginPatterns: s.AllowedOrigins,
	})
	if err != nil {
		return
	}
	defer ws.CloseNow() //nolint:errcheck

	room := s.hub.Room(roomID, stored.HostUserID, stored.QueuePermission)
	metrics := s.hub.Metrics()
	conn := rooms.NewConn(userID)
	s.hub.Join(roomID, conn)
	// Whether the browser said goodbye. A close frame is somebody leaving on
	// purpose -- a closed tab, the page's own close() -- and is believed at
	// once. Anything else (a cut connection, a read that timed out, a write
	// that failed) cannot be told from a blink in the network, and is held
	// for the presence grace so that a reconnect two seconds later is not
	// shown to the room as a departure and an arrival.
	said := false
	// Leave first, announce second, in one defer. Two separate defers run
	// last-registered-first, which announced the member list while this
	// connection was still in it -- so the room was never told anybody
	// had gone.
	defer func() {
		if said || conn.Expelled() {
			s.hub.Leave(roomID, conn)
			s.announcePresence(roomID)
			return
		}
		s.hub.Drop(roomID, conn)
		// Said twice: now, that they are out of touch, and once the grace has
		// run out, that they have gone. A reconnect in between makes the second
		// a no-op repeat of a list the room already has, which is cheaper than
		// tracking and cancelling timers.
		s.announcePresence(roomID)
		time.AfterFunc(s.hub.PresenceGrace+50*time.Millisecond, func() { s.announcePresence(roomID) })
	}()

	// Asked after joining and not before. A ticket outlives its minting by a
	// minute, so somebody just removed may still hold one; and asked earlier,
	// a removal between the question and the join would be seen by neither.
	if removed, err := s.store.Removed(r.Context(), roomID, userID); err != nil || removed {
		said = removed
		return
	}

	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()

	// The writer is a goroutine of its own so that a slow client blocks
	// nothing: the hub drops into a buffer, this drains it.
	//
	// When it stops, so does the connection. Left open, a client the hub has
	// given up on would go on sending heartbeats and never hear another word.
	go func() {
		defer cancel()
		for {
			select {
			case <-ctx.Done():
				return
			case <-conn.Closed():
				return
			case msg := <-conn.Out:
				// A write that takes five seconds is a client that is gone.
				wctx, done := context.WithTimeout(ctx, 5*time.Second)
				err := ws.Write(wctx, websocket.MessageText, msg)
				done()
				if err != nil {
					return
				}
			}
		}
	}()

	// Everything the new arrival needs in one message: where the room is,
	// who is here, who they are, and what time it is.
	//
	// A client that is coming back says which version it last saw. If the
	// room is still on that version, nothing happened while it was away and
	// it is told so -- a dropped socket then costs nothing audible, because
	// the audio element never stopped and does not need to be re-seeked. The
	// server trusts the number for nothing except this hint: it sends the
	// full state regardless, so a client that lies about its version gets
	// corrected by the same message everyone else gets.
	// Before the snapshot, so the person arriving is told the truth about who
	// holds the controls rather than whatever the last departure left behind.
	s.hub.Reconcile(roomID)
	state := room.State()
	last, hadLast := lastVersion(r)
	resumed := hadLast && last == state.Version
	metrics.Joins.WithLabelValues(joinKind(hadLast, resumed)).Inc()
	members, away := s.hub.Who(roomID)
	s.tell(conn, outbound{
		Type: "snapshot", State: &state, Members: members, Away: away,
		Host: room.Controller(),
		You:  userID, ServerNowMs: s.hub.NowMs(), Resumed: resumed,
	})
	s.announcePresence(roomID)

	// As deep as the rate limit, so that only somebody over it can fill it.
	chatter := make(chan inbound, store.ChatLimit)
	defer close(chatter)
	go s.chat(roomID, userID, conn, chatter)

	listen := rooms.Listen{After: s.PlayAfter}

	for {
		// A browser that is gone sends no close frame, so silence is the
		// only signal. Twice the heartbeat interval, then the connection
		// is reaped rather than left to haunt the member list.
		rctx, done := context.WithTimeout(ctx, 2*rooms.HeartbeatEvery)
		_, data, err := ws.Read(rctx)
		done()
		if err != nil {
			said = websocket.CloseStatus(err) != -1
			return
		}

		var msg inbound
		if err := json.Unmarshal(data, &msg); err != nil {
			s.tell(conn, outbound{Type: "error", Code: "malformed", Detail: "not json"})
			continue
		}

		switch msg.Type {
		case "ping":
			// Half of the clock handshake. The client works out the offset;
			// the server only says when it saw this.
			s.tell(conn, outbound{Type: "pong", T0: msg.T0, T1: s.hub.NowMs()})

		case "heartbeat":
			// Says "still here", and carries the client's own measurements
			// if it has any. The server cannot measure drift itself -- the
			// thing being measured happens in two browsers -- so this is the
			// only path by which the product's central claim becomes a
			// number somebody can graph.
			if msg.DriftMs != nil {
				rtt := 0.0
				if msg.RTTMs != nil {
					rtt = *msg.RTTMs
				}
				metrics.ObserveReport(*msg.DriftMs, rtt, msg.Action)
			}
			if msg.ReadyMs != nil {
				metrics.ObserveReady(*msg.ReadyMs)
			}
			// A client measures its drift only while it is making a sound.
			now := room.State()
			if listen.Heard(now, msg.DriftMs != nil, s.hub.NowMs()) && web.IsUUID(now.TrackID) {
				// Not noted is tried again at the next one.
				if s.store.NotePlay(ctx, plays.Event{
					ID: rooms.PlayID(roomID, userID, now), UserID: userID, TrackID: now.TrackID,
					RoomID: roomID, HeardAt: s.Now(),
				}) == nil {
					listen.Noted()
				}
			}

		case "chat", "unsay":
			select {
			case chatter <- msg:
			default:
				metrics.Chat.WithLabelValues("too_fast").Inc()
				s.refuseChat(conn, msg.ID, "chat_too_fast", chatTooFast)
			}

		case "load", "play", "pause", "seek":
			if !s.hub.MaySteer(roomID, userID) {
				metrics.Commands.WithLabelValues(msg.Type, "too_fast").Inc()
				s.tell(conn, outbound{Type: "error", Code: "commands_too_fast", Detail: commandsTooFast})
				continue
			}
			// To everyone, including the sender: the server's version of
			// events is the only one, and a client that applied its own
			// command optimistically has to be corrected by the same
			// message as everybody else. The announcement is made by the
			// same step that makes the state true, not afterwards -- two
			// commands won on two pods in the same millisecond would
			// otherwise be announced in whichever order the scheduler liked.
			_, err := room.ApplyPublishing(userID, rooms.Command{
				Type: msg.Type, TrackID: msg.TrackID, PositionMs: msg.PositionMs,
			}, s.hub.NowMs(), s.stateMessage)
			if err != nil {
				metrics.Commands.WithLabelValues(msg.Type, "rejected").Inc()
				s.tell(conn, outbound{Type: "error", Code: codeFor(err), Detail: err.Error()})
				continue
			}
			metrics.Commands.WithLabelValues(msg.Type, "accepted").Inc()

		default:
			metrics.Commands.WithLabelValues("unknown", "rejected").Inc()
			s.tell(conn, outbound{Type: "error", Code: "unknown_command", Detail: msg.Type})
		}
	}
}

var commandsTooFast = fmt.Sprintf("That is more than %d changes in %.0f seconds. Wait a moment.",
	rooms.CommandLimit, rooms.CommandWindow.Seconds())

// lastVersion reads the version a returning client says it has. Absent,
// empty, negative or not a number all mean "I am new here", which is the
// safe reading: the worst a wrong answer causes is a snapshot applied in
// full, which is what a first connection does anyway.
func lastVersion(r *http.Request) (int64, bool) {
	raw := r.URL.Query().Get("last_version")
	if raw == "" {
		return 0, false
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return 0, false
	}
	return v, true
}

func joinKind(hadLast, resumed bool) string {
	switch {
	case !hadLast:
		return "fresh"
	case resumed:
		return "current"
	default:
		return "stale"
	}
}

func codeFor(err error) string {
	switch {
	case errors.Is(err, rooms.ErrNotAllowed):
		return "forbidden"
	case errors.Is(err, rooms.ErrNoTrack):
		return "nothing_loaded"
	case errors.Is(err, rooms.ErrUnavailable):
		// Not the user's doing, and worth retrying: say so, rather than
		// letting it read as a refusal.
		return "unavailable"
	default:
		return "bad_command"
	}
}

func (s *Server) tell(c *rooms.Conn, msg outbound) {
	if msg.ServerNowMs == 0 && msg.Type != "pong" {
		msg.ServerNowMs = s.hub.NowMs()
	}
	data, err := json.Marshal(msg)
	if err != nil {
		return
	}
	select {
	case c.Out <- data:
	default:
		c.Close()
	}
}

// stateMessage is the announcement of a new state. nil on a marshalling
// failure, which publishes nothing rather than something malformed.
func (s *Server) stateMessage(state rooms.State) []byte {
	data, err := json.Marshal(outbound{Type: "state", State: &state, ServerNowMs: s.hub.NowMs()})
	if err != nil {
		return nil
	}
	return data
}

func (s *Server) announcePresence(roomID string) {
	s.announced.announce(roomID, func() int {
		msg, people := s.membersMessage(roomID)
		if msg != nil {
			s.hub.Broadcast(roomID, msg)
		}
		return people
	})
}

// membersMessage says who is here and who holds the controls, in that order
// of work: the controller is recomputed first, because whether somebody
// arrived, left or blinked is exactly what decides it. And how many are here.
func (s *Server) membersMessage(roomID string) ([]byte, int) {
	s.hub.Reconcile(roomID)
	members, away := s.hub.Who(roomID)
	data, err := json.Marshal(outbound{
		Type: "members", Members: members, Away: away,
		Host: s.hub.Controller(roomID), ServerNowMs: s.hub.NowMs(),
	})
	if err != nil {
		return nil, len(members)
	}
	return data, len(members)
}
