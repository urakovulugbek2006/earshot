package api_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"testing/iotest"

	"github.com/google/uuid"

	"github.com/urakovulugbek2006/earshot/pkg/storage"
	"github.com/urakovulugbek2006/earshot/services/catalog/internal/api"
	"github.com/urakovulugbek2006/earshot/services/media-worker/consume"
)

type begun struct {
	mine
	Sending *struct {
		Size, PartSize int64
		Arrived        []struct {
			Number int
			SHA256 string
		}
	}
}

// inParts is a server that wants ten bytes at a time, and what it keeps.
func inParts(t *testing.T) (s *api.Server, mux *http.ServeMux, kept func() []string) {
	t.Helper()
	newServer(t)
	root := t.TempDir()
	media, err := storage.NewFilesystem(root)
	if err != nil {
		t.Fatal(err)
	}
	s = newAPI(t, media)
	s.PartSize = 10
	return s, s.Routes(), func() (all []string) {
		t.Helper()
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				b, _ := os.ReadFile(path)
				all = append(all, string(b))
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return all
	}
}

func begin(t *testing.T, mux http.Handler, user string, size int) begun {
	t.Helper()
	return read[begun](t, as(t, mux, user, http.MethodPost,
		fmt.Sprintf("/uploads?licence=CC-BY-4.0&title=Qurultoy&artist=Nazira&size=%d", size), ""), http.StatusCreated)
}

func part(t *testing.T, mux http.Handler, user, id string, number int, body string) *httptest.ResponseRecorder {
	t.Helper()
	return as(t, mux, user, http.MethodPut, fmt.Sprintf("/uploads/%s/parts/%d", id, number), body)
}

func TestAFileThatCameInPartsIsTheFileThatWasSent(t *testing.T) {
	_, media := newServer(t)
	s := newAPI(t, media)
	s.PartSize = 50_000
	mux := s.Routes()
	catalog := httptest.NewServer(mux)
	defer catalog.Close()
	user := uuid.NewString()
	tune, err := os.ReadFile(tone(t, 2))
	if err != nil {
		t.Fatal(err)
	}
	cut := func(n int) string { return string(tune[(n-1)*50_000 : min(n*50_000, len(tune))]) }

	u := begin(t, mux, user, len(tune))
	parts := (len(tune) + 49_999) / 50_000
	if parts < 3 || u.Status != "uploading" || u.Sending.Size != int64(len(tune)) || u.Sending.PartSize != 50_000 {
		t.Fatalf("%d parts, and it began as %+v", parts, u)
	}
	// The last one first, and one of them wrong to begin with. Order is what
	// several connections at once would do to it, and a second time is what a
	// lost answer does.
	read[begun](t, part(t, mux, user, u.ID, 2, strings.Repeat("?", 50_000)), http.StatusOK)
	for n := parts; n > 1; n-- {
		got := read[begun](t, part(t, mux, user, u.ID, n, cut(n)), http.StatusOK)
		if got.Status != "uploading" {
			t.Fatalf("with the first part missing it is %s", got.Status)
		}
	}
	if _, ok, _ := claimOne(t, catalog.URL); ok {
		t.Fatal("a file with a hole in it was given to a worker")
	}
	got := read[begun](t, part(t, mux, user, u.ID, 1, cut(1)), http.StatusOK)
	if got.Status != "received" || got.Sending != nil {
		t.Fatalf("with all of it here it is %+v", got)
	}

	work, ok, err := claimOne(t, catalog.URL)
	if err != nil || !ok {
		t.Fatalf("claim: %v %v", ok, err)
	}
	var whole bytes.Buffer
	for _, key := range work.OriginalKeys {
		rc, err := media.Get(context.Background(), key)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(&whole, rc)
		rc.Close()
	}
	if !bytes.Equal(whole.Bytes(), tune) {
		t.Fatal("the worker is given something else than what was sent")
	}
	w := consume.New(catalog.URL, media)
	w.Log = func(string, ...any) {}
	if err := w.Do(context.Background(), work); err != nil {
		t.Fatalf("and cannot publish it: %v", err)
	}
	if all, _, _ := uploadsOf(t, mux, user, ""); all[0].Status != "published" {
		t.Errorf("it ends as %+v", all[0])
	}
}

