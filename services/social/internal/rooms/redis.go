package rooms

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// RedisConfig is what a pod needs to join the others.
type RedisConfig struct {
	URL string
	// What to call this pod in logs and keys. Only a label: a random suffix
	// makes the real name, because a pod that restarts under the same name is
	// a different pod. Its heartbeat would otherwise vouch for connections
	// that died with the last process, and those people could never leave.
	Pod string
	// Prepended to every key and channel, so two fleets (or two test runs)
	// can share one Redis without seeing each other.
	Prefix string
	// How long a pod's entries are believed after it last said it was alive.
	AliveTTL time.Duration
}

// RedisBackplane is the Backplane for more than one pod.
//
//	earshot:room:{id}:state     HASH  version trackId status positionMs startedAtMs loadedAtMs controller
//	earshot:room:{id}:presence  HASH  "{pod}|{user}" -> "{since}|{away}"
//	earshot:pod:{pod}           STRING, with a TTL: "this pod is alive"
//	earshot:pods                ZSET  {pod} scored by when it last said so
//	earshot:room:{id}           the pub/sub channel for the room
//
// Every pod writes only its own presence fields, so there is nothing to
// contend over there; the room state is the only thing pods fight about, and
// the fight is a compare-and-set on its version.
type RedisBackplane struct {
	rdb      *redis.Client
	pod      string
	prefix   string
	aliveTTL time.Duration

	mu      sync.Mutex
	deliver func(roomID string, msg []byte)
	peer    func(Peer)
	// Who is waiting to hear that a channel is subscribed to.
	confirm map[string][]chan struct{}

	ps     *redis.PubSub
	cancel context.CancelFunc
	done   sync.WaitGroup
	// Closed by Abandon.
	abandon     chan struct{}
	abandonOnce sync.Once
}

const (
	defaultPrefix = "earshot:"
	// Comfortably inside PresenceGrace, so that a dead pod is noticed (after
	// at most this and a third) before its people's grace runs out.
	defaultAliveTTL = 15 * time.Second
	// How long a pod that has gone is remembered. It only has to exceed the
	// presence grace; past that, nothing it said can count.
	forgetPodAfter = time.Hour
)

// NewRedisBackplane connects, and starts telling the others this pod is alive.
func NewRedisBackplane(cfg RedisConfig) (*RedisBackplane, error) {
	opts, err := redis.ParseURL(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("REDIS_URL: %w", err)
	}
	if cfg.Pod == "" {
		cfg.Pod = "pod"
	}
	cfg.Pod += "-" + uuid.NewString()[:8]
	if cfg.Prefix == "" {
		cfg.Prefix = defaultPrefix
	}
	if cfg.AliveTTL <= 0 {
		cfg.AliveTTL = defaultAliveTTL
	}
	rdb := redis.NewClient(opts)
	ctx, cancel := bpContext()
	defer cancel()
	if err := rdb.Ping(ctx).Err(); err != nil {
		_ = rdb.Close()
		return nil, fmt.Errorf("redis is not answering: %w", err)
	}

	r := &RedisBackplane{
		rdb: rdb, pod: cfg.Pod, prefix: cfg.Prefix, aliveTTL: cfg.AliveTTL,
		abandon: make(chan struct{}),
		confirm: map[string][]chan struct{}{},
	}
	runCtx, stop := context.WithCancel(context.Background())
	r.cancel = stop

	// One subscription connection for the whole pod, whatever the number of
	// rooms. It starts on this pod's own channel because a subscription has
	// to name something; rooms are added and removed as people arrive.
	r.ps = rdb.Subscribe(runCtx, r.podKey())
	msgs := r.ps.ChannelWithSubscriptions(redis.WithChannelSize(4096))
	// The first heartbeat before anybody can be let in: a pod nobody has heard
	// from is one whose people do not count.
	peers := map[string]bool{}
	r.beat(peers)
	r.done.Add(2)
	go func() {
		defer r.done.Done()
		roomPrefix := r.prefix + "room:"
		for got := range msgs {
			if s, ok := got.(*redis.Subscription); ok && s.Kind == "subscribe" {
				r.confirmed(s.Channel)
			}
			m, ok := got.(*redis.Message)
			if !ok {
				continue
			}
			r.mu.Lock()
			deliver := r.deliver
			r.mu.Unlock()
			if deliver != nil && strings.HasPrefix(m.Channel, roomPrefix) {
				deliver(strings.TrimPrefix(m.Channel, roomPrefix), []byte(m.Payload))
			}
		}
	}()
	go func() {
		defer r.done.Done()
		r.alive(runCtx, peers)
	}()
	return r, nil
}

