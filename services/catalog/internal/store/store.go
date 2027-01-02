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
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound = errors.New("catalog: not found")
	// ErrTaken is a track for a place on an album that another one has.
	ErrTaken = errors.New("catalog: the album has another track there")
	// ErrNotPublished is an upload with no track to change, yet or ever.
	ErrNotPublished = errors.New("catalog: the upload has no track")
)

type UploadStatus string

const (
	// StatusUploading is one that arrives in parts, and has not all of them.
	StatusUploading   UploadStatus = "uploading"
	StatusReceived    UploadStatus = "received"
	StatusTranscoding UploadStatus = "transcoding"
	StatusPublished   UploadStatus = "published"
	StatusFailed      UploadStatus = "failed"
	// StatusReviewing is one with a track that nobody hears yet.
	StatusReviewing UploadStatus = "reviewing"
	// StatusRejected never had listeners and has no track any more. StatusTakenDown
	// had some.
	StatusRejected  UploadStatus = "rejected"
	StatusTakenDown UploadStatus = "taken_down"
)

// About is what is said with a file. Reviews keep it as JSON, by these names.
type About struct {
	Title      string
	ArtistName string
	// Where on an album it goes. Nil for a single.
	On     *AlbumTrack
	Genres []string
	// Nil only for what was here before it was asked.
	Rights *Rights
}

func (a About) columns() (album *string, position *int, licence, source, credit *string) {
	if a.On != nil {
		album, position = &a.On.Title, &a.On.Position
	}
	if a.Rights != nil {
		licence, source, credit = &a.Rights.Licence, a.Rights.Source, a.Rights.Credit
	}
	return
}

type Upload struct {
	ID         string
	UploadedBy string
	// Where the file is, if it came in one piece. Otherwise see PartKeys.
	OriginalKey string
	// How far it has come. Nil once all of it is here.
	Sending *Sending
	About
	Status        UploadStatus
	FailureReason *string
	TrackID       *string
	// Its track was published and then taken out of the catalogue.
	Withdrawn bool
	// A moderator has to look at it. Also when it is being heard already.
	ToReview  bool
	CreatedAt time.Time
	UpdatedAt time.Time
}

// An upload is asked about by whoever sent it, and to them it is the track it
// became: once there is one, what it is called is what the track is called now.
const uploadSelect = `
	select u.id::text, u.uploaded_by::text, coalesce(u.original_key, ''), coalesce(t.title, u.title, ''),
	       coalesce(u.artist_name, ''), u.album_title, u.album_position,
	       case when t.id is null then u.genres else array(
	         select g.name from catalog.track_tags tt join catalog.tags g on g.id = tt.tag_id
	          where tt.track_id = t.id and g.kind = 'genre' order by lower(g.name)) end,
	       case when t.id is null then u.licence else t.licence end,
	       case when t.id is null then u.source_url else t.source_url end,
	       case when t.id is null then u.credit else t.credit end,
	       u.status, u.failure_reason, u.track_id::text, t.withdrawn_at is not null,
	       u.to_review, u.created_at, u.updated_at, u.size_bytes, u.part_bytes,
	       case when u.status = 'uploading' then array(
	         select json_build_object('number', p.number, 'sha256', encode(p.sha256, 'hex'))
	           from catalog.upload_parts p where p.upload_id = u.id order by p.number) end
	  from catalog.uploads u left join catalog.tracks t on t.id = u.track_id`