func TestWhoeverGoesOnIsToldWhatIsThere(t *testing.T) {
	_, mux, kept := inParts(t)
	user := uuid.NewString()
	u := begin(t, mux, user, 25)
	read[begun](t, part(t, mux, user, u.ID, 3, "fifth"), http.StatusOK)
	read[begun](t, part(t, mux, user, u.ID, 1, "the other "), http.StatusOK)
	// Of another file, and then of the right one.
	read[begun](t, part(t, mux, user, u.ID, 1, "the first "), http.StatusOK)

	list := read[struct{ Items []begun }](t, as(t, mux, user, http.MethodGet, "/uploads", ""), http.StatusOK)
	arrived := list.Items[0].Sending.Arrived
	if len(arrived) != 2 || arrived[0].Number != 1 || arrived[1].Number != 3 {
		t.Fatalf("it says that these arrived: %+v", arrived)
	}
	want := sha256.Sum256([]byte("the first "))
	if arrived[0].SHA256 != hex.EncodeToString(want[:]) {
		t.Error("and that the first is another than it is")
	}
	if all := kept(); len(all) != 2 {
		t.Errorf("what was replaced is still there: %q", all)
	}
}

func TestAPartIsWholeOrItIsNotThere(t *testing.T) {
	_, mux, kept := inParts(t)
	user := uuid.NewString()
	u := begin(t, mux, user, 25)

	for name, c := range map[string]struct {
		user, id string
		number   int
		body     string
		want     int
	}{
		"too short":          {user, u.ID, 1, "short", http.StatusUnprocessableEntity},
		"too long":           {user, u.ID, 1, "eleven byte", http.StatusUnprocessableEntity},
		"a last one as long": {user, u.ID, 3, "ten bytes.", http.StatusUnprocessableEntity},
		"a fourth of three":  {user, u.ID, 4, "ten bytes.", http.StatusNotFound},
		"none":               {user, u.ID, 0, "ten bytes.", http.StatusNotFound},
		// Before anything is said about its size.
		"somebody else's": {uuid.NewString(), u.ID, 1, "short", http.StatusNotFound},
		"of nothing":      {user, uuid.NewString(), 1, "ten bytes.", http.StatusNotFound},
		"of no id":        {user, "1", 1, "ten bytes.", http.StatusNotFound},
		"from nobody":     {"", u.ID, 1, "ten bytes.", http.StatusUnauthorized},
	} {
		if res := part(t, mux, c.user, c.id, c.number, c.body); res.Code != c.want {
			t.Errorf("%s: got %d, want %d: %s", name, res.Code, c.want, res.Body)
		}
	}

	// Without a length there is only the counting, and a connection that broke
	// has neither.
	for name, body := range map[string]io.Reader{
		"short": strings.NewReader("short"),
		"long":  strings.NewReader("eleven byte"),
		"cut":   io.MultiReader(strings.NewReader("ten bytes."), iotest.ErrReader(errors.New("gone"))),
	} {
		req := httptest.NewRequest(http.MethodPut, "/uploads/"+u.ID+"/parts/1", struct{ io.Reader }{body})
		req.ContentLength = -1
		req.Header.Set("X-Earshot-User", user)
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		if rec.Code < 400 {
			t.Errorf("%s, with no length given, got %d", name, rec.Code)
		}
	}
	if all := kept(); len(all) != 0 {
		t.Errorf("and these were kept: %q", all)
	}
}

func TestTheLastTwoPartsAtOnceAreOneFile(t *testing.T) {
	_, mux, _ := inParts(t)
	user := uuid.NewString()
	for round := range 20 {
		u := begin(t, mux, user, 20)
		var both sync.WaitGroup
		for n := 1; n <= 2; n++ {
			both.Add(1)
			go func() {
				defer both.Done()
				if res := part(t, mux, user, u.ID, n, "ten bytes."); res.Code != http.StatusOK {
					t.Errorf("part %d: %d %s", n, res.Code, res.Body)
				}
			}()
		}
		both.Wait()
		var status string
		var events int
		if err := pool.QueryRow(context.Background(),
			`select status, (select count(*) from catalog.outbox_events where aggregate_id = u.id)
			   from catalog.uploads u where id = $1`, u.ID).Scan(&status, &events); err != nil {
			t.Fatal(err)
		}
		if status != "received" || events != 1 {
			t.Fatalf("round %d: it is %s, and %d events say so", round, status, events)
		}
	}
}

