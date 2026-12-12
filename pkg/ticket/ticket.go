// Package ticket mints and checks the short-lived token that admits one
// person to one room's socket.
//
// Why this exists at all: the sync socket does not go through the BFF
// (ADR-0022), so social-svc has to recognise the connecting browser by
// itself. The ticket is how an identity the BFF already established travels
// the one hop to a service the browser talks to directly.
//
// It is not a general token format and must not grow into one. It signs
// exactly three facts -- this room, this person, until this moment -- with
// one HMAC over a string that cannot be reparsed into different facts.
package ticket

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// TTL is short on purpose. The ticket is spent within a second of being
// issued -- the client calls join and connects -- so a minute is already
// generous, and a ticket that leaks is worthless by the time anybody reads
// the log it leaked into.
const TTL = 60 * time.Second

var (
	ErrMalformed = errors.New("ticket: malformed")
	ErrSignature = errors.New("ticket: signature does not match")
	ErrExpired   = errors.New("ticket: expired")
)

// Mint returns "<roomID>.<userID>.<unixMs>.<sig>".
//
// The fields are joined with a character none of them can contain: room and
// user are uuids and the expiry is digits. Without that guarantee a user id
// containing a dot could be split into a different room -- the classic
// delimiter confusion, and the reason the parts are not simply concatenated.
func Mint(secret []byte, roomID, userID string, now time.Time) string {
	expires := now.Add(TTL).UnixMilli()
	body := fmt.Sprintf("%s.%s.%d", roomID, userID, expires)
	return body + "." + sign(secret, body)
}

// Check returns the user the ticket admits, for the room it names.
//
// The room is an argument rather than a return value on purpose: the caller
// knows which room the socket is for, and passing it in means a valid
// ticket for room A cannot open room B.
func Check(secret []byte, roomID, raw string, now time.Time) (string, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 4 {
		return "", ErrMalformed
	}
	body := strings.Join(parts[:3], ".")

	// Signature first, every time. Reading the expiry out of an unverified
	// string and acting on it is how a check becomes decoration.
	if !hmac.Equal([]byte(sign(secret, body)), []byte(parts[3])) {
		return "", ErrSignature
	}
	if parts[0] != roomID {
		return "", ErrSignature
	}
	expires, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return "", ErrMalformed
	}
	if now.UnixMilli() > expires {
		return "", ErrExpired
	}
	return parts[1], nil
}

func sign(secret []byte, body string) string {
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte(body))
	return base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}