// Pod is this pod's name, as the other pods see it.
func (r *RedisBackplane) Pod() string { return r.pod }

func (r *RedisBackplane) podKey() string  { return r.prefix + "pod:" + r.pod }
func (r *RedisBackplane) podsKey() string { return r.prefix + "pods" }
func (r *RedisBackplane) stateKey(room string) string {
	return r.prefix + "room:" + room + ":state"
}
func (r *RedisBackplane) spentKey(room, user string) string {
	return r.stateKey(room) + ":spent:" + user
}

func (r *RedisBackplane) presenceKey(room string) string {
	return r.prefix + "room:" + room + ":presence"
}
func (r *RedisBackplane) channel(room string) string { return r.prefix + "room:" + room }

// alive is how the others know to keep believing this pod's presence entries,
// and how this pod learns that one of the others has gone. If it stops -- the
// process dies, the machine goes -- the key expires and every connection this
// pod claimed counts as dropped, with nobody having to clean up after a pod
// that cannot.
//
// The key's TTL decides who is alive, so that no pod's clock is asked; the
// score only says when, for the grace that follows.
func (r *RedisBackplane) alive(ctx context.Context, peers map[string]bool) {
	t := time.NewTicker(r.aliveTTL / 3)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.abandon:
			return
		case <-t.C:
			r.beat(peers)
		}
	}
}

func (r *RedisBackplane) beat(peers map[string]bool) {
	ctx, cancel := bpContext()
	defer cancel()
	now := time.Now()
	_, err := r.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		p.Set(ctx, r.podKey(), "1", r.aliveTTL)
		p.ZAdd(ctx, r.podsKey(), redis.Z{Score: float64(now.UnixMilli()), Member: r.pod})
		p.ZRemRangeByScore(ctx, r.podsKey(), "-inf",
			strconv.FormatInt(now.Add(-forgetPodAfter).UnixMilli(), 10))
		return nil
	})
	// With no Redis there is nothing to conclude about the others.
	if err == nil {
		r.watch(ctx, peers)
	}
}

// watch compares who is answering with who was a moment ago. Polled on the
// heartbeat rather than taken from Redis's expiry notifications: those are off
// unless the server is configured for them, and are not redelivered to a pod
// whose subscription happened to be down.
//
// A pod first seen already dead is reported too. This one may have started
// after the death and taken in the people it stranded, and then nobody else
// has a connection to tell.
func (r *RedisBackplane) watch(ctx context.Context, peers map[string]bool) {
	all, err := r.rdb.ZRangeWithScores(ctx, r.podsKey(), 0, -1).Result()
	if err != nil {
		return
	}
	seen := make(map[string]int64, len(all))
	var names []string
	for _, z := range all {
		if name, _ := z.Member.(string); name != r.pod {
			seen[name] = int64(z.Score)
			names = append(names, name)
		}
	}
	for name := range peers {
		if _, ok := seen[name]; !ok {
			delete(peers, name)
		}
	}
	if len(names) == 0 {
		return
	}
	answering, err := r.rdb.MGet(ctx, r.podKeys(names)...).Result()
	if err != nil {
		return
	}
	r.mu.Lock()
	tell := r.peer
	r.mu.Unlock()
	if tell == nil {
		return // not attached yet; the next beat will find the same news
	}
	for i, name := range names {
		alive := answering[i] != nil
		was, known := peers[name]
		if !known {
			was = true // so that being alive is no news, and being dead is
		}
		peers[name] = alive
		if alive != was {
			tell(Peer{Pod: name, Alive: alive, LastSeenMs: seen[name]})
		}
	}
}

