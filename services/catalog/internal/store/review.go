package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrChanged is a verdict on something that is not what the moderator saw: its
// uploader has changed it since, or another moderator was first.
var ErrChanged = errors.New("catalog: it has changed since")

// Verdict is what a moderator decided.
type Verdict struct {
	Moderator string
	Accepted  bool
	// For its uploader, who reads it. Needed to refuse.
	Reason string
	// The upload's UpdatedAt, as the moderator had it.
	Seen time.Time
}

// Review is a verdict that was given.
type Review struct {
	Moderator string
	Accepted  bool
	Reason    *string
	At        time.Time
}

// Case is an upload with what it takes to decide about it.
type Case struct {
	Upload
	DurationMs int64
	// Empty once it was refused.
	PlaylistKey string
	// How its uploader has done until now.
	Accepted, Refused int
	// Tracks that other uploaders have under the same artist. An artist is found
	// by name, so this is how one gets onto somebody else's page.
	ByOthers int
	// As it was when it was last accepted.
	Before  *About
	Reviews []Review
}

// MostCases is how many a moderator is shown at once.
const MostCases = 50

// ToReview is what waits for a moderator, the longest first, and how much of it
// there is.
func (s *Store) ToReview(ctx context.Context) ([]Case, int, error) {
	var all int
	if err := s.pool.QueryRow(ctx, `select count(*) from catalog.uploads where to_review`).Scan(&all); err != nil {
		return nil, 0, err
	}
	cases, err := s.cases(ctx, `to_review order by u.updated_at, u.id limit $1`, MostCases)
	return cases, all, err
}

// LookUp finds what a moderator has been told about, by a piece of its title or
// its artist. Also what was decided already, to decide it again.
func (s *Store) LookUp(ctx context.Context, text string) ([]Case, error) {
	return s.cases(ctx, `u.status in ('reviewing', 'published', 'rejected', 'taken_down')
		and position(lower($1) in lower(coalesce(t.title, u.title, '') || ' ' || coalesce(u.artist_name, ''))) > 0
		order by u.created_at desc, u.id limit $2`, text, MostCases)
}

func (s *Store) cases(ctx context.Context, where string, args ...any) ([]Case, error) {
	rows, err := s.pool.Query(ctx, uploadSelect+` where `+where, args...)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Case, error) {
		u, err := scanUpload(r)
		return Case{Upload: u}, err
	})
	if err != nil {
		return nil, err
	}
	ids, at := make([]string, len(out)), map[string]*Case{}
	for i := range out {
		ids[i], at[out[i].ID] = out[i].ID, &out[i]
	}

	// How an uploader has done is counted once for each of them, not for each of
	// their uploads: what waits is often fifty by one person.
	rows, err = s.pool.Query(ctx, `
		with done as (
		  select o.uploaded_by, count(*) filter (where r.accepted) as accepted,
		         count(*) filter (where not r.accepted) as refused
		    from catalog.reviews r join catalog.uploads o on o.id = r.upload_id
		   where o.uploaded_by in (select uploaded_by from catalog.uploads where id = any($1::uuid[]))
		   group by o.uploaded_by)
		select u.id::text, coalesce(t.duration_ms, 0),
		       coalesce((select r.playlist_key from catalog.renditions r where r.track_id = t.id
		                  order by (r.bitrate_kbps = 128) desc limit 1), ''),
		       coalesce(done.accepted, 0), coalesce(done.refused, 0),
		       (select count(*) from catalog.uploads o join catalog.track_artists oa on oa.track_id = o.track_id
		         where o.uploaded_by <> u.uploaded_by and o.status = 'published'
		           and oa.artist_id in (select artist_id from catalog.track_artists where track_id = t.id)),
		       (select r.about from catalog.reviews r where r.upload_id = u.id and r.accepted
		         order by r.at desc limit 1)
		  from catalog.uploads u left join catalog.tracks t on t.id = u.track_id
		  left join done on done.uploaded_by = u.uploaded_by
		 where u.id = any($1::uuid[])`, ids)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var id string
		var c Case
		if err = rows.Scan(&id, &c.DurationMs, &c.PlaylistKey, &c.Accepted, &c.Refused, &c.ByOthers, &c.Before); err != nil {
			rows.Close()
			return nil, err
		}
		c.Upload = at[id].Upload
		*at[id] = c
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}

	rows, err = s.pool.Query(ctx, `
		select upload_id::text, moderator, accepted, reason, at from catalog.reviews
		 where upload_id = any($1::uuid[]) order by at`, ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var r Review
		if err = rows.Scan(&id, &r.Moderator, &r.Accepted, &r.Reason, &r.At); err != nil {
			return nil, err
		}
		at[id].Reviews = append(at[id].Reviews, r)
	}
	return out, rows.Err()
}

