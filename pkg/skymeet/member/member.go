// Package member pkg/skymeet/member/member.go c3-app-meet
//
// A participant's side of a meeting: dial the host, prove the link, wait in
// the lobby or enter, follow the roster, and come back with the resume token
// when the conn breaks. Only the participant re-dials, as in call/resume.go.
package member

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/logging"
	"github.com/skycoin/skywire/pkg/skyenv"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/control"
	"github.com/skycoin/skywire/pkg/skymeet/frame"
	"github.com/skycoin/skywire/pkg/skymeet/seal"
	"github.com/skycoin/skywire/pkg/skymeet/sfu"
)

// Reasons a session ends that the participant reads.
const (
	ReasonLeft = "You left the meeting."
	ReasonLost = "Lost the connection to the host."
)

// State is where a session stands.
type State string

// States.
const (
	StateWaiting      State = "waiting"
	StateJoined       State = "joined"
	StateReconnecting State = "reconnecting"
	StateEnded        State = "ended"
)

// Dialer opens a conn to a host's port: the control port or the media port.
type Dialer func(ctx context.Context, host cipher.PubKey, port uint16) (net.Conn, error)

// Config sets up a session.
type Config struct {
	Self      cipher.PubKey
	Name      string
	Companion bool
	Dial      Dialer
	Log       logging.FieldLogger
	// ResumeWindow defaults to skymeet.ResumeWindow.
	ResumeWindow time.Duration
	// PingEvery defaults to 15 s. The host drops a conn quiet for 45 s.
	PingEvery time.Duration
	// OnChange is called after every change, outside the session's lock.
	OnChange func(Snapshot)
	// OnKnock is called when someone asks to join and this participant may answer.
	OnKnock func(control.Knock)
	// Media opens a media conn once in the room. OnFrame then gets every frame
	// that opens, from its own goroutine: it must not block.
	Media   bool
	OnFrame func(h frame.Header, payload []byte)
	// Muted starts with the microphone off.
	Muted bool
}

// Snapshot is the session as the local API shows it.
type Snapshot struct {
	State    State                 `json:"state"`
	Reason   string                `json:"reason,omitempty"`
	Room     skymeet.RoomSettings  `json:"room"`
	Me       skymeet.ParticipantID `json:"me,omitempty"`
	Role     skymeet.Role          `json:"role,omitempty"`
	Position int                   `json:"position,omitempty"`
	Roster   []skymeet.Member      `json:"roster"`
	Lobby    []skymeet.Member      `json:"lobby,omitempty"`
	Muted    bool                  `json:"muted,omitempty"`
	// Media says whether this participant's media conn is up.
	Media bool `json:"media"`
}

// DeniedError is returned when the host refuses to let the participant in.
type DeniedError struct{ Reason string }

func (e DeniedError) Error() string { return "the host refused: " + e.Reason }

// ErrNotModerator is returned for moderation by someone who may not.
var ErrNotModerator = errors.New("only the host and co-hosts can do that")

// ErrNotJoined is returned for actions that need to be in the room.
var ErrNotJoined = errors.New("not in the meeting")

// Session is one participant's place in one meeting.
type Session struct {
	cfg Config
	inv skymeet.Invite

	mu       sync.Mutex
	state    State
	reason   string
	room     skymeet.RoomSettings
	me       skymeet.ParticipantID
	role     skymeet.Role
	position int
	roster   map[skymeet.ParticipantID]skymeet.Member
	lobby    []skymeet.Member
	resume   string
	conn     net.Conn
	leaving  bool
	muted    bool

	// Media state, under mu as well.
	epoch    uint8
	keys     map[uint8]seal.EpochKey
	boxes    map[boxID]*seal.Box
	counters map[counterID]uint32
	media    net.Conn
	sendQ    *sfu.SendQueue
	dropped  uint64
	wake     chan struct{}

	sentTimes, heardTimes frameTimes

	wmu    sync.Mutex
	ctx    context.Context
	cancel context.CancelFunc
	done   chan struct{}
}

