package store

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// ErrRemoved means the owner has put this person out of the room.
var ErrRemoved = errors.New("social: removed from the room")

// RemoveMessage erases a message's words, for its author or the room's owner.
// The owner is the stored one: whoever is holding the controls while they are
// out (ADR-0024) can choose the music, not rewrite the conversation.
//
// ErrNotFound covers a message that is somebody else's, was never there, or
// has been removed already.
func (s *Store) RemoveMessage(ctx context.Context, roomID, id, by string) (Message, error) {
	m := Message{ID: id, Removed: true}
	err := s.pool.QueryRow(ctx,
		`update social.chat_messages m set body = '', removed_at = now()
		   from social.rooms r
		  where m.id = $1 and m.room_id = $2 and r.id = m.room_id and m.removed_at is null
		    and $3 in (m.author_user_id, r.host_user_id)
		 returning m.author_user_id, m.created_at`, id, roomID, by).Scan(&m.Author, &m.At)
	if errors.Is(err, pgx.ErrNoRows) {
		return Message{}, ErrNotFound
	}
	return m, err
}

func (s *Store) RemovePerson(ctx context.Context, roomID, userID string) error {
	_, err := s.pool.Exec(ctx,
		`insert into social.room_removals (room_id, user_id) values ($1, $2) on conflict do nothing`,
		roomID, userID)
	return err
}

func (s *Store) ReadmitPerson(ctx context.Context, roomID, userID string) error {
	_, err := s.pool.Exec(ctx,
		`delete from social.room_removals where room_id = $1 and user_id = $2`, roomID, userID)
	return err
}

func (s *Store) Removed(ctx context.Context, roomID, userID string) (out bool, err error) {
	err = s.pool.QueryRow(ctx,
		`select exists (select 1 from social.room_removals where room_id = $1 and user_id = $2)`,
		roomID, userID).Scan(&out)
	return out, err
}

// RemovedPeople is everybody the owner could let back in, latest first.
func (s *Store) RemovedPeople(ctx context.Context, roomID string) ([]string, error) {
	rows, err := s.pool.Query(ctx,
		`select user_id::text from social.room_removals where room_id = $1 order by removed_at desc`, roomID)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}
