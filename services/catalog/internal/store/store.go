// Package store is catalog-svc's half of the database.
//
// It owns the `catalog` schema and nothing else touches it (ADR-0005). The
// worker that transcodes does not write these tables; it reports back and
// this package writes.
package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound = errors.New("catalog: not found")
	// ErrTaken is a track for a place on an album that another one has.
	ErrTaken = errors.New("catalog: the album has another track there")
)

type UploadStatus string

const (
	StatusReceived    UploadStatus = "received"
	StatusTranscoding UploadStatus = "transcoding"
	StatusPublished   UploadStatus = "published"
	StatusFailed      UploadStatus = "failed"
)

type Upload struct {
	ID            string
	UploadedBy    string
	OriginalKey   string
	Title         string
	ArtistName    string
	Status        UploadStatus
	FailureReason *string
	TrackID       *string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// AlbumTrack is where on an album an upload goes. One without is a single.
type AlbumTrack struct {
	Title    string
	Position int
}

// MostGenres is how many one track can have. One that is everything is found
// under everything, and then a genre says nothing.
const MostGenres = 5

// MostOnAlbum keeps an album to what the BFF can ask about in one question. A
// bigger box set than that is several albums.
const MostOnAlbum = 100

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// CreateUpload records a stored object as work to be done.
//
// The row and its outbox event go in with one transaction, which is the
// whole point of ADR-0007: there is no window where the upload exists and
// nobody has been told about it, and none where an event names a row that
// was rolled back.
func (s *Store) CreateUpload(ctx context.Context, id, uploadedBy, originalKey, title, artistName string, on *AlbumTrack, genres []string) (Upload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Upload{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	var u Upload
	var album *string
	var position *int
	if on != nil {
		album, position = &on.Title, &on.Position
	}
	// The id is given, not generated here. The storage key contains it, and
	// an object whose name does not match its row is an hour lost by
	// whoever has to work out which upload a stray file belongs to.
	err = tx.QueryRow(ctx,
		`insert into catalog.uploads (id, uploaded_by, original_key, title, artist_name, album_title, album_position, genres, status)
		      values ($1, $2, $3, $4, $5, $6, $7, coalesce($8::text[], '{}'), 'received')
		   returning id, uploaded_by, original_key, coalesce(title, ''),
		             coalesce(artist_name, ''), status, failure_reason,
		             track_id, created_at, updated_at`,
		id, uploadedBy, originalKey, title, artistName, album, position, genres,
	).Scan(&u.ID, &u.UploadedBy, &u.OriginalKey, &u.Title, &u.ArtistName, &u.Status,
		&u.FailureReason, &u.TrackID, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		return Upload{}, fmt.Errorf("inserting upload: %w", err)
	}

	payload, _ := json.Marshal(map[string]string{
		"uploadId":    u.ID,
		"originalKey": u.OriginalKey,
		"uploadedBy":  u.UploadedBy,
	})
	if _, err := tx.Exec(ctx,
		`insert into catalog.outbox_events (aggregate_type, aggregate_id, event_type, payload)
		      values ('upload', $1, 'UploadReceived', $2)`,
		u.ID, payload,
	); err != nil {
		return Upload{}, fmt.Errorf("writing the outbox event: %w", err)
	}

	return u, tx.Commit(ctx)
}

func (s *Store) GetUpload(ctx context.Context, id string) (Upload, error) {
	var u Upload
	err := s.pool.QueryRow(ctx,
		`select id, uploaded_by, original_key, coalesce(title, ''),
		        coalesce(artist_name, ''), status, failure_reason,
		        track_id, created_at, updated_at
		   from catalog.uploads where id = $1`, id,
	).Scan(&u.ID, &u.UploadedBy, &u.OriginalKey, &u.Title, &u.ArtistName, &u.Status,
		&u.FailureReason, &u.TrackID, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Upload{}, ErrNotFound
	}
	return u, err
}

// Unsent returns outbox events nobody has relayed yet, oldest first.
//
// This is what the relay reads. Until Redpanda is reachable the worker reads
// it directly, which is the same query with one fewer hop.
func (s *Store) Unsent(ctx context.Context, limit int) ([]Event, error) {
	rows, err := s.pool.Query(ctx,
		`select id, aggregate_type, aggregate_id, event_type, payload, occurred_at
		   from catalog.outbox_events
		  where published_at is null
		  order by occurred_at
		  limit $1`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Event
	for rows.Next() {
		var e Event
		if err := rows.Scan(&e.ID, &e.AggregateType, &e.AggregateID,
			&e.EventType, &e.Payload, &e.OccurredAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}

type Event struct {
	ID            string
	AggregateType string
	AggregateID   string
	EventType     string
	Payload       json.RawMessage
	OccurredAt    time.Time
}

func (s *Store) MarkSent(ctx context.Context, id string) error {
	_, err := s.pool.Exec(ctx,
		`update catalog.outbox_events set published_at = now()
		  where id = $1 and published_at is null`, id)
	return err
}

func (s *Store) MarkFailed(ctx context.Context, uploadID, reason string) error {
	// The check constraint refuses a failed upload with no reason, so a
	// caller that forgets one gets an error here rather than an unexplained
	// dead upload three weeks later.
	tag, err := s.pool.Exec(ctx,
		`update catalog.uploads
		    set status = 'failed', failure_reason = $2, updated_at = now()
		  where id = $1`, uploadID, reason)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

/* ── the work queue ───────────────────────────────────────────────────── */

// Claim takes one upload that nobody is working on, or returns ErrNotFound.
//
// `for update skip locked` is what makes this safe with more than one
// worker: a row another transaction is already holding is passed over
// instead of waited for. Without it two workers block on each other and,
// worse, a naive `select then update` hands the same upload to both.
//
// The outbox event is marked sent in the same transaction. Until there is a
// broker, claiming IS the delivery, so the two must not come apart.
func (s *Store) Claim(ctx context.Context) (Upload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Upload{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	var u Upload
	err = tx.QueryRow(ctx,
		`update catalog.uploads
		    set status = 'transcoding', updated_at = now()
		  where id = (
		        select id from catalog.uploads
		         where status = 'received'
		         order by created_at
		           for update skip locked
		         limit 1)
		 returning id, uploaded_by, original_key, coalesce(title, ''),
		           coalesce(artist_name, ''), status, failure_reason,
		           track_id, created_at, updated_at`,
	).Scan(&u.ID, &u.UploadedBy, &u.OriginalKey, &u.Title, &u.ArtistName, &u.Status,
		&u.FailureReason, &u.TrackID, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Upload{}, ErrNotFound
	}
	if err != nil {
		return Upload{}, err
	}

	if _, err := tx.Exec(ctx,
		`update catalog.outbox_events set published_at = now()
		  where aggregate_id = $1 and event_type = 'UploadReceived' and published_at is null`,
		u.ID); err != nil {
		return Upload{}, err
	}

	return u, tx.Commit(ctx)
}

// Rendition is one quality of a finished transcode, as the worker reports it.
type Rendition struct {
	BitrateKbps    int    `json:"bitrateKbps"`
	SegmentSeconds int    `json:"segmentSeconds"`
	PlaylistKey    string `json:"playlistKey"`
	DurationMs     int64  `json:"durationMs"`
}

// Published is what the WORKER learned: technical facts only. The title and
// the performer were known at upload time and live on the row.
type Published struct {
	// The id the media is already stored under. The worker has to lay out
	// `tracks/<id>/...` before any row exists, so the id is minted there
	// and carried here rather than generated again -- two ids for one
	// thing is how a playlist key ends up naming a track that is not the
	// track the row describes.
	TrackID    string      `json:"trackId"`
	DurationMs int64       `json:"durationMs"`
	Renditions []Rendition `json:"renditions"`
}

// Publish turns a finished transcode into a playable track.
//
// Artist, album, track, performer, renditions, the upload's new status and
// the event announcing it: one transaction. A track that is half-created is
// worse than one that does not exist, because nothing reports it -- the
// catalogue simply has a row that no query can make sense of.
func (s *Store) Publish(ctx context.Context, uploadID string, p Published) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Only an upload that is actually being worked on can be published.
	// Re-publishing one would create a second track from the same bytes.
	var title, artistName string
	var album *string
	position := 1
	var genres []string
	err = tx.QueryRow(ctx,
		`select coalesce(title, ''), coalesce(artist_name, ''), album_title, coalesce(album_position, 1), genres
		   from catalog.uploads
		  where id = $1 and status = 'transcoding' for update`, uploadID).Scan(&title, &artistName, &album, &position, &genres)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", ErrNotFound
	}
	if err != nil {
		return "", err
	}

	// One artist per name among uploads, and two albums of theirs may be
	// finishing in two workers at once. Without the lock neither sees the
	// other's artist and both make one: two pages, with half the tracks and
	// half the followers on each. It keeps an album from being made twice in
	// the same way, since an album is looked for among its artist's.
	if _, err = tx.Exec(ctx,
		`select pg_advisory_xact_lock(hashtextextended('catalog.artists:' || lower($1), 0))`, artistName); err != nil {
		return "", err
	}
	var artistID string
	err = tx.QueryRow(ctx,
		`select id from catalog.artists where source = 'upload' and lower(name) = lower($1)`,
		artistName).Scan(&artistID)
	if errors.Is(err, pgx.ErrNoRows) {
		if err = tx.QueryRow(ctx,
			`insert into catalog.artists (name, source) values ($1, 'upload') returning id`,
			artistName).Scan(&artistID); err != nil {
			return "", fmt.Errorf("creating the artist: %w", err)
		}
	} else if err != nil {
		return "", err
	}

	// A single is an album of one track, so tracks.album_id is never null
	// and no screen carries a special case (conceptual model, Q2).
	kind, albumTitle, albumID := "single", title, ""
	if album != nil {
		kind, albumTitle = "album", *album
		err = tx.QueryRow(ctx,
			`select id from catalog.albums
			  where artist_id = $1 and kind <> 'single' and lower(title) = lower($2)
			  order by created_at limit 1`, artistID, albumTitle).Scan(&albumID)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return "", err
		}
	}
	if albumID == "" {
		if err = tx.QueryRow(ctx,
			`insert into catalog.albums (artist_id, title, kind) values ($1, $2, $3) returning id`,
			artistID, albumTitle, kind).Scan(&albumID); err != nil {
			return "", fmt.Errorf("creating the album: %w", err)
		}
	}
	// Not put anywhere else instead. An album with its tracks out of order is
	// wrong where nobody sees it, and a failed upload says what is wrong.
	var taken bool
	if err = tx.QueryRow(ctx,
		`select exists (select 1 from catalog.tracks where album_id = $1 and position = $2)`,
		albumID, position).Scan(&taken); err != nil {
		return "", err
	}
	if taken {
		return "", ErrTaken
	}

	trackID := p.TrackID
	if _, err = tx.Exec(ctx,
		`insert into catalog.tracks (id, album_id, title, position, duration_ms, published_at)
		      values ($1, $2, $3, $4, $5, now())`,
		trackID, albumID, title, position, p.DurationMs); err != nil {
		return "", fmt.Errorf("creating the track: %w", err)
	}

	if _, err = tx.Exec(ctx,
		`insert into catalog.track_artists (track_id, artist_id, role) values ($1, $2, 'primary')`,
		trackID, artistID); err != nil {
		return "", fmt.Errorf("naming the performer: %w", err)
	}

	// In one order, whatever order they were said in. Two workers making the
	// same two genres the other way round would each wait for the other.
	if _, err = tx.Exec(ctx,
		`insert into catalog.tags (kind, name) select 'genre', g from unnest($1::text[]) g order by lower(g), g
		 on conflict (kind, lower(name)) do nothing`, genres); err != nil {
		return "", fmt.Errorf("making the genres: %w", err)
	}
	if _, err = tx.Exec(ctx,
		`insert into catalog.track_tags (track_id, tag_id)
		 select $1, id from catalog.tags
		  where kind = 'genre' and lower(name) in (select lower(g) from unnest($2::text[]) g)`,
		trackID, genres); err != nil {
		return "", fmt.Errorf("saying what genre it is: %w", err)
	}

	for _, r := range p.Renditions {
		if _, err = tx.Exec(ctx,
			`insert into catalog.renditions
			        (track_id, bitrate_kbps, segment_seconds, playlist_key, duration_ms)
			 values ($1, $2, $3, $4, $5)`,
			trackID, r.BitrateKbps, r.SegmentSeconds, r.PlaylistKey, r.DurationMs); err != nil {
			return "", fmt.Errorf("recording the %dk rendition: %w", r.BitrateKbps, err)
		}
	}

	if _, err = tx.Exec(ctx,
		`update catalog.uploads
		    set status = 'published', track_id = $2, updated_at = now()
		  where id = $1`, uploadID, trackID); err != nil {
		return "", err
	}

	payload, _ := json.Marshal(map[string]any{
		"trackId": trackID, "title": title, "artistId": artistID,
	})
	if _, err = tx.Exec(ctx,
		`insert into catalog.outbox_events (aggregate_type, aggregate_id, event_type, payload)
		      values ('track', $1, 'TrackPublished', $2)`, trackID, payload); err != nil {
		return "", err
	}

	return trackID, tx.Commit(ctx)
}
