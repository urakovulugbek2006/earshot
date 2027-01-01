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

	"github.com/urakovulugbek2006/earshot/pkg/order"
	"github.com/urakovulugbek2006/earshot/pkg/web"
)

var (
	ErrNotFound  = errors.New("library: no such thing")
	ErrForbidden = errors.New("library: somebody else's")
	ErrFull      = errors.New("library: the playlist is full")
	ErrBadCursor = errors.New("library: unreadable cursor")
)

// A playlist is read whole, so there has to be a whole that is not too big.
const MaxItems = 500

var items = order.List{Table: "social.playlist_items", Of: "playlist_id", Key: "sort_key"}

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

func place(ctx context.Context, tx pgx.Tx, id string, after, before *string) (string, error) {
	key, err := items.Place(ctx, tx, id, after, before)
	if errors.Is(err, order.ErrNoNeighbour) {
		return "", ErrNotFound
	}
	return key, err
}

// ── likes and follows ───────────────────────────────────────────────────

// Kept is the ids of one kind of thing somebody keeps: the tracks they like,
// the artists they follow.
type Kept struct {
	pool          *pgxpool.Pool
	table, column string
}

func (s *Store) Likes() Kept   { return Kept{s.pool, "social.track_likes", "track_id"} }
func (s *Store) Follows() Kept { return Kept{s.pool, "social.artist_follows", "artist_id"} }

// Add is idempotent, and a second one does not move the thing to the top: the
// list is by when it was first kept.
func (k Kept) Add(ctx context.Context, user, id string) error {
	_, err := k.pool.Exec(ctx,
		`insert into `+k.table+` (user_id, `+k.column+`) values ($1, $2) on conflict do nothing`, user, id)
	return err
}

func (k Kept) Remove(ctx context.Context, user, id string) error {
	_, err := k.pool.Exec(ctx, `delete from `+k.table+` where user_id = $1 and `+k.column+` = $2`, user, id)
	return err
}

// List is a page of them, the last kept first.
func (k Kept) List(ctx context.Context, user, cursor string, limit int) ([]string, string, error) {
	at, id, err := readCursor(cursor)
	if err != nil {
		return nil, "", err
	}
	rows, err := k.pool.Query(ctx,
		`select `+k.column+`::text, created_at from `+k.table+`
		  where user_id = $1 and ($2::timestamptz is null or (created_at, `+k.column+`) < ($2, $3::uuid))
		  order by created_at desc, `+k.column+` desc limit $4`, user, at, id, limit+1)
	if err != nil {
		return nil, "", err
	}
	type entry struct {
		ID string
		At time.Time
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[entry])
	if err != nil {
		return nil, "", err
	}
	next := ""
	if len(found) > limit {
		found = found[:limit]
		next = writeCursor(found[limit-1].At, found[limit-1].ID)
	}
	ids := make([]string, len(found))
	for i, e := range found {
		ids[i] = e.ID
	}
	return ids, next, nil
}

// Among is which of these somebody keeps.
func (k Kept) Among(ctx context.Context, user string, ids []string) ([]string, error) {
	rows, err := k.pool.Query(ctx,
		`select `+k.column+`::text from `+k.table+` where user_id = $1 and `+k.column+` = any($2::uuid[])`, user, ids)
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
	if err != nil || !web.IsUUID(id) {
		return nil, nil, ErrBadCursor
	}
	return &at, &id, nil
}
