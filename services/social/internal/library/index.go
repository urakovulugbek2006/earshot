package library

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/urakovulugbek2006/earshot/pkg/meili"
)

const playlistIndex = "playlists_v1"

// Relay keeps public playlists findable. Private and unlisted ones never leave
// the database: an index is one more place for them to be read from.
func Relay(pool *pgxpool.Pool, client *meili.Client) *meili.Relay {
	return &meili.Relay{
		Pool: pool, Client: client,
		Outbox: "social.outbox_events", Aggregate: "playlist",
		Indexes: map[string][]string{playlistIndex: {"title", "description"}},
		All:     `select id from social.playlists where visibility = 'public'`,
		Project: func(ctx context.Context, ids []string) ([]meili.Change, error) {
			c := meili.Change{Index: playlistIndex}
			// From the ids and not from the table: a deleted playlist has no row
			// to say that it is gone.
			rows, err := pool.Query(ctx,
				`select a.id, p.id is not null, coalesce(p.title, ''), coalesce(p.description, '')
				   from unnest($1::text[]) as a (id)
				   left join social.playlists p on p.id = a.id::uuid and p.visibility = 'public'`, ids)
			if err != nil {
				return nil, err
			}
			var id, title, description string
			var public bool
			_, err = pgx.ForEachRow(rows, []any{&id, &public, &title, &description}, func() error {
				if public {
					c.Put = append(c.Put, meili.Doc{
						"id": id, "title": meili.Fold(title), "description": meili.Fold(description)})
				} else {
					c.Remove = append(c.Remove, id)
				}
				return nil
			})
			return []meili.Change{c}, err
		},
	}
}