func scanUpload(row pgx.Row) (Upload, error) {
	var u Upload
	var album, licence, source, credit *string
	var position *int
	var size, partSize *int64
	var arrived []Part
	err := row.Scan(&u.ID, &u.UploadedBy, &u.OriginalKey, &u.Title,
		&u.ArtistName, &album, &position, &u.Genres, &licence, &source, &credit,
		&u.Status, &u.FailureReason, &u.TrackID, &u.Withdrawn, &u.ToReview, &u.CreatedAt, &u.UpdatedAt,
		&size, &partSize, &arrived)
	if errors.Is(err, pgx.ErrNoRows) {
		return Upload{}, ErrNotFound
	}
	if album != nil && position != nil {
		u.On = &AlbumTrack{Title: *album, Position: *position}
	}
	u.Rights = rightsOf(licence, source, credit)
	if u.Status == StatusUploading {
		u.Sending = &Sending{Size: *size, PartSize: *partSize, Arrived: arrived}
	}
	return u, err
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
func (s *Store) CreateUpload(ctx context.Context, id, uploadedBy, originalKey string, a About) (Upload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Upload{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	album, position, licence, source, credit := a.columns()
	// The id is given, not generated here. The storage key contains it, and
	// an object whose name does not match its row is an hour lost by
	// whoever has to work out which upload a stray file belongs to.
	if _, err = tx.Exec(ctx,
		`insert into catalog.uploads (id, uploaded_by, original_key, title, artist_name, album_title, album_position, genres, status, licence, source_url, credit)
		      values ($1, $2, $3, $4, $5, $6, $7, coalesce($8::text[], '{}'), 'received', $9, $10, $11)`,
		id, uploadedBy, originalKey, a.Title, a.ArtistName, album, position, a.Genres, licence, source, credit,
	); err != nil {
		return Upload{}, fmt.Errorf("inserting upload: %w", err)
	}
	u, err := scanUpload(tx.QueryRow(ctx, uploadSelect+` where u.id = $1`, id))
	if err != nil {
		return Upload{}, err
	}

	if err := tellReceived(ctx, tx, u); err != nil {
		return Upload{}, err
	}

	return u, tx.Commit(ctx)
}

func (s *Store) GetUpload(ctx context.Context, id string) (Upload, error) {
	return scanUpload(s.pool.QueryRow(ctx, uploadSelect+` where u.id = $1`, id))
}

// UploadsBy is what one person has sent, newest first.
func (s *Store) UploadsBy(ctx context.Context, user, cursor string, limit int) ([]Upload, string, error) {
	where, args := ` where u.uploaded_by = $1`, []any{user, limit + 1}
	if cursor != "" {
		at, id, err := decodeCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		where += ` and (u.created_at, u.id) < ($3, $4)`
		args = append(args, at, id)
	}
	rows, err := s.pool.Query(ctx, uploadSelect+where+` order by u.created_at desc, u.id desc limit $2`, args...)
	if err != nil {
		return nil, "", err
	}
	found, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Upload, error) { return scanUpload(r) })
	if err != nil || len(found) <= limit {
		return found, "", err
	}
	last := found[limit-1]
	return found[:limit], encodeCursor(last.CreatedAt, last.ID), nil
}

// Edit is what an uploader changes about a track. Nil leaves it as it is.
type Edit struct {
	Title     *string
	Genres    *[]string
	Rights    *Rights
	Withdrawn *bool
}

