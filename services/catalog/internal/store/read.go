package store

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// What a client is shown. Deliberately not the row: `withdrawn_at` and
// `isrc` are the catalogue's business, and a storage key must never reach a
// browser (ADR-0017 -- the URL is signed at read time, so a stored one would
// be stale within hours).
type Track struct {
	ID          string
	Title       string
	Position    int
	DurationMs  int64
	PublishedAt time.Time
	Album       Album
	Artists     []TrackArtist
	// Nil for what was here before it was asked.
	Rights *Rights
}

type Album struct {
	ID     string
	Title  string
	Kind   string
	Artist Artist

	// Read only where a page of them has to say where it ended.
	createdAt time.Time
}

type Artist struct {
	ID   string
	Name string
}

type TrackArtist struct {
	Artist
	Role string
}

type Genre struct {
	ID   string
	Name string
}

// What anybody may see and hear. An artist or an album is there for as long as
// something of theirs is.
const (
	Playable = `(t.published_at is not null and t.withdrawn_at is null)`

	ArtistIsHeard = `exists (select 1 from catalog.track_artists ta join catalog.tracks t on t.id = ta.track_id
		where ta.artist_id = ar.id and ` + Playable + `)`
	AlbumIsHeard = `exists (select 1 from catalog.tracks t where t.album_id = al.id and ` + Playable + `)`
)

// The same query twice would drift, so both reads share one body and differ
// only in their predicate. `where true` keeps the clause list uniform.
const trackSelect = `
	select t.id, t.title, t.position, t.duration_ms, t.published_at,
	       t.licence, t.source_url, t.credit,
	       al.id, al.title, al.kind,
	       aa.id, aa.name,
	       ta.role, ar.id, ar.name
	  from catalog.tracks t
	  join catalog.albums al on al.id = t.album_id
	  join catalog.artists aa on aa.id = al.artist_id
	  join catalog.track_artists ta on ta.track_id = t.id
	  join catalog.artists ar on ar.id = ta.artist_id
	 where t.published_at is not null and t.withdrawn_at is null`

// Among narrows a list of tracks. Empty is no narrowing.
type Among struct{ ArtistID, GenreID string }

// ListTracks returns published tracks, newest first.
//
// Keyset pagination, not OFFSET. Offset re-counts the rows it skips on every
// page, so page 50 costs fifty times page 1, and a track published while
// somebody is paging shifts every later page by one -- they see a duplicate
// and miss another. A cursor says "everything after this exact row", which
// is stable and costs the same at any depth (tracks_newest_idx, 0003).
func (s *Store) ListTracks(ctx context.Context, among Among, cursor string, limit int) ([]Track, string, error) {
	if limit < 1 || limit > 100 {
		limit = 20
	}
	args := []any{limit + 1} // one extra: its existence is the next cursor
	where := ""
	if cursor != "" {
		at, id, err := decodeCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		// Published_at alone is not unique -- two tracks published in the
		// same transaction share it to the microsecond -- so the id breaks
		// the tie and nothing is skipped or shown twice.
		where = " and (t.published_at, t.id) < ($2, $3)"
		args = append(args, at, id)
	}
	if among.ArtistID != "" {
		// Whatever the role. Somebody featured on a track is on it, and their
		// page is where a listener looks for it.
		args = append(args, among.ArtistID)
		where += fmt.Sprintf(
			" and exists (select 1 from catalog.track_artists m where m.track_id = t.id and m.artist_id = $%d)", len(args))
	}
	if among.GenreID != "" {
		args = append(args, among.GenreID)
		where += fmt.Sprintf(
			" and exists (select 1 from catalog.track_tags g where g.track_id = t.id and g.tag_id = $%d)", len(args))
	}

	// Planned for this genre or this artist every time. Left to itself Postgres
	// settles after five on one plan for all of them, made for the average, and
	// looks for the three tracks of a small genre among everything there is: over
	// 100,000 tracks, 200,000 blocks instead of a thousand (docs/17).
	if among != (Among{}) {
		args = append([]any{pgx.QueryExecModeCacheDescribe}, args...)
	}

	// The join multiplies rows by performer, so the limit cannot be applied
	// to the join. The ids are chosen first, then filled in.
	rows, err := s.pool.Query(ctx, `
		with page as (
		  select id, published_at from catalog.tracks t
		   where t.published_at is not null and t.withdrawn_at is null`+where+`
		   order by t.published_at desc, t.id desc
		   limit $1
		)`+trackSelect+`
		   and t.id in (select id from page)
		 order by t.published_at desc, t.id desc, (ta.role = 'primary') desc`, args...)
	if err != nil {
		return nil, "", err
	}
	defer rows.Close()

	tracks, err := scanTracks(rows)
	if err != nil {
		return nil, "", err
	}

	next := ""
	if len(tracks) > limit {
		last := tracks[limit-1]
		next = encodeCursor(last.PublishedAt, last.ID)
		tracks = tracks[:limit]
	}
	return tracks, next, nil
}

