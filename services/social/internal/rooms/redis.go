package rooms

import (
	"context"
	"errors"
	"fmt"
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
	// This pod's name, for the presence entries it writes. Random by default,
	// which is right: a pod that restarts is a different pod, and its old
	// entries should stop counting rather than be inherited.
	Pod string
	// Prepended to every key and channel, so two fleets (or two test runs)
	// can share one Redis without seeing each other.
	Prefix string
	// How long a pod's entries are believed after it last said it was alive.
	AliveTTL time.Duration
}

// RedisBackplane is the Backplane for more than one pod.
//
//	earshot:room:{id}:state     HASH  version trackId status positionMs startedAtMs controller
//	earshot:room:{id}:presence  HASH  "{pod}|{user}" -> "{since}|{away}"
//	earshot:pod:{pod}           STRING, with a TTL: "this pod is alive"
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

	ps     *redis.PubSub
	cancel context.CancelFunc
	done   sync.WaitGroup
	// Closed by Abandon: stops saying "alive" without saying goodbye.
	abandon     chan struct{}
	abandonOnce sync.Once
}

const (
	defaultPrefix   = "earshot:"
	defaultAliveTTL = 15 * time.Second
)

// NewRedisBackplane connects, and starts telling the others this pod is alive.
func NewRedisBackplane(cfg RedisConfig) (*RedisBackplane, error) {
	opts, err := redis.ParseURL(cfg.URL)
	if err != nil {
		return nil, fmt.Errorf("REDIS_URL: %w", err)
	}
	if cfg.Pod == "" {
		cfg.Pod = uuid.NewString()
	}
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
	}
	runCtx, stop := context.WithCancel(context.Background())
	r.cancel = stop

	// One subscription connection for the whole pod, whatever the number of
	// rooms. It starts on this pod's own channel because a subscription has
	// to name something; rooms are added and removed as people arrive.
	r.ps = rdb.Subscribe(runCtx, r.podKey())
	msgs := r.ps.Channel(redis.WithChannelSize(4096))
	r.done.Add(2)
	go func() {
		defer r.done.Done()
		roomPrefix := r.prefix + "room:"
		for m := range msgs {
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
		r.alive(runCtx)
	}()
	return r, nil
}

// Pod is this pod's name, as the other pods see it.
func (r *RedisBackplane) Pod() string { return r.pod }

func (r *RedisBackplane) podKey() string { return r.prefix + "pod:" + r.pod }
func (r *RedisBackplane) stateKey(room string) string {
	return r.prefix + "room:" + room + ":state"
}
func (r *RedisBackplane) presenceKey(room string) string {
	return r.prefix + "room:" + room + ":presence"
}
func (r *RedisBackplane) channel(room string) string { return r.prefix + "room:" + room }

// alive is how the others know to keep believing this pod's presence entries.
// If it stops -- the process dies, the machine goes -- the key expires and
// every entry this pod wrote stops counting, with nobody having to clean up
// after a pod that cannot.
func (r *RedisBackplane) alive(ctx context.Context) {
	beat := func() {
		c, cancel := bpContext()
		defer cancel()
		_ = r.rdb.Set(c, r.podKey(), "1", r.aliveTTL).Err()
	}
	beat()
	t := time.NewTicker(r.aliveTTL / 3)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.abandon:
			return
		case <-t.C:
			beat()
		}
	}
}

// Abandon stops this pod saying it is alive, without saying goodbye. That is
// what a crash looks like from the outside, and the only way a test can ask
// "what do the other pods do about a pod that has died" without killing the
// test process.
func (r *RedisBackplane) Abandon() { r.abandonOnce.Do(func() { close(r.abandon) }) }

func (r *RedisBackplane) Attach(deliver func(roomID string, msg []byte)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.deliver = deliver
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
           'positionMs', ARGV[5], 'startedAtMs', ARGV[6])
