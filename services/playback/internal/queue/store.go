// Package queue is what somebody listening alone has lined up, where they are
// in it, and what they played lately.
//
// Rooms have none of this here. What a room is playing is on the room's own
// clock, in social-svc.
package queue

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/urakovulugbek2006/earshot/pkg/order"
	"github.com/urakovulugbek2006/earshot/pkg/plays"
)

var (
	ErrNotFound = errors.New("queue: no such thing")
	ErrFull     = errors.New("queue: full")
	// ErrElsewhere is a device reporting where it is after another one took over.
	ErrElsewhere = errors.New("queue: another device is playing")
)

const (
	// A queue is read whole, and a playlist has to fit in it.
	MaxItems = 500
	// Playing is only believed this long after it was last said: a laptop whose
	// lid was closed never says that it stopped. Three reports, so that losing
	// one is not stopping.
	silence = 30 * time.Second
	// A track passed over on the way to another was not played. Well short of
	// the ten seconds between reports, so that the first one settles it.
	heard = 5 * time.Second
	// The history is a list to look down, not an archive.
	maxRecent = 200
)

type Item struct {
	ID      string
	TrackID string
	// SortKey is where it is in the order the queue is played in.
	SortKey string
	AddedBy string
	AddedAt time.Time
}

// Mode is how a queue is played.
type Mode struct {
	Shuffled bool
	// Repeat is "off", "all" or "one". It is kept here and acted on by whoever
	// is playing, which is the one that knows when a track has ended.
	Repeat string
}

type Queue struct {
	ID    string
	Mode  Mode
	Items []Item
}

// An item of a shuffled queue has a second key, and that is the one to go by.
const (
	byPlay      = `coalesce(i.play_key, i.sort_key)`
	itemColumns = `i.id, i.track_id, ` + byPlay + `, i.added_by, i.added_at`
)

var (
	lined    = order.List{Table: "playback.queue_items", Of: "queue_id", Key: "sort_key"}
	shuffled = order.List{Table: "playback.queue_items", Of: "queue_id", Key: "play_key"}
)

// Outbox is where this service says what has happened (ADR-0007).
const Outbox = "playback.outbox_events"

type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

type querier interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// queueOf is somebody's queue without what is in it. Everybody has one without
// asking. The lock is what to add to the query to get one, if anything.
func queueOf(ctx context.Context, q querier, user, lock string) (Queue, error) {
	var found Queue
	find := func() error {
		return q.QueryRow(ctx, `select id, shuffled, repeat from playback.queues where user_id = $1 `+lock, user).
			Scan(&found.ID, &found.Mode.Shuffled, &found.Mode.Repeat)
	}
	err := find()
	if !errors.Is(err, pgx.ErrNoRows) {
		return found, err
	}
	if _, err := q.Exec(ctx, `insert into playback.queues (user_id) values ($1)
		on conflict (user_id) where user_id is not null do nothing`, user); err != nil {
		return Queue{}, err
	}
	return found, find()
}

func itemsOf(ctx context.Context, q querier, queue string) ([]Item, error) {
	rows, err := q.Query(ctx, `select `+itemColumns+` from playback.queue_items i
		where i.queue_id = $1 order by `+byPlay, queue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Item])
}

func (s *Store) Get(ctx context.Context, user string) (Queue, error) {
	q, err := queueOf(ctx, s.pool, user, "")
	if err != nil {
		return Queue{}, err
	}
	q.Items, err = itemsOf(ctx, s.pool, q.ID)
	return q, err
}

// edit runs fn with somebody's queue locked, because two of their devices may
// be at it at once and must not be given the same key.
func (s *Store) edit(ctx context.Context, user string, fn func(tx pgx.Tx, q Queue) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		q, err := queueOf(ctx, tx, user, "for update")
		if err != nil {
			return err
		}
		return fn(tx, q)
	})
}

