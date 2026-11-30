package commands

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/logging"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/host"
	"github.com/skycoin/skywire/pkg/skymeet/member"
)

// visor is one app instance with its own rooms, reachable by key.
type visor struct {
	pk    cipher.PubKey
	rooms *host.Rooms
	svc   *service
	srv   *httptest.Server
}

func visors(t *testing.T, n int) []*visor {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	log := logging.MustGetLogger("skymeet_test")
	all := make([]*visor, n)
	byPK := map[cipher.PubKey]*visor{}
	for i := range all {
		pk, _ := cipher.GenerateKeyPair()
		v := &visor{pk: pk, rooms: host.RoomsNew(host.Config{Self: pk, Log: log})}
		all[i], byPK[pk] = v, v
	}
	for _, v := range all {
		v := v
		dial := func(_ context.Context, h cipher.PubKey) (net.Conn, error) {
			target := byPK[h]
			if target == nil {
				return nil, errors.New("unreachable")
			}
			a, b := net.Pipe()
			go target.rooms.Serve(ctx, b, v.pk)
			return a, nil
		}
		v.svc = serviceNew(ctx, v.pk, v.rooms, dial, log)
		v.srv = httptest.NewServer(v.svc.handler())
		t.Cleanup(func() { v.srv.Close(); v.svc.close(); v.rooms.Close() })
	}
	return all
}

func call(t *testing.T, v *visor, method, path, body string, out any) int {
	t.Helper()
	req, err := http.NewRequest(method, v.srv.URL+path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close() //nolint:errcheck
	if out != nil {
		if err := json.NewDecoder(res.Body).Decode(out); err != nil {
			t.Fatalf("%s %s: decoding the answer: %v", method, path, err)
		}
	}
	return res.StatusCode
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestAPIHostAndJoin(t *testing.T) {
	vs := visors(t, 2)
	a, b := vs[0], vs[1]

	var created stateReply
	if code := call(t, a, "POST", "/meet/rooms", `{"title":"Weekly","access":"trusted","name":"Alice"}`, &created); code != 200 {
		t.Fatalf("create: %d", code)
	}
	if created.Meeting == nil || created.Meeting.Role != skymeet.RoleHost || created.Link == "" {
		t.Fatalf("create reply %+v", created)
	}
	if code := call(t, a, "POST", "/meet/rooms", `{}`, nil); code != http.StatusConflict {
		t.Fatalf("a second meeting on one visor: %d", code)
	}

	var joined stateReply
	if code := call(t, b, "POST", "/meet/join", `{"link":"`+created.Link+`","name":"Bob"}`, &joined); code != 200 {
		t.Fatalf("join: %d", code)
	}
	if joined.Meeting.State != member.StateWaiting {
		t.Fatalf("Bob in a trusted room should wait, got %s", joined.Meeting.State)
	}

	var roster struct {
		Roster []skymeet.Member `json:"roster"`
		Lobby  []skymeet.Member `json:"lobby"`
	}
	waitFor(t, "Bob in Alice's lobby", func() bool {
		call(t, a, "GET", "/meet/roster", "", &roster)
		return len(roster.Lobby) == 1 && roster.Lobby[0].Name == "Bob"
	})
	id := roster.Lobby[0].Participant
	if code := call(t, b, "POST", "/meet/participants/1/admit", "", nil); code != http.StatusConflict {
		t.Fatalf("a waiting person admitting: %d", code)
	}
	if code := call(t, a, "POST", "/meet/participants/"+itoa(id)+"/admit", "", nil); code != 200 {
		t.Fatalf("admit: %d", code)
	}
	var st stateReply
	waitFor(t, "Bob in", func() bool {
		call(t, b, "GET", "/meet/state", "", &st)
		return st.Meeting.State == member.StateJoined && len(st.Meeting.Roster) == 2
	})

	var rooms struct {
		Rooms []host.RoomSummary `json:"rooms"`
	}
	call(t, a, "GET", "/meet/rooms", "", &rooms)
	if len(rooms.Rooms) != 1 || rooms.Rooms[0].Present != 2 || rooms.Rooms[0].Link != created.Link {
		t.Fatalf("rooms %+v", rooms.Rooms)
	}

	if code := call(t, a, "POST", "/meet/participants/"+itoa(id)+"/remove", `{"ban":true}`, nil); code != 200 {
		t.Fatalf("remove: %d", code)
	}
	waitFor(t, "Bob removed", func() bool {
		call(t, b, "GET", "/meet/state", "", &st)
		return st.Meeting.State == member.StateEnded
	})
	var refused map[string]string
	if code := call(t, b, "POST", "/meet/join", `{"link":"`+created.Link+`"}`, &refused); code != http.StatusForbidden || refused["error"] == "" {
		t.Fatalf("a banned rejoin: %d %v", code, refused)
	}

	id0 := created.Meeting.Room.ID.String()
	if code := call(t, a, "POST", "/meet/rooms/"+id0+"/end", "", nil); code != 200 {
		t.Fatalf("end: %d", code)
	}
	waitFor(t, "Alice's meeting to end", func() bool {
		var fresh stateReply
		call(t, a, "GET", "/meet/state", "", &fresh)
		return fresh.Meeting.State == member.StateEnded && fresh.Link == ""
	})
}

func TestAPIBadInput(t *testing.T) {
	v := visors(t, 1)[0]
	cases := []struct{ method, path, body string }{
		{"POST", "/meet/join", `{"link":"sm1nonsense"}`},
		{"POST", "/meet/rooms", `{"access":"everyone"}`},
		{"POST", "/meet/rooms", `{`},
		{"POST", "/meet/rooms/xyz/end", ""},
		{"POST", "/meet/participants/abc/admit", ""},
	}
	for _, c := range cases {
		if code := call(t, v, c.method, c.path, c.body, nil); code < 400 {
			t.Fatalf("%s %s %s: %d", c.method, c.path, c.body, code)
		}
	}
	if code := call(t, v, "POST", "/meet/leave", "", nil); code != http.StatusConflict {
		t.Fatalf("leave with no meeting: %d", code)
	}
}

func TestAPIEventsStream(t *testing.T) {
	v := visors(t, 1)[0]
	res, err := http.Get(v.srv.URL + "/meet/events")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close() //nolint:errcheck
	if ct := res.Header.Get("Content-Type"); ct != "text/event-stream" {
		t.Fatalf("content type %q", ct)
	}
	lines := bufio.NewScanner(res.Body)
	next := func() (string, stateReply) {
		var name string
		for lines.Scan() {
			l := lines.Text()
			switch {
			case strings.HasPrefix(l, "event: "):
				name = strings.TrimPrefix(l, "event: ")
			case strings.HasPrefix(l, "data: "):
				var st stateReply
				if err := json.Unmarshal([]byte(strings.TrimPrefix(l, "data: ")), &st); err != nil {
					t.Fatalf("event data: %v", err)
				}
				return name, st
			}
		}
		t.Fatal("stream ended")
		return "", stateReply{}
	}
	if name, st := next(); name != "state" || st.Meeting != nil {
		t.Fatalf("first event %s %+v", name, st)
	}
	go func() {
		res, err := http.Post(v.srv.URL+"/meet/rooms", "application/json", strings.NewReader(`{"access":"open"}`))
		if err == nil {
			res.Body.Close() //nolint:errcheck,gosec
		}
	}()
	for {
		name, st := next()
		if name == "state" && st.Meeting != nil && st.Meeting.State == member.StateJoined {
			return
		}
	}
}

func itoa(id skymeet.ParticipantID) string { return strconv.FormatUint(uint64(id), 10) }
