package api_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
)

func (c *client) say(id, body string) {
	c.t.Helper()
	c.send(map[string]any{"type": "chat", "id": id, "body": body})
}

func bodies(f frame) (out []string) {
	for _, m := range f.Messages {
		out = append(out, m.Body)
	}
	return out
}

func TestAMessageIsHeardByTheRoomAndByWhoeverArrivesLater(t *testing.T) {
	srv, room, join := socketRoom(t, "host_only")
	id := room["id"].(string)
	host, guest := room["hostUser"].(string), uuid.NewString()
	a := dial(t, srv, id, join(host))
	a.await("snapshot")
	b := dial(t, srv, id, join(guest))
	b.await("snapshot")

	// The guest, in a room whose playback they may not touch: chat is not
	// playback.
	first := uuid.NewString()
	b.say(first, "  what is <b>this</b>?\n")
	for who, c := range map[string]*client{"the host": a, "the sender": b} {
		f := c.await("chat")
		if len(f.Messages) != 1 || f.Messages[0].ID != first || f.Messages[0].Author != guest ||
			f.Messages[0].Body != "what is <b>this</b>?" {
			t.Fatalf("%s was told %+v", who, f.Messages)
		}
		if ago := f.ServerNowMs - f.Messages[0].AtMs; ago < -1000 || ago > 5000 {
			t.Errorf("said %d ms ago by the server's clock", ago)
		}
	}
	a.say(uuid.NewString(), "wait for the second verse")
	b.await("chat")

	late := dial(t, srv, id, join(uuid.NewString()))
	if got := bodies(late.await("chat")); len(got) != 2 || got[0] != "what is <b>this</b>?" || got[1] != "wait for the second verse" {
		t.Fatalf("somebody arriving later was shown %q, want both, oldest first", got)
	}
}

// A connection that died with a message in it leaves the client not knowing.
// It sends again, and that has to be safe however the first attempt ended.
func TestSendingTheSameMessageAgainDoesNotSayItTwice(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id := room["id"].(string)
	host, guest := room["hostUser"].(string), uuid.NewString()
	a := dial(t, srv, id, join(host))
	a.await("snapshot")
	b := dial(t, srv, id, join(guest))
	b.await("snapshot")

	msg := uuid.NewString()
	b.say(msg, "once")
	a.await("chat")
	b.await("chat")
	b.say(msg, "once")
	if f := b.await("chat"); len(f.Messages) != 1 || f.Messages[0].ID != msg {
		t.Fatalf("the sender was not told it had arrived: %+v", f.Messages)
	}
	b.say(uuid.NewString(), "next")
	if got := bodies(a.await("chat")); len(got) != 1 || got[0] != "next" {
		t.Fatalf("after a resend the host heard %q, want only what is new", got)
	}

	// An id is the author's, not a handle on anybody's message.
	a.say(msg, "forged")
	if e := a.await("error"); e.Code != "bad_command" || e.Ref != msg {
		t.Fatalf("reusing somebody else's id got %+v", e)
	}
}

func TestWhatIsNotAMessageIsRefusedByName(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	c := dial(t, srv, room["id"].(string), join(room["hostUser"].(string)))
	c.await("snapshot")
	for name, body := range map[string]string{
		"blank": " \n\t ", "a NUL": "a\x00b", "too long": strings.Repeat("ж", 2001),
	} {
		id := uuid.NewString()
		c.say(id, body)
		if e := c.await("error"); e.Code != "chat_invalid" || e.Ref != id {
			t.Errorf("%s: %+v", name, e)
		}
	}
	c.say("not-a-uuid", "hello")
	if e := c.await("error"); e.Code != "bad_command" {
		t.Errorf("a bad id: %+v", e)
	}
	// Characters, not bytes: two thousand Cyrillic letters are four thousand.
	c.say(uuid.NewString(), strings.Repeat("ж", 2000))
	if f := c.await("chat"); len(f.Messages) != 1 {
		t.Fatalf("the longest allowed message: %+v", f)
	}
}

