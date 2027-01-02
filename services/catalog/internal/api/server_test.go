package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/urakovulugbek2006/earshot/pkg/storage"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/api"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/store"
)

// Real Postgres. The interesting parts of this package are a transaction and
// a check constraint, and neither exists in a fake.
var pool *pgxpool.Pool

func TestMain(m *testing.M) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		println("DATABASE_URL is not set; see docs/10-local-setup.md")
		os.Exit(0) // not a failure: the fast path is meant to be runnable anywhere
	}
	ctx := context.Background()
	p, err := pgxpool.New(ctx, url)
	if err != nil {
		panic(err)
	}
	pool = p

	// Every migration, in order -- the same files `pnpm migrate catalog`
	// applies. Found rather than listed: a list is one migration short from the
	// day somebody forgets it, and only a database nobody has migrated notices.
	files, err := filepath.Glob("../../migrations/*.sql")
	if err != nil || len(files) == 0 {
		panic(fmt.Sprintf("no migrations found (%v)", err))
	}
	for _, f := range files {
		schema, err := os.ReadFile(f)
		if err != nil {
			panic(err)
		}
		if _, err := pool.Exec(ctx, string(schema)); err != nil {
			panic(fmt.Sprintf("%s: %v", f, err))
		}
	}
	code := m.Run()
	pool.Close()
	os.Exit(code)
}

