package rooms

import (
	"bytes"
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Hub holds the connections this pod has, and is where the room service meets
// the rest of the fleet.
//
// What is local is the sockets: a *Conn is a browser connected to this
// process and nothing else can write to it. Everything that must be agreed
// between pods -- the room's state, who is present, where a message goes --
// lives behind the Backplane, which is memory with one pod and Redis with
// several. The socket layer sees the same four verbs either way: arrive,
// leave, who is here, say something to the room.
type Hub struct {
	clock   *Clock
	metrics *Metrics
	bp      Backplane
	// How long an empty room is kept. EmptyRoomGrace, except in tests,
	// which would otherwise have to wait a minute to watch a sweep happen.
	// Set it before the hub is in use; nothing reads it under a lock.
	Grace time.Duration
	// How long somebody whose connection dropped stays in the member list.
	// PresenceGrace, except in tests, for the same reason as Grace.
	PresenceGrace time.Duration

	mu    sync.RWMutex
	rooms map[string]*liveRoom
	// See OnPeerPresence.
	peerPresence func(roomID string)
}

// liveRoom is this pod's side of a room: the connections it holds. The room's
// state is not here, because another pod may be the one that changes it.
type liveRoom struct {
	room    *Room
	members map[*Conn]struct{}
	// When the last local member left, on the shared clock, and whether it
	// has. Two fields rather than a zero sentinel, because a sentinel is a
	// value that something eventually legitimately holds.
	empty   bool
	emptyAt int64
}

// has reports whether somebody on this pod is connected as that person.
func (l *liveRoom) has(userID string) bool {
	for c := range l.members {
		if c.UserID == userID {
			return true
		}
	}
	return false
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
	expelled  atomic.Bool
}

func NewConn(userID string) *Conn {
	return &Conn{UserID: userID, Out: make(chan []byte, 32), closed: make(chan struct{})}
}

func (c *Conn) Close() {
	c.closeOnce.Do(func() { close(c.closed) })
}

// Expelled reports whether this was closed because the person was put out of
// the room. They are not coming back, so they get no presence grace.
func (c *Conn) Expelled() bool { return c.expelled.Load() }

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

// NewHub builds a hub for one process: the whole backplane in memory. m may be
// nil, which means "do not export anything" rather than "crash on the first
// connection".
func NewHub(clock *Clock, m *Metrics) *Hub {
	return NewHubWith(clock, m, NewLocalBackplane())
}

// NewHubWith builds a hub on a backplane of the caller's choosing, which is
// how a second pod is added: the same hub, a different backplane.
func NewHubWith(clock *Clock, m *Metrics, bp Backplane) *Hub {
	if m == nil {
		m = NewMetrics(nil)
	}
	h := &Hub{
		clock: clock, metrics: m, bp: bp,
		Grace: EmptyRoomGrace, PresenceGrace: PresenceGrace,
		rooms: map[string]*liveRoom{},
	}
	bp.Attach(h.deliver, h.peerChanged)
	return h
}

// OnPeerPresence says what to do about a room whose member list has changed
// with nobody on this pod having done anything: another pod died, or its
// people have not come back since, or somebody was put out. Every pod notices for itself, so what it says
// should go to its own connections (Tell) and not to the fleet.
func (h *Hub) OnPeerPresence(announce func(roomID string)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.peerPresence = announce
}

// peerChanged makes the announcements a dead pod cannot: the two it would have
// made for a connection that dropped, that its people are out of touch, and,
// when their grace runs out, that they have gone. One that comes back (it was
// only cut off from Redis) needs just the first, which then says the opposite.
func (h *Hub) peerChanged(p Peer) {
	h.mu.RLock()
	grace := h.PresenceGrace
	h.mu.RUnlock()
	go h.reannounce(p.Pod)
	if !p.Alive {
		left := time.Duration(p.LastSeenMs+grace.Milliseconds()-h.NowMs()) * time.Millisecond
		time.AfterFunc(max(0, left)+50*time.Millisecond, func() { h.reannounce(p.Pod) })
	}
}

// reannounce goes over this pod's occupied rooms and announces the ones that
// pod had anybody in. The rest have not changed, and a pod's death should not
// cost every room in the building a message.
func (h *Hub) reannounce(pod string) {
	h.mu.RLock()
	announce := h.peerPresence
	h.mu.RUnlock()
	if announce == nil {
		return
	}
	for _, id := range h.occupied() {
		ctx, cancel := bpContext()
		entries, err := h.bp.Presence(ctx, id)
		cancel()
		if err != nil {
			h.bpFailed("presence", err)
			continue
		}
		if slices.ContainsFunc(entries, func(e PresenceEntry) bool { return e.Pod == pod }) {
			announce(id)
		}
	}
}

// occupied is the rooms somebody on this pod is in.
func (h *Hub) occupied() []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	var ids []string
	for id, live := range h.rooms {
		if len(live.members) > 0 {
			ids = append(ids, id)
		}
	}
	return ids
}

