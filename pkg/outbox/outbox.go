// Package outbox keeps something outside a service's database in step with what
// its outbox says has happened (ADR-0007).
package outbox

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"
)

// Batch is how many events are dealt with at once. All of them fit in one
// request to another service (web.Read).
const Batch = 100

// Follow deals with one kind of event in one outbox table until ctx ends. The
// step does up to a Batch and says how many that was.
//
// What is fed being down is a stale copy and not a stopped service, so nothing
// here is fatal; what says that it is happening is the age of the oldest event
// nobody has dealt with.
func Follow(ctx context.Context, pool *pgxpool.Pool, table, aggregate string, reg prometheus.Registerer,
	step func(context.Context) (int, error)) {
	// A label of its own and not a vector: a service may follow two kinds, and
	// would register the vector twice.
	age := promauto.With(reg).NewGauge(prometheus.GaugeOpts{
		Name:        "earshot_outbox_unpublished_age_seconds",
		Help:        "How long the oldest event nobody has dealt with has waited. Growing means projections are going stale (ADR-0007).",
		ConstLabels: prometheus.Labels{"aggregate": aggregate},
	})

	last := ""
	for {
		n, err := step(ctx)
		if ctx.Err() != nil {
			return
		}
		said := ""
		if err != nil {
			said = err.Error()
		}
		if said != last {
			// Once when it starts and once when it stops, not every second.
			fmt.Fprintf(os.Stderr, "outbox, every %s: %s\n", aggregate, map[bool]string{true: "caught up", false: said}[err == nil])
			last = said
		}
		var seconds float64
		if pool.QueryRow(ctx, `select coalesce(extract(epoch from clock_timestamp() - min(occurred_at)), 0)::float8
			from `+table+` where published_at is null and aggregate_type = $1`, aggregate).Scan(&seconds) == nil {
			age.Set(seconds)
		}
		if n == Batch {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(500 * time.Millisecond):
		}
	}
}
