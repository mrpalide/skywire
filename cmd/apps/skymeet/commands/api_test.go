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

	"github.com/skycoin/skywire/pkg/app/launcher"
	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/logging"
	"github.com/skycoin/skywire/pkg/skyenv"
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
		dial := func(_ context.Context, h cipher.PubKey, port uint16) (net.Conn, error) {
			target := byPK[h]
			if target == nil {
				return nil, errors.New("unreachable")
			}
			a, b := net.Pipe()
			if port == skyenv.SkymeetMediaPort {
				go target.rooms.MediaServe(ctx, b, v.pk)
			} else {
				go target.rooms.Serve(ctx, b, v.pk)
			}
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
	if method == http.MethodPost {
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

// A page on another site can send a form or plain text POST without asking
// first. The API must refuse it.
func TestAPIRefusesPostsThatAreNotJSON(t *testing.T) {
	v := visors(t, 1)[0]
	for _, ct := range []string{"", "text/plain", "application/x-www-form-urlencoded", "multipart/form-data; boundary=x"} {
		req, err := http.NewRequest(http.MethodPost, v.srv.URL+"/meet/rooms", strings.NewReader(`{"access":"open"}`))
		if err != nil {
			t.Fatal(err)
		}
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close() //nolint:errcheck,gosec
		if res.StatusCode != http.StatusUnsupportedMediaType {
			t.Fatalf("a POST with content type %q got %d", ct, res.StatusCode)
		}
	}
	var st stateReply
	call(t, v, "GET", "/meet/state", "", &st)
	if st.Meeting != nil {
		t.Fatal("a refused POST started a meeting")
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

func TestUIIsServed(t *testing.T) {
	v := visors(t, 1)[0]
	for path, want := range map[string]string{"/": "text/html", "/js/app.js": "javascript", "/js/media/worklets.js": "javascript", "/style.css": "text/css"} {
		res, err := http.Get(v.srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close() //nolint:errcheck,gosec
		if res.StatusCode != 200 || !strings.Contains(res.Header.Get("Content-Type"), want) {
			t.Fatalf("%s: %d %s", path, res.StatusCode, res.Header.Get("Content-Type"))
		}
	}
	if res, err := http.Get(v.srv.URL + "/meet/state"); err != nil || res.StatusCode != 200 {
		t.Fatalf("the API is shadowed by the UI: %v", err)
	}
}

func TestLocalAddressRefusesOtherHostNames(t *testing.T) {
	h := localHostsOnly(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }), "127.0.0.1:8020")
	for host, want := range map[string]int{
		"127.0.0.1:8020":         http.StatusNoContent,
		"localhost:8020":         http.StatusNoContent,
		"[::1]:8020":             http.StatusNoContent,
		"vnet:8020":              http.StatusNoContent,
		"8020.vnet":              http.StatusNoContent,
		"evil.vnet:8020":         http.StatusMisdirectedRequest,
		"evil.example:8020":      http.StatusMisdirectedRequest,
		"127.0.0.1.evil.example": http.StatusMisdirectedRequest,
		"192.168.1.5:8020":       http.StatusMisdirectedRequest,
	} {
		r := httptest.NewRequest(http.MethodGet, "/meet/state", nil)
		r.Host = host
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != want {
			t.Errorf("Host %s: %d, want %d", host, w.Code, want)
		}
	}
}

// Stopping the app takes its handler out of the launcher registry. That
// comparison panicked on the bare func svc.handler returns.
func TestHandlerLeavesTheLauncherRegistry(t *testing.T) {
	v := visors(t, 1)[0]
	withdraw := handlerPublish(v.svc.handler())
	if launcher.GetHTTPHandler(Name) == nil {
		t.Fatal("the handler was not published")
	}
	withdraw()
	if launcher.GetHTTPHandler(Name) != nil {
		t.Fatal("the handler is still published after the app stopped")
	}
}
