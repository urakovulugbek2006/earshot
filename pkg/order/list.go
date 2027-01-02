package order

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrNoNeighbour is being asked for a place next to something that is not in
// the list.
var ErrNoNeighbour = errors.New("order: neither neighbour is in the list")

// MaxKeyLength is when a list is given fresh keys. They grow by a digit for
// every few items put in the same gap, and the columns stop at 100.
const MaxKeyLength = 40

// List is a table whose rows are kept in order by a key, many lists to a table.
// The key's column has to be collated "C" and unique within a list.
//
// The caller holds a lock on the list while it uses a key it was given: two
// that asked at once would be given the same one.
type List struct {
	Table string
	// Of is the column that says which list a row is in.
	Of string
	// Key is the column with the key in it.
	Key string
}

// Place is a free key right after one row, or right before the other. With
// neither it is the end.
//
// The two were next to each other on the screen of whoever asked, and may not
// be any more. After is believed first, and before is there for when after has
// gone or there was nothing above.
func (l List) Place(ctx context.Context, tx pgx.Tx, id string, after, before *string) (string, error) {
	keyOf := func(row *string) (key string, err error) {
		if row == nil {
			return "", nil
		}
		err = tx.QueryRow(ctx,
			`select `+l.Key+` from `+l.Table+` where `+l.Of+` = $1 and id = $2`, id, *row).Scan(&key)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return key, err
	}
	find := func() (string, error) {
		lo, err := keyOf(after)
		if err != nil {
			return "", err
		}
		hi := ""
		if lo == "" {
			if hi, err = keyOf(before); err != nil {
				return "", err
			}
			if hi == "" && (after != nil || before != nil) {
				return "", ErrNoNeighbour
			}
		}
		switch {
		case lo != "":
			err = tx.QueryRow(ctx,
				`select coalesce(min(`+l.Key+`), '') from `+l.Table+`
				  where `+l.Of+` = $1 and `+l.Key+` > $2`, id, lo).Scan(&hi)
		default:
			err = tx.QueryRow(ctx,
				`select coalesce(max(`+l.Key+`), '') from `+l.Table+`
				  where `+l.Of+` = $1 and ($2 = '' or `+l.Key+` < $2)`, id, hi).Scan(&lo)
		}
		return Between(lo, hi), err
	}
	key, err := find()
	if err != nil || len(key) <= MaxKeyLength {
		return key, err
	}
	if err := l.respace(ctx, tx, id); err != nil {
		return "", err
	}
	return find()
}

// respace gives every row of a list a fresh short key, in the same order.
func (l List) respace(ctx context.Context, tx pgx.Tx, id string) error {
	rows, err := tx.Query(ctx,
		`select id::text from `+l.Table+` where `+l.Of+` = $1 order by `+l.Key, id)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err
	}
	// Out of the way first. The unique index is checked row by row, and a new
	// key may be one that a later row still has. '~' is after every digit.
	if _, err := tx.Exec(ctx,
		`update `+l.Table+` set `+l.Key+` = '~' || id where `+l.Of+` = $1`, id); err != nil {
		return err
	}
	_, err = tx.Exec(ctx,
		`update `+l.Table+` i set `+l.Key+` = n.key
		   from unnest($1::uuid[], $2::text[]) as n (id, key) where i.id = n.id`, ids, Spread(len(ids)))
	return err
}
