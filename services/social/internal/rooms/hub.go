package rooms

import (
	"context"
	"sync"
	"time"
)

// Hub holds the live rooms and the connections in them.
//
// One process today, so a map and a mutex. The design (docs/04) puts state
// in Redis with PUBLISH for fanout once there is a second pod, and this
// type is the seam: Send and Broadcast are the only two things the socket
// layer knows how to do, and both become a Redis call without the socket
// layer noticing.
type Hub struct {
	clock   *Clock
	metrics *Metrics
	// How long an empty room is kept. EmptyRoomGrace, except in tests,
	// which would otherwise have to wait a minute to watch a sweep happen.
	// Set it before the hub is in use; nothing reads it under a lock.
	Grace time.Duration
	// How long somebody whose connection dropped stays in the member list.
	// PresenceGrace, except in tests, for the same reason as Grace.
	PresenceGrace time.Duration

	mu    sync.RWMutex
	rooms map[string]*liveRoom
}

type liveRoom struct {
	room    *Room
	members map[*Conn]struct{}
	// When the last member left, on the hub's clock, and whether it has.
	// Two fields rather than a zero sentinel: the clock counts from this
	// process starting, so zero is a real timestamp for the first
	// millisecond of a run, and a room that emptied then would never be
	// swept. A test caught exactly that.
	empty   bool
	emptyAt int64
	// People whose last connection dropped without saying goodbye, and when,
	// on the hub's clock. Still listed by Members until PresenceGrace passes.
	away map[string]int64
	// When each present person first arrived, on the hub's clock. It survives
	// a blink (the person is still "away", not gone), which is what makes
	// "longest present" mean the same thing before and after a reconnect.
	since map[string]int64
}

// EmptyRoomGrace is how long an empty room is kept before it is forgotten.
//
// Without it, a room with one listener in it is destroyed the instant their
// Wi-Fi hiccups, and the reconnect two seconds later lands in a brand new
// room: paused, at zero, version 1. That is the single worst thing a sync
// service can do to somebody on a train. With it, the reconnect finds the
// same room object, the same version, and the music keeps playing.
//
// A minute is long enough for a tunnel and short enough that an abandoned
// room is not held for an afternoon.
const EmptyRoomGrace = 60 * time.Second

// PresenceGrace is how long a dropped listener stays in the member list.
//
// The room's own grace keeps the room; this keeps the *person*. Without it a
// Wi-Fi blink shows everybody else "left" and then "joined" two seconds later,
// which reads as someone walking out and back in. docs/04 asks for thirty
// seconds of "reconnecting" rather than "gone", and the client backoff caps
// at ten, so a few failed attempts fit well inside it.
//
// The price is that somebody whose battery dies is listed for thirty seconds
// after they stopped hearing anything. A clean close skips the wait entirely
// (see Leave), so only the cases that cannot be told from a blink pay it.
const PresenceGrace = 30 * time.Second

// Conn is one browser. The socket layer owns the actual connection; this is
// the part the hub needs: who it is, and somewhere to put a message.
//
// Out is buffered and a slow reader is dropped rather than waited for. A
// fanout that blocks on the slowest member makes one bad network everyone's
// problem, which is the opposite of what a room is for.
type Conn struct {
	UserID string
	Out    chan []byte

	closeOnce sync.Once
	closed    chan struct{}
}

func NewConn(userID string) *Conn {
	return &Conn{UserID: userID, Out: make(chan []byte, 32), closed: make(chan struct{})}
}

func (c *Conn) Close() {
	c.closeOnce.Do(func() { close(c.closed) })
}

func (c *Conn) Closed() <-chan struct{} { return c.closed }

// send never blocks, and reports whether the message got as far as the
// buffer. A full buffer means this client has not read 32 messages, which at
// the rate a room produces them means it is gone.
func (c *Conn) send(msg []byte) bool {
	select {
	case c.Out <- msg:
		return true
	default:
		c.Close()
		return false
	}
}

// NewHub builds the hub. m may be nil, which means "do not export
// anything" rather than "crash on the first connection".
func NewHub(clock *Clock, m *Metrics) *Hub {
	if m == nil {
		m = NewMetrics(nil)
	}
	return &Hub{
		clock: clock, metrics: m, Grace: EmptyRoomGrace, PresenceGrace: PresenceGrace,
		rooms: map[string]*liveRoom{},
	}
}

