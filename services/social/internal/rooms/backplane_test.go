package rooms_test

import (
	"context"
	"encoding/json"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/services/social/internal/rooms"
)

// redisURL is where the shared-state tests run. Without it they skip, as the
// database tests do -- except in CI, where a skip is a suite that passes while
// testing nothing, and the absence of Redis is a failure.
func redisURL(t *testing.T) string {
	t.Helper()
	url := os.Getenv("REDIS_URL")
	if url == "" {
		if os.Getenv("CI") != "" {
			t.Fatal("REDIS_URL is not set in CI: the multi-pod tests would silently not run")
		}
		t.Skip("REDIS_URL is not set; see docs/10-local-setup.md")
	}
	return url
}

// A fleet is some pods sharing one Redis, and nothing else: a prefix of its
// own, so tests do not see each other's rooms.
type fleet struct {
	t      *testing.T
	url    string
	prefix string
}

func newFleet(t *testing.T) *fleet {
	return &fleet{t: t, url: redisURL(t), prefix: "test-" + uuid.NewString() + ":"}
}

func (f *fleet) pod(aliveTTL time.Duration) *rooms.RedisBackplane {
	f.t.Helper()
	bp, err := rooms.NewRedisBackplane(rooms.RedisConfig{URL: f.url, Prefix: f.prefix, AliveTTL: aliveTTL})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { _ = bp.Close() })
	return bp
}

// recorder is a pod's connections, as far as the backplane can tell: it keeps
// what was delivered.
type recorder struct {
	mu   sync.Mutex
	msgs []string
}

func attach(bp rooms.Backplane) *recorder {
	r := &recorder{}
	bp.Attach(func(_ string, msg []byte) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.msgs = append(r.msgs, string(msg))
	})
	return r
}

func (r *recorder) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.msgs...)
}

// waitFor polls: Redis delivers asynchronously, and a fixed sleep is either
// too short on a slow runner or a wasted second on a fast one.
func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("gave up waiting for %s", what)
}

// The contract, run against every implementation. A second pod is only a
// second pod if it means the same thing by every one of these.
func eachBackplane(t *testing.T, run func(t *testing.T, bp rooms.Backplane)) {
	t.Run("local", func(t *testing.T) { run(t, rooms.NewLocalBackplane()) })
	t.Run("redis", func(t *testing.T) { run(t, newFleet(t).pod(0)) })
}

var ctx = context.Background()

func TestBackplaneStateIsCompareAndSet(t *testing.T) {
	eachBackplane(t, func(t *testing.T, bp rooms.Backplane) {
		room := uuid.NewString()
		if _, err := bp.LoadRoom(ctx, room); err != rooms.ErrRoomGone {
			t.Fatalf("a room nobody made loaded as %v", err)
		}
		if err := bp.InitRoom(ctx, room, "owner", time.Minute); err != nil {
			t.Fatal(err)
		}
		snap, err := bp.LoadRoom(ctx, room)
		if err != nil || snap.State.Version != 1 || snap.State.Status != rooms.Paused || snap.Controller != "owner" {
			t.Fatalf("a new room is %+v (%v)", snap, err)
		}

		next := rooms.State{Version: 2, TrackID: "t", Status: rooms.Playing, PositionMs: 1234, StartedAtMs: 1_700_000_000_123}
		if won, err := bp.SwapState(ctx, room, 1, next, nil, time.Minute); err != nil || !won {
			t.Fatalf("the first swap lost: %v %v", won, err)
		}
		// The same expectation again is the second of two racing commands.
		if won, _ := bp.SwapState(ctx, room, 1, rooms.State{Version: 2, TrackID: "other"}, nil, time.Minute); won {
			t.Fatal("two swaps from the same version both won")
		}
		got, _ := bp.LoadRoom(ctx, room)
		if got.State != next {
			t.Fatalf("the loser changed the state: %+v, want %+v", got.State, next)
		}

		// Creating it again must not reset it: a second pod arriving at a
		// room that is already playing.
		if err := bp.InitRoom(ctx, room, "someone-else", time.Minute); err != nil {
			t.Fatal(err)
		}
		if again, _ := bp.LoadRoom(ctx, room); again.State != next || again.Controller != "owner" {
			t.Fatalf("a second InitRoom reset the room to %+v", again)
		}

		if changed, _ := bp.SetController(ctx, room, "guest"); !changed {
			t.Fatal("handing over the controls changed nothing")
		}
		if changed, _ := bp.SetController(ctx, room, "guest"); changed {
			t.Fatal("handing over to the same person reported a change")
		}
	})
}