func (h *Hub) NowMs() int64 { return h.clock.NowMs() }

// Metrics is what the socket layer records into. Exposed rather than passed
// separately so there is one of them and no way to wire up a second.
func (h *Hub) Metrics() *Metrics { return h.metrics }

// roomTTL is how long the shared state of a room survives with nobody
// keeping it alive: a grace period and a half, so that a pod refreshing it
// every half a grace period always gets there in time. The floor is for tests
// that shrink Grace to milliseconds: a TTL shorter than a Redis round trip is
// a room that expires before it has been written.
func (h *Hub) roomTTL() time.Duration {
	return max(h.Grace+h.Grace/2, 2*time.Second)
}

// bpFailed records that the shared state misbehaved, by what was being done.
// Counted rather than only logged: "Redis is slow" is a rate, and a rate is
// what an alert is made of.
func (h *Hub) bpFailed(op string, err error) {
	if err != nil {
		h.metrics.BackplaneErrors.WithLabelValues(op).Inc()
	}
}

// Room returns the live room, creating it from the stored row if this is
// the first person through the door -- on this pod. The shared state is
// created if no pod has made it yet, and found if one has.
func (h *Hub) Room(id, hostUserID, permission string) *Room {
	h.mu.Lock()
	if live, ok := h.rooms[id]; ok {
		// Re-occupied, so it is no longer a candidate for sweeping.
		live.empty = false
		room := live.room
		h.mu.Unlock()
		return room
	}
	h.mu.Unlock()

	// Outside the lock: this talks to Redis, and nothing else in the hub
	// should wait for it.
	room := newRoom(id, hostUserID, permission, h.bp, h.roomTTL)
	ctx, cancel := bpContext()
	h.bpFailed("init", h.bp.InitRoom(ctx, id, hostUserID, h.roomTTL()))
	h.bpFailed("subscribe", h.bp.Subscribe(ctx, id))
	cancel()

	h.mu.Lock()
	defer h.mu.Unlock()
	if live, ok := h.rooms[id]; ok {
		// Somebody else on this pod got there first; use theirs.
		live.empty = false
		return live.room
	}
	h.rooms[id] = &liveRoom{room: room, members: map[*Conn]struct{}{}}
	h.metrics.Rooms.Set(float64(len(h.rooms)))
	return room
}

func (h *Hub) setPresence(roomID, user string, connected bool, atMs int64) {
	ctx, cancel := bpContext()
	defer cancel()
	h.bpFailed("presence", h.bp.SetPresence(ctx, roomID, user, connected, atMs, h.roomTTL()))
}

