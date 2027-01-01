package rooms

import (
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/plays"
)

// Listen adds up how long one connection has been hearing what the room plays.
type Listen struct {
	// After is how much makes a play. Zero is plays.After; a test has less time.
	After time.Duration

	track  string
	loaded int64
	heard  int64
	noted  bool
	lastMs int64
}

// Heard is called at every heartbeat, with whether the client measured itself
// playing since the one before, and says whether this is now a play to be
// noted. It goes on saying so until Noted.
//
// That it was playing is the client's word, and the only one there is: a
// browser that was not allowed to make a sound is in the room all the same.
// How long it was is the time between two heartbeats here.
func (l *Listen) Heard(s State, playing bool, nowMs int64) bool {
	since := nowMs - l.lastMs
	if l.lastMs == 0 || since > 2*HeartbeatEvery.Milliseconds() {
		since = 0
	}
	l.lastMs = nowMs
	if s.TrackID != l.track || s.LoadedAtMs != l.loaded {
		l.track, l.loaded, l.heard, l.noted = s.TrackID, s.LoadedAtMs, 0, false
		// Some of that time was the track before this one's.
		since = min(since, max(nowMs-s.LoadedAtMs, 0))
	}
	if playing {
		l.heard += since
	}
	after := l.After
	if after == 0 {
		after = plays.After
	}
	return !l.noted && s.TrackID != "" && l.heard >= after.Milliseconds()
}

func (l *Listen) Noted() { l.noted = true }

// PlayID is the same for the same person hearing the same playing of a track in
// the same room, and so it is one play however many times they reconnected and
// however many tabs they have open.
func PlayID(roomID, userID string, s State) string {
	room, _ := uuid.Parse(roomID)
	return uuid.NewSHA1(room, fmt.Appendf(nil, "%s %s %d", userID, s.TrackID, s.LoadedAtMs)).String()
}
