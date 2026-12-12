package ticket_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/urakovulugbek2006/earshot/pkg/ticket"
)

var (
	secret = []byte("test-secret-at-least-32-characters-long")
	room   = "11111111-1111-4111-8111-111111111111"
	user   = "22222222-2222-4222-8222-222222222222"
)

func TestAFreshTicketAdmitsItsOwner(t *testing.T) {
	now := time.Now()
	got, err := ticket.Check(secret, room, ticket.Mint(secret, room, user, now), now)
	if err != nil {
		t.Fatal(err)
	}
	if got != user {
		t.Errorf("admitted %s, minted for %s", got, user)
	}
}

// The one that matters: a valid ticket for one room must not open another.
func TestATicketIsBoundToItsRoom(t *testing.T) {
	now := time.Now()
	raw := ticket.Mint(secret, room, user, now)
	other := "33333333-3333-4333-8333-333333333333"
	if _, err := ticket.Check(secret, other, raw, now); !errors.Is(err, ticket.ErrSignature) {
		t.Errorf("a ticket for another room was accepted (%v)", err)
	}
}

func TestEveryWayOfTamperingIsRefused(t *testing.T) {
	now := time.Now()
	raw := ticket.Mint(secret, room, user, now)
	parts := strings.Split(raw, ".")

	cases := map[string]string{
		"a different user":    strings.Join([]string{parts[0], "44444444-4444-4444-8444-444444444444", parts[2], parts[3]}, "."),
		"a later expiry":      strings.Join([]string{parts[0], parts[1], "99999999999999", parts[3]}, "."),
		"no signature":        strings.Join(parts[:3], "."),
		"someone's signature": strings.Join([]string{parts[0], parts[1], parts[2], "AAAA"}, "."),
		"empty":               "",
		"nonsense":            "not-a-ticket",
	}
	for what, raw := range cases {
		if _, err := ticket.Check(secret, room, raw, now); err == nil {
			t.Errorf("%s was accepted", what)
		}
	}

	// Signed by someone else entirely.
	elsewhere := ticket.Mint([]byte("another-secret-at-least-32-characters"), room, user, now)
	if _, err := ticket.Check(secret, room, elsewhere, now); !errors.Is(err, ticket.ErrSignature) {
		t.Errorf("a foreign signature was accepted (%v)", err)
	}
}

func TestATicketExpires(t *testing.T) {
	now := time.Now()
	raw := ticket.Mint(secret, room, user, now)
	if _, err := ticket.Check(secret, room, raw, now.Add(ticket.TTL-time.Second)); err != nil {
		t.Errorf("rejected while still valid: %v", err)
	}
	if _, err := ticket.Check(secret, room, raw, now.Add(ticket.TTL+time.Second)); !errors.Is(err, ticket.ErrExpired) {
		t.Errorf("an expired ticket was accepted (%v)", err)
	}
}
