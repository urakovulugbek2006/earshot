package rooms_test

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/services/social/internal/rooms"
)

// pods is a fleet of hubs over one Redis, which is what "more than one
// replica" means to the code.
func pods(t *testing.T, n int) []*rooms.Hub {
	t.Helper()
	f := newFleet(t)
	hubs := make([]*rooms.Hub, n)
	for i := range hubs {
		hubs[i] = rooms.NewHubWith(rooms.NewClock(), nil, f.pod(0))
	}
	return hubs
}

func receive(t *testing.T, c *rooms.Conn) string {
	t.Helper()
	select {
	case m := <-c.Out:
		return string(m)
	case <-time.After(3 * time.Second):
		t.Fatal("nothing arrived")
		return ""
	}
}

// The point of the whole exercise: one room, two pods, and what one person
// does is heard by the person on the other.
func TestACommandOnOnePodIsHeardOnTheOther(t *testing.T) {
	hubs := pods(t, 2)
	a, b := hubs[0], hubs[1]
	id := uuid.NewString()

	roomA := a.Room(id, "host", "host_only")
	b.Room(id, "host", "host_only")
	hostConn, guestConn := rooms.NewConn("host"), rooms.NewConn("guest")
	a.Join(id, hostConn)
	b.Join(id, guestConn)

	if _, err := roomA.ApplyPublishing("host", rooms.Command{Type: "load", TrackID: "t1"}, a.NowMs(),
		func(s rooms.State) []byte { return []byte(fmt.Sprintf("state v%d %s", s.Version, s.TrackID)) }); err != nil {
		t.Fatal(err)
	}
	if got := receive(t, guestConn); got != "state v2 t1" {
		t.Fatalf("the guest on the other pod heard %q", got)
	}
	// And the sender is told too, by the same route as everyone.
	if got := receive(t, hostConn); got != "state v2 t1" {
		t.Fatalf("the host heard %q", got)
	}
}

// Both pods can see the same members, in the same order.
func TestEveryPodListsTheWholeRoom(t *testing.T) {
	hubs := pods(t, 2)
	id := uuid.NewString()
	for _, h := range hubs {
		h.Room(id, "host", "host_only")
	}
	hubs[0].Join(id, rooms.NewConn("first"))
	time.Sleep(3 * time.Millisecond)
	hubs[1].Join(id, rooms.NewConn("second"))
	time.Sleep(3 * time.Millisecond)
	hubs[0].Join(id, rooms.NewConn("third"))

	want := []string{"first", "second", "third"}
	for i, h := range hubs {
		got := h.Members(id)
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Fatalf("pod %d lists %v, want %v", i, got, want)
		}
	}
}

// The failure that per-pod presence would cause, and the reason presence is
// shared: the owner is connected to pod A, so pod B -- whose own sockets do
// not include them -- must not conclude they are gone and hand their room to
// somebody else.
func TestAPodDoesNotTakeTheRoomFromAnOwnerConnectedElsewhere(t *testing.T) {
	hubs := pods(t, 2)
	a, b := hubs[0], hubs[1]
	id := uuid.NewString()
	a.Room(id, "owner", "host_only")
	b.Room(id, "owner", "host_only")
	a.Join(id, rooms.NewConn("owner"))
	b.Join(id, rooms.NewConn("guest"))

	if got, changed := b.Reconcile(id); changed || got != "owner" {
		t.Fatalf("pod b moved the controls to %q because the owner is not on pod b", got)
	}
}

