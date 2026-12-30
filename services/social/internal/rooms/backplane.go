package rooms

import (
	"context"
	"errors"
	"sort"
	"time"
)

// ErrRoomGone means the shared state for a room has expired or never existed.
// Room treats it as "start again from the stored row", which is exactly what
// a room that outlived its grace period always did.
var ErrRoomGone = errors.New("rooms: no such live room")

// ErrUnavailable means the shared state could not be reached or kept losing
// races. The command is refused rather than half-applied: the caller can say
// "try again", which is true, where "forbidden" would not be.
var ErrUnavailable = errors.New("rooms: the shared room state is unavailable")

// Snapshot is everything about a live room that is not static: what is
// playing, and who may steer it.
type Snapshot struct {
	State      State
	Controller string
}

// PresenceEntry is one pod's account of one person in one room. Several pods
// can hold an entry for the same person (two tabs, or a reconnect that landed
// elsewhere), and the room's view of them is the union.
type PresenceEntry struct {
	Pod  string
	User string
	// When this pod first saw them, on the shared clock. It is kept across a
	// blink, which is what makes "longest present" mean the same thing before
	// and after a reconnect.
	Since int64
	// Zero while connected here; otherwise when the connection dropped without
	// saying goodbye, so the entry can be honoured for PresenceGrace.
	Away int64
}

// Peer is another pod, at the moment it stopped answering or came back.
type Peer struct {
	Pod   string
	Alive bool
	// When it was last heard from, on the shared clock. For a pod that has
	// gone, that is when its people lost their connections, as near as
	// anybody can know.
	LastSeenMs int64
}

// Backplane is everything that has to be shared for two pods to host one
// room: the state, the fan-out, and who is present.
//
// There are two implementations. LocalBackplane keeps it all in memory, which
// is a single pod and what the service did before it had a second one;
// RedisBackplane is the same contract over Redis. The contract tests run
// against both, so "works on one pod" and "works on two" are the same claim.
//
// Hub never calls these while holding its own lock. LocalBackplane delivers
// published messages while holding *its* lock (that is what keeps their order
// equal to version order), so the two locks must never be taken the other way
// round.
type Backplane interface {
	// Attach says where messages published for a room are to be delivered:
	// the connections this pod holds. Called once, before use. peer is told
	// when another pod dies or returns, because a pod that has died is the
	// one thing nobody is left to announce; it must not block.
	Attach(deliver func(roomID string, msg []byte), peer func(Peer))

	// InitRoom creates the live room if there is none, and refreshes it if
	// there is. The owner becomes the first controller.
	InitRoom(ctx context.Context, roomID, owner string, ttl time.Duration) error
	LoadRoom(ctx context.Context, roomID string) (Snapshot, error)
	// SwapState is compare-and-set on the version: it replaces the state only
	// if the stored version is still expect, and reports whether it did. When
	// msg is not nil it is published to the room *in the same step*, because
	// that is the only way the order messages arrive in can be the order the
	// versions were won in.
	SwapState(ctx context.Context, roomID string, expect int64, next State, msg []byte, ttl time.Duration) (bool, error)
	SetController(ctx context.Context, roomID, user string) (changed bool, err error)
	// KeepRoom is what a pod does for a room it still has people in, so that
	// the room outlives its grace period only when it is actually empty.
	KeepRoom(ctx context.Context, roomID string, ttl time.Duration) error

	// Spend uses one of somebody's limit actions per window, and reports
	// whether they had one. A refusal costs nothing, so that trying again too
	// early does not put off the moment it works.
	Spend(ctx context.Context, roomID, user string, atMs int64, limit int, window time.Duration) (bool, error)

	// Publish delivers msg to every pod's local members of the room,
	// including this one's. Delivery happens by way of the Attach callback.
	Publish(ctx context.Context, roomID string, msg []byte) error
	// Subscribe returns when the subscription is in effect: whatever is
	// published after that is delivered.
	Subscribe(ctx context.Context, roomID string) error
	Unsubscribe(ctx context.Context, roomID string) error

	// SetPresence records this pod's view of one person. Connected, atMs is
	// since when they have been in the room, which the caller works out from
	// every pod's entries: the pod they were on before knows it and this one
	// does not. Not connected, atMs is when the connection dropped, and the
	// Since already recorded is kept. ClearPresence is a clean goodbye.
	SetPresence(ctx context.Context, roomID, user string, connected bool, atMs int64, ttl time.Duration) error
	ClearPresence(ctx context.Context, roomID, user string) error
	// ForgetPerson is ClearPresence on behalf of every pod.
	ForgetPerson(ctx context.Context, roomID, user string) error
	// Presence is every pod's entries, not just this one's. The connections of
	// a pod that has stopped answering are reported as dropped at the moment
	// it was last heard from, which is what happened to them: its people are
	// reconnecting elsewhere, and get the same grace as anybody else who is.
	Presence(ctx context.Context, roomID string) ([]PresenceEntry, error)

	Close() error
}

// presenceView is the room's account of who is here, worked out from every
// pod's entries. It is a pure function of its inputs, which is why it can be
// tested without a server.
type presenceView struct {
	// Has a live connection somewhere.
	connected map[string]bool
	// Connected, or dropped inside the grace period and so still counted.
	present map[string]bool
	// The earliest arrival among the entries that count.
	since map[string]int64
}

func viewOf(entries []PresenceEntry, nowMs int64, grace time.Duration) presenceView {
	v := presenceView{
		connected: map[string]bool{}, present: map[string]bool{}, since: map[string]int64{},
	}
	cutoff := nowMs - grace.Milliseconds()
	for _, e := range entries {
		switch {
		case e.Away == 0:
			v.connected[e.User] = true
		case e.Away > cutoff:
			// Dropped, but recently enough to be a blink.
		default:
			continue
		}
		v.present[e.User] = true
		if at, ok := v.since[e.User]; !ok || e.Since < at {
			v.since[e.User] = e.Since
		}
	}
	return v
}

// ordered lists everybody who counts, longest present first and ties broken
// by id, so that the member list is the same on every pod and on every call
// rather than whatever order a map happened to be walked in.
func (v presenceView) ordered() []string {
	out := make([]string, 0, len(v.present))
	for u := range v.present {
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := v.since[out[i]], v.since[out[j]]
		if a != b {
			return a < b
		}
		return out[i] < out[j]
	})
	return out
}

// oldestConnected is who inherits the controls: the longest-present person
// who actually has a connection. Somebody mid-blink cannot be handed a room,
// and handing it to them would be handing it to nobody.
func (v presenceView) oldestConnected() string {
	best, bestAt := "", int64(0)
	for u := range v.connected {
		at := v.since[u]
		if best == "" || at < bestAt || (at == bestAt && u < best) {
			best, bestAt = u, at
		}
	}
	return best
}
