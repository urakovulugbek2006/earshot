// Package library is playlists and likes: the half of social-svc that is
// ordinary CRUD (ADR-0018).
//
// It shares no table and no connection pool with the rooms, and imports
// nothing of theirs. That is what keeps moving it out a deployment change.
package library

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound  = errors.New("library: no such thing")
	ErrForbidden = errors.New("library: somebody else's")
	ErrFull      = errors.New("library: the playlist is full")
	ErrBadCursor = errors.New("library: unreadable cursor")
)

const (
	// A playlist is read whole, so there has to be a whole that is not too big.
	MaxItems = 500
	// Keys grow by a digit for every few items put in the same gap. Past this
	// the playlist gets fresh ones; the column stops at 100.
	maxKeyLength = 40
)

type Playlist struct {
	ID          string
	OwnerID     string
	Title       string
	Description *string
	Visibility  string
	UpdatedAt   time.Time
	TrackCount  int
}

type Item struct {
	ID      string
	TrackID string
	SortKey string
	AddedAt time.Time
}

type Like struct {
	TrackID string
	At      time.Time
}

type Store struct{ pool *pgxpool.Pool }

func NewStore(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

const playlistColumns = `p.id, p.owner_user_id, p.title, p.description, p.visibility, p.updated_at,
	(select count(*) from social.playlist_items i where i.playlist_id = p.id)`

func scanPlaylist(row pgx.Row) (Playlist, error) {
	var p Playlist
	err := row.Scan(&p.ID, &p.OwnerID, &p.Title, &p.Description, &p.Visibility, &p.UpdatedAt, &p.TrackCount)
	if errors.Is(err, pgx.ErrNoRows) {
		return Playlist{}, ErrNotFound
	}
	return p, err
}

func (s *Store) Create(ctx context.Context, owner, title string, description *string, visibility string) (Playlist, error) {
	var p Playlist
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		p, err = scanPlaylist(tx.QueryRow(ctx,
			`insert into social.playlists as p (owner_user_id, title, description, visibility)
			 values ($1, $2, $3, $4) returning `+playlistColumns, owner, title, description, visibility))
		if err != nil {
			return err
		}
		return announce(ctx, tx, p.ID)
	})
	return p, err
}

// announce writes down that a playlist is not what it was, in the transaction
// that made it so (ADR-0007). For what it can be found by, which its tracks are
// not part of.
func announce(ctx context.Context, tx pgx.Tx, id string) error {
	_, err := tx.Exec(ctx,
		`insert into social.outbox_events (aggregate_type, aggregate_id, event_type, payload)
		 values ('playlist', $1, 'PlaylistChanged', '{}')`, id)
	return err
}

// Public is the ones among these that everybody may see.
func (s *Store) Public(ctx context.Context, ids []string) ([]Playlist, error) {
	rows, err := s.pool.Query(ctx,
		`select `+playlistColumns+` from social.playlists p
		  where p.id = any($1::uuid[]) and p.visibility = 'public'
		  order by array_position($1::uuid[], p.id)`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Playlist, error) { return scanPlaylist(r) })
}

// Mine is somebody's playlists, last touched first.
func (s *Store) Mine(ctx context.Context, owner, cursor string, limit int) ([]Playlist, string, error) {
	at, id, err := readCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := s.pool.Query(ctx,
		`select `+playlistColumns+` from social.playlists p
		  where p.owner_user_id = $1 and ($2::timestamptz is null or (p.updated_at, p.id) < ($2, $3::uuid))
		  order by p.updated_at desc, p.id desc limit $4`, owner, at, id, limit+1)
	if err != nil {
		return nil, "", err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Playlist, error) { return scanPlaylist(r) })
	if err != nil || len(out) <= limit {
		return out, "", err
	}
	last := out[limit-1]
	return out[:limit], writeCursor(last.UpdatedAt, last.ID), nil
}

// Get is a playlist and what is in it, for its owner or for anybody it is not
// private to. A private one is reported missing rather than forbidden: that it
// exists is part of what is private.
func (s *Store) Get(ctx context.Context, id, viewer string) (Playlist, []Item, error) {
	p, err := scanPlaylist(s.pool.QueryRow(ctx,
		`select `+playlistColumns+` from social.playlists p
		  where p.id = $1 and (p.owner_user_id = $2 or p.visibility <> 'private')`, id, viewer))
	if err != nil {
		return Playlist{}, nil, err
	}
	rows, err := s.pool.Query(ctx,
		`select id, track_id, sort_key, added_at from social.playlist_items
		  where playlist_id = $1 order by sort_key`, id)
	if err != nil {
		return Playlist{}, nil, err
	}
	items, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Item])
	// Counted here, not by the query before: something may have been added
	// between the two, and the answer should agree with itself.
	p.TrackCount = len(items)
	return p, items, err
}

