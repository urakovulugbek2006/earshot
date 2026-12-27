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
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/urakovulugbek2006/earshot/services/social/internal/api"
	"github.com/urakovulugbek2006/earshot/services/social/internal/rooms"
	"github.com/urakovulugbek2006/earshot/services/social/internal/store"
)

// Real Postgres: the invite-code uniqueness and the host-only update in
// CloseRoom are constraints, and neither exists in a fake.
var pool *pgxpool.Pool

const testSecret = "test-secret-at-least-32-characters-long"

func TestMain(m *testing.M) {
	url := os.Getenv("DATABASE_URL")
	if url == "" {
		println("DATABASE_URL is not set; see docs/10-local-setup.md")
		os.Exit(0)
	}
	ctx := context.Background()
	p, err := pgxpool.New(ctx, url)
	if err != nil {
		panic(err)
	}
	pool = p
	// Every migration, in order -- the same files `pnpm migrate social`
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

func newServer(t *testing.T) *api.Server {
	t.Helper()
	s, _, _ := newServerWithMetrics(t)
	return s
}

// newServerWithMetrics also hands back the hub and a registry of its own.
// Of its own matters: a package-level registry would carry counters from one
// test into the next, and an assertion on a counter that another test
// already touched is an assertion about test order.
func newServerWithMetrics(t *testing.T) (*api.Server, *rooms.Hub, *prometheus.Registry) {
	t.Helper()
	if _, err := pool.Exec(context.Background(),
		`truncate social.rooms cascade`); err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	hub := rooms.NewHub(rooms.NewClock(), rooms.NewMetrics(reg))
	s := api.New(store.New(pool), hub)
	s.Ticket = []byte(testSecret)
	s.SocketURL = "ws://social.test"
	return s, hub, reg
}

func do(t *testing.T, s *api.Server, method, path, user, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	if user != "" {
		req.Header.Set("X-Earshot-User", user)
	}
	rec := httptest.NewRecorder()
	s.Routes().ServeHTTP(rec, req)
	return rec
}

func open(t *testing.T, s *api.Server, host, permission string) map[string]any {
	t.Helper()
	res := do(t, s, http.MethodPost, "/rooms", host,
		`{"name":"Friday night","queuePermission":"`+permission+`"}`)
	if res.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", res.Code, res.Body)
	}
	var room map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &room)
	return room
}

func TestOpeningARoomGivesTheHostACode(t *testing.T) {
	s := newServer(t)
	host := uuid.NewString()
	room := open(t, s, host, "host_only")

	code, _ := room["inviteCode"].(string)
	if len(code) < 16 {
		t.Fatalf("invite code is %q", code)
	}
	if room["hostId"] != host || room["closed"] != false {
		t.Errorf("room = %v", room)
	}
}

// The code is the whole access control, so it must never appear in an
// answer to anybody else.
func TestOnlyTheHostIsToldTheInviteCode(t *testing.T) {
	s := newServer(t)
	host, guest := uuid.NewString(), uuid.NewString()
	room := open(t, s, host, "host_only")
	id := room["id"].(string)

	asGuest := do(t, s, http.MethodGet, "/rooms/"+id, guest, "")
	if strings.Contains(asGuest.Body.String(), room["inviteCode"].(string)) {
		t.Errorf("a guest was handed the code: %s", asGuest.Body)
	}
	asHost := do(t, s, http.MethodGet, "/rooms/"+id, host, "")
	if !strings.Contains(asHost.Body.String(), room["inviteCode"].(string)) {
		t.Errorf("the host was not: %s", asHost.Body)
	}
}

func TestJoiningNeedsARealCode(t *testing.T) {
	s := newServer(t)
	host, guest := uuid.NewString(), uuid.NewString()
	room := open(t, s, host, "host_only")

	ok := do(t, s, http.MethodPost, "/rooms/join", guest,
		`{"inviteCode":"`+room["inviteCode"].(string)+`"}`)
	if ok.Code != http.StatusOK {
		t.Fatalf("join: %d %s", ok.Code, ok.Body)
	}
	var ticket map[string]any
	_ = json.Unmarshal(ok.Body.Bytes(), &ticket)
	if ticket["socketToken"] == nil || ticket["socketUrl"] == nil {
		t.Errorf("join answered %v", ticket)
	}
	// A guest who joined is still not the host.
	if joined := ticket["room"].(map[string]any); joined["inviteCode"] != nil {
		t.Errorf("joining handed out the code: %v", joined)
	}

	for _, body := range []string{`{"inviteCode":"wrong-code-but-long-enough"}`, `{}`, `{"roomId":"` + room["id"].(string) + `"}`} {
		res := do(t, s, http.MethodPost, "/rooms/join", guest, body)
		if res.Code == http.StatusOK {
			t.Errorf("%s got in", body)
		}
	}
	// The host may rejoin their own room without pasting their own code.
	if res := do(t, s, http.MethodPost, "/rooms/join", host,
		`{"roomId":"`+room["id"].(string)+`"}`); res.Code != http.StatusOK {
		t.Errorf("the host could not rejoin: %d %s", res.Code, res.Body)
	}
}