// sinceWhen is how long somebody arriving has already been here: since now,
// unless the room still counts them as present, from another tab or from
// before a blink. Asked of every pod, because a reconnect lands on whichever
// one the balancer picks, and that one has never heard of them.
func (h *Hub) sinceWhen(roomID, user string) int64 {
	ctx, cancel := bpContext()
	defer cancel()
	now := h.NowMs()
	entries, err := h.bp.Presence(ctx, roomID)
	h.bpFailed("presence", err)
	if at, ok := viewOf(entries, now, h.PresenceGrace).since[user]; ok {
		return at
	}
	return now
}

func (h *Hub) Join(roomID string, c *Conn) {
	h.mu.Lock()
	live, ok := h.rooms[roomID]
	if ok {
		live.members[c] = struct{}{}
		live.empty = false
		h.metrics.Connections.Inc()
	}
	h.mu.Unlock()
	if ok {
		// Back, so no longer "away". Also what makes a reconnect invisible:
		// the list the room saw before the blink is the list it sees after.
		h.setPresence(roomID, c.UserID, true, h.sinceWhen(roomID, c.UserID))
	}
}

// Leave forgets a connection that said goodbye. The room itself is kept for
// EmptyRoomGrace after the last member goes, and Sweep is what actually
// forgets it.
//
// This used to delete the room immediately, which is tidy and wrong: a solo
// listener who loses their connection for three seconds would come back to a
// room reset to paused-at-zero. Holding it costs one small struct per room
// per minute; dropping it costs the feature.
func (h *Hub) Leave(roomID string, c *Conn) {
	h.remove(roomID, c, false)
}

// Drop is Leave for a connection that vanished rather than said goodbye: no
// close frame, a read that timed out, a write that failed. From here that is
// indistinguishable from a blink, so the person stays in Members for
// PresenceGrace unless another of their connections is still open. A
// connection that did close properly goes through Leave and is believed.
func (h *Hub) Drop(roomID string, c *Conn) {
	h.remove(roomID, c, true)
}

// remove is the shared half of Leave and Drop.
func (h *Hub) remove(roomID string, c *Conn, hold bool) {
	h.mu.Lock()
	live, ok := h.rooms[roomID]
	if !ok {
		h.mu.Unlock()
		return
	}
	_, was := live.members[c]
	if was {
		h.metrics.Connections.Dec()
	}
	delete(live.members, c)
	c.Close()
	if len(live.members) == 0 {
		live.empty = true
		live.emptyAt = h.clock.NowMs()
	}
	// Only the person's *last* connection on this pod changes what this pod
	// says about them. Whether they are still present on another pod is not
	// this pod's to decide: the room's view is the union.
	last := was && !live.has(c.UserID)
	h.mu.Unlock()

	if !last {
		return
	}
	if hold {
		h.setPresence(roomID, c.UserID, false, h.NowMs())
		return
	}
	ctx, cancel := bpContext()
	defer cancel()
	h.bpFailed("presence", h.bp.ClearPresence(ctx, roomID, c.UserID))
}