// SessionJoin dials the host and returns once the participant is in the room
// or in its lobby. A refusal is a DeniedError.
func SessionJoin(ctx context.Context, cfg Config, inv skymeet.Invite) (*Session, error) {
	if cfg.ResumeWindow == 0 {
		cfg.ResumeWindow = skymeet.ResumeWindow
	}
	if cfg.PingEvery == 0 {
		cfg.PingEvery = 15 * time.Second
	}
	if cfg.Log == nil {
		cfg.Log = logging.MustGetLogger("skymeet_member")
	}
	sctx, cancel := context.WithCancel(context.Background())
	s := &Session{cfg: cfg, inv: inv, roster: map[skymeet.ParticipantID]skymeet.Member{}, ctx: sctx, cancel: cancel, done: make(chan struct{}),
		keys: map[uint8]seal.EpochKey{}, boxes: map[boxID]*seal.Box{}, counters: map[counterID]uint32{}, wake: make(chan struct{}, 1), muted: cfg.Muted}
	// The host tells the rest of the room's settings on welcome. Until then,
	// the invite already says which room and whose.
	s.room = skymeet.RoomSettings{ID: inv.Room, Host: inv.Host}
	conn, first, err := s.handshake(ctx, "")
	if err != nil {
		cancel()
		return nil, err
	}
	s.mu.Lock()
	s.conn = conn
	s.apply(first)
	s.mu.Unlock()
	go s.run()
	go s.pingLoop()
	if cfg.Media {
		go s.mediaLoop()
	}
	s.changed()
	return s, nil
}

// handshake dials, answers the challenge and returns the host's reply.
func (s *Session) handshake(ctx context.Context, resume string) (net.Conn, control.Received, error) {
	conn, err := s.cfg.Dial(ctx, s.inv.Host, skyenv.SkymeetControlPort)
	if err != nil {
		return nil, control.Received{}, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() }) //nolint:errcheck
	defer stop()
	_ = conn.SetDeadline(time.Now().Add(30 * time.Second)) //nolint:errcheck
	fail := func(err error) (net.Conn, control.Received, error) {
		_ = conn.Close() //nolint:errcheck
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return nil, control.Received{}, err
	}
	r, err := control.MessageRead(conn)
	if err != nil {
		return fail(fmt.Errorf("reading the host's challenge: %w", err))
	}
	if r.Kind == control.KindDenied {
		var d control.Denied
		_ = r.Decode(&d) //nolint:errcheck
		return fail(DeniedError{Reason: d.Reason})
	}
	var ch control.Challenge
	if r.Kind != control.KindChallenge || r.Decode(&ch) != nil {
		return fail(fmt.Errorf("the host sent %s, not a challenge", r.Kind))
	}
	hello := control.Hello{
		Version:   control.Version,
		Room:      s.inv.Room,
		Name:      skymeet.NameClean(s.cfg.Name),
		Proof:     skymeet.JoinProof(s.inv.Secret, ch.Nonce, s.inv.Room, s.cfg.Self),
		Resume:    resume,
		Companion: s.cfg.Companion,
	}
	if err := control.MessageWrite(conn, hello); err != nil {
		return fail(err)
	}
	r, err = control.MessageRead(conn)
	if err != nil {
		return fail(fmt.Errorf("reading the host's answer: %w", err))
	}
	switch r.Kind {
	case control.KindWelcome, control.KindWaiting:
	case control.KindDenied:
		var d control.Denied
		_ = r.Decode(&d) //nolint:errcheck
		return fail(DeniedError{Reason: d.Reason})
	default:
		return fail(fmt.Errorf("the host answered with %s", r.Kind))
	}
	_ = conn.SetDeadline(time.Time{}) //nolint:errcheck
	return conn, r, nil
}