func (s *Store) GetTrack(ctx context.Context, id string) (Track, error) {
	rows, err := s.pool.Query(ctx, trackSelect+` and t.id = $1 order by (ta.role = 'primary') desc`, id)
	if err != nil {
		return Track{}, err
	}
	defer rows.Close()

	tracks, err := scanTracks(rows)
	if err != nil {
		return Track{}, err
	}
	if len(tracks) == 0 {
		// Also the answer for a withdrawn track. Tracks are never deleted
		// (logical model, part 3), so a playlist can hold one that is no
		// longer served; the client renders it unavailable rather than
		// treating it as a broken link.
		return Track{}, ErrNotFound
	}
	return tracks[0], nil
}

// TracksByID is the published ones among these, in no particular order. One
// that is missing is withdrawn or never was, which to whoever holds the id is
// the same thing: it cannot be shown or played.
func (s *Store) TracksByID(ctx context.Context, ids []string) ([]Track, error) {
	rows, err := s.pool.Query(ctx,
		trackSelect+` and t.id = any($1::uuid[]) order by t.id, (ta.role = 'primary') desc`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTracks(rows)
}

func (s *Store) ArtistsByID(ctx context.Context, ids []string) ([]Artist, error) {
	rows, err := s.pool.Query(ctx,
		`select ar.id::text, ar.name from catalog.artists ar where ar.id = any($1::uuid[]) and `+ArtistIsHeard, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Artist])
}

// MostListed is how many genres there are to choose from. Uploaders make them
// up, so there is no end to them, and the ones past this have a track or two.
const MostListed = 100

// Genres are the ones with something to hear, those with the most of it first.
func (s *Store) Genres(ctx context.Context) ([]Genre, error) {
	rows, err := s.pool.Query(ctx, `
		select g.id::text, g.name
		  from catalog.tags g
		  join catalog.track_tags tt on tt.tag_id = g.id
		  join catalog.tracks t on t.id = tt.track_id
		 where g.kind = 'genre' and `+Playable+`
		 group by g.id order by count(*) desc, lower(g.name) limit $1`, MostListed)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[Genre])
}

const albumSelect = `
	select al.id::text, al.title, al.kind, ar.id::text, ar.name, al.created_at
	  from catalog.albums al join catalog.artists ar on ar.id = al.artist_id
	 where ` + AlbumIsHeard

func (s *Store) albums(ctx context.Context, where string, args ...any) ([]Album, error) {
	rows, err := s.pool.Query(ctx, albumSelect+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(r pgx.CollectableRow) (Album, error) {
		var a Album
		err := r.Scan(&a.ID, &a.Title, &a.Kind, &a.Artist.ID, &a.Artist.Name, &a.createdAt)
		return a, err
	})
}

func (s *Store) AlbumsByID(ctx context.Context, ids []string) ([]Album, error) {
	return s.albums(ctx, ` and al.id = any($1::uuid[])`, ids)
}

