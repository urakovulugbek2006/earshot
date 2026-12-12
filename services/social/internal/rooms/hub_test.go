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