func (r *RedisBackplane) podKeys(names []string) []string {
	keys := make([]string, len(names))
	for i, n := range names {
		keys[i] = r.prefix + "pod:" + n
	}
	return keys
}

// Abandon cuts this pod off from Redis without saying goodbye. That is what a
// crash looks like from the outside, and the only way a test can ask "what do
// the other pods do about a pod that has died" without killing the test
// process. The connection goes too, not just the heartbeat: a dead pod that
// can still publish would make the announcements the test is checking that
// somebody else makes.
func (r *RedisBackplane) Abandon() {
	r.abandonOnce.Do(func() {
		close(r.abandon)
		_ = r.rdb.Close()
	})
}

func (r *RedisBackplane) Attach(deliver func(roomID string, msg []byte), peer func(Peer)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deliver, r.peer = deliver, peer
}

var (
	initScript = redis.NewScript(`
if redis.call('EXISTS', KEYS[1]) == 0 then
  redis.call('HSET', KEYS[1], 'version', 1, 'trackId', '', 'status', 'paused',
             'positionMs', 0, 'startedAtMs', 0, 'controller', ARGV[1])
end
redis.call('PEXPIRE', KEYS[1], ARGV[2])
return 1`)

	// The heart of it. Compare-and-set on the version, the new state, the
	// expiry and the announcement are one atomic step: nothing can see the
	// state without its announcement already being on the way, and two pods
	// that win two swaps have their announcements published in the order they
	// won.
	swapScript = redis.NewScript(`
local v = redis.call('HGET', KEYS[1], 'version')
if not v then return -1 end
if tonumber(v) ~= tonumber(ARGV[1]) then return 0 end
redis.call('HSET', KEYS[1], 'version', ARGV[2], 'trackId', ARGV[3], 'status', ARGV[4],
           'positionMs', ARGV[5], 'startedAtMs', ARGV[6], 'loadedAtMs', ARGV[10])
redis.call('PEXPIRE', KEYS[1], ARGV[7])
if ARGV[9] ~= '' then redis.call('PUBLISH', ARGV[8], ARGV[9]) end
return 1`)

	controllerScript = redis.NewScript(`
local c = redis.call('HGET', KEYS[1], 'controller')
if not c then return -1 end
if c == ARGV[1] then return 0 end
redis.call('HSET', KEYS[1], 'controller', ARGV[1])
return 1`)

	// The newest first, never more than the limit of them: the last one in the
	// list is the one that has to be out of the window.
	spendScript = redis.NewScript(`
local limit = tonumber(ARGV[2])
local oldest = redis.call('LINDEX', KEYS[1], limit - 1)
if oldest and tonumber(ARGV[1]) - tonumber(oldest) < tonumber(ARGV[3]) then return 0 end
redis.call('LPUSH', KEYS[1], ARGV[1])
redis.call('LTRIM', KEYS[1], 0, limit - 1)
redis.call('PEXPIRE', KEYS[1], ARGV[3])
return 1`)

	// Dropping keeps the "since" already there, so that a blink does not send
	// somebody to the back of the line.
	presenceScript = redis.NewScript(`
local since, away = ARGV[2], '0'
if ARGV[3] == '0' then
  local cur = redis.call('HGET', KEYS[1], ARGV[1])
  if cur then since = string.match(cur, '^(%d+)|') or since end
  away = ARGV[2]
end
redis.call('HSET', KEYS[1], ARGV[1], since .. '|' .. away)
redis.call('PEXPIRE', KEYS[1], ARGV[4])
return 1`)
)

func ms(d time.Duration) int64 { return d.Milliseconds() }

