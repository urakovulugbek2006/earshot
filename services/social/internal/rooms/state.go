// Package rooms holds what a room is doing right now, and decides who may
// change it.
//
// The server owns the clock. The alternative -- the host's browser is the
// source of truth -- fails three ways: the room dies when the host closes
// their laptop, the host's buffering stalls everybody, and two conflicting
// commands have no arbiter. So every client derives its own target position
// from state the server publishes, and is never told where to be:
//
//	playing: target = PositionMs + (serverNow - StartedAtMs)
//	paused:  target = PositionMs
//
// That one formula is the whole feature. Note what it does not need: any
// per-client message at all once the state is known. A room can sit silent
// for ten minutes and stay in sync.
package rooms

import (
	"errors"
	"sync"
	"time"
)

type Status string

const (
	Paused  Status = "paused"
	Playing Status = "playing"
)

// LeadMs is the buffer barrier: a play command starts the room a moment in
// the future, so every client has time to load and seek before the instant
// that matters. Starting "now" means the fast client plays while the slow
// one is still fetching its first segment.
//
// 1500 ms is a starting value, not a measurement. Clients now report how long
// a new track took to become playable, as earshot_room_ready_seconds. Replace
// this with that histogram's p95 once it holds samples from real networks;
// loopback samples (tens of milliseconds) say nothing about a phone on 4G.
const LeadMs int64 = 1500

var (
	ErrNotAllowed = errors.New("rooms: not your room to control")
	ErrNoTrack    = errors.New("rooms: nothing is loaded")
	ErrBadCommand = errors.New("rooms: unknown command")
)

// State is what every member is told, and the only thing they need.
type State struct {
	Version int64  `json:"version"`
	TrackID string `json:"trackId,omitempty"`
	Status  Status `json:"status"`
	// Where the track is at StartedAtMs. While paused, where it simply is.
	PositionMs int64 `json:"positionMs"`
	// On the server's own monotonic clock -- the one clients estimate with
	// the ping handshake. It may be in the future: that is the lead.
	StartedAtMs int64 `json:"startedAtMs"`
}

// Room is the live state of one room. Everything here is in memory and dies
// with the process, which is correct: a room nobody is connected to has no
// position worth keeping. What survives a restart is the row in Postgres --
// the room exists, its members can rejoin, and it starts paused at zero.
//
// With more than one pod this moves to Redis, with a Lua compare-and-set on
// Version and PUBLISH for fanout (docs/04). The seam is this type: nothing
// outside it knows where the state lives.
type Room struct {
	ID string
	// The owner: whose room this is, from the stored row. Closing the room and
	// rotating its code are theirs and do not move. Who may *steer playback*
	// is a separate, live question -- see Controller.
	HostUserID string
	// "host_only" or "open". Checked here, on the server, every time --
	// hiding a button is user interface, not authorisation.
	QueuePermission string

	mu    sync.Mutex
	state State
	// Who may steer, in a host_only room. The owner to begin with; Hub.Reconcile
	// moves it when the owner is gone and returns it when they are back. In
	// memory only, like the rest of the live room: a restart starts it with the
	// owner again, which is the same reset the playback state gets.
	controller string
}

func NewRoom(id, hostUserID, permission string) *Room {
	return &Room{
		ID: id, HostUserID: hostUserID, QueuePermission: permission,
		state: State{Version: 1, Status: Paused}, controller: hostUserID,
	}
}

func (r *Room) State() State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.state
}

// MayControl is the authorisation rule, in one place so there is one place
// to get it wrong and one place to test.
func (r *Room) MayControl(userID string) bool {
	return r.QueuePermission == "open" || userID == r.Controller()
}

// Controller is whoever may steer playback in a host_only room right now.
func (r *Room) Controller() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.controller
}

// setController reports whether it changed anything. Version is deliberately
// not touched: who holds the controls is not part of what everybody is
// playing, and bumping it would make every client re-apply a state that has
// not changed.
func (r *Room) setController(userID string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.controller == userID {
		return false
	}
	r.controller = userID
	return true
}

type Command struct {
	Type       string `json:"type"`
	TrackID    string `json:"trackId,omitempty"`
	PositionMs int64  `json:"positionMs,omitempty"`
}

// Apply runs one command and returns the new state.
//
// Version increments by exactly one per accepted command, whoever sent it
// and however many arrive at once: the lock makes two conflicting skips in
// the same millisecond into one winner and one loser, not two half-applied
// changes.
func (r *Room) Apply(userID string, cmd Command, nowMs int64) (State, error) {
	if !r.MayControl(userID) {
		return State{}, ErrNotAllowed
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	next := r.state

	switch cmd.Type {
	case "load":
		if cmd.TrackID == "" {
			return State{}, ErrNoTrack
		}
		// A new track always starts paused at its beginning. Loading and
		// playing are separate commands because the client has to buffer
		// between them, and a server that pretends otherwise is a server
		// whose rooms start out of sync.
		next.TrackID = cmd.TrackID
		next.Status = Paused
		next.PositionMs = max(cmd.PositionMs, 0)
		next.StartedAtMs = nowMs

	case "play":
		if next.TrackID == "" {
			return State{}, ErrNoTrack
		}
		if next.Status == Playing {
			// Already playing. Re-issuing the same state would restart the
			// clock and jerk everyone backwards by the lead.
			return next, nil
		}
		next.Status = Playing
		next.StartedAtMs = nowMs + LeadMs

	case "pause":
		if next.Status == Paused {
			return next, nil
		}
		// Freeze where the room actually is, not where it was told to be.
		next.PositionMs = at(r.state, nowMs)
		next.Status = Paused
		next.StartedAtMs = nowMs

	case "seek":
		if next.TrackID == "" {
			return State{}, ErrNoTrack
		}
		if cmd.PositionMs < 0 {
			return State{}, ErrBadCommand
		}
		next.PositionMs = cmd.PositionMs
		// Seeking while playing keeps playing, and takes the lead again:
		// everyone has to find the new position before it counts.
		if next.Status == Playing {
			next.StartedAtMs = nowMs + LeadMs
		} else {
			next.StartedAtMs = nowMs
		}

	default:
		return State{}, ErrBadCommand
	}

	next.Version = r.state.Version + 1
	r.state = next
	return next, nil
}

// at is the clients' formula, on the server, used wherever the server needs
// to know where the room is -- pausing, mainly. Written once so the two
// cannot drift apart.
func at(s State, nowMs int64) int64 {
	if s.Status != Playing {
		return s.PositionMs
	}
	elapsed := nowMs - s.StartedAtMs
	if elapsed < 0 {
		// Still inside the lead: the track has not started yet.
		return s.PositionMs
	}
	return s.PositionMs + elapsed
}

// PositionAt is `at` for callers outside this file (tests, mostly: the
// clients do this arithmetic themselves, which is the point).
func PositionAt(s State, nowMs int64) int64 { return at(s, nowMs) }

// Clock is the server's own monotonic millisecond clock.
//
// Monotonic, not wall clock: `time.Now()` steps when NTP corrects it, and a
// room whose clock jumps backwards tells every client to seek. Since the
// zero point is this process starting, it means nothing outside one run --
// which is fine, because nothing outside one run uses it.
type Clock struct{ epoch time.Time }

func NewClock() *Clock { return &Clock{epoch: time.Now()} }

func (c *Clock) NowMs() int64 { return int64(time.Since(c.epoch) / time.Millisecond) }