// Judge carries out a verdict and writes down who gave it. What it does depends on
// where the upload is: to accept is to publish it, to leave it as it is now, or to
// put it back, and to refuse is to turn it away or to take it down.
func (s *Store) Judge(ctx context.Context, uploadID string, v Verdict) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	if _, err = tx.Exec(ctx, `select 1 from catalog.uploads where id = $1 for update`, uploadID); err != nil {
		return err
	}
	u, err := scanUpload(tx.QueryRow(ctx, uploadSelect+` where u.id = $1`, uploadID))
	if err != nil {
		return err
	}
	if !u.UpdatedAt.Equal(v.Seen) {
		return ErrChanged
	}

	status, event, change := StatusPublished, "TrackChanged", ""
	switch {
	case v.Accepted && u.Status == StatusReviewing:
		event, change = "TrackPublished", `update catalog.tracks set published_at = now() where id = $1`
	case v.Accepted && u.Status == StatusPublished:
		event = ""
	case v.Accepted && u.Status == StatusTakenDown:
		// Unless its uploader had hidden it before that, and then it is still hidden.
		change = `update catalog.tracks set withdrawn_at = null
			where id = $1 and withdrawn_at = (select max(r.at) from catalog.reviews r
			  join catalog.uploads u on u.id = r.upload_id where u.track_id = $1 and not r.accepted)`
	case !v.Accepted && u.Status == StatusReviewing:
		status, event, change = StatusRejected, "", `delete from catalog.tracks where id = $1`
	case !v.Accepted && u.Status == StatusPublished:
		status, change = StatusTakenDown, `update catalog.tracks set withdrawn_at = coalesce(withdrawn_at, now()) where id = $1`
	default:
		return ErrNotFound
	}

	if change != "" {
		if _, err = tx.Exec(ctx, change, *u.TrackID); err != nil {
			return err
		}
	}
	var reason *string
	if !v.Accepted {
		reason = &v.Reason
	}
	if _, err = tx.Exec(ctx,
		`update catalog.uploads set status = $2, failure_reason = $3, to_review = false, updated_at = now() where id = $1`,
		uploadID, status, reason); err != nil {
		return err
	}
	about, _ := json.Marshal(u.About)
	if _, err = tx.Exec(ctx,
		`insert into catalog.reviews (upload_id, moderator, accepted, reason, about) values ($1, $2, $3, $4, $5)`,
		uploadID, v.Moderator, v.Accepted, reason, about); err != nil {
		return fmt.Errorf("writing down the verdict: %w", err)
	}
	if event != "" {
		if err = tellTrack(ctx, tx, event, *u.TrackID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// tellTrack says that a track is not what it was. Not how: whoever hears of it reads
// the track again, and two of these in the wrong order then say the same thing.
func tellTrack(ctx context.Context, tx pgx.Tx, event, trackID string) error {
	payload, _ := json.Marshal(map[string]string{"trackId": trackID})
	_, err := tx.Exec(ctx,
		`insert into catalog.outbox_events (aggregate_type, aggregate_id, event_type, payload)
		      values ('track', $1, $2, $3)`, trackID, event, payload)
	return err
}