func (r *RedisBackplane) InitRoom(ctx context.Context, roomID, owner string, ttl time.Duration) error {
	return initScript.Run(ctx, r.rdb, []string{r.stateKey(roomID)}, owner, ms(ttl)).Err()
}

func (r *RedisBackplane) LoadRoom(ctx context.Context, roomID string) (Snapshot, error) {
	h, err := r.rdb.HGetAll(ctx, r.stateKey(roomID)).Result()
	if err != nil {
		return Snapshot{}, err
	}
	if len(h) == 0 {
		return Snapshot{}, ErrRoomGone
	}
	num := func(k string) int64 {
		n, _ := strconv.ParseInt(h[k], 10, 64)
		return n
	}
	return Snapshot{
		State: State{
			Version: num("version"), TrackID: h["trackId"], Status: Status(h["status"]),
			PositionMs: num("positionMs"), StartedAtMs: num("startedAtMs"), LoadedAtMs: num("loadedAtMs"),
		},
		Controller: h["controller"],
	}, nil
}

func (r *RedisBackplane) SwapState(ctx context.Context, roomID string, expect int64, next State, msg []byte, ttl time.Duration) (bool, error) {
	res, err := swapScript.Run(ctx, r.rdb, []string{r.stateKey(roomID)},
		expect, next.Version, next.TrackID, string(next.Status), next.PositionMs, next.StartedAtMs,
		ms(ttl), r.channel(roomID), string(msg), next.LoadedAtMs).Int()
	if err != nil {
		return false, err
	}
	switch res {
	case 1:
		return true, nil
	case -1:
		return false, ErrRoomGone
	default:
		return false, nil
	}
}

func (r *RedisBackplane) SetController(ctx context.Context, roomID, user string) (bool, error) {
	res, err := controllerScript.Run(ctx, r.rdb, []string{r.stateKey(roomID)}, user).Int()
	if err != nil {
		return false, err
	}
	if res == -1 {
		return false, ErrRoomGone
	}
	return res == 1, nil
}

func (r *RedisBackplane) KeepRoom(ctx context.Context, roomID string, ttl time.Duration) error {
	_, err := r.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
		p.PExpire(ctx, r.stateKey(roomID), ttl)
		p.PExpire(ctx, r.presenceKey(roomID), ttl)
		return nil
	})
	return err
}

func (r *RedisBackplane) Publish(ctx context.Context, roomID string, msg []byte) error {
	return r.rdb.Publish(ctx, r.channel(roomID), string(msg)).Err()
}

