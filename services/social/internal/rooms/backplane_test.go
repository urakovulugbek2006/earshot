package rooms_test

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/url"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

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
	}, nil)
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

		next := rooms.State{Version: 2, TrackID: "t", Status: rooms.Playing, PositionMs: 1234, StartedAtMs: 1_700_000_000_123, LoadedAtMs: 1_700_000_000_001}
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

func TestBackplanePresenceRecordsArrivalDropAndReturn(t *testing.T) {
	eachBackplane(t, func(t *testing.T, bp rooms.Backplane) {
		room := uuid.NewString()
		_ = bp.InitRoom(ctx, room, "o", time.Minute)

		_ = bp.SetPresence(ctx, room, "u", true, 1000, time.Minute)
		_ = bp.SetPresence(ctx, room, "u", false, 5000, time.Minute) // dropped
		es, _ := bp.Presence(ctx, room)
		if len(es) != 1 || es[0].Since != 1000 || es[0].Away != 5000 {
			t.Fatalf("after a drop: %+v", es)
		}
		// Back, as of whenever the caller says: a return inside the grace is
		// given the old Since, one long after it a new one.
		_ = bp.SetPresence(ctx, room, "u", true, 9000, time.Minute)
		es, _ = bp.Presence(ctx, room)
		if len(es) != 1 || es[0].Since != 9000 || es[0].Away != 0 {
			t.Fatalf("after coming back: %+v", es)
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

func TestBackplaneSpendIsASlidingWindowPerPersonAndRoom(t *testing.T) {
	eachBackplane(t, func(t *testing.T, bp rooms.Backplane) {
		room, other := uuid.NewString(), uuid.NewString()
		_ = bp.InitRoom(ctx, room, "o", time.Minute)
		_ = bp.InitRoom(ctx, other, "o", time.Minute)
		spend := func(room, user string, atMs int64, want bool) {
			t.Helper()
			if got, err := bp.Spend(ctx, room, user, atMs, 3, 10*time.Second); err != nil || got != want {
				t.Fatalf("at %d ms: %v (%v), want %v", atMs, got, err, want)
			}
		}
		spend(room, "u", 0, true)
		spend(room, "u", 9000, true)
		spend(room, "u", 9001, true)
		spend(room, "u", 9002, false)
		spend(room, "someone-else", 9002, true)
		spend(other, "u", 9002, true)
		// Only the first has left the window. A counter that starts afresh
		// every ten seconds would allow three more here, five in a second.
		spend(room, "u", 10_000, true)
		spend(room, "u", 10_001, false)
		// The refusals above were not counted, or this would be one as well.
		spend(room, "u", 19_000, true)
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

// Whoever has just come in is told the state right after the subscription, so a
// change made between the two must already be covered by it. Here the way from
// this pod to Redis is slow and everybody else's is not: with a Subscribe that
// only sends the command, the message overtakes it and nobody ever hears.
func TestASubscriptionCountsFromTheMomentItReturns(t *testing.T) {
	f := newFleet(t)
	a := f.pod(0)
	f.url = slowly(t, f.url, 50*time.Millisecond)
	b := f.pod(0)
	got := attach(b)
	room := uuid.NewString()
	if err := b.Subscribe(ctx, room); err != nil {
		t.Fatal(err)
	}
	if err := a.Publish(ctx, room, []byte("hello")); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "a message sent right after subscribing", func() bool { return len(got.all()) == 1 })
}

// slowly is the same Redis, with everything sent to it arriving late.
func slowly(t *testing.T, to string, late time.Duration) string {
	t.Helper()
	u, err := url.Parse(to)
	if err != nil {
		t.Fatal(err)
	}
	redisAt := u.Host
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = l.Close() })
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", redisAt)
			if err != nil {
				_ = in.Close()
				return
			}
			go func() {
				_, _ = io.Copy(in, out)
				_ = in.Close()
			}()
			go func() {
				defer out.Close()
				buf := make([]byte, 32<<10)
				for {
					n, err := in.Read(buf)
					if err != nil {
						return
					}
					time.Sleep(late)
					if _, err := out.Write(buf[:n]); err != nil {
						return
					}
				}
			}()
		}
	}()
	u.Host = l.Addr().String()
	return u.String()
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

func TestPresenceIsTheUnionOfThePodsAndADeadPodsPeopleAreDropped(t *testing.T) {
	f := newFleet(t)
	a, b := f.pod(300*time.Millisecond), f.pod(300*time.Millisecond)
	room := uuid.NewString()
	_ = a.InitRoom(ctx, room, "o", time.Minute)
	_ = a.SetPresence(ctx, room, "on-a", true, 1000, time.Minute)
	_ = b.SetPresence(ctx, room, "on-b", true, 2000, time.Minute)

	seen := func() map[string]rooms.PresenceEntry {
		es, _ := b.Presence(ctx, room)
		out := map[string]rooms.PresenceEntry{}
		for _, e := range es {
			out[e.User] = e
		}
		return out
	}
	if u := seen(); len(u) != 2 || u["on-a"].Away != 0 || u["on-b"].Away != 0 {
		t.Fatalf("pod b sees %+v, want both connected", u)
	}

	// Nobody can clean up after a process that has died, so its entries have
	// to change meaning by themselves: dropped, when it was last heard from.
	abandoned := time.Now().UnixMilli()
	a.Abandon()
	waitFor(t, "the dead pod's people to count as dropped", func() bool { return seen()["on-a"].Away != 0 })
	u := seen()
	if got := u["on-a"]; got.Away > abandoned || got.Away < abandoned-1000 || got.Since != 1000 {
		t.Fatalf("dropped at %d since %d; the pod was last heard from just before %d", got.Away, got.Since, abandoned)
	}
	if u["on-b"].Away != 0 {
		t.Fatal("the living pod's own entry went with the dead one")
	}
}

// A death is news exactly once, being alive is not news, and coming back is:
// a pod that was only cut off from Redis still has its people.
func TestAPodIsToldWhenAnotherDies(t *testing.T) {
	f := newFleet(t)
	b := f.pod(300 * time.Millisecond)
	var mu sync.Mutex
	var heard []rooms.Peer
	b.Attach(func(string, []byte) {}, func(p rooms.Peer) {
		mu.Lock()
		defer mu.Unlock()
		heard = append(heard, p)
	})
	news := func() []rooms.Peer {
		mu.Lock()
		defer mu.Unlock()
		return append([]rooms.Peer(nil), heard...)
	}

	a := f.pod(300 * time.Millisecond)
	time.Sleep(400 * time.Millisecond)
	if n := news(); len(n) != 0 {
		t.Fatalf("with everybody alive pod b was told %+v", n)
	}
	a.Abandon()
	waitFor(t, "the death to be noticed", func() bool { return len(news()) > 0 })
	time.Sleep(400 * time.Millisecond)
	if n := news(); len(n) != 1 || n[0].Pod != a.Pod() || n[0].Alive {
		t.Fatalf("told %+v, want one death, of %s", n, a.Pod())
	}

	// What the other pod's heartbeat does when it can reach Redis again.
	opts, _ := redis.ParseURL(f.url)
	rdb := redis.NewClient(opts)
	defer rdb.Close() //nolint:errcheck
	rdb.Set(ctx, f.prefix+"pod:"+a.Pod(), "1", time.Minute)
	waitFor(t, "the return to be noticed", func() bool { return len(news()) == 2 })
	if n := news(); !n[1].Alive {
		t.Fatalf("a returning pod was reported as %+v", n[1])
	}
}

func TestAPodThatSaysGoodbyeIsNoticedAtOnce(t *testing.T) {
	f := newFleet(t)
	a, b := f.pod(time.Minute), f.pod(time.Minute)
	room := uuid.NewString()
	_ = a.InitRoom(ctx, room, "o", time.Minute)
	_ = a.SetPresence(ctx, room, "on-a", true, 1000, time.Minute)
	if es, _ := b.Presence(ctx, room); len(es) != 1 || es[0].Away != 0 {
		t.Fatalf("before: %+v", es)
	}
	_ = a.Close()
	if es, _ := b.Presence(ctx, room); len(es) != 1 || es[0].Away == 0 {
		t.Fatalf("a pod that shut down cleanly still vouches for its people: %+v", es)
	}
}
