package rooms_test

import (
	"errors"
	"sync"
	"testing"

	"github.com/urakovulugbek2006/earshot/services/social/internal/rooms"
)

const (
	host    = "11111111-1111-4111-8111-111111111111"
	guest   = "22222222-2222-4222-8222-222222222222"
	trackID = "33333333-3333-4333-8333-333333333333"
)

func load(t *testing.T, r *rooms.Room, nowMs int64) rooms.State {
	t.Helper()
	s, err := r.Apply(host, rooms.Command{Type: "load", TrackID: trackID}, nowMs)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// The formula every client runs. If this is wrong, every other test in the
// project can pass and the feature still does not exist.
func TestEveryoneDerivesTheSamePosition(t *testing.T) {
	r := rooms.NewRoom("room", host, "host_only")
	load(t, r, 1000)
	s, err := r.Apply(host, rooms.Command{Type: "play"}, 1000)
	if err != nil {
		t.Fatal(err)
	}

	// Before the lead has elapsed the track has not started: a client that
	// joins now must sit at the start, not at a negative position.
	if got := rooms.PositionAt(s, 1000); got != 0 {
		t.Errorf("at the instant of the command, position = %d, want 0", got)
	}
	if got := rooms.PositionAt(s, 1000+rooms.LeadMs-1); got != 0 {
		t.Errorf("inside the lead, position = %d, want 0", got)
	}
	// And then it runs at one millisecond per millisecond, forever, with no
	// further messages from anyone.
	for _, after := range []int64{0, 1, 5_000, 300_000} {
		want := after
		if got := rooms.PositionAt(s, 1000+rooms.LeadMs+after); got != want {
			t.Errorf("%dms after the start, position = %d, want %d", after, got, want)
		}
	}
}

func TestPausingFreezesWhereTheRoomActuallyIs(t *testing.T) {
	r := rooms.NewRoom("room", host, "host_only")
	load(t, r, 0)
	if _, err := r.Apply(host, rooms.Command{Type: "play"}, 0); err != nil {
		t.Fatal(err)
	}

	// 10s after the music started, which is LeadMs after the command.
	at := rooms.LeadMs + 10_000
	s, err := r.Apply(host, rooms.Command{Type: "pause"}, at)
	if err != nil {
		t.Fatal(err)
	}
	if s.PositionMs != 10_000 {
		t.Errorf("paused at %dms, want 10000", s.PositionMs)
	}
	// Paused means paused: the position must not keep moving.
	if got := rooms.PositionAt(s, at+60_000); got != 10_000 {
		t.Errorf("a minute later it says %dms", got)
	}
}

func TestPlayingTwiceDoesNotJerkTheRoomBackwards(t *testing.T) {
	r := rooms.NewRoom("room", host, "host_only")
	load(t, r, 0)
	first, _ := r.Apply(host, rooms.Command{Type: "play"}, 0)

	// A second play -- a double click, or two devices -- must change
	// nothing. Re-issuing would restart the clock and drag everybody back
	// by the lead.
	again, err := r.Apply(host, rooms.Command{Type: "play"}, 5_000)
	if err != nil {
		t.Fatal(err)
	}
	if again != first {
		t.Errorf("a second play changed the state: %+v -> %+v", first, again)
	}
}

func TestSeekingWhilePlayingTakesTheLeadAgain(t *testing.T) {
	r := rooms.NewRoom("room", host, "host_only")
	load(t, r, 0)
	if _, err := r.Apply(host, rooms.Command{Type: "play"}, 0); err != nil {
		t.Fatal(err)
	}

	s, err := r.Apply(host, rooms.Command{Type: "seek", PositionMs: 42_000}, 10_000)
	if err != nil {
		t.Fatal(err)
	}
	if s.Status != rooms.Playing {
		t.Errorf("seeking stopped the music")
	}
	// Everybody has to find the new position before it counts, so the new
	// start is in the future by exactly one lead.
	if got := rooms.PositionAt(s, 10_000); got != 42_000 {
		t.Errorf("during the lead after a seek, position = %d, want 42000", got)
	}
	if got := rooms.PositionAt(s, 10_000+rooms.LeadMs+1_000); got != 43_000 {
		t.Errorf("a second after the seek lands, position = %d, want 43000", got)
	}
}

// The most likely authorisation bug in the project, so it gets the bluntest
// test: a guest sends every command there is.
func TestAGuestCannotControlAHostOnlyRoom(t *testing.T) {
	r := rooms.NewRoom("room", host, "host_only")
	load(t, r, 0)
	before := r.State()

	for _, cmd := range []rooms.Command{
		{Type: "play"},
		{Type: "pause"},
		{Type: "seek", PositionMs: 60_000},
		{Type: "load", TrackID: "44444444-4444-4444-8444-444444444444"},
	} {
		if _, err := r.Apply(guest, cmd, 1_000); !errors.Is(err, rooms.ErrNotAllowed) {
			t.Errorf("%s by a guest returned %v, want not allowed", cmd.Type, err)
		}
	}
	if r.State() != before {
		t.Errorf("a refused command changed the state anyway: %+v", r.State())
	}
}

func TestAnOpenRoomLetsAnybodyControlIt(t *testing.T) {
	r := rooms.NewRoom("room", host, "open")
	load(t, r, 0)
	if _, err := r.Apply(guest, rooms.Command{Type: "play"}, 0); err != nil {
		t.Errorf("a guest could not play in an open room: %v", err)
	}
}

func TestNothingPlaysBeforeSomethingIsLoaded(t *testing.T) {
	r := rooms.NewRoom("room", host, "open")
	for _, cmd := range []rooms.Command{{Type: "play"}, {Type: "seek", PositionMs: 1}} {
		if _, err := r.Apply(host, cmd, 0); !errors.Is(err, rooms.ErrNoTrack) {
			t.Errorf("%s on an empty room returned %v", cmd.Type, err)
		}
	}
	if _, err := r.Apply(host, rooms.Command{Type: "load"}, 0); !errors.Is(err, rooms.ErrNoTrack) {
		t.Error("loading nothing was accepted")
	}
	if _, err := r.Apply(host, rooms.Command{Type: "fly"}, 0); !errors.Is(err, rooms.ErrBadCommand) {
		t.Error("an invented command was accepted")
	}
}

// Two people skip in the same millisecond. Exactly one wins, and the
// version moves by exactly one per accepted command -- which is what lets a
// reconnecting client ask "what did I miss" and get a straight answer.
func TestConcurrentCommandsLeaveOneConsistentVersion(t *testing.T) {
	r := rooms.NewRoom("room", host, "open")
	load(t, r, 0)
	start := r.State().Version

	const senders = 32
	var wg sync.WaitGroup
	for i := range senders {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, _ = r.Apply(guest, rooms.Command{Type: "seek", PositionMs: int64(i) * 1000}, 1_000)
		}(i)
	}
	wg.Wait()

	if got := r.State().Version - start; got != senders {
		t.Errorf("version moved by %d after %d commands", got, senders)
	}
	// And the room is in one of the states somebody asked for, not a blend
	// of several.
	if got := r.State().PositionMs; got%1000 != 0 || got >= senders*1000 {
		t.Errorf("position %d is not any single command's position", got)
	}
}