func TestChatIsLimitedPerPersonNotPerRoomOrPerTab(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id := room["id"].(string)
	noisy, other := room["hostUser"].(string), uuid.NewString()
	phone := dial(t, srv, id, join(noisy))
	phone.await("snapshot")
	first := uuid.NewString()
	for i := range 20 {
		msg := uuid.NewString()
		if i == 0 {
			msg = first
		}
		phone.say(msg, fmt.Sprint(i))
		phone.await("chat")
	}

	laptop := dial(t, srv, id, join(noisy))
	laptop.await("chat")
	over := uuid.NewString()
	laptop.say(over, "21")
	if e := laptop.await("error"); e.Code != "chat_too_fast" || e.Ref != over {
		t.Fatalf("the twenty-first message from a second tab got %+v", e)
	}
	// Finding out whether an old one arrived is not saying anything new.
	laptop.say(first, "0")
	if f := laptop.await("chat"); f.Messages[0].ID != first {
		t.Fatalf("a resend over the limit got %+v", f)
	}
	b := dial(t, srv, id, join(other))
	b.await("chat")
	b.say(uuid.NewString(), "my first")
	if got := bodies(b.await("chat")); len(got) != 1 || got[0] != "my first" {
		t.Fatalf("one person's noise silenced another: %q", got)
	}

	// The window slides: a minute later they may speak again.
	if _, err := pool.Exec(context.Background(),
		`update social.chat_messages set created_at = created_at - interval '61 seconds' where author_user_id = $1`, noisy); err != nil {
		t.Fatal(err)
	}
	phone.say(uuid.NewString(), "a minute later")
	for {
		if got := bodies(phone.await("chat")); got[len(got)-1] == "a minute later" {
			break
		}
	}
}

func TestGoodbyeIsHeardEvenIfTheTabClosesOnIt(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id := room["id"].(string)
	a := dial(t, srv, id, join(room["hostUser"].(string)))
	a.await("snapshot")
	b := dial(t, srv, id, join(uuid.NewString()))
	b.await("snapshot")
	b.say(uuid.NewString(), "gotta go")
	_ = b.ws.Close(websocket.StatusNormalClosure, "")
	if got := bodies(a.await("chat")); len(got) != 1 || got[0] != "gotta go" {
		t.Fatalf("heard %q", got)
	}
}

func TestAClosedRoomTakesNoMoreMessages(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	id, host := room["id"].(string), room["hostUser"].(string)
	c := dial(t, srv, id, join(host))
	c.await("snapshot")
	req, _ := http.NewRequest(http.MethodDelete, srv.URL+"/rooms/"+id, nil)
	req.Header.Set("X-Earshot-User", host)
	res, err := http.DefaultClient.Do(req)
	if err != nil || res.StatusCode >= 300 {
		t.Fatalf("closing: %v %v", res, err)
	}
	_ = res.Body.Close()
	c.say(uuid.NewString(), "anyone?")
	if e := c.await("error"); e.Code != "room_closed" {
		t.Fatalf("chat in a closed room got %+v", e)
	}
}

// The reason chat has a goroutine of its own. The table is locked, so nothing
// can be stored; the clock handshake has to come back as if nothing happened.
func TestASlowChatDoesNotDelayTheClock(t *testing.T) {
	srv, room, join := socketRoom(t, "open")
	c := dial(t, srv, room["id"].(string), join(room["hostUser"].(string)))
	c.await("snapshot")
	c.say(uuid.NewString(), "warm")
	c.await("chat")

	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	if _, err := tx.Exec(ctx, `lock table social.chat_messages in exclusive mode`); err != nil {
		t.Fatal(err)
	}
	c.say(uuid.NewString(), "stuck")
	asked := time.Now()
	c.send(map[string]any{"type": "ping", "t0": 1})
	c.await("pong")
	if took := time.Since(asked); took > 200*time.Millisecond {
		t.Fatalf("a ping behind a slow chat message took %v", took)
	}
	_ = tx.Rollback(ctx)
	if got := bodies(c.await("chat")); len(got) != 1 || got[0] != "stuck" {
		t.Fatalf("then %q", got)
	}
}