// ListAlbums is an artist's albums, newest first. Not their singles: those are
// albums of one, and each is already on the list of their tracks.
func (s *Store) ListAlbums(ctx context.Context, artistID, cursor string, limit int) ([]Album, string, error) {
	where, args := ` and al.artist_id = $1 and al.kind <> 'single'`, []any{artistID, limit + 1}
	if cursor != "" {
		at, id, err := decodeCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		where += ` and (al.created_at, al.id) < ($3, $4)`
		args = append(args, at, id)
	}
	found, err := s.albums(ctx, where+` order by al.created_at desc, al.id desc limit $2`, args...)
	if err != nil || len(found) <= limit {
		return found, "", err
	}
	last := found[limit-1]
	return found[:limit], encodeCursor(last.createdAt, last.ID), nil
}

// AlbumTracks is what can be heard of an album, in its order.
func (s *Store) AlbumTracks(ctx context.Context, albumID string) ([]Track, error) {
	rows, err := s.pool.Query(ctx,
		trackSelect+` and t.album_id = $1 order by t.position, (ta.role = 'primary') desc`, albumID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	return scanTracks(rows)
}

// Renditions are what a playback ticket is built from (ADR-0021). A withdrawn
// track has none for anybody, whoever still has its id in a playlist.
func (s *Store) Renditions(ctx context.Context, trackID string) ([]Rendition, error) {
	rows, err := s.pool.Query(ctx,
		`select r.bitrate_kbps, r.segment_seconds, r.playlist_key, r.duration_ms
		   from catalog.renditions r join catalog.tracks t on t.id = r.track_id
		  where t.id = $1 and `+Playable+` order by r.bitrate_kbps`, trackID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Rendition
	for rows.Next() {
		var r Rendition
		if err := rows.Scan(&r.BitrateKbps, &r.SegmentSeconds, &r.PlaylistKey, &r.DurationMs); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// One track per id, performers appended in the order the query returned them.
func scanTracks(rows pgx.Rows) ([]Track, error) {
	var out []Track
	byID := map[string]int{}
	for rows.Next() {
		var t Track
		var performer TrackArtist
		var licence, source, credit *string
		if err := rows.Scan(
			&t.ID, &t.Title, &t.Position, &t.DurationMs, &t.PublishedAt,
			&licence, &source, &credit,
			&t.Album.ID, &t.Album.Title, &t.Album.Kind,
			&t.Album.Artist.ID, &t.Album.Artist.Name,
			&performer.Role, &performer.ID, &performer.Name,
		); err != nil {
			return nil, err
		}
		if i, seen := byID[t.ID]; seen {
			out[i].Artists = append(out[i].Artists, performer)
			continue
		}
		t.Artists = []TrackArtist{performer}
		t.Rights = rightsOf(licence, source, credit)
		byID[t.ID] = len(out)
		out = append(out, t)
	}
	return out, rows.Err()
}

// ErrBadCursor is a client mistake, not a server one: a 422, not a 500.
var ErrBadCursor = errors.New("catalog: unreadable cursor")

// Opaque to the client by contract, so base64 of a private format rather
// than anything it could construct. Changing the format breaks only cursors
// in flight, which is why there is no promise about what is inside.
func encodeCursor(at time.Time, id string) string {
	return base64.RawURLEncoding.EncodeToString(
		[]byte(at.UTC().Format(time.RFC3339Nano) + "|" + id))
}

func decodeCursor(c string) (time.Time, string, error) {
	raw, err := base64.RawURLEncoding.DecodeString(c)
	if err != nil {
		return time.Time{}, "", ErrBadCursor
	}
	parts := strings.SplitN(string(raw), "|", 2)
	if len(parts) != 2 {
		return time.Time{}, "", ErrBadCursor
	}
	at, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", fmt.Errorf("%w: %v", ErrBadCursor, err)
	}
	return at, parts[1], nil
}