// apply updates the session from one host message. The lock is held.
func (s *Session) apply(r control.Received) {
	switch r.Kind {
	case control.KindWelcome:
		var w control.Welcome
		if r.Decode(&w) != nil {
			return
		}
		s.state, s.me, s.role, s.room, s.resume, s.position = StateJoined, w.Participant, w.Role, w.Room, w.Resume, 0
		s.roster = map[skymeet.ParticipantID]skymeet.Member{}
		for _, m := range w.Roster {
			s.roster[m.Participant] = m
		}
		s.lobby = w.Lobby
		s.keyAddLocked(w.Epoch, w.Key)
		s.wakeMedia()
		if s.muted {
			muted := true
			go s.send(control.StateSet{Muted: &muted}) //nolint:errcheck // each welcome tells the room again
		}
	case control.KindKey:
		var k control.Key
		if r.Decode(&k) == nil {
			s.keyAddLocked(k.Epoch, k.Key)
		}
	case control.KindWaiting:
		var w control.Waiting
		if r.Decode(&w) == nil {
			s.state, s.position = StateWaiting, w.Position
		}
	case control.KindRoster:
		var m control.Roster
		if r.Decode(&m) != nil {
			return
		}
		for _, j := range m.Joined {
			s.roster[j.Participant] = j
		}
		for _, c := range m.Changed {
			s.roster[c.Participant] = c
		}
		for _, id := range m.Left {
			delete(s.roster, id)
		}
	case control.KindLobby:
		var m control.Lobby
		if r.Decode(&m) == nil {
			s.lobby = m.Waiting
		}
	case control.KindDenied:
		var m control.Denied
		_ = r.Decode(&m) //nolint:errcheck
		s.endLocked(m.Reason)
	case control.KindRemoved:
		var m control.Removed
		_ = r.Decode(&m) //nolint:errcheck
		s.endLocked(m.Reason)
	case control.KindEnded:
		var m control.Ended
		_ = r.Decode(&m) //nolint:errcheck
		s.endLocked(m.Reason)
	}
}

func (s *Session) endLocked(reason string) {
	if s.state == StateEnded {
		return
	}
	s.state, s.reason = StateEnded, reason
	s.cancel()
}

func (s *Session) run() {
	defer close(s.done)
	for {
		s.mu.Lock()
		conn := s.conn
		s.mu.Unlock()
		err := s.readConn(conn)
		_ = conn.Close() //nolint:errcheck
		s.mu.Lock()
		state, leaving := s.state, s.leaving
		if state == StateEnded {
			s.mu.Unlock()
			s.changed()
			return
		}
		if leaving || state != StateJoined {
			reason := ReasonLost
			if leaving {
				reason = ReasonLeft
			}
			s.endLocked(reason)
			s.mu.Unlock()
			s.changed()
			return
		}
		s.state = StateReconnecting
		s.mu.Unlock()
		s.cfg.Log.WithError(err).Info("SkyMeet: lost the host, resuming")
		s.changed()
		if !s.reconnect() {
			s.changed()
			return
		}
		s.changed()
	}
}

// readConn applies host messages until the conn fails.
func (s *Session) readConn(conn net.Conn) error {
	for {
		_ = conn.SetReadDeadline(time.Now().Add(3 * s.cfg.PingEvery)) //nolint:errcheck
		r, err := control.MessageRead(conn)
		if err != nil {
			return err
		}
		if r.Kind == control.KindKnock {
			var k control.Knock
			if r.Decode(&k) == nil && s.cfg.OnKnock != nil {
				s.cfg.OnKnock(k)
			}
			continue
		}
		if r.Kind == control.KindPong {
			continue
		}
		s.mu.Lock()
		s.apply(r)
		ended := s.state == StateEnded
		s.mu.Unlock()
		s.changed()
		if ended {
			return nil
		}
	}
}

// reconnect re-dials with the resume token until it works or the window ends.
func (s *Session) reconnect() bool {
	deadline := time.Now().Add(s.cfg.ResumeWindow)
	backoff := time.Second
	for {
		s.mu.Lock()
		tok, leaving := s.resume, s.leaving
		s.mu.Unlock()
		if leaving {
			s.mu.Lock()
			s.endLocked(ReasonLeft)
			s.mu.Unlock()
			return false
		}
		left := time.Until(deadline)
		if left <= 0 {
			break
		}
		ctx, cancel := context.WithTimeout(s.ctx, min(left, 15*time.Second))
		conn, first, err := s.handshake(ctx, tok)
		cancel()
		if err == nil {
			s.mu.Lock()
			s.conn = conn
			s.apply(first)
			s.mu.Unlock()
			s.cfg.Log.Info("SkyMeet: resumed")
			return true
		}
		var denied DeniedError
		if errors.As(err, &denied) {
			s.mu.Lock()
			s.endLocked(denied.Reason)
			s.mu.Unlock()
			return false
		}
		select {
		case <-time.After(min(backoff, time.Until(deadline))):
		case <-s.ctx.Done():
			s.endGiveUp()
			return false
		}
		backoff = min(backoff*2, 5*time.Second)
	}
	s.endGiveUp()
	return false
}

