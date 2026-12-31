// Package queue is what somebody listening alone has lined up, where they are
// in it, and what they played lately.
//
// Rooms have none of this here. What a room is playing is on the room's own
// clock, in social-svc.
package queue

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/urakovulugbek2006/earshot/pkg/order"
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
	SortKey string
	AddedBy string
	AddedAt time.Time
}

const itemColumns = `i.id, i.track_id, i.sort_key, i.added_by, i.added_at`

var items = order.List{Table: "playback.queue_items", Of: "queue_id"}

type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

type querier interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
	Query(context.Context, string, ...any) (pgx.Rows, error)
	QueryRow(context.Context, string, ...any) pgx.Row
}

// queueOf is somebody's queue, which everybody has without asking for one.
func queueOf(ctx context.Context, q querier, user string) (id string, err error) {
	const find = `select id from playback.queues where user_id = $1`
	err = q.QueryRow(ctx, find, user).Scan(&id)
	if !errors.Is(err, pgx.ErrNoRows) {
		return id, err
	}
	if _, err := q.Exec(ctx, `insert into playback.queues (user_id) values ($1)
		on conflict (user_id) where user_id is not null do nothing`, user); err != nil {
		return "", err
	}
	return id, q.QueryRow(ctx, find, user).Scan(&id)
}

func itemsOf(ctx context.Context, q querier, queue string) ([]Item, error) {
	rows, err := q.Query(ctx, `select `+itemColumns+` from playback.queue_items i
		where i.queue_id = $1 order by i.sort_key`, queue)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Item])
}

func (s *Store) Get(ctx context.Context, user string) (id string, found []Item, err error) {
	if id, err = queueOf(ctx, s.pool, user); err != nil {
		return "", nil, err
	}
	found, err = itemsOf(ctx, s.pool, id)
	return id, found, err
}

// edit runs fn with somebody's queue locked, because two of their devices may
// be at it at once and must not be given the same key.
func (s *Store) edit(ctx context.Context, user string, fn func(tx pgx.Tx, queue string) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		id, err := queueOf(ctx, tx, user)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `select from playback.queues where id = $1 for update`, id); err != nil {
			return err
		}
		return fn(tx, id)
	})
}

// Replace puts these tracks in the queue in place of whatever was there.
func (s *Store) Replace(ctx context.Context, user string, tracks []string) (id string, now []Item, err error) {
	err = s.edit(ctx, user, func(tx pgx.Tx, queue string) error {
		id = queue
		if _, err := tx.Exec(ctx, `delete from playback.queue_items where queue_id = $1`, queue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx,
			`insert into playback.queue_items (queue_id, track_id, sort_key, added_by)
			 select $1, n.track, n.key, $2 from unnest($3::uuid[], $4::text[]) as n (track, key)`,
			queue, user, tracks, order.Spread(len(tracks))); err != nil {
			return err
		}
		now, err = itemsOf(ctx, tx, queue)
		return err
	})
	return id, now, err
}

// Clear takes out everything except what is playing.
func (s *Store) Clear(ctx context.Context, user string) error {
	return s.edit(ctx, user, func(tx pgx.Tx, queue string) error {
		_, err := tx.Exec(ctx, `delete from playback.queue_items where queue_id = $1 and id not in
			(select queue_item_id from playback.play_states where user_id = $2 and queue_item_id is not null)`,
			queue, user)
		return err
	})
}

// Add puts a track after another item, or at the end if after is nil.
func (s *Store) Add(ctx context.Context, user, track string, after *string) (Item, error) {
	item := Item{TrackID: track, AddedBy: user}
	err := s.edit(ctx, user, func(tx pgx.Tx, queue string) error {
		key, err := place(ctx, tx, queue, after, nil)
		if err != nil {
			return err
		}
		var count int
		if err := tx.QueryRow(ctx,
			`select count(*) from playback.queue_items where queue_id = $1`, queue).Scan(&count); err != nil {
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
				 where i.queue_id = $1 and i.sort_key < c.sort_key order by i.sort_key limit 1)`, queue, user)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return ErrFull
			}
		}
		return tx.QueryRow(ctx,
			`insert into playback.queue_items (queue_id, track_id, sort_key, added_by) values ($1, $2, $3, $4)
			 returning id, sort_key, added_at`, queue, track, key, user).Scan(&item.ID, &item.SortKey, &item.AddedAt)
	})
	return item, err
}

func (s *Store) Move(ctx context.Context, user, itemID string, after, before *string) (Item, error) {
	var item Item
	err := s.edit(ctx, user, func(tx pgx.Tx, queue string) error {
		key, err := place(ctx, tx, queue, after, before)
		if err != nil {
			return err
		}
		item, err = scanItem(tx.QueryRow(ctx,
			`update playback.queue_items i set sort_key = $3 where i.id = $2 and i.queue_id = $1
			 returning `+itemColumns, queue, itemID, key))
		return err
	})
	return item, err
}

func (s *Store) Remove(ctx context.Context, user, itemID string) error {
	return s.edit(ctx, user, func(tx pgx.Tx, queue string) error {
		tag, err := tx.Exec(ctx,
			`delete from playback.queue_items where id = $2 and queue_id = $1`, queue, itemID)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

func place(ctx context.Context, tx pgx.Tx, queue string, after, before *string) (string, error) {
	key, err := items.Place(ctx, tx, queue, after, before)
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
		tag, err := tx.Exec(ctx,
			`insert into playback.play_states as s
			        (user_id, queue_item_id, position_ms, is_playing, device_id, updated_at)
			 values ($1, $2, $3, $4, $5, clock_timestamp())
			 on conflict (user_id) do update
			    set queue_item_id = excluded.queue_item_id, position_ms = excluded.position_ms,
			        is_playing = excluded.is_playing, device_id = excluded.device_id,
			        updated_at = excluded.updated_at
			  where $6 or s.device_id = excluded.device_id`,
			user, r.ItemID, r.PositionMs, r.Playing, r.DeviceID, r.Take)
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
