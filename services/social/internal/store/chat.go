package store

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

// The chat limit from docs/04: twenty messages in any sixty seconds, per
// person per room.
const (
	ChatLimit  = 20
	ChatWindow = time.Minute
)

// ErrTooFast means the author has used up ChatLimit.
var ErrTooFast = errors.New("social: too many messages")

// ErrTaken means the message id belongs to some other message.
var ErrTaken = errors.New("social: message id already used")

type Message struct {
	ID     string
	Author string
	Body   string
	// The database's clock, not the pod's: two pods inserting into one room
	// have to agree on what came first.
	At time.Time
	// Taken back: Body is empty, and it is still listed so that a client which
	// has the words already is told to drop them.
	Removed bool
}

// AddMessage stores one line of chat, and reports whether it is new.
//
// The id is the client's, which is what makes sending again safe. A client
// whose connection died does not know whether its message arrived, and both
// guesses are bad: not sending loses it, sending says it twice. With its own
// id on it, the second copy finds the first and is answered with it.
//
// The rate limit is counted from the messages themselves. That makes it one
// limit however many pods or tabs the author is on, with no counter to keep
// or expire. Two inserts racing can both see nineteen, so it can be overshot
// by the number of tabs somebody has open, which is not worth a lock.
func (s *Store) AddMessage(ctx context.Context, roomID, id, author, body string) (Message, bool, error) {
	m := Message{ID: id, Author: author, Body: body}
	err := s.pool.QueryRow(ctx,
		`insert into social.chat_messages (id, room_id, author_user_id, body)
		 select $1::uuid, r.id, $3::uuid, $4::text
		   from social.rooms r
		  where r.id = $2::uuid and r.closed_at is null
		    and not exists (select 1 from social.room_removals
		                     where room_id = $2::uuid and user_id = $3::uuid)
		    and (select count(*) from social.chat_messages
		          where room_id = $2::uuid and author_user_id = $3::uuid
		            and created_at > now() - $6::interval) < $5::int
		 on conflict (id) do nothing
		 returning created_at`,
		id, roomID, author, body, ChatLimit, ChatWindow).Scan(&m.At)
	if err == nil {
		return m, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return Message{}, false, err
	}

	// Nothing was inserted. Which of the reasons it was only matters
	// now, so the ordinary message pays for none of this.
	var room string
	err = s.pool.QueryRow(ctx,
		`select room_id, author_user_id, body, created_at, removed_at is not null
		   from social.chat_messages where id = $1`, id).
		Scan(&room, &m.Author, &m.Body, &m.At, &m.Removed)
	switch {
	case err == nil && room == roomID && m.Author == author:
		return m, false, nil
	case err == nil:
		// Somebody else's, or another room's. Said without saying whose.
		return Message{}, false, ErrTaken
	case !errors.Is(err, pgx.ErrNoRows):
		return Message{}, false, err
	}
	r, err := s.Room(ctx, roomID)
	if err != nil {
		return Message{}, false, err
	}
	if r.Closed() {
		return Message{}, false, ErrNotFound
	}
	if removed, err := s.Removed(ctx, roomID, author); err != nil {
		return Message{}, false, err
	} else if removed {
		return Message{}, false, ErrRemoved
	}
	return Message{}, false, ErrTooFast
}

// RecentMessages is the end of the room's chat, oldest first.
func (s *Store) RecentMessages(ctx context.Context, roomID string, n int) ([]Message, error) {
	rows, err := s.pool.Query(ctx,
		`select id, author_user_id, body, created_at, removed_at is not null from social.chat_messages
		  where room_id = $1 order by created_at desc limit $2`, roomID, n)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Message])
	slices.Reverse(out)
	return out, err
}