// ...and when the owner really does leave, the pod that still has people is
// the one that notices, and the other pod's view agrees.
func TestWhenTheOwnerLeavesAPodTheOtherPodSeesItToo(t *testing.T) {
	hubs := pods(t, 2)
	a, b := hubs[0], hubs[1]
	id := uuid.NewString()
	roomA, roomB := a.Room(id, "owner", "host_only"), b.Room(id, "owner", "host_only")
	ownerConn := rooms.NewConn("owner")
	a.Join(id, ownerConn)
	time.Sleep(3 * time.Millisecond)
	b.Join(id, rooms.NewConn("guest"))

	a.Leave(id, ownerConn)
	if got, changed := b.Reconcile(id); !changed || got != "guest" {
		t.Fatalf("after the owner left, control is with %q (changed %v)", got, changed)
	}
	for name, room := range map[string]*rooms.Room{"a": roomA, "b": roomB} {
		if c := room.Controller(); c != "guest" {
			t.Fatalf("pod %s thinks %q holds the controls", name, c)
		}
	}
	// The guest can steer from their pod; the owner, who left, cannot.
	if _, err := roomB.Apply("guest", rooms.Command{Type: "load", TrackID: "t"}, b.NowMs()); err != nil {
		t.Fatalf("the new controller was refused: %v", err)
	}
	if _, err := roomA.Apply("owner", rooms.Command{Type: "load", TrackID: "t2"}, a.NowMs()); err == nil {
		t.Fatal("the owner steers a room they have left")
	}
}

// A blink on one pod followed by a reconnect to the other is still a blink:
// the person keeps their place and the room is not handed over.
func TestAReconnectToAnotherPodIsStillABlink(t *testing.T) {
	hubs := pods(t, 2)
	a, b := hubs[0], hubs[1]
	for _, h := range hubs {
		h.PresenceGrace = time.Minute
	}
	id := uuid.NewString()
	a.Room(id, "owner", "host_only")
	b.Room(id, "owner", "host_only")
	ownerConn := rooms.NewConn("owner")
	a.Join(id, ownerConn)
	time.Sleep(3 * time.Millisecond)
	b.Join(id, rooms.NewConn("guest"))

	a.Drop(id, ownerConn) // no goodbye
	if got, changed := b.Reconcile(id); changed || got != "owner" {
		t.Fatalf("a dropped connection on pod a moved control to %q", got)
	}
	b.Join(id, rooms.NewConn("owner")) // comes back, to the other pod
	if got := b.Members(id); fmt.Sprint(got) != "[owner guest]" {
		t.Fatalf("after reconnecting elsewhere the list is %v, want the owner still first", got)
	}
}

// Many commands, from both pods at once: every one accepted, the version
// counting exactly them, the room not torn.
func TestCommandsFromBothPodsAreAllAcceptedInSomeOrder(t *testing.T) {
	hubs := pods(t, 2)
	id := uuid.NewString()
	var rs []*rooms.Room
	for _, h := range hubs {
		rs = append(rs, h.Room(id, "host", "open"))
	}
	var wg sync.WaitGroup
	const each = 20
	for i, r := range rs {
		for range each {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if _, err := r.Apply("anyone", rooms.Command{Type: "load", TrackID: fmt.Sprintf("t%d", i)}, hubs[i].NowMs()); err != nil {
					t.Error(err)
				}
			}()
		}
	}
	wg.Wait()
	if v := rs[0].State().Version; v != 1+2*each {
		t.Fatalf("version %d after %d accepted commands, want %d", v, 2*each, 1+2*each)
	}
}

// A Redis that disappears must cost the room its cross-pod reach, not its
// ability to be heard by the people already in it.
func TestWhenRedisIsDownTheRoomStillWorksOnThisPod(t *testing.T) {
	f := newFleet(t)
	bp := f.pod(0)
	hub := rooms.NewHubWith(rooms.NewClock(), nil, bp)
	id := uuid.NewString()
	room := hub.Room(id, "host", "host_only")
	conn := rooms.NewConn("host")
	hub.Join(id, conn)

	_ = bp.Close() // Redis becomes unreachable from this pod's point of view

	hub.Broadcast(id, []byte("still here"))
	if got := receive(t, conn); got != "still here" {
		t.Fatalf("a broadcast with Redis down reached %q", got)
	}
	// Looking works (stale, but not invented); steering is refused honestly.
	if st := room.State(); st.Version < 1 {
		t.Fatalf("the room forgot itself: %+v", st)
	}
	if _, err := room.Apply("host", rooms.Command{Type: "load", TrackID: "t"}, hub.NowMs()); err == nil {
		t.Fatal("a command was accepted with nowhere to record it")
	}
}