// presence is every pod's entries for the room. If the shared state cannot be
// reached it is this pod's own connections, so a Redis outage shrinks the
// member list to the people here rather than emptying it.
func (h *Hub) presence(roomID string) (presenceView, bool) {
	h.mu.RLock()
	live, ok := h.rooms[roomID]
	if !ok {
		h.mu.RUnlock()
		return presenceView{}, false
	}
	local := make([]PresenceEntry, 0, len(live.members))
	for c := range live.members {
		local = append(local, PresenceEntry{User: c.UserID})
	}
	h.mu.RUnlock()

	ctx, cancel := bpContext()
	defer cancel()
	entries, err := h.bp.Presence(ctx, roomID)
	if err != nil {
		h.bpFailed("presence", err)
		entries = local
	}
	return viewOf(entries, h.NowMs(), h.PresenceGrace), true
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
//
// "Present" means present on any pod. A pod that judged by its own sockets
// alone would see an owner connected elsewhere as absent, and take their
// room away.
func (h *Hub) Reconcile(roomID string) (controller string, changed bool) {
	view, ok := h.presence(roomID)
	if !ok {
		return "", false
	}
	h.mu.RLock()
	room := h.rooms[roomID].room
	h.mu.RUnlock()

	snap, err := room.snapshot()
	if err != nil {
		h.bpFailed("load", err)
		return room.lastKnown().Controller, false
	}
	cur := snap.Controller
	want := cur
	switch {
	case view.present[room.HostUserID]:
		want = room.HostUserID
	case view.present[cur]:
		// Keeps it.
	default:
		if best := view.oldestConnected(); best != "" {
			want = best
		}
	}
	if want == cur {
		return cur, false
	}
	ctx, cancel := bpContext()
	defer cancel()
	changed, err = h.bp.SetController(ctx, roomID, want)
	h.bpFailed("controller", err)
	return want, changed
}

// Controller is who may steer the room right now, for announcing it.
func (h *Hub) Controller(roomID string) string {
	h.mu.RLock()
	live, ok := h.rooms[roomID]
	h.mu.RUnlock()
	if !ok {
		return ""
	}
	return live.room.Controller()
}

// Sweep forgets this pod's rooms that have been empty for longer than the
// grace period. Returns how many it dropped, which is what the test asserts
// on. The shared state is not touched: it expires on its own once no pod is
// keeping it alive, and a pod that forgets a room another pod still has
// people in has forgotten nothing that matters.
func (h *Hub) Sweep() int {
	cutoff := h.clock.NowMs() - h.Grace.Milliseconds()
	h.mu.Lock()
	var gone []string
	for id, live := range h.rooms {
		if len(live.members) == 0 && live.empty && live.emptyAt <= cutoff {
			delete(h.rooms, id)
			gone = append(gone, id)
		}
	}
	if len(gone) > 0 {
		h.metrics.Rooms.Set(float64(len(h.rooms)))
	}
	h.mu.Unlock()

	for _, id := range gone {
		ctx, cancel := bpContext()
		h.bpFailed("unsubscribe", h.bp.Unsubscribe(ctx, id))
		cancel()
	}
	return len(gone)
}

// keepAlive tells the shared state which rooms still have somebody in them
// on this pod. A room expires when *no* pod does that, which is the empty
// room's grace period expressed as a TTL (ADR-0023).
func (h *Hub) keepAlive() {
	for _, id := range h.occupied() {
		ctx, cancel := bpContext()
		h.bpFailed("keepalive", h.bp.KeepRoom(ctx, id, h.roomTTL()))
		cancel()
	}
}

// Janitor sweeps and keeps rooms alive until ctx is cancelled. Twice per
// grace period, so a room is forgotten between one and one and a half
// minutes after emptying -- close enough for something whose only job is to
// stop a map growing.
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
			h.keepAlive()
			h.Sweep()
		}
	}
}

// Broadcast says something to everybody in the room, on every pod. If the
// shared fan-out is down it still reaches the people on this pod: a room
// that goes silent for everyone because Redis blinked is worse than one that
// is briefly split by pod.
func (h *Hub) Broadcast(roomID string, msg []byte) {
	ctx, cancel := bpContext()
	defer cancel()
	if err := h.bp.Publish(ctx, roomID, msg); err != nil {
		h.bpFailed("publish", err)
		h.deliver(roomID, msg)
	}
}

// expelPrefix marks a message to the pods rather than to the people. A NUL,
// which no JSON starts with, so nothing a client is sent can be taken for one.
const expelPrefix = "\x00expel:"

// Expel closes every connection somebody has to the room, on every pod, and
// takes them off the member list. Keeping them out is the caller's business:
// this knows about connections, not about who is allowed one.
func (h *Hub) Expel(roomID, userID string) {
	ctx, cancel := bpContext()
	defer cancel()
	// Every pod's account of them, first: the pod they were on may be dead, or
	// be holding their place because they dropped a moment ago.
	h.bpFailed("presence", h.bp.ForgetPerson(ctx, roomID, userID))
	h.Broadcast(roomID, []byte(expelPrefix+userID))
}