func TestBackplaneRoomsExpireUnlessKept(t *testing.T) {
	eachBackplane(t, func(t *testing.T, bp rooms.Backplane) {
		kept, lost := uuid.NewString(), uuid.NewString()
		for _, r := range []string{kept, lost} {
			if err := bp.InitRoom(ctx, r, "o", 300*time.Millisecond); err != nil {
				t.Fatal(err)
			}
		}
		time.Sleep(150 * time.Millisecond)
		if err := bp.KeepRoom(ctx, kept, 300*time.Millisecond); err != nil {
			t.Fatal(err)
		}
		time.Sleep(250 * time.Millisecond) // 400 ms in: past the first TTL
		if _, err := bp.LoadRoom(ctx, lost); err != rooms.ErrRoomGone {
			t.Fatalf("a room nobody kept alive is still there (%v)", err)
		}
		if _, err := bp.LoadRoom(ctx, kept); err != nil {
			t.Fatalf("a room somebody kept alive is gone (%v)", err)
		}
	})
}

func TestBackplanePresenceKeepsSeniorityThroughABlink(t *testing.T) {
	eachBackplane(t, func(t *testing.T, bp rooms.Backplane) {
		room := uuid.NewString()
		_ = bp.InitRoom(ctx, room, "o", time.Minute)

		_ = bp.SetPresence(ctx, room, "u", true, 1000, time.Minute)
		_ = bp.SetPresence(ctx, room, "u", false, 5000, time.Minute) // dropped
		es, _ := bp.Presence(ctx, room)
		if len(es) != 1 || es[0].Since != 1000 || es[0].Away != 5000 {
			t.Fatalf("after a drop: %+v", es)
		}
		_ = bp.SetPresence(ctx, room, "u", true, 9000, time.Minute) // back
		es, _ = bp.Presence(ctx, room)
		if len(es) != 1 || es[0].Since != 1000 || es[0].Away != 0 {
			t.Fatalf("after coming back the person lost their place in the queue: %+v", es)
		}
		_ = bp.ClearPresence(ctx, room, "u")
		if es, _ = bp.Presence(ctx, room); len(es) != 0 {
			t.Fatalf("a clean goodbye left %+v", es)
		}
	})
}

func TestBackplaneAnnouncesASwapInTheSameStep(t *testing.T) {
	eachBackplane(t, func(t *testing.T, bp rooms.Backplane) {
		got := attach(bp)
		room := uuid.NewString()
		_ = bp.InitRoom(ctx, room, "o", time.Minute)
		_ = bp.Subscribe(ctx, room)

		if won, _ := bp.SwapState(ctx, room, 1, rooms.State{Version: 2}, []byte("v2"), time.Minute); !won {
			t.Fatal("swap lost")
		}
		waitFor(t, "the announcement", func() bool { return len(got.all()) == 1 })
		// A swap that loses announces nothing: a state nobody holds must not
		// be told to the room.
		_, _ = bp.SwapState(ctx, room, 1, rooms.State{Version: 2}, []byte("loser"), time.Minute)
		time.Sleep(100 * time.Millisecond)
		if m := got.all(); len(m) != 1 || m[0] != "v2" {
			t.Fatalf("announcements: %q", m)
		}
	})
}

// --- Redis only: what only exists with more than one pod ---