// Replace puts these tracks in the queue in place of whatever was there. If it
// is shuffled, so are they, except that the one at first is played first.
func (s *Store) Replace(ctx context.Context, user string, tracks []string, first int, by Artists) (now Queue, err error) {
	err = s.edit(ctx, user, func(tx pgx.Tx, q Queue) error {
		if _, err := tx.Exec(ctx, `delete from playback.queue_items where queue_id = $1`, q.ID); err != nil {
			return err
		}
		keys := order.Spread(len(tracks))
		var play []*string
		if q.Mode.Shuffled {
			play = make([]*string, len(tracks))
			for at, track := range shuffle(by.of(tracks), first) {
				play[track] = &keys[at]
			}
		}
		if _, err := tx.Exec(ctx,
			`insert into playback.queue_items (queue_id, track_id, sort_key, play_key, added_by)
			 select $1, n.track, n.key, n.play, $2
			   from unnest($3::uuid[], $4::text[], $5::text[]) as n (track, key, play)`,
			q.ID, user, tracks, keys, play); err != nil {
			return err
		}
		now = q
		now.Items, err = itemsOf(ctx, tx, q.ID)
		return err
	})
	return now, err
}

// Artists is whose the tracks are, by track. Nothing here knows, so whoever
// asks for a shuffle says. One it leaves out is taken to be somebody else's.
type Artists map[string]string

func (by Artists) of(tracks []string) []string {
	artists := make([]string, len(tracks))
	for i, track := range tracks {
		if artists[i] = by[track]; artists[i] == "" {
			artists[i] = track
		}
	}
	return artists
}

// SetRepeat and SetShuffled leave the rest of the mode alone, so that two
// devices changing one each do not undo each other.
func (s *Store) SetRepeat(ctx context.Context, user, repeat string) error {
	return s.edit(ctx, user, func(tx pgx.Tx, q Queue) error {
		_, err := tx.Exec(ctx, `update playback.queues set repeat = $2 where id = $1`, q.ID, repeat)
		return err
	})
}

// SetShuffled shuffles the queue with the item first at the top of it, or puts
// it back into the order it was lined up in. A shuffled queue is not shuffled
// again: that the other device asked too does not mean twice.
//
// All of it is shuffled and not only what is still to come. A playlist started
// in the middle has tracks above that one which nobody has heard.
func (s *Store) SetShuffled(ctx context.Context, user string, on bool, first string, by Artists) error {
	return s.edit(ctx, user, func(tx pgx.Tx, q Queue) error {
		if q.Mode.Shuffled == on {
			return nil
		}
		if _, err := tx.Exec(ctx, `update playback.queues set shuffled = $2 where id = $1`, q.ID, on); err != nil {
			return err
		}
		if !on {
			_, err := tx.Exec(ctx, `update playback.queue_items set play_key = null where queue_id = $1`, q.ID)
			return err
		}
		found, err := itemsOf(ctx, tx, q.ID)
		if err != nil {
			return err
		}
		tracks, ids := make([]string, len(found)), make([]string, len(found))
		for i, item := range found {
			tracks[i] = item.TrackID
		}
		at := slices.IndexFunc(found, func(i Item) bool { return i.ID == first })
		for i, from := range shuffle(by.of(tracks), at) {
			ids[i] = found[from].ID
		}
		_, err = tx.Exec(ctx, `update playback.queue_items i set play_key = n.key
			  from unnest($1::uuid[], $2::text[]) as n (id, key) where i.id = n.id`, ids, order.Spread(len(ids)))
		return err
	})
}

// Clear takes out everything except what is playing.
func (s *Store) Clear(ctx context.Context, user string) error {
	return s.edit(ctx, user, func(tx pgx.Tx, q Queue) error {
		_, err := tx.Exec(ctx, `delete from playback.queue_items where queue_id = $1 and id not in
			(select queue_item_id from playback.play_states where user_id = $2 and queue_item_id is not null)`,
			q.ID, user)
		return err
	})
}