func (h *Hub) NowMs() int64 { return h.clock.NowMs() }

// Metrics is what the socket layer records into. Exposed rather than passed
// separately so there is one of them and no way to wire up a second.
func (h *Hub) Metrics() *Metrics { return h.metrics }

// Room returns the live room, creating it from the stored row if this is
// the first person through the door. A room with nobody in it holds no
// position worth keeping, so it is simply absent until someone arrives.
func (h *Hub) Room(id, hostUserID, permission string) *Room {
	h.mu.Lock()
	defer h.mu.Unlock()
	if live, ok := h.rooms[id]; ok {
		// Re-occupied, so it is no longer a candidate for sweeping.
		live.empty = false
		return live.room
	}
	live := &liveRoom{
		room: NewRoom(id, hostUserID, permission), members: map[*Conn]struct{}{},
		away: map[string]int64{}, since: map[string]int64{},
	}
	h.rooms[id] = live
	h.metrics.Rooms.Set(float64(len(h.rooms)))
	return live.room
}

func (h *Hub) Join(roomID string, c *Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if live, ok := h.rooms[roomID]; ok {
		live.members[c] = struct{}{}
		live.empty = false
		// Back, so no longer "away". Also what makes a reconnect invisible:
		// the list the room saw before the blink is the list it sees after.
		delete(live.away, c.UserID)
		if _, known := live.since[c.UserID]; !known {
			live.since[c.UserID] = h.clock.NowMs()
		}
		h.metrics.Connections.Inc()
	}
}

// Leave forgets a connection. The room itself is kept for EmptyRoomGrace
// after the last member goes, and Sweep is what actually forgets it.
//
// This used to delete the room immediately, which is tidy and wrong: a solo
// listener who loses their connection for three seconds would come back to a
// room reset to paused-at-zero. Holding it costs one small struct per room
// per minute; dropping it costs the feature.
func (h *Hub) Leave(roomID string, c *Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.remove(roomID, c, false)
}

// Drop is Leave for a connection that vanished rather than said goodbye: no
// close frame, a read that timed out, a write that failed. From here that is
// indistinguishable from a blink, so the person stays in Members for
// PresenceGrace unless another of their connections is still open. A
// connection that did close properly goes through Leave and is believed.
func (h *Hub) Drop(roomID string, c *Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.remove(roomID, c, true)
}

// remove is the shared half of Leave and Drop; the caller holds the lock.
func (h *Hub) remove(roomID string, c *Conn, hold bool) {
	live, ok := h.rooms[roomID]
	if !ok {
		return
	}
	_, was := live.members[c]
	if was {
		h.metrics.Connections.Dec()
	}
	delete(live.members, c)
	c.Close()
	if was && hold && !live.has(c.UserID) {
		live.away[c.UserID] = h.clock.NowMs()
	}
	if was && !hold && !live.has(c.UserID) {
		delete(live.since, c.UserID)
	}
	if len(live.members) == 0 {
		live.empty = true
		live.emptyAt = h.clock.NowMs()
	}
}

// has reports whether the person still has a connection open.
func (l *liveRoom) has(userID string) bool {
	for c := range l.members {
		if c.UserID == userID {
			return true
		}
	}
	return false
}

// Reconcile decides who may steer, from who is actually here, and reports it
// and whether that changed. Called when somebody arrives or leaves and when a
// presence grace runs out -- never on a timer of its own.
//
//   - The owner, if present, always holds the controls. A migrated host is a
//     stand-in, and the person whose room it is gets it back by returning.
//   - Otherwise the current controller keeps them while they count as present,
//     which includes the presence grace. A network blink is not an abdication.
//   - Otherwise the person who has been connected longest, ties broken by id so
//     the answer does not depend on map order. Only somebody with a live
//     connection can be chosen: handing the room to a person who is
//     mid-blink would be handing it to nobody.
//   - With nobody connected the controller stays where it was.
func (h *Hub) Reconcile(roomID string) (controller string, changed bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	live, ok := h.rooms[roomID]
	if !ok {
		return "", false
	}
	cutoff := h.clock.NowMs() - h.PresenceGrace.Milliseconds()
	connected := map[string]bool{}
	for c := range live.members {
		connected[c.UserID] = true
	}
	present := func(u string) bool {
		if connected[u] {
			return true
		}
		at, ok := live.away[u]
		return ok && at > cutoff
	}
	// Nothing else forgets the seniority of somebody who blinked out and
	// never came back.
	for u := range live.since {
		if !present(u) {
			delete(live.since, u)
		}
	}

	cur := live.room.Controller()
	want := cur
	switch {
	case present(live.room.HostUserID):
		want = live.room.HostUserID
	case present(cur):
		// Keeps it.
	default:
		best, bestAt := "", int64(0)
		for u := range connected {
			at := live.since[u]
			if best == "" || at < bestAt || (at == bestAt && u < best) {
				best, bestAt = u, at
			}
		}
		if best != "" {
			want = best
		}
	}
	return want, live.room.setController(want)
}