func TestAMessagePublishedOnOnePodReachesTheSubscribedOnes(t *testing.T) {
	f := newFleet(t)
	a, b, c := f.pod(0), f.pod(0), f.pod(0)
	gotB, gotC := attach(b), attach(c)
	room := uuid.NewString()
	_ = b.Subscribe(ctx, room)

	if err := a.Publish(ctx, room, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the subscribed pod to hear it", func() bool { return len(gotB.all()) == 1 })
	time.Sleep(100 * time.Millisecond)
	if len(gotC.all()) != 0 {
		t.Fatalf("a pod with nobody in the room was sent %q", gotC.all())
	}

	_ = b.Unsubscribe(ctx, room)
	time.Sleep(50 * time.Millisecond)
	_ = a.Publish(ctx, room, []byte("again"))
	time.Sleep(100 * time.Millisecond)
	if len(gotB.all()) != 1 {
		t.Fatalf("a pod that left the room still hears it: %q", gotB.all())
	}
}

// The reason the announcement is made inside the swap. Fifty swaps are won
// from two pods at once; a third pod must hear exactly fifty announcements and
// in the order the versions were won, or a client that applies them as they
// arrive ends up on the wrong state.
func TestConcurrentSwapsOnTwoPodsAreAnnouncedInVersionOrder(t *testing.T) {
	f := newFleet(t)
	a, b, watcher := f.pod(0), f.pod(0), f.pod(0)
	heard := attach(watcher)
	room := uuid.NewString()
	_ = a.InitRoom(ctx, room, "o", time.Minute)
	_ = watcher.Subscribe(ctx, room)

	var wg sync.WaitGroup
	for _, pod := range []*rooms.RedisBackplane{a, b} {
		for range 25 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					snap, err := pod.LoadRoom(ctx, room)
					if err != nil {
						t.Error(err)
						return
					}
					v := snap.State.Version + 1
					msg, _ := json.Marshal(map[string]int64{"v": v})
					won, err := pod.SwapState(ctx, room, snap.State.Version, rooms.State{Version: v}, msg, time.Minute)
					if err != nil {
						t.Error(err)
						return
					}
					if won {
						return
					}
				}
			}()
		}
	}
	wg.Wait()

	if snap, _ := a.LoadRoom(ctx, room); snap.State.Version != 51 {
		t.Fatalf("final version %d, want 51: a command was lost or applied twice", snap.State.Version)
	}
	waitFor(t, "all fifty announcements", func() bool { return len(heard.all()) == 50 })
	last := int64(1) // a new room is version 1; the first swap makes it 2
	for _, m := range heard.all() {
		var p struct{ V int64 }
		_ = json.Unmarshal([]byte(m), &p)
		if p.V != last+1 {
			t.Fatalf("announcement for version %d arrived after %d", p.V, last)
		}
		last = p.V
	}
}

func TestPresenceIsTheUnionOfThePodsAndForgetsADeadOne(t *testing.T) {
	f := newFleet(t)
	a, b := f.pod(300*time.Millisecond), f.pod(300*time.Millisecond)
	room := uuid.NewString()
	_ = a.InitRoom(ctx, room, "o", time.Minute)
	_ = a.SetPresence(ctx, room, "on-a", true, 1000, time.Minute)
	_ = b.SetPresence(ctx, room, "on-b", true, 2000, time.Minute)

	users := func(bp rooms.Backplane) map[string]bool {
		es, _ := bp.Presence(ctx, room)
		out := map[string]bool{}
		for _, e := range es {
			out[e.User] = true
		}
		return out
	}
	if u := users(b); !u["on-a"] || !u["on-b"] {
		t.Fatalf("pod b sees %v, want both", u)
	}

	// A pod that stops answering takes its entries with it, with nobody
	// having to clean up after a process that cannot.
	a.Abandon()
	waitFor(t, "the dead pod's entries to stop counting", func() bool { return !users(b)["on-a"] })
	if !users(b)["on-b"] {
		t.Fatal("the living pod's own entry went with the dead one")
	}
}

func TestAPodThatSaysGoodbyeIsForgottenAtOnce(t *testing.T) {
	f := newFleet(t)
	a, b := f.pod(time.Minute), f.pod(time.Minute)
	room := uuid.NewString()
	_ = a.InitRoom(ctx, room, "o", time.Minute)
	_ = a.SetPresence(ctx, room, "on-a", true, 1000, time.Minute)
	if es, _ := b.Presence(ctx, room); len(es) != 1 {
		t.Fatalf("before: %+v", es)
	}
	_ = a.Close()
	if es, _ := b.Presence(ctx, room); len(es) != 0 {
		t.Fatalf("a pod that shut down cleanly is still counted: %+v", es)
	}
}
