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
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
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
	// When this track was put on. It tells one playing of a track from the next
	// on every pod, which the version does not: that goes up at every pause and
	// starts again when the room is forgotten. No client needs it.
	LoadedAtMs int64 `json:"-"`
}

// Room is one live room. It holds what never changes (who owns it, who may
// queue) and a way to reach what does: the state lives in the Backplane, which
// is in this process or in Redis, and Room does not know which.
//
// What survives a restart is the row in Postgres -- the room exists, its
// members can rejoin, and it starts paused at zero -- and, with Redis, the
// live state too, for as long as somebody keeps it alive (see KeepRoom).
type Room struct {
	ID string
	// The owner: whose room this is, from the stored row. Closing the room and
	// rotating its code are theirs and do not move. Who may *steer playback*
	// is a separate, live question -- see Controller.
	HostUserID string
	// "host_only" or "open". Checked here, on the server, every time --
	// hiding a button is user interface, not authorisation.
	QueuePermission string

	bp  Backplane
	ttl func() time.Duration

	// Commands for this room take turns on this pod. The compare-and-set is
	// for the contest between pods, of which there are as many as replicas;
	// without this it is also a contest between every command on this one,
	// and forty at once cannot all win inside a bounded number of retries.
	cmd sync.Mutex

	mu sync.Mutex
	// The last snapshot successfully read. What State and Controller fall back
	// to when the backplane cannot be reached, so a Redis outage degrades the
	// room to "can look, cannot steer" instead of to an error page.
	last Snapshot
}

// backplaneTimeout bounds every call to the shared state. A room that waits
// for Redis forever is a socket that hangs, which is worse than one that says
// "unavailable".
const backplaneTimeout = 2 * time.Second

func bpContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), backplaneTimeout)
}

// NewRoom is a room on a backplane of its own: one process, nothing shared.
// It is what the state-machine tests use, and it is the same code path the
// hub takes with a LocalBackplane.
func NewRoom(id, hostUserID, permission string) *Room {
	bp := NewLocalBackplane()
	r := newRoom(id, hostUserID, permission, bp, func() time.Duration { return 24 * time.Hour })
	ctx, cancel := bpContext()
	defer cancel()
	_ = bp.InitRoom(ctx, id, hostUserID, r.ttl())
	return r
}

func newRoom(id, hostUserID, permission string, bp Backplane, ttl func() time.Duration) *Room {
	return &Room{
		ID: id, HostUserID: hostUserID, QueuePermission: permission, bp: bp, ttl: ttl,
		last: Snapshot{State: State{Version: 1, Status: Paused}, Controller: hostUserID},
	}
}

// snapshot reads the live room. A room whose shared state has expired is not
// an error: it is created again from the stored row, which is the same reset
// a room that outlived its grace period has always had.
func (r *Room) snapshot() (Snapshot, error) {
	ctx, cancel := bpContext()
	defer cancel()
	snap, err := r.bp.LoadRoom(ctx, r.ID)
	if errors.Is(err, ErrRoomGone) {
		if err = r.bp.InitRoom(ctx, r.ID, r.HostUserID, r.ttl()); err == nil {
			snap, err = r.bp.LoadRoom(ctx, r.ID)
		}
	}
	if err != nil {
		return Snapshot{}, err
	}
	r.mu.Lock()
	r.last = snap
	r.mu.Unlock()
	return snap, nil
}

func (r *Room) lastKnown() Snapshot {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.last
}

// State is where the room is. If the shared state cannot be read it is the
// last thing that could be, which is stale but never invented.
func (r *Room) State() State {
	if snap, err := r.snapshot(); err == nil {
		return snap.State
	}
	return r.lastKnown().State
}

// Controller is whoever may steer playback in a host_only room right now. The
// owner to begin with; Hub.Reconcile moves it when the owner is gone and
// returns it when they are back.
func (r *Room) Controller() string {
	if snap, err := r.snapshot(); err == nil {
		return snap.Controller
	}
	return r.lastKnown().Controller
}

// MayControl is the authorisation rule, in one place so there is one place
// to get it wrong and one place to test.
func (r *Room) MayControl(userID string) bool {
	return r.QueuePermission == "open" || userID == r.Controller()
}

type Command struct {
	Type       string `json:"type"`
	TrackID    string `json:"trackId,omitempty"`
	PositionMs int64  `json:"positionMs,omitempty"`
}

// Apply runs one command and returns the new state, without announcing it.
// The socket uses ApplyPublishing; this is the same thing for callers (the
// tests) that have no one to tell.
func (r *Room) Apply(userID string, cmd Command, nowMs int64) (State, error) {
	return r.ApplyPublishing(userID, cmd, nowMs, nil)
}

// maxSwapAttempts bounds the retry loop. Each lost race means somebody else's
// command landed first, so a handful is plenty; running out means something
// is wrong with the backplane, not that the room is busy.
const maxSwapAttempts = 12