// endGiveUp ends a session that stopped trying to come back.
func (s *Session) endGiveUp() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.leaving {
		s.endLocked(ReasonLeft)
	} else {
		s.endLocked(ReasonLost)
	}
}

func (s *Session) pingLoop() {
	t := time.NewTicker(s.cfg.PingEvery)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			_ = s.send(control.Ping{Clock: time.Now().UnixMilli()}) //nolint:errcheck
		case <-s.ctx.Done():
			return
		}
	}
}

func (s *Session) send(m control.Message) error {
	s.mu.Lock()
	conn, state := s.conn, s.state
	s.mu.Unlock()
	if state == StateEnded || state == StateReconnecting || conn == nil {
		return ErrNotJoined
	}
	s.wmu.Lock()
	defer s.wmu.Unlock()
	_ = conn.SetWriteDeadline(time.Now().Add(10 * time.Second)) //nolint:errcheck
	return control.MessageWrite(conn, m)
}

func (s *Session) changed() {
	if s.cfg.OnChange != nil {
		s.cfg.OnChange(s.Snapshot())
	}
}

// Snapshot returns the session as it stands.
func (s *Session) Snapshot() Snapshot {
	s.mu.Lock()
	defer s.mu.Unlock()
	snap := Snapshot{State: s.state, Reason: s.reason, Room: s.room, Me: s.me, Role: s.role, Position: s.position, Muted: s.muted, Media: s.media != nil}
	snap.Roster = make([]skymeet.Member, 0, len(s.roster))
	for _, m := range s.roster {
		snap.Roster = append(snap.Roster, m)
	}
	sort.Slice(snap.Roster, func(i, j int) bool { return snap.Roster[i].Participant < snap.Roster[j].Participant })
	if s.role.Moderator() {
		snap.Lobby = append([]skymeet.Member(nil), s.lobby...)
	}
	return snap
}

// Invite is the link this session joined with.
func (s *Session) Invite() skymeet.Invite { return s.inv }

// Done is closed when the session has ended.
func (s *Session) Done() <-chan struct{} { return s.done }

// Leave tells the host and ends the session. It waits a moment for the host
// to close, so the leave is not overtaken by the close.
func (s *Session) Leave() {
	s.mu.Lock()
	if s.state == StateEnded {
		s.mu.Unlock()
		return
	}
	s.leaving = true
	conn := s.conn
	if s.state == StateReconnecting {
		s.cancel()
	}
	s.mu.Unlock()
	if err := s.send(control.Leave{}); err != nil && conn != nil {
		_ = conn.Close() //nolint:errcheck
	}
	select {
	case <-s.done:
	case <-time.After(3 * time.Second):
		s.mu.Lock()
		if s.conn != nil {
			_ = s.conn.Close() //nolint:errcheck
		}
		s.mu.Unlock()
		<-s.done
	}
}

func (s *Session) moderate(m control.Message) error {
	s.mu.Lock()
	state, role := s.state, s.role
	s.mu.Unlock()
	if state != StateJoined {
		return ErrNotJoined
	}
	if !role.Moderator() {
		return ErrNotModerator
	}
	return s.send(m)
}

// Admit lets someone in from the lobby.
func (s *Session) Admit(id skymeet.ParticipantID) error {
	return s.moderate(control.ParticipantAdmit{Participant: id})
}

// Deny turns someone in the lobby away.
func (s *Session) Deny(id skymeet.ParticipantID) error {
	return s.moderate(control.ParticipantDeny{Participant: id})
}

// Remove sends someone out. With ban they cannot ask again.
func (s *Session) Remove(id skymeet.ParticipantID, ban bool) error {
	return s.moderate(control.ParticipantRemove{Participant: id, Ban: ban})
}

// End ends the meeting for everyone. The host only.
func (s *Session) End() error {
	s.mu.Lock()
	role := s.role
	s.mu.Unlock()
	if role != skymeet.RoleHost {
		return errors.New("only the host can end the meeting for everyone")
	}
	return s.moderate(control.RoomEnd{})
}