redis.call('PEXPIRE', KEYS[1], ARGV[7])
if ARGV[9] ~= '' then redis.call('PUBLISH', ARGV[8], ARGV[9]) end
return 1`)

	controllerScript = redis.NewScript(`
local c = redis.call('HGET', KEYS[1], 'controller')
if not c then return -1 end
if c == ARGV[1] then return 0 end
redis.call('HSET', KEYS[1], 'controller', ARGV[1])
return 1`)

	// Keeps the earliest "since" this pod already had for the person, so that
	// a blink does not send somebody to the back of the line.
	presenceScript = redis.NewScript(`
local cur = redis.call('HGET', KEYS[1], ARGV[1])
local since = ARGV[2]
if cur then since = string.match(cur, '^(%d+)|') or since end
local away = '0'
if ARGV[3] == '0' then away = ARGV[2] end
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
			PositionMs: num("positionMs"), StartedAtMs: num("startedAtMs"),
		},
		Controller: h["controller"],
	}, nil
}

func (r *RedisBackplane) SwapState(ctx context.Context, roomID string, expect int64, next State, msg []byte, ttl time.Duration) (bool, error) {
	res, err := swapScript.Run(ctx, r.rdb, []string{r.stateKey(roomID)},
		expect, next.Version, next.TrackID, string(next.Status), next.PositionMs, next.StartedAtMs,
		ms(ttl), r.channel(roomID), string(msg)).Int()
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

func (r *RedisBackplane) Subscribe(ctx context.Context, roomID string) error {
	return r.ps.Subscribe(ctx, r.channel(roomID))
}

func (r *RedisBackplane) Unsubscribe(ctx context.Context, roomID string) error {
	return r.ps.Unsubscribe(ctx, r.channel(roomID))
}

func (r *RedisBackplane) SetPresence(ctx context.Context, roomID, user string, connected bool, nowMs int64, ttl time.Duration) error {
	flag := "0"
	if connected {
		flag = "1"
	}
	return presenceScript.Run(ctx, r.rdb, []string{r.presenceKey(roomID)},
		r.pod+"|"+user, nowMs, flag, ms(ttl)).Err()
}

func (r *RedisBackplane) ClearPresence(ctx context.Context, roomID, user string) error {
	return r.rdb.HDel(ctx, r.presenceKey(roomID), r.pod+"|"+user).Err()
}

func (r *RedisBackplane) Presence(ctx context.Context, roomID string) ([]PresenceEntry, error) {
	h, err := r.rdb.HGetAll(ctx, r.presenceKey(roomID)).Result()
	if err != nil {
		return nil, err
	}
	if len(h) == 0 {
		return nil, nil
	}

	// Which of the pods that wrote these are still answering? This pod always
	// is; the others have to have refreshed their key recently.
	pods := map[string]bool{r.pod: true}
	var names []string
	for field := range h {
		pod, _, _ := strings.Cut(field, "|")
		if _, seen := pods[pod]; !seen {
			pods[pod] = false
			names = append(names, pod)
		}
	}
	if len(names) > 0 {
		keys := make([]string, len(names))
		for i, n := range names {
			keys[i] = r.prefix + "pod:" + n
		}
		vals, err := r.rdb.MGet(ctx, keys...).Result()
		if err != nil {
			return nil, err
		}
		for i, v := range vals {
			pods[names[i]] = v != nil
		}
	}

	out := make([]PresenceEntry, 0, len(h))
	for field, val := range h {
		pod, user, ok := strings.Cut(field, "|")
		if !ok || !pods[pod] {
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
		out = append(out, PresenceEntry{Pod: pod, User: user, Since: s, Away: a})
	}
	return out, nil
}

// Close says goodbye: the pod's key is deleted so the others stop counting
// its entries at once instead of after the TTL.
func (r *RedisBackplane) Close() error {
	r.cancel()
	c, cancel := bpContext()
	_ = r.rdb.Del(c, r.podKey()).Err()
	cancel()
	err := r.ps.Close()
	r.done.Wait()
	return errors.Join(err, r.rdb.Close())
}
