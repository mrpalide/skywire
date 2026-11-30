// Package commands cmd/apps/skymeet/commands/api.go c4-app-meet
//
// The local API, appendix B of skymeet/skymeet-playbook.md. JSON in and out,
// errors as {"error": "..."}. One meeting at a time per visor.
package commands

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/logging"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/control"
	"github.com/skycoin/skywire/pkg/skymeet/host"
	"github.com/skycoin/skywire/pkg/skymeet/member"
)

// joinTimeout bounds a join: dialing the host and its first answer.
const joinTimeout = 60 * time.Second

// service is the app's state behind the local API.
type service struct {
	ctx   context.Context
	self  cipher.PubKey
	rooms *host.Rooms
	dial  member.Dialer
	log   logging.FieldLogger
	hub   *eventHub

	mu      sync.Mutex
	session *member.Session
	joining bool
	bridge  *mediaBridge
}

func serviceNew(ctx context.Context, self cipher.PubKey, rooms *host.Rooms, dial member.Dialer, log logging.FieldLogger) *service {
	return &service{ctx: ctx, self: self, rooms: rooms, dial: dial, log: log, hub: eventHubNew()}
}

func (s *service) close() {
	s.mu.Lock()
	sess := s.session
	s.mu.Unlock()
	if sess != nil {
		sess.Leave()
	}
	s.hub.close()
}

// stateReply is the app's state as GET /meet/state and the "state" event give it.
type stateReply struct {
	Self cipher.PubKey `json:"self"`
	// Meeting is null before the first meeting. After one ends it stays, with its reason.
	Meeting *member.Snapshot `json:"meeting"`
	// Link is the meeting's link, for any participant to pass on.
	Link string `json:"link,omitempty"`
}

func (s *service) state() stateReply {
	s.mu.Lock()
	sess := s.session
	s.mu.Unlock()
	out := stateReply{Self: s.self}
	if sess != nil {
		snap := sess.Snapshot()
		out.Meeting = &snap
		if snap.State != member.StateEnded {
			out.Link = sess.Invite().Link()
		}
	}
	return out
}

func (s *service) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /meet/state", func(w http.ResponseWriter, _ *http.Request) { reply(w, http.StatusOK, s.state()) })
	mux.HandleFunc("GET /meet/events", s.events)
	mux.HandleFunc("GET /meet/rooms", func(w http.ResponseWriter, _ *http.Request) {
		reply(w, http.StatusOK, map[string]any{"rooms": s.rooms.RoomList()})
	})
	mux.HandleFunc("POST /meet/rooms", s.roomCreate)
	mux.HandleFunc("POST /meet/rooms/{room}/end", s.roomEnd)
	mux.HandleFunc("POST /meet/join", s.join)
	mux.HandleFunc("POST /meet/leave", s.leave)
	mux.HandleFunc("GET /meet/roster", s.roster)
	mux.HandleFunc("POST /meet/participants/{participant}/{action}", s.moderate)
	mux.HandleFunc("POST /meet/self", s.selfSet)
	mux.HandleFunc("GET /meet/media", s.media)
	mux.HandleFunc("GET /meet/stats", s.stats)
	mux.Handle("GET /", staticHandler())
	return jsonPostsOnly(mux)
}

