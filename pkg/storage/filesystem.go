package storage

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Filesystem keeps objects as files under a root directory.
//
// This is the development store, and it is a real implementation rather than
// a stub: the same code path that will talk to a bucket runs against it, so
// the pipeline above is exercised end to end without a server to install.
//
// It is not a toy. Writes land in a temporary file and are renamed into
// place, because a reader must never see a half-written segment — the same
// guarantee a bucket gives for free and a naive os.Create does not.
type Filesystem struct{ root string }

func NewFilesystem(root string) (*Filesystem, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(abs, 0o755); err != nil {
		return nil, err
	}
	return &Filesystem{root: abs}, nil
}

// path refuses anything that would escape the root. A key is attacker-shaped
// data the moment uploads exist, and "../../etc/passwd" is the oldest trick
// there is.
func (f *Filesystem) path(key string) (string, error) {
	if key == "" || strings.HasPrefix(key, "/") {
		return "", fmt.Errorf("storage: bad key %q", key)
	}
	full := filepath.Join(f.root, filepath.FromSlash(key))
	if full != f.root && !strings.HasPrefix(full, f.root+string(os.PathSeparator)) {
		return "", fmt.Errorf("storage: key escapes the root: %q", key)
	}
	return full, nil
}

func (f *Filesystem) Put(_ context.Context, key, _ string, r io.Reader) error {
	full, err := f.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(full), ".partial-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name()) // no-op once the rename below succeeds
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// Rename is atomic within a filesystem: the key either does not exist or
	// holds the whole object. Never a prefix of it.
	return os.Rename(tmp.Name(), full)
}

func (f *Filesystem) Get(_ context.Context, key string) (io.ReadCloser, error) {
	full, err := f.path(key)
	if err != nil {
		return nil, err
	}
	return os.Open(full)
}

func (f *Filesystem) Exists(_ context.Context, key string) (bool, error) {
	full, err := f.path(key)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(full)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func (f *Filesystem) Delete(_ context.Context, key string) error {
	full, err := f.path(key)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}
