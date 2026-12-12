// Package storage is where audio actually lives.
//
// The interface exists because the thing behind it changes and the code
// above it must not. In development that is a directory; in production an
// S3-compatible bucket. Everything that writes media writes through Put and
// never learns which one it got.
package storage

import (
	"context"
	"io"
)

// Store is the whole contract. Four methods, deliberately: an interface wide
// enough to express everything S3 can do would be an interface nothing else
// can implement.
type Store interface {
	// Put stores r at key. contentType is carried because a browser will not
	// play audio it has been told is application/octet-stream.
	Put(ctx context.Context, key, contentType string, r io.Reader) error
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	Exists(ctx context.Context, key string) (bool, error)
	// Delete must not fail when the key is already gone. Cleanup runs after
	// failures, and a cleanup that itself fails is how a half-written upload
	// becomes permanent.
	Delete(ctx context.Context, key string) error
}

// Key layout for one track's media.
//
// The first two characters of the id come first on purpose. A flat prefix
// with a million objects under it is slow to list and, on real S3, lands on
// one partition — ADR-0006 called this out and this is where it is paid.
//
//	tracks/7f/7f3a9c1e-.../128/index.m3u8
//	tracks/7f/7f3a9c1e-.../128/s0000.ts
func TrackPrefix(trackID string) string {
	if len(trackID) < 2 {
		// Not a real id. Returning something unusable beats silently writing
		// every short id into the same bucket prefix.
		return "tracks/__/" + trackID
	}
	return "tracks/" + trackID[:2] + "/" + trackID
}
