// Package store is social-svc's half of the database.
//
// It owns the `social` schema and nothing else touches it (ADR-0005). What
// lives here is what must outlive a process: the room exists, who opened
// it, and the code that lets someone in. Where the room is in a track does
// not -- that is in memory, and a room nobody is connected to has no
// position worth keeping.
package store

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("social: not found")

type Room struct {
	ID              string
	HostUserID      string
	Name            string
	InviteCode      string
	QueuePermission string
	CreatedAt       time.Time
	ClosedAt        *time.Time
}

func (r Room) Closed() bool { return r.ClosedAt != nil }

type Store struct{ pool *pgxpool.Pool }

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

// NewInviteCode is 192 bits of randomness in 32 url-safe characters.
//
// It is the entire access control for a room, so it is sized to be
// unguessable rather than typable. Anything short enough to read down a
// phone is short enough to enumerate.
func NewInviteCode() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		// crypto/rand failing is not a condition to carry on through with a
		// weaker code.
		panic("social: no randomness available: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

const columns = `id, host_user_id, name, invite_code, queue_permission, created_at, closed_at`

func scan(row pgx.Row) (Room, error) {
	var r Room
	err := row.Scan(&r.ID, &r.HostUserID, &r.Name, &r.InviteCode, &r.QueuePermission, &r.CreatedAt, &r.ClosedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return Room{}, ErrNotFound
	}
	return r, err
}

func (s *Store) CreateRoom(ctx context.Context, hostUserID, name, permission string) (Room, error) {
	return scan(s.pool.QueryRow(ctx,
		`insert into social.rooms (host_user_id, name, invite_code, queue_permission)
		      values ($1, $2, $3, $4) returning `+columns,
		hostUserID, name, NewInviteCode(), permission))
}

func (s *Store) Room(ctx context.Context, id string) (Room, error) {
	return scan(s.pool.QueryRow(ctx, `select `+columns+` from social.rooms where id = $1`, id))
}

// RoomByInviteCode is how anybody but the host gets in. A closed room is
// not found: the code still exists and still matches, and the answer is
// still no.
func (s *Store) RoomByInviteCode(ctx context.Context, code string) (Room, error) {
	r, err := scan(s.pool.QueryRow(ctx,
		`select `+columns+` from social.rooms where invite_code = $1`, code))
	if err != nil {
		return Room{}, err
	}
	if r.Closed() {
		return Room{}, ErrNotFound
	}
	return r, nil
}

// CloseRoom is the host's only destructive control, and it is a timestamp
// rather than a delete: the chat in it is still somebody's evening.
func (s *Store) CloseRoom(ctx context.Context, id, byUserID string) error {
	tag, err := s.pool.Exec(ctx,
		`update social.rooms set closed_at = now()
		  where id = $1 and host_user_id = $2 and closed_at is null`, id, byUserID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		// Not the host, already closed, or no such room. The caller turns
		// that into 403 or 404 by looking the room up; from here they are
		// one answer: nothing happened.
		return ErrNotFound
	}
	return nil
}

// RotateInviteCode replaces the code without disturbing anyone inside.
// Codes do not expire -- an expiry breaks a room that is still in use --
// so this is the same control with a better failure mode.
//
// inside is who that is. They may come back without the new code; anybody let
// off by an earlier change and no longer here may not, or a room would
// collect people who can never be shut out by changing it.
func (s *Store) RotateInviteCode(ctx context.Context, id, byUserID string, inside []string) (Room, error) {
	var room Room
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		if room, err = scan(tx.QueryRow(ctx,
			`update social.rooms set invite_code = $3
			  where id = $1 and host_user_id = $2 and closed_at is null
			 returning `+columns, id, byUserID, NewInviteCode())); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from social.room_admissions where room_id = $1`, id); err != nil {
			return err
		}
		_, err = tx.Exec(ctx,
			`insert into social.room_admissions (room_id, user_id)
			 select $1, unnest($2::uuid[]) on conflict do nothing`, id, inside)
		return err
	})
	return room, err
}

// MayReturn reports whether somebody can come back to a room without its
// code: the owner always, and whoever was inside when it last changed.
func (s *Store) MayReturn(ctx context.Context, room Room, userID string) (out bool, err error) {
	if room.HostUserID == userID {
		return true, nil
	}
	err = s.pool.QueryRow(ctx,
		`select exists (select 1 from social.room_admissions where room_id = $1 and user_id = $2)`,
		room.ID, userID).Scan(&out)
	return out, err
}