// A deploy stops pods one at a time, politely. The people on the one going
// away are about to reconnect somewhere else, which is a blink; treating it as
// everybody leaving would take the owner's room off them on every release.
func TestAPodShuttingDownDoesNotTakeItsPeopleWithIt(t *testing.T) {
	f := newFleet(t)
	bpA := f.pod(0)
	a := rooms.NewHubWith(rooms.NewClock(), nil, bpA)
	b := rooms.NewHubWith(rooms.NewClock(), nil, f.pod(0))
	b.PresenceGrace = 400 * time.Millisecond
	id := uuid.NewString()
	a.Room(id, "owner", "host_only")
	b.Room(id, "owner", "host_only")
	a.Join(id, rooms.NewConn("owner"))
	time.Sleep(3 * time.Millisecond)
	b.Join(id, rooms.NewConn("guest"))

	_ = bpA.Close()
	if got, changed := b.Reconcile(id); changed || got != "owner" {
		t.Fatalf("a pod restarting moved the controls to %q", got)
	}
	if got := fmt.Sprint(b.Members(id)); got != "[owner guest]" {
		t.Fatalf("while the owner is reconnecting the list is %s", got)
	}
	// And if they never come back, they are not kept for ever either.
	time.Sleep(450 * time.Millisecond)
	if got := fmt.Sprint(b.Members(id)); got != "[guest]" {
		t.Fatalf("after the grace the list is %s", got)
	}
}

// A pod with a configured name comes back under it. The process that comes
// back holds none of the old one's connections, so its heartbeat must not
// vouch for them: that would be a listener who can never leave.
func TestARestartedPodDoesNotVouchForItsPredecessorsPeople(t *testing.T) {
	f := newFleet(t)
	named := func() *rooms.RedisBackplane {
		bp, err := rooms.NewRedisBackplane(rooms.RedisConfig{
			URL: f.url, Prefix: f.prefix, Pod: "pod-a", AliveTTL: 300 * time.Millisecond,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = bp.Close() })
		return bp
	}
	id := uuid.NewString()
	before := named()
	old := rooms.NewHubWith(rooms.NewClock(), nil, before)
	old.Room(id, "owner", "host_only")
	old.Join(id, rooms.NewConn("ghost"))
	before.Abandon()

	again := rooms.NewHubWith(rooms.NewClock(), nil, named())
	again.PresenceGrace = 500 * time.Millisecond
	again.Room(id, "owner", "host_only")
	again.Join(id, rooms.NewConn("guest"))
	waitFor(t, "the ghost to be let go", func() bool {
		return fmt.Sprint(again.Members(id)) == "[guest]"
	})
}

// Seniority decides who inherits the controls, so it has to outlast the grace
// of the pod the person used to be on, not just the blink itself.
func TestSeniorityMovesWithThePersonToAnotherPod(t *testing.T) {
	hubs := pods(t, 2)
	a, b := hubs[0], hubs[1]
	for _, h := range hubs {
		h.PresenceGrace = 300 * time.Millisecond
	}
	id := uuid.NewString()
	a.Room(id, "owner", "host_only")
	b.Room(id, "owner", "host_only")
	first := rooms.NewConn("first")
	a.Join(id, first)
	time.Sleep(3 * time.Millisecond)
	b.Join(id, rooms.NewConn("second"))
	a.Drop(id, first)
	time.Sleep(3 * time.Millisecond)
	b.Join(id, rooms.NewConn("first"))

	time.Sleep(400 * time.Millisecond) // pod a's memory of them has lapsed
	if got := fmt.Sprint(b.Members(id)); got != "[first second]" {
		t.Fatalf("the list is %s: moving pods sent the longest-present person to the back", got)
	}
}
