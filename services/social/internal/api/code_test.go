package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
)

// Changing the code is for somebody outside who has it. Everybody inside came
// in by the old one too, and their page will present it again after a reload.
func TestChangingTheCodeShutsOutOnlyThoseWhoAreNotInside(t *testing.T) {
	servers, apis, _ := replicas(t, 3)
	host, inside, left, outside := uuid.NewString(), uuid.NewString(), uuid.NewString(), uuid.NewString()
	room := open(t, apis[0], host, "open")
	id, code := room["id"].(string), room["inviteCode"].(string)
	join := func(user, code string) (int, string) {
		res := do(t, apis[2], http.MethodPost, "/rooms/join", user, `{"inviteCode":"`+code+`","roomId":"`+id+`"}`)
		return res.Code, jsonField(res.Body.Bytes(), "socketToken")
	}
	enter := func(user, code string) *client {
		t.Helper()
		status, token := join(user, code)
		if status != http.StatusOK {
			t.Fatalf("join: %d", status)
		}
		c := dial(t, servers[1], id, token)
		c.await("snapshot")
		return c
	}
	rotate := func() string {
		t.Helper()
		// On a pod that has nobody in the room.
		res := do(t, apis[2], http.MethodPost, "/rooms/"+id+"/invite-code", host, "")
		if res.Code != http.StatusOK {
			t.Fatalf("rotate: %d %s", res.Code, res.Body)
		}
		return jsonField(res.Body.Bytes(), "inviteCode")
	}

	h := enter(host, code)
	in := enter(inside, code)
	gone := enter(left, code)
	h.awaitMembers(host, inside, left)
	_ = gone.ws.Close(1000, "")
	h.awaitMembers(host, inside)

	fresh := rotate()
	// Long enough gone that nothing but the database remembers them.
	_ = in.ws.Close(1000, "")
	h.awaitMembers(host)
	for who, want := range map[string]int{host: 200, inside: 200, left: 404, outside: 404} {
		if got, _ := join(who, code); got != want {
			t.Errorf("with the old code %s got %d, want %d", who, got, want)
		}
	}
	if got, _ := join(outside, fresh); got != http.StatusOK {
		t.Errorf("with the new code: %d", got)
	}

	// Changed again while they are out, they are outside like anybody else.
	rotate()
	if got, _ := join(inside, code); got != http.StatusNotFound {
		t.Errorf("somebody who left two codes ago got %d", got)
	}
}

func TestBeingInsideWhenTheCodeChangedDoesNotOutrankBeingRemoved(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id, host, pest := room["id"].(string), room["hostUser"].(string), uuid.NewString()
	p := dial(t, srv, id, join(pest))
	p.await("snapshot")
	if got := asUser(t, srv, http.MethodPost, "/rooms/"+id+"/invite-code", host); got != http.StatusOK {
		t.Fatalf("rotate: %d", got)
	}
	if got := asUser(t, srv, http.MethodPut, "/rooms/"+id+"/removed/"+pest, host); got != http.StatusNoContent {
		t.Fatalf("remove: %d", got)
	}
	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/rooms/join", strings.NewReader(`{"roomId":"`+id+`"}`))
	req.Header.Set("X-Earshot-User", pest)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("got %d", res.StatusCode)
	}
}

func TestSteeringIsLimitedPerPersonOverTheirTabsAndEveryPod(t *testing.T) {
	servers, apis, _ := replicas(t, 2)
	host, guest := uuid.NewString(), uuid.NewString()
	room := open(t, apis[0], host, "open")
	id := room["id"].(string)
	enter := func(pod int, user string) *client {
		res := do(t, apis[pod], http.MethodPost, "/rooms/join", user, `{"inviteCode":"`+room["inviteCode"].(string)+`"}`)
		c := dial(t, servers[pod], id, jsonField(res.Body.Bytes(), "socketToken"))
		c.await("snapshot")
		return c
	}
	tabs := []*client{enter(0, host), enter(1, host)}
	watcher := enter(1, guest)
	tabs[0].send(map[string]any{"type": "load", "trackId": "t"})
	watcher.await("state")
	for i := range 9 {
		tabs[i%2].send(map[string]any{"type": "seek", "positionMs": 1000 * (i + 1)})
		watcher.await("state")
	}
	tabs[1].send(map[string]any{"type": "seek", "positionMs": 99_000})
	if e := tabs[1].await("error"); e.Code != "commands_too_fast" {
		t.Fatalf("the eleventh got %+v", e)
	}
	// It is their limit, not the room's.
	watcher.send(map[string]any{"type": "seek", "positionMs": 5})
	for {
		if f := watcher.await("state"); f.State.PositionMs == 5 {
			return
		} else if f.State.PositionMs == 99_000 {
			t.Fatal("the refused command was applied")
		}
	}
}
