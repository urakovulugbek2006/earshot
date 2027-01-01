// Package plays is what counts as having played a track, and how a service
// that has seen somebody do it says so (ADR-0030).
package plays

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"github.com/urakovulugbek2006/earshot/pkg/outbox"
)

// After is how much of a track has to be heard, in time that passed on the
// server's clock. Nothing the player says can make it pass faster, which is
// what keeps one account from making a thousand plays in a minute.
const After = 30 * time.Second

// Event is one play. Whoever receives it may receive it twice, and tells by
// the ID.
type Event struct {
	ID      string    `json:"id"`
	UserID  string    `json:"userId"`
	TrackID string    `json:"trackId"`
	RoomID  string    `json:"roomId,omitempty"`
	HeardAt time.Time `json:"heardAt"`
}

const aggregate = "play"

// Note writes a play into a service's outbox. The same ID again is the same
// play and changes nothing.
func Note(ctx context.Context, db interface {
	Exec(context.Context, string, ...any) (pgconn.CommandTag, error)
}, table string, e Event) error {
	payload, err := json.Marshal(e)
	if err != nil {
		return err
	}
	_, err = db.Exec(ctx, `insert into `+table+` (id, aggregate_type, aggregate_id, event_type, payload, occurred_at)
		values ($1, $2, $3, 'TrackPlayed', $4, $5) on conflict (id) do nothing`,
		e.ID, aggregate, e.TrackID, payload, e.HeardAt)
	return err
}

// Relay takes the plays in a service's outbox to analytics-svc.
type Relay struct {
	Pool *pgxpool.Pool
	// Table is the outbox, and URL where analytics-svc is.
	Table, URL string
}

func (r *Relay) Run(ctx context.Context, reg prometheus.Registerer) {
	outbox.Follow(ctx, r.Pool, r.Table, aggregate, reg, r.Step)
}

// Step sends up to a batch and says how many that was. They are marked as sent
// once they have been taken. A crash in between sends them again.
func (r *Relay) Step(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a commit

	rows, err := tx.Query(ctx, `select id::text, payload from `+r.Table+`
		where published_at is null and aggregate_type = $1
		order by occurred_at limit $2 for update skip locked`, aggregate, outbox.Batch)
	if err != nil {
		return 0, err
	}
	var ids []string
	var id string
	var payload json.RawMessage
	var events []json.RawMessage
	if _, err := pgx.ForEachRow(rows, []any{&id, &payload}, func() error {
		ids, events = append(ids, id), append(events, bytes.Clone(payload))
		return nil
	}); err != nil || len(ids) == 0 {
		return 0, err
	}

	body, err := json.Marshal(map[string]any{"plays": events})
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(r.URL, "/")+"/plays", bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		said, _ := io.ReadAll(io.LimitReader(res.Body, 500))
		return 0, fmt.Errorf("analytics-svc answered %d: %s", res.StatusCode, said)
	}
	if _, err := tx.Exec(ctx, `update `+r.Table+` set published_at = now() where id = any($1::uuid[])`, ids); err != nil {
		return 0, err
	}
	return len(ids), tx.Commit(ctx)
}
