package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrSent is a part for an upload that has all of them.
var ErrSent = errors.New("catalog: the upload has all its parts")

// Sending is how far a file has come that arrives in parts.
type Sending struct {
	Size     int64
	PartSize int64
	Arrived  []Part
}

// Part is one that has arrived. Its checksum is there for whoever sends the
// rest: it is how they know that it is the rest of the same file.
type Part struct {
	Number int    `json:"number"`
	SHA256 string `json:"sha256"`
}

// Parts is how many there are in all.
func (s Sending) Parts() int { return int((s.Size + s.PartSize - 1) / s.PartSize) }

// Length is how long one of them is: as long as the others, but for the last.
func (s Sending) Length(number int) int64 {
	return min(s.PartSize, s.Size-int64(number-1)*s.PartSize)
}

// BeginUpload records a file that is going to arrive in parts. Nobody is told of
// it: there is no work until the last one is here.
func (s *Store) BeginUpload(ctx context.Context, id, uploadedBy, title, artistName string, on *AlbumTrack, genres []string, size, partSize int64) (Upload, error) {
	var album *string
	var position *int
	if on != nil {
		album, position = &on.Title, &on.Position
	}
	if _, err := s.pool.Exec(ctx,
		`insert into catalog.uploads (id, uploaded_by, title, artist_name, album_title, album_position, genres, status, size_bytes, part_bytes)
		      values ($1, $2, $3, $4, $5, $6, coalesce($7::text[], '{}'), 'uploading', $8, $9)`,
		id, uploadedBy, title, artistName, album, position, genres, size, partSize,
	); err != nil {
		return Upload{}, fmt.Errorf("beginning an upload: %w", err)
	}
	return s.GetUpload(ctx, id)
}

// Unfinished is this person's upload, if it still wants parts.
func (s *Store) Unfinished(ctx context.Context, id, user string) (Upload, error) {
	u, err := scanUpload(s.pool.QueryRow(ctx, uploadSelect+` where u.id = $1 and u.uploaded_by = $2`, id, user))
	if err == nil && u.Sending == nil {
		return u, ErrSent
	}
	return u, err
}

// AddPart records a part that has been stored. With the last of them the upload
// becomes work, in the same transaction.
//
// One that is sent again takes the place of the first, and the key of that is
// returned: nothing names the object any more.
func (s *Store) AddPart(ctx context.Context, id, user string, number int, key string, sum []byte) (u Upload, replaced string, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Upload{}, "", err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit

	// Held until the end. Two parts that arrive at once would each count the
	// other as missing, and the file would be whole with nobody told.
	if err = heldUnfinished(ctx, tx, id, user); err != nil {
		return Upload{}, "", err
	}
	err = tx.QueryRow(ctx,
		`select storage_key from catalog.upload_parts where upload_id = $1 and number = $2`, id, number).Scan(&replaced)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return Upload{}, "", err
	}
	if _, err = tx.Exec(ctx,
		`insert into catalog.upload_parts (upload_id, number, storage_key, sha256) values ($1, $2, $3, $4)
		 on conflict (upload_id, number) do update set storage_key = excluded.storage_key, sha256 = excluded.sha256`,
		id, number, key, sum); err != nil {
		return Upload{}, "", err
	}
	// Also when it is not the last: the sweep goes by when something last came.
	if _, err = tx.Exec(ctx,
		`update catalog.uploads
		    set updated_at = now(),
		        status = case when (select count(*) from catalog.upload_parts where upload_id = $1) * part_bytes >= size_bytes
		                      then 'received' else status end
		  where id = $1`, id); err != nil {
		return Upload{}, "", err
	}
	u, err = scanUpload(tx.QueryRow(ctx, uploadSelect+` where u.id = $1`, id))
	if err != nil {
		return Upload{}, "", err
	}
	if u.Status == StatusReceived {
		if err = tellReceived(ctx, tx, u); err != nil {
			return Upload{}, "", err
		}
	}
	return u, replaced, tx.Commit(ctx)
}

func heldUnfinished(ctx context.Context, tx pgx.Tx, id, user string) error {
	var status UploadStatus
	err := tx.QueryRow(ctx,
		`select status from catalog.uploads where id = $1 and uploaded_by = $2 for update`, id, user).Scan(&status)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return ErrNotFound
	case err == nil && status != StatusUploading:
		return ErrSent
	}
	return err
}

// PartKeys is where the parts are, first to last.
func (s *Store) PartKeys(ctx context.Context, id string) ([]string, error) {
	return partKeys(ctx, s.pool, id)
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

func partKeys(ctx context.Context, q querier, id string) ([]string, error) {
	rows, err := q.Query(ctx,
		`select storage_key from catalog.upload_parts where upload_id = $1 order by number`, id)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// Discard forgets an upload its uploader does not want to finish. What is
// returned is where its parts are: with the row gone, nothing else knows.
func (s *Store) Discard(ctx context.Context, id, user string) (keys []string, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a successful commit
	if err = heldUnfinished(ctx, tx, id, user); err != nil {
		return nil, err
	}
	if keys, err = partKeys(ctx, tx, id); err != nil {
		return nil, err
	}
	if _, err = tx.Exec(ctx, `delete from catalog.uploads where id = $1`, id); err != nil {
		return nil, err
	}
	return keys, tx.Commit(ctx)
}

// Forgotten is the uploads that nothing has come of for this long, and whose
// they are.
func (s *Store) Forgotten(ctx context.Context, after time.Duration) (ids, users []string, err error) {
	rows, err := s.pool.Query(ctx,
		`select id::text, uploaded_by::text from catalog.uploads
		  where status = 'uploading' and updated_at < now() - $1::interval
		  order by updated_at limit 100`, after)
	if err != nil {
		return nil, nil, err
	}
	var id, user string
	_, err = pgx.ForEachRow(rows, []any{&id, &user}, func() error {
		ids, users = append(ids, id), append(users, user)
		return nil
	})
	return ids, users, err
}

func tellReceived(ctx context.Context, tx pgx.Tx, u Upload) error {
	payload, _ := json.Marshal(map[string]string{"uploadId": u.ID, "uploadedBy": u.UploadedBy})
	if _, err := tx.Exec(ctx,
		`insert into catalog.outbox_events (aggregate_type, aggregate_id, event_type, payload)
		      values ('upload', $1, 'UploadReceived', $2)`,
		u.ID, payload,
	); err != nil {
		return fmt.Errorf("writing the outbox event: %w", err)
	}
	return nil
}
