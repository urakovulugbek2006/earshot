package rooms

import (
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
	clock *Clock

	mu    sync.RWMutex
	rooms map[string]*liveRoom
}

type liveRoom struct {
	room    *Room
	members map[*Conn]struct{}
}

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

// send never blocks. A full buffer means this client has not read 32
// messages, which at the rate a room produces them means it is gone.
func (c *Conn) send(msg []byte) {
	select {
	case c.Out <- msg:
	default:
		c.Close()
	}
}

func NewHub(clock *Clock) *Hub {
	return &Hub{clock: clock, rooms: map[string]*liveRoom{}}
}

func (h *Hub) NowMs() int64 { return h.clock.NowMs() }

// Room returns the live room, creating it from the stored row if this is
// the first person through the door. A room with nobody in it holds no
// position worth keeping, so it is simply absent until someone arrives.
func (h *Hub) Room(id, hostUserID, permission string) *Room {
	h.mu.Lock()
	defer h.mu.Unlock()
	if live, ok := h.rooms[id]; ok {
		return live.room
	}
	live := &liveRoom{room: NewRoom(id, hostUserID, permission), members: map[*Conn]struct{}{}}
	h.rooms[id] = live
	return live.room
}

func (h *Hub) Join(roomID string, c *Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if live, ok := h.rooms[roomID]; ok {
		live.members[c] = struct{}{}
	}
}

// Leave forgets a connection, and forgets the room itself once the last one
// goes. Keeping it would leak a room per room ever opened; dropping it
// means a room that empties and refills starts paused at zero, which is
// both correct and what anybody would expect.
func (h *Hub) Leave(roomID string, c *Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	live, ok := h.rooms[roomID]
	if !ok {
		return
	}
	delete(live.members, c)
	c.Close()
	if len(live.members) == 0 {
		delete(h.rooms, roomID)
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
		c.send(msg)
	}
}

// Members is presence: who is in the room now. Distinct people, because one
// person with a phone and a laptop is one listener.
func (h *Hub) Members(roomID string) []string {
	h.mu.RLock()
	defer h.mu.RUnlock()
	live, ok := h.rooms[roomID]
	if !ok {
		return nil
	}
	seen := map[string]struct{}{}
	out := make([]string, 0, len(live.members))
	for c := range live.members {
		if _, dup := seen[c.UserID]; dup {
			continue
		}
		seen[c.UserID] = struct{}{}
		out = append(out, c.UserID)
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