// Add puts a track after another item, or at the end if after is nil.
func (s *Store) Add(ctx context.Context, user, track string, after *string) (Item, error) {
	item := Item{TrackID: track, AddedBy: user}
	err := s.edit(ctx, user, func(tx pgx.Tx, q Queue) error {
		key, err := place(ctx, tx, lined, q, after, nil)
		if err != nil {
			return err
		}
		var play *string
		if q.Mode.Shuffled {
			// After the same one in both orders. "Next" is next, shuffled or not.
			key, err := place(ctx, tx, shuffled, q, after, nil)
			if err != nil {
				return err
			}
			play = &key
		}
		var count int
		if err := tx.QueryRow(ctx,
			`select count(*) from playback.queue_items where queue_id = $1`, q.ID).Scan(&count); err != nil {
			return err
		}
		if count >= MaxItems {
			// What has been played stays above what is playing, so a queue that
			// is only ever added to fills up with the past. The oldest of it
			// makes room; what is still to come does not.
			tag, err := tx.Exec(ctx, `delete from playback.queue_items where id = (
				select i.id from playback.queue_items i
				  join playback.play_states s on s.user_id = $2
				  join playback.queue_items c on c.id = s.queue_item_id
				 where i.queue_id = $1 and `+byPlay+` < coalesce(c.play_key, c.sort_key)
				 order by `+byPlay+` limit 1)`, q.ID, user)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return ErrFull
			}
		}
		return tx.QueryRow(ctx,
			`insert into playback.queue_items as i (queue_id, track_id, sort_key, play_key, added_by)
			 values ($1, $2, $3, $4, $5) returning id, `+byPlay+`, added_at`, q.ID, track, key, play, user).Scan(&item.ID, &item.SortKey, &item.AddedAt)
	})
	return item, err
}

func (s *Store) Move(ctx context.Context, user, itemID string, after, before *string) (Item, error) {
	var item Item
	err := s.edit(ctx, user, func(tx pgx.Tx, q Queue) error {
		// Only the order that is on the screen. The other is as it was left.
		list := lined
		if q.Mode.Shuffled {
			list = shuffled
		}
		key, err := place(ctx, tx, list, q, after, before)
		if err != nil {
			return err
		}
		item, err = scanItem(tx.QueryRow(ctx,
			`update playback.queue_items i set `+list.Key+` = $3 where i.id = $2 and i.queue_id = $1
			 returning `+itemColumns, q.ID, itemID, key))
		return err
	})
	return item, err
}

