package meili

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Relay reads a service's own outbox and keeps its indexes up to date.
//
// An event is taken to say only *which* thing changed. What it is now is read
// from the tables, so an event delivered twice, late or out of order does no
// harm, and neither does one whose payload was written by an older release.
type Relay struct {
	Pool   *pgxpool.Pool
	Client *Client
	// Outbox is the table (ADR-0007), and Aggregate which of its events.
	Outbox, Aggregate string
	// Indexes and the fields each is searched by. A change to what goes into
	// one is a change to its name: the new one is missing, and so is filled.
	Indexes map[string][]string
	// All is a query for the id of everything that belongs in the indexes.
	All string
	// Project says what these things look like now. Whatever should no longer
	// be found goes in Remove.
	Project func(ctx context.Context, ids []string) ([]Change, error)
}

type Change struct {
	Index  string
	Put    []Doc
	Remove []string
}

const batch = 200

// Step does what there is to do, up to a batch, and says how many events it
// dealt with. Nothing is marked as sent until the index has it.
func (r *Relay) Step(ctx context.Context) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	tx, err := r.Pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback(ctx) //nolint:errcheck // no-op after a commit

	// One pod at a time, and not `for update skip locked` as in ADR-0007. Two
	// pods with an event each for the same track would read it at different
	// moments and could write in the other order, leaving the older text.
	var mine bool
	if err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended($1, 0))`,
		"meili "+r.Client.Prefix+r.Outbox+" "+r.Aggregate).Scan(&mine); err != nil || !mine {
		return 0, err
	}

	if err := r.ensure(ctx); err != nil {
		return 0, err
	}

	rows, err := tx.Query(ctx, `select id::text, aggregate_id::text from `+r.Outbox+`
		where published_at is null and aggregate_type = $1 order by occurred_at limit $2`, r.Aggregate, batch)
	if err != nil {
		return 0, err
	}
	var events, ids []string
	seen := map[string]bool{}
	for rows.Next() {
		var event, id string
		if err := rows.Scan(&event, &id); err != nil {
			return 0, err
		}
		events = append(events, event)
		if !seen[id] {
			seen[id], ids = true, append(ids, id)
		}
	}
	if err := rows.Err(); err != nil || len(events) == 0 {
		return 0, err
	}

	changes, err := r.Project(ctx, ids)
	if err != nil {
		return 0, err
	}
	for _, c := range changes {
		if err := r.Client.put(ctx, c.Index, c.Put); err != nil {
			return 0, err
		}
		if err := r.Client.remove(ctx, c.Index, c.Remove); err != nil {
			return 0, err
		}
	}
	if _, err := tx.Exec(ctx, `update `+r.Outbox+` set published_at = now() where id = any($1::uuid[])`, events); err != nil {
		return 0, err
	}
	return len(events), tx.Commit(ctx)
}

// ensure makes the indexes that are missing, and has everything put into them.
//
// Asked every time, because the index is not the source of anything and may go
// at any moment: a wiped volume, a new server. The engine would then make an
// empty one at the next write, and nothing would ever say what was not in it.
func (r *Relay) ensure(ctx context.Context) error {
	var missing []string
	for name := range r.Indexes {
		switch ok, err := r.Client.exists(ctx, name); {
		case err != nil:
			return err
		case !ok:
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	// The work is written down before the index exists, on its own connection
	// so that it is committed. The other way round, a crash in between leaves
	// an index that looks finished and is empty. Not twice for the same thing,
	// or an engine that takes no writes would grow the table at every try.
	if _, err := r.Pool.Exec(ctx, `insert into `+r.Outbox+` (aggregate_type, aggregate_id, event_type, payload)
		select $1, a.id, 'ReindexRequested', '{}' from (`+r.All+`) as a (id)
		 where not exists (select 1 from `+r.Outbox+` o where o.published_at is null
		                      and o.aggregate_type = $1 and o.aggregate_id = a.id)`, r.Aggregate); err != nil {
		return err
	}
	for _, name := range missing {
		if err := r.Client.create(ctx, name, r.Indexes[name]); err != nil {
			return err
		}
	}
	return nil
}

// Run keeps at it until ctx ends. A search engine that is down is a stale
// search and not a stopped service, so nothing here is fatal; what says that
// it is happening is the age of the oldest event nobody has dealt with.
func (r *Relay) Run(ctx context.Context, reg prometheus.Registerer) {
	age := promauto.With(reg).NewGaugeVec(prometheus.GaugeOpts{
		Name: "earshot_outbox_unpublished_age_seconds",
		Help: "How long the oldest event nobody has dealt with has waited. Growing means projections are going stale (ADR-0007).",
	}, []string{"aggregate"}).WithLabelValues(r.Aggregate)

	last := ""
	for {
		n, err := r.Step(ctx)
		if ctx.Err() != nil {
			return
		}
		said := ""
		if err != nil {
			said = err.Error()
		}
		if said != last {
			// Once when it starts and once when it stops, not every second.
			fmt.Fprintf(os.Stderr, "search index of %ss: %s\n", r.Aggregate, map[bool]string{true: "caught up", false: said}[err == nil])
			last = said
		}
		var seconds float64
		if r.Pool.QueryRow(ctx, `select coalesce(extract(epoch from clock_timestamp() - min(occurred_at)), 0)::float8
			from `+r.Outbox+` where published_at is null and aggregate_type = $1`, r.Aggregate).Scan(&seconds) == nil {
			age.Set(seconds)
		}
		if n == batch {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}