func TestOnlyTheHostClosesOrRotates(t *testing.T) {
	s := newServer(t)
	host, guest := uuid.NewString(), uuid.NewString()
	room := open(t, s, host, "host_only")
	id := room["id"].(string)

	if res := do(t, s, http.MethodDelete, "/rooms/"+id, guest, ""); res.Code != http.StatusForbidden {
		t.Errorf("a guest closing the room got %d", res.Code)
	}
	if res := do(t, s, http.MethodPost, "/rooms/"+id+"/invite-code", guest, ""); res.Code != http.StatusForbidden {
		t.Errorf("a guest rotating the code got %d", res.Code)
	}

	rotated := do(t, s, http.MethodPost, "/rooms/"+id+"/invite-code", host, "")
	if rotated.Code != http.StatusOK {
		t.Fatalf("rotate: %d %s", rotated.Code, rotated.Body)
	}
	var after map[string]any
	_ = json.Unmarshal(rotated.Body.Bytes(), &after)
	if after["inviteCode"] == room["inviteCode"] {
		t.Error("the code did not change")
	}
	// The old code stops working; nobody inside is disturbed, which is the
	// point of rotating rather than expiring.
	if res := do(t, s, http.MethodPost, "/rooms/join", guest,
		`{"inviteCode":"`+room["inviteCode"].(string)+`"}`); res.Code != http.StatusNotFound {
		t.Errorf("the old code still works: %d", res.Code)
	}

	if res := do(t, s, http.MethodDelete, "/rooms/"+id, host, ""); res.Code != http.StatusNoContent {
		t.Errorf("the host closing it got %d", res.Code)
	}
	// A closed room cannot be joined, and the answer is the same 404 a
	// wrong code gets.
	if res := do(t, s, http.MethodPost, "/rooms/join", guest,
		`{"inviteCode":"`+after["inviteCode"].(string)+`"}`); res.Code != http.StatusNotFound {
		t.Errorf("joining a closed room got %d", res.Code)
	}
}

func TestARoomNeedsANameAndAKnownOpener(t *testing.T) {
	s := newServer(t)
	host := uuid.NewString()
	for _, c := range []struct {
		user, body string
		want       int
	}{
		{"", `{"name":"x"}`, http.StatusUnauthorized},
		{"not-a-uuid", `{"name":"x"}`, http.StatusUnauthorized},
		{host, `{"name":""}`, http.StatusUnprocessableEntity},
		{host, `{"name":"` + strings.Repeat("x", 81) + `"}`, http.StatusUnprocessableEntity},
		{host, `{"name":"x","queuePermission":"anarchy"}`, http.StatusUnprocessableEntity},
		{host, `not json`, http.StatusUnprocessableEntity},
	} {
		if res := do(t, s, http.MethodPost, "/rooms", c.user, c.body); res.Code != c.want {
			t.Errorf("%q by %q got %d, want %d", c.body, c.user, res.Code, c.want)
		}
	}
}

func TestAnUnknownRoomIsNotFound(t *testing.T) {
	s := newServer(t)
	for _, path := range []string{"/rooms/" + uuid.NewString(), "/rooms/not-a-uuid"} {
		if res := do(t, s, http.MethodGet, path, uuid.NewString(), ""); res.Code != http.StatusNotFound {
			t.Errorf("%s got %d", path, res.Code)
		}
	}
}

// Rooms are created with host_only unless somebody chooses otherwise.
// Opening control to everyone should be a decision, not a default.
func TestTheDefaultIsHostOnly(t *testing.T) {
	s := newServer(t)
	res := do(t, s, http.MethodPost, "/rooms", uuid.NewString(), `{"name":"Friday night"}`)
	var room map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &room)
	if room["queuePermission"] != "host_only" {
		t.Errorf("default permission is %v", room["queuePermission"])
	}
}

func TestTheTicketExpiryIsShort(t *testing.T) {
	s := newServer(t)
	host := uuid.NewString()
	room := open(t, s, host, "open")
	res := do(t, s, http.MethodPost, "/rooms/join", host, `{"roomId":"`+room["id"].(string)+`"}`)
	var ticket map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &ticket)

	expires, err := time.Parse(time.RFC3339, ticket["expiresAt"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Until(expires); d > 5*time.Minute {
		t.Errorf("a socket ticket lasts %v; it is spent in under a second", d)
	}
}
