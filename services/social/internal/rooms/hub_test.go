package rooms_test

import (
	"math"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/urakovulugbek2006/earshot/services/social/internal/metricstest"
	"github.com/urakovulugbek2006/earshot/services/social/internal/rooms"
)

// The reason the grace period exists: one listener, one hiccup.
//
// Without it the room is destroyed the instant the socket drops and the
// reconnect lands in a new room at version 1, paused, at zero. The test is
// written from that failure, not from the implementation.
func TestARoomOutlivesItsLastMemberForTheGracePeriod(t *testing.T) {
	hub := rooms.NewHub(rooms.NewClock(), nil)
	hub.Grace = 50 * time.Millisecond

	room := hub.Room("r1", "host", "host_only")
	conn := rooms.NewConn("host")
	hub.Join("r1", conn)
	if _, err := room.Apply("host", rooms.Command{Type: "load", TrackID: "t1"}, 0); err != nil {
		t.Fatal(err)
	}

	hub.Leave("r1", conn)
	// Still here, and still remembers the track.
	if n := hub.RoomCount(); n != 1 {
		t.Fatalf("the room was dropped the moment it emptied: %d rooms", n)
	}
	if dropped := hub.Sweep(); dropped != 0 {
		t.Fatalf("swept %d rooms while still inside the grace period", dropped)
	}
	again := hub.Room("r1", "host", "host_only")
	if again != room {
		t.Fatal("a reconnect inside the grace period got a different room")
	}
	if got := again.State().TrackID; got != "t1" {
		t.Fatalf("the room forgot its track: %q", got)
	}

	// And it does not live forever: an abandoned room is a leak.
	hub.Leave("r1", rooms.NewConn("host")) // no-op, nobody is in it
	time.Sleep(60 * time.Millisecond)
	if dropped := hub.Sweep(); dropped != 1 {
		t.Fatalf("an empty room outlived its grace: dropped %d", dropped)
	}
	if n := hub.RoomCount(); n != 0 {
		t.Fatalf("%d rooms left after the sweep", n)
	}
}

// The flap: a listener's Wi-Fi blinks, and everybody else in the room sees
// them leave and come back two seconds later. docs/04 says a blip must not
// remove anyone from the member list; this is the test written from the way
// it did.
func TestADroppedListenerStaysInTheListUntilTheGraceRunsOut(t *testing.T) {
	hub := rooms.NewHub(rooms.NewClock(), nil)
	hub.PresenceGrace = 50 * time.Millisecond
	hub.Room("r1", "host", "open")
	host, guest := rooms.NewConn("host"), rooms.NewConn("guest")
	hub.Join("r1", host)
	hub.Join("r1", guest)

	hub.Drop("r1", guest)
	if got := hub.Members("r1"); len(got) != 2 {
		t.Fatalf("a dropped connection removed somebody at once: %v", got)
	}

	// Back inside the grace: one entry, not two, and nothing was ever missing.
	hub.Join("r1", rooms.NewConn("guest"))
	if got := hub.Members("r1"); len(got) != 2 {
		t.Fatalf("after reconnecting the list is %v", got)
	}

	// Dropped for good, and the grace runs out.
	hub.Drop("r1", host)
	time.Sleep(60 * time.Millisecond)
	got := hub.Members("r1")
	if len(got) != 1 || got[0] != "guest" {
		t.Fatalf("the grace ran out and the list is still %v", got)
	}
}

// Closing the tab is not a blip. A clean Leave is believed immediately,
// otherwise every person who clicks "leave" haunts the room for half a minute.
func TestALeaveIsNotHeldOpen(t *testing.T) {
	hub := rooms.NewHub(rooms.NewClock(), nil)
	hub.PresenceGrace = time.Minute
	hub.Room("r1", "host", "open")
	host, guest := rooms.NewConn("host"), rooms.NewConn("guest")
	hub.Join("r1", host)
	hub.Join("r1", guest)

	hub.Leave("r1", guest)
	if got := hub.Members("r1"); len(got) != 1 || got[0] != "host" {
		t.Fatalf("somebody who left is still listed: %v", got)
	}
}