// Controller is who may steer the room right now, for announcing it.
func (h *Hub) Controller(roomID string) string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	if live, ok := h.rooms[roomID]; ok {
		return live.room.Controller()
	}
	return ""
}

// Sweep forgets rooms that have been empty for longer than the grace period.
// Returns how many it dropped, which is what the test asserts on.
func (h *Hub) Sweep() int {
	cutoff := h.clock.NowMs() - h.Grace.Milliseconds()
	h.mu.Lock()
	defer h.mu.Unlock()
	dropped := 0
	presenceCutoff := h.clock.NowMs() - h.PresenceGrace.Milliseconds()
	for id, live := range h.rooms {
		// Nothing else removes an expired entry, so without this a room that
		// people keep dropping out of grows a map entry per person for ever.
		for u, at := range live.away {
			if at <= presenceCutoff {
				delete(live.away, u)
			}
		}
		if len(live.members) == 0 && live.empty && live.emptyAt <= cutoff {
			delete(h.rooms, id)
			dropped++
		}
	}
	if dropped > 0 {
		h.metrics.Rooms.Set(float64(len(h.rooms)))
	}
	return dropped
}

// Janitor runs Sweep until ctx is cancelled. Twice per grace period, so a
// room is forgotten between one and one and a half minutes after emptying --
// close enough for something whose only job is to stop a map growing.
func (h *Hub) Janitor(ctx context.Context) {
	every := h.Grace / 2
	if every <= 0 {
		every = EmptyRoomGrace / 2
	}
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			h.Sweep()
		}
	}
}

func (h *Hub) Broadcast(roomID string, msg []byte) {
	h.mu.RLock()
	live, ok := h.rooms[roomID]
	if !ok {
		h.mu.RUnlock()
		return
	}
	// Copied under the read lock and sent outside it: sending holds no
	// lock, so one wedged client cannot stop the rest of the room.
	members := make([]*Conn, 0, len(live.members))
	for c := range live.members {
		members = append(members, c)
	}
	h.mu.RUnlock()

	for _, c := range members {
		if !c.send(msg) {
			// Dropped for not reading. Counted, because "a few clients are
			// being disconnected" and "every client is being disconnected"
			// look identical in a log and nothing alike on a graph.
			h.metrics.SlowClients.Inc()
		}
	}
}

// Members is presence: who is in the room now. Distinct people, because one
// person with a phone and a laptop is one listener. People whose connection
// dropped inside PresenceGrace are still listed -- see Drop.
func (h *Hub) Members(roomID string) []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	live, ok := h.rooms[roomID]
	if !ok {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(live.members)+len(live.away))
	for c := range live.members {
		if _, dup := seen[c.UserID]; dup {
			continue
		}
		seen[c.UserID] = struct{}{}
		out = append(out, c.UserID)
	}
	cutoff := h.clock.NowMs() - h.PresenceGrace.Milliseconds()
	for u, at := range live.away {
		if at <= cutoff {
			continue
		}
		if _, dup := seen[u]; dup {
			continue
		}
		seen[u] = struct{}{}
		out = append(out, u)
	}
	return out
}

func (h *Hub) RoomCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.rooms)
}

// HeartbeatEvery is how often a client is expected to say something. The
// socket layer closes a connection that has been silent for twice this --
// a browser that is gone does not send a close frame, and a room full of
// ghosts is worse than an empty one.
const HeartbeatEvery = 15 * time.Second