// Change is the fields to write. Nil is left alone, except that Describe says
// whether Description is meant, because nil is one of its values.
type Change struct {
	Title       *string
	Describe    bool
	Description *string
	Visibility  *string
}

func (s *Store) Update(ctx context.Context, id, by string, c Change) (Playlist, error) {
	var p Playlist
	err := s.edit(ctx, id, by, func(tx pgx.Tx) error {
		var err error
		p, err = scanPlaylist(tx.QueryRow(ctx,
			`update social.playlists p
			    set title = coalesce($2, title), visibility = coalesce($3, visibility),
			        description = case when $4 then $5 else description end
			  where id = $1 returning `+playlistColumns, id, c.Title, c.Visibility, c.Describe, c.Description))
		if err != nil {
			return err
		}
		return announce(ctx, tx, id)
	})
	return p, err
}

func (s *Store) Delete(ctx context.Context, id, by string) error {
	return s.edit(ctx, id, by, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from social.playlists where id = $1`, id); err != nil {
			return err
		}
		return announce(ctx, tx, id)
	})
}

// edit runs fn on a playlist that by owns, with the playlist locked. Two tabs
// rearranging one playlist would otherwise both read the same two neighbours
// and make the same key.
func (s *Store) edit(ctx context.Context, id, by string, fn func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var owner, visibility string
		err := tx.QueryRow(ctx,
			`select owner_user_id, visibility from social.playlists where id = $1 for update`, id).
			Scan(&owner, &visibility)
		switch {
		case errors.Is(err, pgx.ErrNoRows), err == nil && owner != by && visibility == "private":
			return ErrNotFound
		case err != nil:
			return err
		case owner != by:
			return ErrForbidden
		}
		// The clock and not now(), which is when the transaction began: one
		// that waited for the lock would be dated before what it waited for.
		if _, err := tx.Exec(ctx,
			`update social.playlists set updated_at = clock_timestamp() where id = $1`, id); err != nil {
			return err
		}
		return fn(tx)
	})
}

// Add puts a track after another item, or at the end if after is nil.
func (s *Store) Add(ctx context.Context, id, by, trackID string, after *string) (Item, error) {
	item := Item{TrackID: trackID}
	err := s.edit(ctx, id, by, func(tx pgx.Tx) error {
		var count int
		if err := tx.QueryRow(ctx,
			`select count(*) from social.playlist_items where playlist_id = $1`, id).Scan(&count); err != nil {
			return err
		}
		if count >= MaxItems {
			return ErrFull
		}
		key, err := place(ctx, tx, id, after, nil)
		if err != nil {
			return err
		}
		return tx.QueryRow(ctx,
			`insert into social.playlist_items (playlist_id, track_id, sort_key) values ($1, $2, $3)
			 returning id, sort_key, added_at`, id, trackID, key).Scan(&item.ID, &item.SortKey, &item.AddedAt)
	})
	return item, err
}

// Move puts an item right after one neighbour, or right before the other.
//
// The two were next to each other on the screen of whoever moved it, and may
// not be any more. After is believed first, and before is there for when after
// has gone or there was nothing above.
func (s *Store) Move(ctx context.Context, id, by, itemID string, after, before *string) (Item, error) {
	var item Item
	err := s.edit(ctx, id, by, func(tx pgx.Tx) error {
		key, err := place(ctx, tx, id, after, before)
		if err != nil {
			return err
		}
		err = tx.QueryRow(ctx,
			`update social.playlist_items set sort_key = $3 where id = $2 and playlist_id = $1
			 returning id, track_id, sort_key, added_at`, id, itemID, key).
			Scan(&item.ID, &item.TrackID, &item.SortKey, &item.AddedAt)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		return err
	})
	return item, err
}

func (s *Store) Remove(ctx context.Context, id, by, itemID string) error {
	return s.edit(ctx, id, by, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx,
			`delete from social.playlist_items where id = $2 and playlist_id = $1`, id, itemID)
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		return err
	})
}

// place is a free key at the spot described. With neither neighbour given it is
// the end.
func place(ctx context.Context, tx pgx.Tx, id string, after, before *string) (string, error) {
	keyOf := func(item *string) (key string, err error) {
		if item == nil {
			return "", nil
		}
		err = tx.QueryRow(ctx,
			`select sort_key from social.playlist_items where playlist_id = $1 and id = $2`, id, *item).Scan(&key)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return key, err
	}
	find := func() (string, error) {
		lo, err := keyOf(after)
		if err != nil {
			return "", err
		}
		hi := ""
		if lo == "" {
			if hi, err = keyOf(before); err != nil {
				return "", err
			}
			if hi == "" && (after != nil || before != nil) {
				return "", ErrNotFound
			}
		}
		switch {
		case lo != "":
			err = tx.QueryRow(ctx,
				`select coalesce(min(sort_key), '') from social.playlist_items
				  where playlist_id = $1 and sort_key > $2`, id, lo).Scan(&hi)
		default:
			err = tx.QueryRow(ctx,
				`select coalesce(max(sort_key), '') from social.playlist_items
				  where playlist_id = $1 and ($2 = '' or sort_key < $2)`, id, hi).Scan(&lo)
		}
		return Between(lo, hi), err
	}
	key, err := find()
	if err != nil || len(key) <= maxKeyLength {
		return key, err
	}
	if err := respace(ctx, tx, id); err != nil {
		return "", err
	}
	return find()
}

// respace gives every item a fresh short key, in the same order.
func respace(ctx context.Context, tx pgx.Tx, id string) error {
	rows, err := tx.Query(ctx,
		`select id::text from social.playlist_items where playlist_id = $1 order by sort_key`, id)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	// Out of the way first. The unique index is checked row by row, and a new
	// key may be one that a later row still has. '~' is after every digit.
	if _, err := tx.Exec(ctx,
		`update social.playlist_items set sort_key = '~' || id where playlist_id = $1`, id); err != nil {
		return err
	}
	_, err = tx.Exec(ctx,
		`update social.playlist_items i set sort_key = n.key
		   from unnest($1::uuid[], $2::text[]) as n (id, key) where i.id = n.id`, ids, Spread(len(ids)))
	return err
}

// ── likes ───────────────────────────────────────────────────────────────

// Like is idempotent, and a second one does not move the track to the top:
// the list is by when it was first liked.
func (s *Store) Like(ctx context.Context, user, trackID string) error {
	_, err := s.pool.Exec(ctx,
		`insert into social.track_likes (user_id, track_id) values ($1, $2) on conflict do nothing`, user, trackID)
	return err
}

func (s *Store) Unlike(ctx context.Context, user, trackID string) error {
	_, err := s.pool.Exec(ctx,
		`delete from social.track_likes where user_id = $1 and track_id = $2`, user, trackID)
	return err
}

func (s *Store) Likes(ctx context.Context, user, cursor string, limit int) ([]Like, string, error) {
	at, id, err := readCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := s.pool.Query(ctx,
		`select track_id, created_at from social.track_likes
		  where user_id = $1 and ($2::timestamptz is null or (created_at, track_id) < ($2, $3::uuid))
		  order by created_at desc, track_id desc limit $4`, user, at, id, limit+1)
	if err != nil {
		return nil, "", err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Like])
	if err != nil || len(out) <= limit {
		return out, "", err
	}
	last := out[limit-1]
	return out[:limit], writeCursor(last.At, last.TrackID), nil
}

// LikedAmong is which of these tracks somebody likes.
func (s *Store) LikedAmong(ctx context.Context, user string, trackIDs []string) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`select track_id::text from social.track_likes where user_id = $1 and track_id = any($2::uuid[])`,
		user, trackIDs)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ── cursors ─────────────────────────────────────────────────────────────

func writeCursor(at time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString([]byte(at.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func readCursor(c string) (*time.Time, *string, error) {
	if c == "" {
		return nil, nil, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return nil, nil, ErrBadCursor
	}
	stamp, id, _ := strings.Cut(string(raw), "|")
	at, err := time.Parse(time.RFC3339Nano, stamp)
	if err != nil || !isUUID(id) {
		return nil, nil, ErrBadCursor
	}
	return &at, &id, nil
}
