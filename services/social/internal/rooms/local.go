package rooms

import (
	"context"
	"sync"
	"time"
)

// LocalBackplane is the whole backplane inside one process: what the service
// was before it had a second pod, now behind the same interface the Redis one
// implements.
type LocalBackplane struct {
	// Overridable so a test can watch a room expire without waiting for it.
	now func() time.Time

	mu      sync.Mutex
	deliver func(roomID string, msg []byte)
	rooms   map[string]*localRoom
}

type localRoom struct {
	snap     Snapshot
	expires  time.Time
	presence map[string]PresenceEntry
	// When each person's last few commands were, oldest first.
	spent map[string][]int64
}

const localPod = "local"

func NewLocalBackplane() *LocalBackplane {
	return &LocalBackplane{now: time.Now, rooms: map[string]*localRoom{}}
}

// Attach ignores peer: there are no others to lose.
func (l *LocalBackplane) Attach(deliver func(roomID string, msg []byte), _ func(Peer)) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.deliver = deliver
}

// live returns the room if it is still inside its time to live. Expiry is
// lazy, which is observably the same as Redis's: nobody can tell the
// difference between "deleted a moment ago" and "about to be".
func (l *LocalBackplane) live(roomID string) *localRoom {
	r, ok := l.rooms[roomID]
	if !ok {
		return nil
	}
	if !l.now().Before(r.expires) {
		delete(l.rooms, roomID)
		return nil
	}
	return r
}

func (l *LocalBackplane) InitRoom(_ context.Context, roomID, owner string, ttl time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.live(roomID)
	if r == nil {
		r = &localRoom{
			snap:     Snapshot{State: State{Version: 1, Status: Paused}, Controller: owner},
			presence: map[string]PresenceEntry{},
			spent:    map[string][]int64{},
		}
		l.rooms[roomID] = r
	}
	r.expires = l.now().Add(ttl)
	return nil
}

func (l *LocalBackplane) LoadRoom(_ context.Context, roomID string) (Snapshot, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.live(roomID)
	if r == nil {
		return Snapshot{}, ErrRoomGone
	}
	return r.snap, nil
}

func (l *LocalBackplane) SwapState(_ context.Context, roomID string, expect int64, next State, msg []byte, ttl time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.live(roomID)
	if r == nil {
		return false, ErrRoomGone
	}
	if r.snap.State.Version != expect {
		return false, nil
	}
	r.snap.State = next
	r.expires = l.now().Add(ttl)
	// Delivered with the lock held, so two commands that both win cannot have
	// their messages cross. Safe because delivery only ever does non-blocking
	// sends and never calls back in.
	if msg != nil && l.deliver != nil {
		l.deliver(roomID, msg)
	}
	return true, nil
}

func (l *LocalBackplane) SetController(_ context.Context, roomID, user string) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.live(roomID)
	if r == nil {
		return false, ErrRoomGone
	}
	if r.snap.Controller == user {
		return false, nil
	}
	r.snap.Controller = user
	return true, nil
}

func (l *LocalBackplane) KeepRoom(_ context.Context, roomID string, ttl time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.live(roomID); r != nil {
		r.expires = l.now().Add(ttl)
	}
	return nil
}

func (l *LocalBackplane) Publish(_ context.Context, roomID string, msg []byte) error {
	l.mu.Lock()
	deliver := l.deliver
	l.mu.Unlock()
	if deliver != nil {
		deliver(roomID, msg)
	}
	return nil
}

// Subscribing is meaningless in one process: everything published is already
// where it is going.
func (l *LocalBackplane) Subscribe(context.Context, string) error   { return nil }
func (l *LocalBackplane) Unsubscribe(context.Context, string) error { return nil }

func (l *LocalBackplane) SetPresence(_ context.Context, roomID, user string, connected bool, atMs int64, _ time.Duration) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.live(roomID)
	if r == nil {
		return ErrRoomGone
	}
	e, ok := r.presence[user]
	if !ok || connected {
		e = PresenceEntry{Pod: localPod, User: user, Since: atMs}
	}
	if !connected {
		e.Away = atMs
	}
	r.presence[user] = e
	return nil
}

func (l *LocalBackplane) ClearPresence(_ context.Context, roomID, user string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if r := l.live(roomID); r != nil {
		delete(r.presence, user)
	}
	return nil
}

func (l *LocalBackplane) ForgetPerson(ctx context.Context, roomID, user string) error {
	return l.ClearPresence(ctx, roomID, user)
}

func (l *LocalBackplane) Spend(_ context.Context, roomID, user string, atMs int64, limit int, window time.Duration) (bool, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.live(roomID)
	if r == nil {
		return false, ErrRoomGone
	}
	spent := r.spent[user]
	if len(spent) >= limit {
		if atMs-spent[len(spent)-limit] < window.Milliseconds() {
			return false, nil
		}
		spent = spent[len(spent)-limit+1:]
	}
	r.spent[user] = append(spent, atMs)
	return true, nil
}

func (l *LocalBackplane) Presence(_ context.Context, roomID string) ([]PresenceEntry, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	r := l.live(roomID)
	if r == nil {
		return nil, nil
	}
	out := make([]PresenceEntry, 0, len(r.presence))
	for _, e := range r.presence {
		out = append(out, e)
	}
	return out, nil
}

func (l *LocalBackplane) Close() error { return nil }
