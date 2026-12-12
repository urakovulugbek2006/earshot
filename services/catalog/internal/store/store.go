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

var ErrNotFound = errors.New("catalog: not found")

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
	Status        UploadStatus
	FailureReason *string
	TrackID       *string
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// CreateUpload records a stored object as work to be done.
//
// The row and its outbox event go in with one transaction, which is the
// whole point of ADR-0007: there is no window where the upload exists and
// nobody has been told about it, and none where an event names a row that
// was rolled back.
func (s *Store) CreateUpload(ctx context.Context, id, uploadedBy, originalKey string) (Upload, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Upload{}, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	var u Upload
	// The id is given, not generated here. The storage key contains it, and
	// an object whose name does not match its row is an hour lost by
	// whoever has to work out which upload a stray file belongs to.
	err = tx.QueryRow(ctx,
		`insert into catalog.uploads (id, uploaded_by, original_key, status)
		      values ($1, $2, $3, 'received')
		   returning id, uploaded_by, original_key, status, failure_reason,
		             track_id, created_at, updated_at`,
		id, uploadedBy, originalKey,
	).Scan(&u.ID, &u.UploadedBy, &u.OriginalKey, &u.Status, &u.FailureReason,
		&u.TrackID, &u.CreatedAt, &u.UpdatedAt)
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
		`select id, uploaded_by, original_key, status, failure_reason,
		        track_id, created_at, updated_at
		   from catalog.uploads where id = $1`, id,
	).Scan(&u.ID, &u.UploadedBy, &u.OriginalKey, &u.Status, &u.FailureReason,
		&u.TrackID, &u.CreatedAt, &u.UpdatedAt)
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
