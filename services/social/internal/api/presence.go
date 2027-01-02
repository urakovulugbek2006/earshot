package api

import (
	"sync"
	"time"
)

// A member list goes to everybody in it, so everybody arriving at once and each
// being announced is as many lists as there are people, each sent to all of
// them and each as long as they are many. At a hundred that overran the buffer
// of connections that had only just opened, and a room of 500 never came to
// rest: whoever was dropped came back, which was announced. Measured with
// ops/load, and told in docs/17.
//
// So a room is told at once, and then not again for a while that grows with the
// room, after which it is told once what it has missed.
const (
	announceEvery     = 100 * time.Millisecond
	announcePerMember = 4 * time.Millisecond
)

type announcements struct {
	mu sync.Mutex
	// A room is in here for as long as it is not to be told again. True is that
	// there is something to tell it then.
	quiet map[string]bool
}

// announce calls say now or, when it was called a moment ago, once that moment
// is over. Whatever happened before a call is known to a say that starts after
// it. say reports how many people it told.
func (a *announcements) announce(roomID string, say func() int) {
	a.mu.Lock()
	if _, quiet := a.quiet[roomID]; quiet {
		a.quiet[roomID] = true
		a.mu.Unlock()
		return
	}
	if a.quiet == nil {
		a.quiet = map[string]bool{}
	}
	a.quiet[roomID] = false
	a.mu.Unlock()

	wait := max(announceEvery, time.Duration(say())*announcePerMember)
	time.AfterFunc(wait, func() {
		a.mu.Lock()
		missed := a.quiet[roomID]
		delete(a.quiet, roomID)
		a.mu.Unlock()
		if missed {
			a.announce(roomID, say)
		}
	})
}