// EditTrack changes the track an upload became, if it is this person's upload. Unless
// they are trusted, somebody looks at what it is called now and whose it is said to
// be: otherwise anything could be accepted under one name and heard under another.
func (s *Store) EditTrack(ctx context.Context, uploadID, user string, trusted bool, e Edit) (Upload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Upload{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	// Somebody else's is not found, like one that never was. Whose it is goes
	// into the question, so that there is no answer to forget to check.
	if _, err = tx.Exec(ctx,
		`select 1 from catalog.uploads where id = $1 and uploaded_by = $2 for update`, uploadID, user); err != nil {
		return Upload{}, err
	}
	was, err := scanUpload(tx.QueryRow(ctx, uploadSelect+` where u.id = $1 and u.uploaded_by = $2`, uploadID, user))
	if err != nil {
		return Upload{}, err
	}
	// Taken down has a track, and is not its uploader's to put back.
	trackID := was.TrackID
	if trackID == nil || was.Status == StatusTakenDown {
		return Upload{}, ErrNotPublished
	}

	if e.Title != nil {
		if _, err = tx.Exec(ctx, `update catalog.tracks set title = $2 where id = $1`, *trackID, *e.Title); err != nil {
			return Upload{}, err
		}
		// A single is an album of one and has its track's name. Left behind, the
		// old one would be on the single's page and in what search looks through.
		if _, err = tx.Exec(ctx,
			`update catalog.albums set title = $2
			  where kind = 'single' and id = (select album_id from catalog.tracks where id = $1)`,
			*trackID, *e.Title); err != nil {
			return Upload{}, err
		}
	}
	if e.Genres != nil {
		if _, err = tx.Exec(ctx,
			`delete from catalog.track_tags tt using catalog.tags g
			  where tt.track_id = $1 and g.id = tt.tag_id and g.kind = 'genre'`, *trackID); err != nil {
			return Upload{}, err
		}
		if err = saveGenres(ctx, tx, *trackID, *e.Genres); err != nil {
			return Upload{}, err
		}
	}
	if e.Rights != nil {
		// All of it or none. Where it is from and who made it are said with the
		// licence, and would be untrue with another.
		if _, err = tx.Exec(ctx,
			`update catalog.tracks set licence = $2, source_url = $3, credit = $4 where id = $1`,
			*trackID, e.Rights.Licence, e.Rights.Source, e.Rights.Credit); err != nil {
			return Upload{}, err
		}
	}
	if e.Withdrawn != nil {
		if _, err = tx.Exec(ctx,
			`update catalog.tracks set withdrawn_at = case when $2 then coalesce(withdrawn_at, now()) end
			  where id = $1`, *trackID, *e.Withdrawn); err != nil {
			return Upload{}, err
		}
	}

	if err = tellTrack(ctx, tx, "TrackChanged", *trackID); err != nil {
		return Upload{}, err
	}
	u, err := scanUpload(tx.QueryRow(ctx, uploadSelect+` where u.id = $1`, uploadID))
	if err != nil {
		return Upload{}, err
	}
	// The form sends all of it, whatever was typed.
	if !reflect.DeepEqual(u.About, was.About) {
		if _, err = tx.Exec(ctx,
			`update catalog.uploads set updated_at = now(), to_review = to_review or $2 where id = $1`,
			uploadID, !trusted); err != nil {
			return Upload{}, err
		}
	}
	return u, tx.Commit(ctx)
}

func saveGenres(ctx context.Context, tx pgx.Tx, trackID string, genres []string) error {
	// In one order, whatever order they were said in. Two transactions making
	// the same two genres the other way round would each wait for the other.
	if _, err := tx.Exec(ctx,
		`insert into catalog.tags (kind, name) select 'genre', g from unnest($1::text[]) g order by lower(g), g
		 on conflict (kind, lower(name)) do nothing`, genres); err != nil {
		return fmt.Errorf("making the genres: %w", err)
	}
	if _, err := tx.Exec(ctx,
		`insert into catalog.track_tags (track_id, tag_id)
		 select $1, id from catalog.tags
		  where kind = 'genre' and lower(name) in (select lower(g) from unnest($2::text[]) g)`,
		trackID, genres); err != nil {
		return fmt.Errorf("saying what genre it is: %w", err)
	}
	return nil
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

// Abandoned is how long an upload may be worked on before somebody else gets
// it. A worker that is stopped halfway says nothing, and whoever sent the file
// would be told that it is being processed for good. Longer than a worker takes
// before it gives up by itself, so that two are never at one file.
const Abandoned = 15 * time.Minute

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

	var id string
	err = tx.QueryRow(ctx,
		`update catalog.uploads
		    set status = 'transcoding', updated_at = now()
		  where id = (
		        select id from catalog.uploads
		         where status = 'received'
		            or (status = 'transcoding' and updated_at < now() - $1::interval)
		         order by created_at
		           for update skip locked
		         limit 1)
		 returning id::text`, Abandoned).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return Upload{}, ErrNotFound
	}
	if err != nil {
		return Upload{}, err
	}
	u, err := scanUpload(tx.QueryRow(ctx, uploadSelect+` where u.id = $1`, id))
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

// Publish turns a finished transcode into a playable track, or into one that waits
// for a moderator if its uploader is not trusted.
//
// Artist, album, track, performer, renditions, the upload's new status and
// the event announcing it: one transaction. A track that is half-created is
// worse than one that does not exist, because nothing reports it -- the
// catalogue simply has a row that no query can make sense of.
func (s *Store) Publish(ctx context.Context, uploadID string, p Published, trusted func(user string) bool) (string, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck

	// Only an upload that is actually being worked on can be published.
	// Re-publishing one would create a second track from the same bytes.
	var title, artistName, uploader string
	var album, licence, source, credit *string
	position := 1
	var genres []string
	err = tx.QueryRow(ctx,
		`select coalesce(title, ''), coalesce(artist_name, ''), album_title, coalesce(album_position, 1), genres,
		        licence, source_url, credit, uploaded_by::text
		   from catalog.uploads
		  where id = $1 and status = 'transcoding' for update`, uploadID).Scan(&title, &artistName, &album, &position, &genres,
		&licence, &source, &credit, &uploader)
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
	status, heard := StatusReviewing, trusted(uploader)
	if heard {
		status = StatusPublished
	}
	if _, err = tx.Exec(ctx,
		`insert into catalog.tracks (id, album_id, title, position, duration_ms, published_at, licence, source_url, credit)
		      values ($1, $2, $3, $4, $5, case when $9 then now() end, $6, $7, $8)`,
		trackID, albumID, title, position, p.DurationMs, licence, source, credit, heard); err != nil {
		return "", fmt.Errorf("creating the track: %w", err)
	}

	if _, err = tx.Exec(ctx,
		`insert into catalog.track_artists (track_id, artist_id, role) values ($1, $2, 'primary')`,
		trackID, artistID); err != nil {
		return "", fmt.Errorf("naming the performer: %w", err)
	}

	if err = saveGenres(ctx, tx, trackID, genres); err != nil {
		return "", err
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
		    set status = $3, to_review = not $4, track_id = $2, updated_at = now()
		  where id = $1`, uploadID, trackID, status, heard); err != nil {
		return "", err
	}
	if heard {
		if err = tellTrack(ctx, tx, "TrackPublished", trackID); err != nil {
			return "", err
		}
	}

	return trackID, tx.Commit(ctx)
}