// Subscribe returns once Redis has said so. The client only sends the command,
// and what another pod published before it arrived would be heard by nobody
// here: a listener let in with the state from before that change would stay on
// it until the next one.
func (r *RedisBackplane) Subscribe(ctx context.Context, roomID string) error {
	channel, done := r.channel(roomID), make(chan struct{})
	r.mu.Lock()
	r.confirm[channel] = append(r.confirm[channel], done)
	r.mu.Unlock()

	err := r.ps.Subscribe(ctx, channel)
	if err == nil {
		select {
		case <-done:
			return nil
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.confirm[channel] = slices.DeleteFunc(r.confirm[channel], func(c chan struct{}) bool { return c == done })
	if len(r.confirm[channel]) == 0 {
		delete(r.confirm, channel)
	}
	return err
}

func (r *RedisBackplane) confirmed(channel string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, done := range r.confirm[channel] {
		close(done)
	}
	delete(r.confirm, channel)
}

func (r *RedisBackplane) Unsubscribe(ctx context.Context, roomID string) error {
	return r.ps.Unsubscribe(ctx, r.channel(roomID))
}

func (r *RedisBackplane) SetPresence(ctx context.Context, roomID, user string, connected bool, atMs int64, ttl time.Duration) error {
	flag := "0"
	if connected {
		flag = "1"
	}
	return presenceScript.Run(ctx, r.rdb, []string{r.presenceKey(roomID)},
		r.pod+"|"+user, atMs, flag, ms(ttl)).Err()
}

func (r *RedisBackplane) ClearPresence(ctx context.Context, roomID, user string) error {
	return r.rdb.HDel(ctx, r.presenceKey(roomID), r.pod+"|"+user).Err()
}

func (r *RedisBackplane) ForgetPerson(ctx context.Context, roomID, user string) error {
	fields, err := r.rdb.HKeys(ctx, r.presenceKey(roomID)).Result()
	if err != nil {
		return err
	}
	theirs := slices.DeleteFunc(fields, func(f string) bool {
		_, who, _ := strings.Cut(f, "|")
		return who != user
	})
	if len(theirs) == 0 {
		return nil
	}
	return r.rdb.HDel(ctx, r.presenceKey(roomID), theirs...).Err()
}

func (r *RedisBackplane) Spend(ctx context.Context, roomID, user string, atMs int64, limit int, window time.Duration) (bool, error) {
	return spendScript.Run(ctx, r.rdb, []string{r.spentKey(roomID, user)}, atMs, limit, ms(window)).Bool()
}

func (r *RedisBackplane) Presence(ctx context.Context, roomID string) ([]PresenceEntry, error) {
	h, err := r.rdb.HGetAll(ctx, r.presenceKey(roomID)).Result()
	if err != nil {
		return nil, err
	}
	if len(h) == 0 {
		return nil, nil
	}

	// Which of the pods that wrote these are still answering, and when were
	// the rest last heard from? This pod always is; the others have to have
	// refreshed their key recently. Zero is alive, -1 is a pod gone so long
	// that it has been forgotten.
	pods := map[string]int64{r.pod: 0}
	var names []string
	for field := range h {
		pod, _, _ := strings.Cut(field, "|")
		if _, seen := pods[pod]; !seen {
			pods[pod] = -1
			names = append(names, pod)
		}
	}
	if len(names) > 0 {
		var answering *redis.SliceCmd
		var lastSeen *redis.FloatSliceCmd
		if _, err := r.rdb.Pipelined(ctx, func(p redis.Pipeliner) error {
			answering = p.MGet(ctx, r.podKeys(names)...)
			lastSeen = p.ZMScore(ctx, r.podsKey(), names...)
			return nil
		}); err != nil {
			return nil, err
		}
		for i, v := range answering.Val() {
			if v != nil {
				pods[names[i]] = 0
			} else if at := int64(lastSeen.Val()[i]); at > 0 {
				pods[names[i]] = at
			}
		}
	}

	out := make([]PresenceEntry, 0, len(h))
	for field, val := range h {
		pod, user, ok := strings.Cut(field, "|")
		diedAt := pods[pod]
		if !ok || diedAt < 0 {
			continue
		}
		since, away, ok := strings.Cut(val, "|")
		if !ok {
			continue
		}
		s, err1 := strconv.ParseInt(since, 10, 64)
		a, err2 := strconv.ParseInt(away, 10, 64)
		if err1 != nil || err2 != nil {
			continue
		}
		if a == 0 {
			a = diedAt
		}
		out = append(out, PresenceEntry{Pod: pod, User: user, Since: s, Away: a})
	}
	return out, nil
}

// Close says goodbye: the others count this pod's people as dropped from now,
// rather than finding out when the key expires. Dropped, not gone -- a pod
// closes because it is being replaced, and its people are about to turn up
// somewhere else.
func (r *RedisBackplane) Close() error {
	r.cancel()
	err := r.ps.Close()
	// Before the goodbye, or a heartbeat already on its way could land after
	// it and bring the key back for a whole TTL.
	r.done.Wait()
	c, cancel := bpContext()
	defer cancel()
	_, _ = r.rdb.Pipelined(c, func(p redis.Pipeliner) error {
		p.Del(c, r.podKey())
		p.ZAdd(c, r.podsKey(), redis.Z{Score: float64(time.Now().UnixMilli()), Member: r.pod})
		return nil
	})
	return errors.Join(err, r.rdb.Close())
}