// One person on two devices dropping one of them has not gone anywhere.
func TestDroppingOneOfTwoDevicesAddsNobodyToTheAwayList(t *testing.T) {
	hub := rooms.NewHub(rooms.NewClock(), nil)
	hub.PresenceGrace = time.Minute
	hub.Room("r1", "host", "open")
	laptop, phone := rooms.NewConn("host"), rooms.NewConn("host")
	hub.Join("r1", laptop)
	hub.Join("r1", phone)

	hub.Drop("r1", laptop)
	hub.Leave("r1", phone) // a clean leave of the last device is believed
	if got := hub.Members("r1"); len(got) != 0 {
		t.Fatalf("a clean leave after a drop left %v behind", got)
	}
}

// A room somebody is still in is never swept, however long it sits there.
func TestAnOccupiedRoomIsNeverSwept(t *testing.T) {
	hub := rooms.NewHub(rooms.NewClock(), nil)
	hub.Grace = time.Millisecond
	hub.Room("r1", "host", "host_only")
	hub.Join("r1", rooms.NewConn("host"))

	time.Sleep(5 * time.Millisecond)
	if dropped := hub.Sweep(); dropped != 0 {
		t.Fatalf("swept a room with somebody in it")
	}
}

func TestConnectionsAndRoomsAreCounted(t *testing.T) {
	reg := prometheus.NewRegistry()
	hub := rooms.NewHub(rooms.NewClock(), rooms.NewMetrics(reg))
	hub.Grace = time.Millisecond

	hub.Room("r1", "host", "open")
	a, b := rooms.NewConn("u1"), rooms.NewConn("u2")
	hub.Join("r1", a)
	hub.Join("r1", b)
	if got := metricstest.Gauge(t, reg, "earshot_room_connections_active"); got != 2 {
		t.Fatalf("connections = %v, want 2", got)
	}

	hub.Leave("r1", a)
	if got := metricstest.Gauge(t, reg, "earshot_room_connections_active"); got != 1 {
		t.Fatalf("after one left, connections = %v, want 1", got)
	}
	// Leaving twice must not double-count: the socket layer's defer can
	// fire after the hub has already dropped the connection.
	hub.Leave("r1", a)
	if got := metricstest.Gauge(t, reg, "earshot_room_connections_active"); got != 1 {
		t.Fatalf("a repeated Leave moved the gauge to %v", got)
	}

	hub.Leave("r1", b)
	time.Sleep(3 * time.Millisecond)
	hub.Sweep()
	if got := metricstest.Gauge(t, reg, "earshot_rooms_live"); got != 0 {
		t.Fatalf("rooms = %v after the sweep, want 0", got)
	}
}

// Client-reported numbers come from a browser, which means they come from
// whoever is sitting at it. Nothing here may blow up or invent a time series.
func TestAClientReportIsClamped(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := rooms.NewMetrics(reg)

	m.ObserveReport(math.NaN(), math.NaN(), "nudge")
	m.ObserveReport(math.Inf(1), math.Inf(1), "seek")
	m.ObserveReport(-1e18, 1e18, "'; drop table rooms; --")
	m.ObserveReport(-120, 42, "none")

	// Two of the four drifts were unusable; the other two were recorded.
	if got := metricstest.HistogramCount(t, reg, "earshot_room_sync_drift_seconds"); got != 2 {
		t.Fatalf("drift observations = %d, want 2", got)
	}
	if got := metricstest.HistogramSum(t, reg, "earshot_room_sync_drift_seconds"); got > 60.2 {
		t.Fatalf("drift sum = %v, want the huge value clamped to 60 s", got)
	}
	// The junk action became one bounded label, not a new one.
	if got := metricstest.Counter(t, reg, "earshot_room_corrections_total", "other"); got != 1 {
		t.Fatalf("unknown actions counted as %v, want 1 under \"other\"", got)
	}
	if got := metricstest.Counter(t, reg, "earshot_room_corrections_total", "nudge"); got != 1 {
		t.Fatalf("nudge = %v, want 1", got)
	}
}

// LeadMs is going to be chosen from this histogram, so a number that should
// never have been in it is a wrong lead for everybody. Zero and negative are
// "no measurement", not a very fast client.
func TestAReadyReportIsClampedAndAMissingOneIsNotZero(t *testing.T) {
	reg := prometheus.NewRegistry()
	m := rooms.NewMetrics(reg)

	m.ObserveReady(math.NaN())
	m.ObserveReady(math.Inf(1))
	m.ObserveReady(0)
	m.ObserveReady(-40)
	m.ObserveReady(1e18)
	m.ObserveReady(800)

	if got := metricstest.HistogramCount(t, reg, "earshot_room_ready_seconds"); got != 2 {
		t.Fatalf("ready observations = %d, want 2 (the huge one, clamped, and 800 ms)", got)
	}
	if got := metricstest.HistogramSum(t, reg, "earshot_room_ready_seconds"); got > 60.9 {
		t.Fatalf("ready sum = %v, want the huge value clamped to 60 s", got)
	}
}

