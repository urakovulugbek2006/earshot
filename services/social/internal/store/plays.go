package store

import (
	"context"

	"github.com/urakovulugbek2006/earshot/pkg/plays"
)

// Outbox is where this service says what has happened (ADR-0007).
const Outbox = "social.outbox_events"

// NotePlay says that somebody has played what their room was playing.
func (s *Store) NotePlay(ctx context.Context, e plays.Event) error {
	return plays.Note(ctx, s.pool, Outbox, e)
}
