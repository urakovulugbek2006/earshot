package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
)

func asUser(t *testing.T, srv *httptest.Server, method, path, user string) int {
	t.Helper()
	req, _ := http.NewRequest(method, srv.URL+path, nil)
	req.Header.Set("X-Earshot-User", user)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	return res.StatusCode
}

// awaitEnd reads until the server hangs up. A deadline of our own running out
// is the opposite of that, and fails.
func (c *client) awaitEnd() {
	c.t.Helper()
	ctx, cancel := context.WithTimeout(c.ctx, 5*time.Second)
	defer cancel()
	for {
		if _, _, err := c.ws.Read(ctx); err != nil {
			if ctx.Err() != nil {
				c.t.Fatal("still connected after 5 s")
			}
			return
		}
	}
}

func (c *client) awaitMembers(want ...string) {
	c.t.Helper()
	for {
		f := c.await("members")
		if len(f.Members) == len(want) && len(f.Away) == 0 && !slices.ContainsFunc(want, func(u string) bool {
			return !slices.Contains(f.Members, u)
		}) {
			return
		}
	}
}

func TestARemovedMessageLosesItsWordsForEverybodyAndForGood(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id := room["id"].(string)
	host, author := room["hostUser"].(string), uuid.NewString()
	a := dial(t, srv, id, join(host))
	a.await("snapshot")
	b := dial(t, srv, id, join(author))
	b.await("snapshot")
	c := dial(t, srv, id, join(uuid.NewString()))
	c.await("snapshot")

	msg := uuid.NewString()
	b.say(msg, "something awful")
	for _, who := range []*client{a, b, c} {
		who.await("chat")
	}

	c.send(map[string]any{"type": "unsay", "id": msg})
	if e := c.await("error"); e.Code != "forbidden" || e.Ref != msg {
		t.Fatalf("a bystander removing somebody's message got %+v", e)
	}

	a.send(map[string]any{"type": "unsay", "id": msg})
	for who, conn := range map[string]*client{"the host": a, "the author": b, "a bystander": c} {
		m := conn.await("chat").Messages[0]
		if m.ID != msg || !m.Removed || m.Body != "" || m.Author != author {
			t.Fatalf("%s was told %+v", who, m)
		}
	}

	// The author's client never heard that it arrived, and sends it again.
	b.say(msg, "something awful")
	if m := b.await("chat").Messages[0]; !m.Removed || m.Body != "" {
		t.Fatalf("a resend brought it back: %+v", m)
	}
	late := dial(t, srv, id, join(uuid.NewString()))
	if m := late.await("chat").Messages[0]; !m.Removed || m.Body != "" {
		t.Fatalf("somebody arriving later was shown %+v", m)
	}
	var left string
	if err := pool.QueryRow(context.Background(),
		`select body from social.chat_messages where id = $1`, msg).Scan(&left); err != nil || left != "" {
		t.Fatalf("the database still has %q (%v)", left, err)
	}

	own := uuid.NewString()
	c.say(own, "typo")
	c.await("chat")
	c.send(map[string]any{"type": "unsay", "id": own})
	if m := c.await("chat").Messages[0]; m.ID != own || !m.Removed {
		t.Fatalf("taking back one's own message got %+v", m)
	}
}