func TestAnUnfinishedUploadCanBeGivenUp(t *testing.T) {
	_, mux, kept := inParts(t)
	user := uuid.NewString()
	u, whole := begin(t, mux, user, 25), begin(t, mux, user, 5)
	read[begun](t, part(t, mux, user, u.ID, 1, "ten bytes."), http.StatusOK)
	read[begun](t, part(t, mux, user, whole.ID, 1, "whole"), http.StatusOK)
	giveUp := func(user, id string) int { return as(t, mux, user, http.MethodDelete, "/uploads/"+id, "").Code }

	if code := giveUp(uuid.NewString(), u.ID); code != http.StatusNotFound {
		t.Errorf("somebody else gave it up: %d", code)
	}
	// A worker may have it open.
	if code := giveUp(user, whole.ID); code != http.StatusConflict {
		t.Errorf("one that is all here was given up: %d", code)
	}
	if code := part(t, mux, user, whole.ID, 1, "other").Code; code != http.StatusConflict {
		t.Errorf("and one of its parts was changed: %d", code)
	}
	if code := giveUp(user, u.ID); code != http.StatusNoContent {
		t.Fatalf("giving it up: %d", code)
	}
	if code := giveUp(user, u.ID); code != http.StatusNotFound {
		t.Errorf("giving it up again: %d", code)
	}
	if all := kept(); len(all) != 1 || all[0] != "whole" {
		t.Errorf("what is kept is %q", all)
	}
	if got, _, _ := uploadsOf(t, mux, user, ""); len(got) != 1 || got[0].ID != whole.ID {
		t.Errorf("and listed %+v", got)
	}
}

func TestWhatNobodyComesBackToIsSweptAway(t *testing.T) {
	s, mux, kept := inParts(t)
	user := uuid.NewString()
	left, current := begin(t, mux, user, 25), begin(t, mux, user, 25)
	read[begun](t, part(t, mux, user, left.ID, 1, "ten bytes."), http.StatusOK)
	sent := send(t, mux, user, "title=Shabada&artist=Nazira", false)
	sql(t, `update catalog.uploads set updated_at = now() - interval '8 days'`)
	// Begun as long ago, and still coming.
	read[begun](t, part(t, mux, user, current.ID, 1, "ten bytes?"), http.StatusOK)

	if err := s.SweepOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _, _ := uploadsOf(t, mux, user, "")
	if len(got) != 2 || got[0].ID != sent.ID || got[1].ID != current.ID {
		t.Errorf("what is left is %+v", got)
	}
	if all := kept(); len(all) != 2 {
		t.Errorf("and what is kept is %q", all)
	}
}

func TestAnUploadIsNotBegunThatCouldNotBeFinished(t *testing.T) {
	s, mux, _ := inParts(t)
	user := uuid.NewString()
	for size, want := range map[string]int{
		"0": http.StatusUnprocessableEntity, "-5": http.StatusUnprocessableEntity, "big": http.StatusUnprocessableEntity,
		fmt.Sprint(api.MaxUpload + 1): http.StatusRequestEntityTooLarge,
	} {
		if code := as(t, mux, user, http.MethodPost, "/uploads?licence=CC-BY-4.0&title=Qurultoy&artist=Nazira&size="+size, "").Code; code != want {
			t.Errorf("a size of %s got %d, want %d", size, code, want)
		}
	}
	s.Uploaders = api.Uploaders{}
	if code := as(t, mux, user, http.MethodPost, "/uploads?licence=CC-BY-4.0&title=Qurultoy&artist=Nazira&size=5", "").Code; code != http.StatusForbidden {
		t.Errorf("somebody who was not invited got %d", code)
	}
	if got, _, _ := uploadsOf(t, mux, user, ""); len(got) != 0 {
		t.Errorf("there is now %+v", got)
	}
}