// jsonPostsOnly refuses a POST that is not JSON. Another site can send JSON only
// after a preflight this API never answers, so it cannot drive a meeting.
// localHostsOnly refuses a request named for another host, so a site whose
// name a DNS rebinding points at 127.0.0.1 is not same origin with the page.
func localHostsOnly(next http.Handler, addr string) http.Handler {
	own, _, _ := net.SplitHostPort(addr) //nolint:errcheck // a bad addr fails at Listen
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := r.Host
		if h, _, err := net.SplitHostPort(r.Host); err == nil {
			name = h
		}
		name = strings.ToLower(strings.Trim(name, "[]"))
		ip := net.ParseIP(name)
		port, onVnet := strings.CutSuffix(name, ".vnet") // the desk's <port>.vnet
		_, numErr := strconv.ParseUint(port, 10, 16)
		local := name == "localhost" || name == "vnet" || (onVnet && numErr == nil) ||
			(ip != nil && ip.IsLoopback()) || (own != "" && name == strings.Trim(own, "[]"))
		if !local {
			replyError(w, http.StatusMisdirectedRequest, errors.New("open SkyMeet at 127.0.0.1 or localhost"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func jsonPostsOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json") {
			replyError(w, http.StatusUnsupportedMediaType, errors.New("POST needs Content-Type: application/json"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// statsReply is GET /meet/stats: what this visor's forwarders and session did.
type statsReply struct {
	Hosted  []hostedStats `json:"hosted"`
	Session *sessionStats `json:"session,omitempty"`
}

type hostedStats struct {
	Room        skymeet.RoomID `json:"room"`
	Forwarded   uint64         `json:"forwarded"`
	NotSpeaking uint64         `json:"not_speaking"`
	WrongSender uint64         `json:"wrong_sender"`
}

type sessionStats struct {
	Media         bool   `json:"media"`
	FramesDropped uint64 `json:"frames_dropped"`
	// With ?frames=1, the last microphone frames sent and heard, for delay
	// between two visors whose clocks agree.
	Sent  []member.FrameTime `json:"sent,omitempty"`
	Heard []member.FrameTime `json:"heard,omitempty"`
}

func (s *service) stats(w http.ResponseWriter, r *http.Request) {
	out := statsReply{Hosted: []hostedStats{}}
	for _, r := range s.rooms.RoomList() {
		f, n, ws, ok := s.rooms.ForwardStats(r.Settings.ID)
		if ok {
			out.Hosted = append(out.Hosted, hostedStats{Room: r.Settings.ID, Forwarded: f, NotSpeaking: n, WrongSender: ws})
		}
	}
	if sess, err := s.current(); err == nil {
		out.Session = &sessionStats{Media: sess.Snapshot().Media, FramesDropped: sess.FramesDropped()}
		if r.URL.Query().Get("frames") == "1" {
			out.Session.Sent, out.Session.Heard = sess.FrameTimes()
		}
	}
	reply(w, http.StatusOK, out)
}

// selfRequest is the body of POST /meet/self.
type selfRequest struct {
	Muted *bool `json:"muted"`
}

func (s *service) selfSet(w http.ResponseWriter, r *http.Request) {
	var req selfRequest
	if err := decodeBody(r, &req); err != nil {
		replyError(w, http.StatusBadRequest, err)
		return
	}
	sess, err := s.current()
	if err != nil {
		replyError(w, http.StatusConflict, err)
		return
	}
	if req.Muted != nil {
		if err := sess.SetMuted(*req.Muted); err != nil {
			replyError(w, http.StatusConflict, err)
			return
		}
	}
	reply(w, http.StatusOK, s.state())
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v) //nolint:errcheck
}

func replyError(w http.ResponseWriter, status int, err error) {
	reply(w, status, map[string]string{"error": err.Error()})
}

func decodeBody(r *http.Request, v any) error {
	if r.ContentLength == 0 {
		return nil
	}
	dec := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 64<<10))
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("bad request body: %w", err)
	}
	return nil
}

// roomCreateRequest is the body of POST /meet/rooms.
type roomCreateRequest struct {
	Title   string          `json:"title"`
	Access  string          `json:"access"`
	Invited []cipher.PubKey `json:"invited"`
	// Name is how this visor's person appears in the room.
	Name string `json:"name"`
	// Muted joins with the microphone off.
	Muted bool `json:"muted"`
}

// joinRequest is the body of POST /meet/join.
type joinRequest struct {
	Link      string `json:"link"`
	Name      string `json:"name"`
	Companion bool   `json:"companion"`
	Muted     bool   `json:"muted"`
}

var errInMeeting = errors.New("this visor is already in a meeting. Leave it first")

func (s *service) roomCreate(w http.ResponseWriter, r *http.Request) {
	var req roomCreateRequest
	if err := decodeBody(r, &req); err != nil {
		replyError(w, http.StatusBadRequest, err)
		return
	}
	access, err := skymeet.AccessModeParse(req.Access)
	if err != nil {
		replyError(w, http.StatusBadRequest, err)
		return
	}
	if !s.claim() {
		replyError(w, http.StatusConflict, errInMeeting)
		return
	}
	inv, err := s.rooms.RoomOpen(host.RoomOptions{Title: req.Title, Access: access, Invited: req.Invited})
	if err != nil {
		s.release(nil)
		replyError(w, http.StatusInternalServerError, err)
		return
	}
	s.joinWith(w, inv, req.Name, false, req.Muted)
}

func (s *service) join(w http.ResponseWriter, r *http.Request) {
	var req joinRequest
	if err := decodeBody(r, &req); err != nil {
		replyError(w, http.StatusBadRequest, err)
		return
	}
	inv, err := skymeet.InviteParse(req.Link)
	if err != nil {
		replyError(w, http.StatusBadRequest, err)
		return
	}
	if !s.claim() {
		replyError(w, http.StatusConflict, errInMeeting)
		return
	}
	s.joinWith(w, inv, req.Name, req.Companion, req.Muted)
}

// claim reserves the one meeting slot. A meeting that ended frees it.
func (s *service) claim() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.joining {
		return false
	}
	if s.session != nil && s.session.Snapshot().State != member.StateEnded {
		return false
	}
	s.joining = true
	return true
}

func (s *service) release(sess *member.Session) {
	s.mu.Lock()
	s.joining = false
	if sess != nil {
		s.session = sess
	}
	s.mu.Unlock()
}

func (s *service) joinWith(w http.ResponseWriter, inv skymeet.Invite, name string, companion, muted bool) {
	if name == "" {
		name = "Visor " + s.self.Hex()[:8]
	}
	cfg := member.Config{
		Self:      s.self,
		Name:      name,
		Companion: companion,
		Dial:      s.dial,
		Log:       s.log,
		OnChange:  func(member.Snapshot) { s.hub.publish("state", s.state()) },
		OnKnock:   func(k control.Knock) { s.hub.publish("knock", k) },
		Media:     true,
		Muted:     muted,
		OnFrame:   s.deliverFrame,
	}
	ctx, cancel := context.WithTimeout(s.ctx, joinTimeout)
	defer cancel()
	sess, err := member.SessionJoin(ctx, cfg, inv)
	s.release(sess)
	if err != nil {
		var denied member.DeniedError
		if errors.As(err, &denied) {
			replyError(w, http.StatusForbidden, errors.New(denied.Reason))
			return
		}
		replyError(w, http.StatusBadGateway, err)
		return
	}
	s.hub.publish("state", s.state())
	reply(w, http.StatusOK, s.state())
}

func (s *service) current() (*member.Session, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session == nil || s.session.Snapshot().State == member.StateEnded {
		return nil, member.ErrNotJoined
	}
	return s.session, nil
}

func (s *service) leave(w http.ResponseWriter, _ *http.Request) {
	sess, err := s.current()
	if err != nil {
		replyError(w, http.StatusConflict, err)
		return
	}
	sess.Leave()
	reply(w, http.StatusOK, s.state())
}

func (s *service) roomEnd(w http.ResponseWriter, r *http.Request) {
	id, err := skymeet.RoomIDParse(r.PathValue("room"))
	if err != nil {
		replyError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.rooms.RoomEnd(id); err != nil {
		replyError(w, http.StatusNotFound, err)
		return
	}
	reply(w, http.StatusOK, map[string]string{"ended": id.String()})
}

func (s *service) roster(w http.ResponseWriter, _ *http.Request) {
	sess, err := s.current()
	if err != nil {
		replyError(w, http.StatusConflict, err)
		return
	}
	snap := sess.Snapshot()
	reply(w, http.StatusOK, map[string]any{"roster": snap.Roster, "lobby": snap.Lobby})
}

// removeRequest is the body of POST /meet/participants/{participant}/remove.
type removeRequest struct {
	Ban bool `json:"ban"`
}

func (s *service) moderate(w http.ResponseWriter, r *http.Request) {
	n, err := strconv.ParseUint(r.PathValue("participant"), 10, 16)
	if err != nil {
		replyError(w, http.StatusBadRequest, fmt.Errorf("bad participant %q", r.PathValue("participant")))
		return
	}
	id := skymeet.ParticipantID(n)
	sess, err := s.current()
	if err != nil {
		replyError(w, http.StatusConflict, err)
		return
	}
	switch r.PathValue("action") {
	case "admit":
		err = sess.Admit(id)
	case "deny":
		err = sess.Deny(id)
	case "remove":
		var req removeRequest
		if err = decodeBody(r, &req); err == nil {
			err = sess.Remove(id, req.Ban)
		}
	default:
		replyError(w, http.StatusNotFound, fmt.Errorf("no action %q", r.PathValue("action")))
		return
	}
	if err != nil {
		status := http.StatusConflict
		if errors.Is(err, member.ErrNotModerator) {
			status = http.StatusForbidden
		}
		replyError(w, status, err)
		return
	}
	reply(w, http.StatusOK, map[string]any{"participant": id, "action": r.PathValue("action")})
}

// events streams "state" after any change and "knock" when someone asks to
// join. A new client gets the latest state at once, so it needs no replay.
func (s *service) events(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		replyError(w, http.StatusInternalServerError, errors.New("streaming unsupported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	ch, cancel := s.hub.subscribe()
	defer cancel()
	write := func(ev event) bool {
		b, err := json.Marshal(ev.body)
		if err != nil {
			return true
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, b); err != nil {
			return false
		}
		fl.Flush()
		return true
	}
	if !write(event{name: "state", body: s.state()}) {
		return
	}
	keep := time.NewTicker(15 * time.Second)
	defer keep.Stop()
	for {
		select {
		case ev, open := <-ch:
			if !open || !write(ev) {
				return
			}
		case <-keep.C:
			if _, err := fmt.Fprint(w, ": keep\n\n"); err != nil {
				return
			}
			fl.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

type event struct {
	name string
	body any
}

// eventHub fans events out to the stream clients. A client too slow to keep
// up loses events, never blocks the app; the next "state" catches it up.
type eventHub struct {
	mu     sync.Mutex
	subs   map[chan event]struct{}
	closed bool
}

func eventHubNew() *eventHub { return &eventHub{subs: map[chan event]struct{}{}} }

func (h *eventHub) subscribe() (chan event, func()) {
	ch := make(chan event, 32)
	h.mu.Lock()
	if h.closed {
		close(ch)
	} else {
		h.subs[ch] = struct{}{}
	}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
		h.mu.Unlock()
	}
}

func (h *eventHub) publish(name string, body any) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- event{name: name, body: body}:
		default:
		}
	}
}

func (h *eventHub) close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for ch := range h.subs {
		delete(h.subs, ch)
		close(ch)
	}
}