// Three pods: the owner on one, the person being removed on another, and the
// request landing on a third that has never heard of the room, which is where
// a load balancer is free to send it.
func TestARemovedPersonIsOutOnEveryPodAndStaysOut(t *testing.T) {
	servers, apis, _ := replicas(t, 3)
	host, pest, friend := uuid.NewString(), uuid.NewString(), uuid.NewString()
	room := open(t, apis[0], host, "open")
	id := room["id"].(string)
	join := func(user string) (int, string) {
		res := do(t, apis[2], http.MethodPost, "/rooms/join", user, `{"inviteCode":"`+room["inviteCode"].(string)+`"}`)
		return res.Code, jsonField(res.Body.Bytes(), "socketToken")
	}
	ticket := func(user string) string { _, token := join(user); return token }

	a := dial(t, servers[0], id, ticket(host))
	a.await("snapshot")
	p := dial(t, servers[1], id, ticket(pest))
	p.await("snapshot")
	f := dial(t, servers[1], id, ticket(friend))
	f.await("snapshot")
	a.awaitMembers(host, pest, friend)
	spare := ticket(pest)

	door := "/rooms/" + id + "/removed"
	// The room is open, so the friend may steer. That is not this.
	if got := asUser(t, servers[2], http.MethodPut, door+"/"+pest, friend); got != http.StatusForbidden {
		t.Fatalf("a guest removing somebody got %d", got)
	}
	if got := asUser(t, servers[2], http.MethodPut, door+"/"+host, host); got != http.StatusUnprocessableEntity {
		t.Fatalf("the owner removing themselves got %d", got)
	}
	if got := asUser(t, servers[2], http.MethodPut, door+"/"+pest, host); got != http.StatusNoContent {
		t.Fatalf("removing got %d", got)
	}

	asked := time.Now()
	p.awaitEnd()
	a.awaitMembers(host, friend)
	f.awaitMembers(host, friend)
	// These pods hold a dropped person's place for a second, and a list that is
	// right only after that is a list that waited for them.
	if took := time.Since(asked); took > 900*time.Millisecond {
		t.Fatalf("the room took %v to be rid of them", took)
	}
	// And stays that way once their pod has finished with the connection:
	// treated as a drop, it would hold their place for the whole grace.
	time.Sleep(200 * time.Millisecond)
	snap := dial(t, servers[0], id, ticket(host)).await("snapshot")
	if slices.Contains(snap.Members, pest) {
		t.Fatalf("they are back on the list: %v (away %v)", snap.Members, snap.Away)
	}
	if code, _ := join(pest); code != http.StatusForbidden {
		t.Fatalf("they still have the code, and joining with it got %d", code)
	}
	// Minted before they were removed, and good for a minute.
	dial(t, servers[0], id, spare).awaitEnd()

	if got := asUser(t, servers[2], http.MethodDelete, door+"/"+pest, host); got != http.StatusNoContent {
		t.Fatalf("letting them back got %d", got)
	}
	back := dial(t, servers[1], id, ticket(pest))
	back.await("snapshot")
	a.awaitMembers(host, pest, friend)
}

// Somebody who dropped a moment ago is held on the member list in case they
// come back. Removed, they are not coming back.
func TestRemovingSomebodyWhoIsReconnectingDoesNotWaitForThem(t *testing.T) {
	srv, hub, room, join := socketRoomWithHub(t, "open")
	hub.PresenceGrace = time.Minute
	id := room["id"].(string)
	host, pest := room["hostUser"].(string), uuid.NewString()
	a := dial(t, srv, id, join(host))
	a.await("snapshot")
	p := dial(t, srv, id, join(pest))
	p.await("snapshot")
	_ = p.ws.CloseNow()
	for len(a.await("members").Away) == 0 {
	}
	if got := asUser(t, srv, http.MethodPut, "/rooms/"+id+"/removed/"+pest, host); got != http.StatusNoContent {
		t.Fatalf("got %d", got)
	}
	a.awaitMembers(host)
}

// The word to close their connection travels by publish, which can be lost. The
// row cannot, so they are at least not heard.
func TestSomebodyRemovedButStillConnectedCannotSpeak(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id, pest := room["id"].(string), uuid.NewString()
	p := dial(t, srv, id, join(pest))
	p.await("snapshot")
	if _, err := pool.Exec(context.Background(),
		`insert into social.room_removals (room_id, user_id) values ($1, $2)`, id, pest); err != nil {
		t.Fatal(err)
	}
	p.say(uuid.NewString(), "ha")
	if e := p.await("error"); e.Code != "forbidden" {
		t.Fatalf("got %+v", e)
	}
	_ = p.ws.Close(websocket.StatusNormalClosure, "")
}

func TestOnlyTheOwnerIsToldWhoWasRemoved(t *testing.T) {
	srv, room, _ := socketRoom(t, "open")
	path := "/rooms/" + room["id"].(string) + "/removed"
	if got := asUser(t, srv, http.MethodGet, path, uuid.NewString()); got != http.StatusForbidden {
		t.Errorf("a stranger got %d", got)
	}
	if got := asUser(t, srv, http.MethodGet, path, room["hostUser"].(string)); got != http.StatusOK {
		t.Errorf("the owner got %d", got)
	}
}