// joined puts a person in a room and waits a moment, so that "longest
// present" is a real ordering and not a tie the test happens to win.
func joined(hub *rooms.Hub, room, user string) *rooms.Conn {
	c := rooms.NewConn(user)
	hub.Join(room, c)
	time.Sleep(3 * time.Millisecond)
	return c
}

// The failure this exists for: the host closes their laptop and the room is
// left with nobody who can press play. The listener who has been there the
// longest is the one it should go to, not whoever the map iterates first.
func TestControlPassesToTheLongestPresentWhenTheHostLeaves(t *testing.T) {
	hub := rooms.NewHub(rooms.NewClock(), nil)
	room := hub.Room("r1", "host", "host_only")
	host := joined(hub, "r1", "host")
	joined(hub, "r1", "early")
	joined(hub, "r1", "late")

	hub.Leave("r1", host)
	got, changed := hub.Reconcile("r1")
	if !changed || got != "early" {
		t.Fatalf("control went to %q (changed %v), want the longest-present, \"early\"", got, changed)
	}
	if _, err := room.Apply("early", rooms.Command{Type: "load", TrackID: "t1"}, 0); err != nil {
		t.Fatalf("the new controller was refused: %v", err)
	}
	// And only them: migrating is not the same as opening the room up.
	if _, err := room.Apply("late", rooms.Command{Type: "load", TrackID: "t2"}, 0); err == nil {
		t.Fatal("somebody who is not the controller was allowed to steer")
	}
	if _, err := room.Apply("host", rooms.Command{Type: "load", TrackID: "t2"}, 0); err == nil {
		t.Fatal("the host who left still steers a room they are not in")
	}
}

// A blink must not hand the room away. This is the PresenceGrace's whole
// point, applied to the one thing a blink could cost somebody besides a
// flicker in a list.
func TestABlinkingHostKeepsTheRoom(t *testing.T) {
	hub := rooms.NewHub(rooms.NewClock(), nil)
	hub.PresenceGrace = time.Minute
	hub.Room("r1", "host", "host_only")
	host := joined(hub, "r1", "host")
	joined(hub, "r1", "guest")

	hub.Drop("r1", host) // no goodbye: indistinguishable from a bad network
	if got, changed := hub.Reconcile("r1"); changed || got != "host" {
		t.Fatalf("a dropped connection moved control to %q", got)
	}
}

// ...but a host who does not come back inside the grace is gone, and the
// owner who returns later gets the room back.
func TestAHostWhoNeverReturnsIsReplacedAndTheOwnerCanReclaim(t *testing.T) {
	hub := rooms.NewHub(rooms.NewClock(), nil)
	hub.PresenceGrace = 40 * time.Millisecond
	hub.Room("r1", "host", "host_only")
	host := joined(hub, "r1", "host")
	joined(hub, "r1", "guest")

	hub.Drop("r1", host)
	time.Sleep(60 * time.Millisecond)
	if got, changed := hub.Reconcile("r1"); !changed || got != "guest" {
		t.Fatalf("after the grace control is with %q (changed %v), want guest", got, changed)
	}

	hub.Join("r1", rooms.NewConn("host"))
	if got, changed := hub.Reconcile("r1"); !changed || got != "host" {
		t.Fatalf("the owner came back and control is with %q", got)
	}
}

// An empty room keeps its last controller, and that must not lock out the
// next person through the door: somebody has to be able to steer.
func TestARoomWhoseControllerIsLongGoneIsTakenByWhoeverIsThere(t *testing.T) {
	hub := rooms.NewHub(rooms.NewClock(), nil)
	hub.PresenceGrace = 10 * time.Millisecond
	hub.Room("r1", "host", "host_only")
	host := joined(hub, "r1", "host")
	hub.Leave("r1", host)
	hub.Reconcile("r1") // nobody to give it to: stays with the host

	hub.Join("r1", rooms.NewConn("stranger"))
	if got, _ := hub.Reconcile("r1"); got != "stranger" {
		t.Fatalf("an owner-less room is controlled by %q, want the person in it", got)
	}
}