// ApplyPublishing runs one command and, if render is not nil, announces the
// resulting state to the room in the same step that makes it the state (see
// Backplane.SwapState).
//
// Version increments by exactly one per accepted command, whoever sent it and
// however many arrive at once, on however many pods. The mechanism is
// optimistic: read the version, work out the next state, and swap only if the
// version is still what was read. Two conflicting skips in the same
// millisecond are two commands that both read version v; one swaps, the other
// finds v+1, reads again, and applies on top -- both accepted, in an order the
// store decided, with no half-applied state in between.
func (r *Room) ApplyPublishing(userID string, cmd Command, nowMs int64, render func(State) []byte) (State, error) {
	r.cmd.Lock()
	defer r.cmd.Unlock()
	for attempt := range maxSwapAttempts {
		snap, err := r.snapshot()
		if err != nil {
			return State{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		if r.QueuePermission != "open" && userID != snap.Controller {
			return State{}, ErrNotAllowed
		}
		next, changed, err := step(snap.State, cmd, nowMs)
		if err != nil {
			return State{}, err
		}
		if !changed {
			// Say it again anyway. Re-sending an unchanged state costs
			// nothing and puts right a client that missed the first one.
			if render != nil {
				ctx, cancel := bpContext()
				_ = r.bp.Publish(ctx, r.ID, render(snap.State))
				cancel()
			}
			return snap.State, nil
		}
		next.Version = snap.State.Version + 1
		var msg []byte
		if render != nil {
			msg = render(next)
		}
		ctx, cancel := bpContext()
		won, err := r.bp.SwapState(ctx, r.ID, snap.State.Version, next, msg, r.ttl())
		cancel()
		if err != nil && !errors.Is(err, ErrRoomGone) {
			return State{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		if won {
			return next, nil
		}
		// Lost to a command from another pod. Retrying at once is how one
		// busy pod starves another: the winner is already starting its next
		// command, and the loser meets it again, and again. A random pause
		// that grows a little each time breaks the lock-step.
		time.Sleep(rand.N(time.Duration(attempt+1) * time.Millisecond))
	}
	return State{}, fmt.Errorf("%w: lost the race %d times", ErrUnavailable, maxSwapAttempts)
}

// step is the state machine: given where the room is and a command, where it
// goes next, and whether that is a change at all. Pure, so it can be reasoned
// about without a backplane in the way.
func step(cur State, cmd Command, nowMs int64) (State, bool, error) {
	next := cur

	switch cmd.Type {
	case "load":
		if cmd.TrackID == "" {
			return State{}, false, ErrNoTrack
		}
		// A new track always starts paused at its beginning. Loading and
		// playing are separate commands because the client has to buffer
		// between them, and a server that pretends otherwise is a server
		// whose rooms start out of sync.
		next.TrackID = cmd.TrackID
		next.Status = Paused
		next.PositionMs = max(cmd.PositionMs, 0)
		next.StartedAtMs = nowMs
		next.LoadedAtMs = nowMs

	case "play":
		if next.TrackID == "" {
			return State{}, false, ErrNoTrack
		}
		if next.Status == Playing {
			// Already playing. Re-issuing the same state would restart the
			// clock and jerk everyone backwards by the lead.
			return cur, false, nil
		}
		next.Status = Playing
		next.StartedAtMs = nowMs + LeadMs

	case "pause":
		if next.Status == Paused {
			return cur, false, nil
		}
		// Freeze where the room actually is, not where it was told to be.
		next.PositionMs = at(cur, nowMs)
		next.Status = Paused
		next.StartedAtMs = nowMs

	case "seek":
		if next.TrackID == "" {
			return State{}, false, ErrNoTrack
		}
		if cmd.PositionMs < 0 {
			return State{}, false, ErrBadCommand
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
		return State{}, false, ErrBadCommand
	}

	return next, true, nil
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

// Clock is the server's millisecond clock, and the one every pod shares.
//
// This was a monotonic clock counting from the process starting, chosen
// because `time.Now()` can step when NTP corrects it and a room whose clock
// jumps backwards tells every client to seek. That was right while one
// process was the only reader. It is wrong for two: see NowMs for what
// replaced it and what it costs.
type Clock struct{}

func NewClock() *Clock { return &Clock{} }

// NowMs is the shared clock: Unix milliseconds.
//
// It used to count from this process starting, which is monotonic and
// cannot be compared with any other process's. With a second pod that stops
// being acceptable: StartedAtMs is written by whichever pod took the command
// and read by clients of every pod, so all pods have to mean the same instant
// by the same number. The price is that the pods are only as agreed as their
// wall clocks, which is what NTP is for, and that a step in the host's clock
// is a step in the room's. Clients re-estimate their offset every few seconds
// and drop old samples, so they follow it.
func (c *Clock) NowMs() int64 { return time.Now().UnixMilli() }
