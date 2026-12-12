package storage_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/urakovulugbek2006/earshot/services/media-worker/internal/storage"
)

func newStore(t *testing.T) (*storage.Filesystem, string) {
	t.Helper()
	root := t.TempDir()
	s, err := storage.NewFilesystem(root)
	if err != nil {
		t.Fatal(err)
	}
	return s, root
}

func TestPutGetRoundTrip(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()

	if err := s.Put(ctx, "tracks/ab/abc/128/s0000.ts", "video/mp2t", strings.NewReader("segment")); err != nil {
		t.Fatal(err)
	}
	rc, err := s.Get(ctx, "tracks/ab/abc/128/s0000.ts")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if string(got) != "segment" {
		t.Errorf("read %q, want %q", got, "segment")
	}
}

func TestRefusesAKeyThatEscapesTheRoot(t *testing.T) {
	// Keys come from upload metadata the moment users can upload, so this is
	// attacker-shaped data, not a hypothetical.
	s, root := newStore(t)
	ctx := context.Background()

	for _, key := range []string{
		"../escaped",
		"tracks/../../escaped",
		"/etc/passwd",
		"",
		"a/../../b",
	} {
		if err := s.Put(ctx, key, "text/plain", strings.NewReader("x")); err == nil {
			t.Errorf("Put accepted %q", key)
		}
		if _, err := s.Get(ctx, key); err == nil {
			t.Errorf("Get accepted %q", key)
		}
	}

	// And nothing landed next to the root either.
	if _, err := os.Stat(filepath.Join(filepath.Dir(root), "escaped")); err == nil {
		t.Fatal("a file was written outside the root")
	}
}

func TestPutIsAtomic(t *testing.T) {
	// A reader must never see half a segment. The write goes to a temporary
	// file and is renamed, so the key either does not exist or is complete.
	s, root := newStore(t)
	ctx := context.Background()
	big := strings.Repeat("0123456789", 200_000) // 2 MB

	if err := s.Put(ctx, "big.ts", "video/mp2t", strings.NewReader(big)); err != nil {
		t.Fatal(err)
	}
	// No leftovers: a partial file surviving means a failed upload leaves
	// rubbish behind forever.
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".partial-") {
			t.Errorf("a temporary file survived: %s", e.Name())
		}
	}
	rc, _ := s.Get(ctx, "big.ts")
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if len(got) != len(big) {
		t.Errorf("read %d bytes, wrote %d", len(got), len(big))
	}
}

func TestDeletingSomethingThatIsNotThereIsFine(t *testing.T) {
	// Cleanup runs after failures. A cleanup that fails because the thing it
	// is cleaning never existed turns one error into two.
	s, _ := newStore(t)
	if err := s.Delete(context.Background(), "never/existed.ts"); err != nil {
		t.Errorf("Delete on a missing key returned %v", err)
	}
}

func TestExists(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()
	if ok, err := s.Exists(ctx, "nope.ts"); ok || err != nil {
		t.Errorf("Exists on a missing key = %v, %v", ok, err)
	}
	_ = s.Put(ctx, "yes.ts", "video/mp2t", strings.NewReader("x"))
	if ok, err := s.Exists(ctx, "yes.ts"); !ok || err != nil {
		t.Errorf("Exists on a present key = %v, %v", ok, err)
	}
}

func TestTrackPrefixSpreadsAcrossPartitions(t *testing.T) {
	// ADR-0006 asked for this: a flat prefix with a million objects under it
	// lists slowly and, on real S3, lands on one partition.
	got := storage.TrackPrefix("7f3a9c1e-5b7d-4e8a-9c21-7d4e5f6a8b90")
	want := "tracks/7f/7f3a9c1e-5b7d-4e8a-9c21-7d4e5f6a8b90"
	if got != want {
		t.Errorf("TrackPrefix = %q, want %q", got, want)
	}
	if n := storage.TrackPrefix("a"); !strings.Contains(n, "__") {
		t.Errorf("a short id should be obvious, got %q", n)
	}
}