func newServer(t *testing.T) (*http.ServeMux, storage.Store) {
	t.Helper()
	ctx := context.Background()
	// Every table this package writes, not just the obvious two. Leaving
	// tracks behind made one test count rows from the test before it and
	// report a double publish that never happened.
	if _, err := pool.Exec(ctx, `truncate catalog.uploads, catalog.outbox_events,
	                                      catalog.artists, catalog.albums, catalog.tracks,
	                                      catalog.tags cascade`); err != nil {
		t.Fatal(err)
	}
	media, err := storage.NewFilesystem(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return newAPI(t, media).Routes(), media
}

// Configured the way catalogd configures it, signing secret included, so a
// test exercises the real thing rather than a server missing half its
// settings. testSecret is a literal: it signs nothing anybody serves.
const testSecret = "test-secret-at-least-32-characters-long"

func newAPI(t *testing.T, media storage.Store) *api.Server {
	t.Helper()
	s := api.New(store.New(pool), media)
	s.Signing = []byte(testSecret)
	s.MediaBase = "http://media.test"
	s.Uploaders, _ = api.ParseUploaders("*")
	s.Trusted = s.Uploaders
	return s
}

func upload(t *testing.T, mux *http.ServeMux, user, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/uploads?licence=CC-BY-4.0&title=Qurultoy&artist=Nazira", strings.NewReader(body))
	if user != "" {
		req.Header.Set("X-Earshot-User", user)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func TestAnUploadIsStoredAndRecordedTogether(t *testing.T) {
	mux, media := newServer(t)
	user := uuid.NewString()

	res := upload(t, mux, user, "pretend this is a wav")
	if res.Code != http.StatusAccepted {
		t.Fatalf("got %d, want 202: %s", res.Code, res.Body)
	}

	var got map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	id, _ := got["id"].(string)
	if id == "" || got["status"] != "received" {
		t.Fatalf("unexpected body: %v", got)
	}
	if res.Header().Get("Location") != "/uploads/"+id {
		t.Errorf("Location = %q", res.Header().Get("Location"))
	}

	// The row and the bytes must both exist, or the worker has nothing to do
	// or nothing to do it to.
	ctx := context.Background()
	row, err := store.New(pool).GetUpload(ctx, id)
	if err != nil {
		t.Fatalf("the upload was not recorded: %v", err)
	}
	ok, err := media.Exists(ctx, row.OriginalKey)
	if err != nil || !ok {
		t.Fatalf("no object at %s", row.OriginalKey)
	}

	// One id, not two. A stray object has to be traceable back to its row by
	// name alone, because that is all anyone has at three in the morning.
	if !strings.Contains(row.OriginalKey, id) {
		t.Errorf("the key %s does not contain the upload id %s", row.OriginalKey, id)
	}

	// And the outbox event went in with it -- one transaction, so there is
	// no window where the upload exists and nobody has been told (ADR-0007).
	var events int
	if err := pool.QueryRow(ctx,
		`select count(*) from catalog.outbox_events
		  where aggregate_id = $1 and event_type = 'UploadReceived' and published_at is null`,
		id).Scan(&events); err != nil {
		t.Fatal(err)
	}
	if events != 1 {
		t.Errorf("%d outbox events, want 1", events)
	}
}

func TestTheResponseDoesNotSayWhereTheBytesLive(t *testing.T) {
	mux, _ := newServer(t)
	res := upload(t, mux, uuid.NewString(), "x")
	if strings.Contains(res.Body.String(), "uploads/") {
		t.Errorf("a storage key reached the client: %s", res.Body)
	}
}

func TestAnUploadNeedsATitleAndAnArtist(t *testing.T) {
	// Deriving them from a filename gives you tracks called
	// "final_mix_v3 (1)" and no way to tell which were meant.
	mux, _ := newServer(t)
	const ok = "?licence=CC-BY-4.0&title=T&artist=A"
	for _, q := range []string{"", "?title=Only", "?artist=Only", "?title=&artist=Nazira",
		// And half of where it goes on an album is not where it goes.
		ok + "&album=B", ok + "&position=1", ok + "&album=B&position=0", ok + "&album=B&position=101",
		ok + "&album=B&position=first", ok + "&album=" + strings.Repeat("b", 301) + "&position=1"} {
		req := httptest.NewRequest(http.MethodPost, "/uploads"+q, strings.NewReader("x"))
		req.Header.Set("X-Earshot-User", uuid.NewString())
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%q got %d, want 422", q, rec.Code)
		}
	}
}

func TestAnUploadNeedsAKnownUploader(t *testing.T) {
	mux, _ := newServer(t)
	for _, user := range []string{"", "not-a-uuid", "' or 1=1 --"} {
		if got := upload(t, mux, user, "x").Code; got != http.StatusUnauthorized {
			t.Errorf("user %q got %d, want 401", user, got)
		}
	}
}

func TestABodyOverTheCapIsRefused(t *testing.T) {
	mux, media := newServer(t)
	// One byte past the limit is enough; the reader stops there rather than
	// buffering half a gigabyte to find out.
	res := upload(t, mux, uuid.NewString(), strings.Repeat("a", api.MaxUpload+1))
	if res.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("got %d, want 413", res.Code)
	}
	// And nothing was kept.
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from catalog.uploads`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("%d uploads recorded for a refused body", rows)
	}
	_ = media
}

func TestAnUnknownUploadIs404(t *testing.T) {
	mux, _ := newServer(t)
	req := httptest.NewRequest(http.MethodGet, "/uploads/"+uuid.NewString(), nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("got %d, want 404", rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.Contains(ct, "application/problem+json") {
		t.Errorf("content-type = %q", ct)
	}
}

func TestAFailureMustCarryItsReason(t *testing.T) {
	// The check constraint in the migration refuses a failed upload with no
	// reason. This is what stops an upload dying silently and nobody being
	// able to say why three weeks later.
	mux, _ := newServer(t)
	res := upload(t, mux, uuid.NewString(), "x")
	var got map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &got)
	id := got["id"].(string)

	ctx := context.Background()
	if _, err := pool.Exec(ctx,
		`update catalog.uploads set status = 'failed' where id = $1`, id); err == nil {
		t.Error("the database accepted a failed upload with no reason")
	}
	if err := store.New(pool).MarkFailed(ctx, id, "ffprobe found no audio"); err != nil {
		t.Errorf("MarkFailed with a reason: %v", err)
	}
}