// expel is this pod's part of Expel.
func (h *Hub) expel(roomID, userID string, members []*Conn) {
	for _, c := range members {
		if c.UserID == userID {
			c.expelled.Store(true)
			c.Close()
		}
	}
	h.mu.RLock()
	announce := h.peerPresence
	h.mu.RUnlock()
	if announce != nil {
		// Not from here: this runs inside the backplane's delivery, and the
		// announcement asks the backplane who is present.
		go announce(roomID)
	}
}

// Tell says something to the people in the room on this pod only, for news
// that every pod works out for itself.
func (h *Hub) Tell(roomID string, msg []byte) { h.deliver(roomID, msg) }

// deliver puts a message on this pod's connections for the room. It is what
// the backplane calls, for messages published by any pod including this one.
func (h *Hub) deliver(roomID string, msg []byte) {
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

	if userID, ok := bytes.CutPrefix(msg, []byte(expelPrefix)); ok {
		h.expel(roomID, string(userID), members)
		return
	}
	for _, c := range members {
		if !c.send(msg) {
			// Dropped for not reading. Counted, because "a few clients are
			// being disconnected" and "every client is being disconnected"
			// look identical in a log and nothing alike on a graph.
			h.metrics.SlowClients.Inc()
		}
	}
}

// Members is presence: who is in the room now, on any pod. Distinct people,
// because one person with a phone and a laptop is one listener, and in the
// order they arrived, so the list is the same on every pod. People whose
// connection dropped inside PresenceGrace are still listed -- see Drop.
func (h *Hub) Members(roomID string) []string {
	members, _ := h.Who(roomID)
	return members
}

// Who is Members, and which of them have no connection just now. One call, so
// that the two lists are of the same moment: read separately, somebody could
// be away from a room they are not in.
func (h *Hub) Who(roomID string) (members, away []string) {
	view, ok := h.presence(roomID)
	if !ok {
		return nil, nil
	}
	members = view.ordered()
	for _, u := range members {
		if !view.connected[u] {
			away = append(away, u)
		}
	}
	return members, away
}

// Present is everybody in the room whichever pod they are on, asked of the
// shared state and nothing else. Who answers with whatever this pod knows when
// that is out of reach, which is right for a member list and wrong for a
// decision about who gets to stay.
func (h *Hub) Present(roomID string) ([]string, error) {
	ctx, cancel := bpContext()
	defer cancel()
	entries, err := h.bp.Presence(ctx, roomID)
	if err != nil {
		h.bpFailed("presence", err)
		return nil, err
	}
	return viewOf(entries, h.NowMs(), h.PresenceGrace).ordered(), nil
}

// How often one person may steer one room, over all their tabs and every pod.
// Every accepted command makes every client in the room re-seek, so this is
// about everybody else's ears more than the server's load.
const (
	CommandLimit  = 10
	CommandWindow = 10 * time.Second
)

// MaySteer counts one command against somebody's allowance, and reports
// whether there was any left.
func (h *Hub) MaySteer(roomID, userID string) bool {
	ctx, cancel := bpContext()
	defer cancel()
	ok, err := h.bp.Spend(ctx, roomID, userID, h.NowMs(), CommandLimit, CommandWindow)
	h.bpFailed("spend", err)
	// Unanswered is not a refusal. The command needs the same store, and says
	// what is actually wrong when it fails.
	return ok || err != nil
}

func (h *Hub) RoomCount() int {
	h.mu.RLock()
	defer h.mu.RUnlock()
	return len(h.rooms)
}

// Close lets go of the backplane.
func (h *Hub) Close() error { return h.bp.Close() }

// HeartbeatEvery is how often a client is expected to say something. The
// socket layer closes a connection that has been silent for twice this --
// a browser that is gone does not send a close frame, and a room full of
// ghosts is worse than an empty one.
const HeartbeatEvery = 15 * time.Second