func (s *Store) Remove(ctx context.Context, user, itemID string) error {
	return s.edit(ctx, user, func(tx pgx.Tx, q Queue) error {
		tag, err := tx.Exec(ctx,
			`delete from playback.queue_items where id = $2 and queue_id = $1`, q.ID, itemID)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func place(ctx context.Context, tx pgx.Tx, list order.List, q Queue, after, before *string) (string, error) {
	key, err := list.Place(ctx, tx, q.ID, after, before)
	if errors.Is(err, order.ErrNoNeighbour) {
		return "", ErrNotFound
	}
	return key, err
}

func scanItem(row pgx.Row) (Item, error) {
	var i Item
	err := row.Scan(&i.ID, &i.TrackID, &i.SortKey, &i.AddedBy, &i.AddedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	return i, err
}

// ── where they are ──────────────────────────────────────────────────────

// State is where somebody is, as of now and not as of the last report.
type State struct {
	Item       *Item
	PositionMs int64
	Playing    bool
	DeviceID   *string
	UpdatedAt  time.Time
}

func (s *Store) State(ctx context.Context, user string) (State, error) {
	var st State
	var item *string
	// Worked out here, because a device that asks has a clock of its own.
	err := s.pool.QueryRow(ctx,
		`with s as (
		   select *, clock_timestamp() - updated_at as ago,
		          is_playing and updated_at > clock_timestamp() - $2::interval as live
		     from playback.play_states where user_id = $1)
		 select queue_item_id, live, device_id, updated_at,
		        position_ms + case when live then (extract(epoch from ago) * 1000)::bigint else 0 end
		   from s`, user, silence).Scan(&item, &st.Playing, &st.DeviceID, &st.UpdatedAt, &st.PositionMs)
	if errors.Is(err, pgx.ErrNoRows) {
		return State{UpdatedAt: time.Now()}, nil
	}
	if err != nil {
		return State{}, err
	}
	if item == nil {
		// Taken out of the queue. A position in nothing is no position.
		return State{DeviceID: st.DeviceID, UpdatedAt: st.UpdatedAt}, nil
	}
	i, err := scanItem(s.pool.QueryRow(ctx,
		`select `+itemColumns+` from playback.queue_items i where i.id = $1`, *item))
	if errors.Is(err, ErrNotFound) {
		// Taken out between the two reads.
		return State{DeviceID: st.DeviceID, UpdatedAt: st.UpdatedAt}, nil
	}
	st.Item = &i
	return st, err
}

// Report is one device saying where it is.
type Report struct {
	DeviceID   string
	ItemID     string
	PositionMs int64
	Playing    bool
	// Finished is that the track played to its end.
	Finished bool
	// Take is that somebody pressed play on this device. Only that moves the
	// playing from one device to another: were every report believed, two that
	// play would keep overwriting each other and neither would find out.
	Take bool
}

func (s *Store) Report(ctx context.Context, user string, r Report) error {
	if r.Finished {
		// It starts from the beginning when it is played again.
		r.PositionMs, r.Playing = 0, false
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var track string
		err := tx.QueryRow(ctx,
			`select i.track_id from playback.queue_items i join playback.queues q on q.id = i.queue_id
			  where i.id = $1 and q.user_id = $2 for key share of i`, r.ItemID, user).Scan(&track)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		soFar, err := listened(ctx, tx, user, r)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx,
			`insert into playback.play_states as s
			        (user_id, queue_item_id, position_ms, is_playing, device_id, updated_at, track_id, heard_ms)
			 values ($1, $2, $3, $4, $5, clock_timestamp(), $7, $8)
			 on conflict (user_id) do update
			    set queue_item_id = excluded.queue_item_id, position_ms = excluded.position_ms,
			        is_playing = excluded.is_playing, device_id = excluded.device_id,
			        updated_at = excluded.updated_at, track_id = excluded.track_id, heard_ms = excluded.heard_ms
			  where $6 or s.device_id = excluded.device_id`,
			user, r.ItemID, r.PositionMs, r.Playing, r.DeviceID, r.Take, track, soFar.Milliseconds())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrElsewhere
		}
		if r.Finished || (!r.Take && r.PositionMs >= heard.Milliseconds()) {
			return remember(ctx, tx, user, track)
		}
		return nil
	})
}

// listened adds the time since the last report to the listen that was going on,
// notes a play if that made it one, and says how much has been heard of the one
// that goes on from here.
//
// The time is this server's. The position is not looked at: a player can say
// any, and somebody who goes back to hear a part again has heard no less. If
// the report is then refused, all of this is undone with it.
func listened(ctx context.Context, tx pgx.Tx, user string, r Report) (time.Duration, error) {
	var item, track *string
	var heardMs, sinceMs int64
	err := tx.QueryRow(ctx,
		`select queue_item_id, track_id, heard_ms,
		        case when is_playing and clock_timestamp() - updated_at < $2::interval
		             then extract(epoch from clock_timestamp() - updated_at) * 1000 else 0 end::bigint
		   from playback.play_states where user_id = $1 for update`,
		user, silence).Scan(&item, &track, &heardMs, &sinceMs)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	before := time.Duration(heardMs) * time.Millisecond
	heard := before + time.Duration(sinceMs)*time.Millisecond
	if before < plays.After && heard >= plays.After && track != nil {
		if err := plays.Note(ctx, tx, Outbox, plays.Event{
			ID: uuid.NewString(), UserID: user, TrackID: *track, HeardAt: time.Now(),
		}); err != nil {
			return 0, err
		}
	}
	if r.Finished || item == nil || *item != r.ItemID {
		return 0, nil
	}
	// No more than it takes, or a track left on repeat by seeking would one day
	// not fit in the column.
	return min(heard, plays.After), nil
}

// ── what they played lately ─────────────────────────────────────────────

func remember(ctx context.Context, tx pgx.Tx, user, track string) error {
	var isNew bool
	err := tx.QueryRow(ctx,
		`insert into playback.recently_played (user_id, track_id, played_at) values ($1, $2, clock_timestamp())
		 on conflict (user_id, track_id) do update set played_at = excluded.played_at
		 returning xmax = 0`, user, track).Scan(&isNew)
	if err != nil || !isNew {
		return err
	}
	_, err = tx.Exec(ctx,
		`delete from playback.recently_played where user_id = $1 and track_id in
		   (select track_id from playback.recently_played where user_id = $1 order by played_at desc offset $2)`,
		user, maxRecent)
	return err
}

// Recent is the tracks somebody played, the latest first.
func (s *Store) Recent(ctx context.Context, user string, limit int) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`select track_id::text from playback.recently_played where user_id = $1
		  order by played_at desc limit $2`, user, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
