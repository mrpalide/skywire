// Package host pkg/skymeet/host/host.go c3-app-meet
//
// The meeting host: the rooms this visor owns and the control conns of the
// people in them and in their lobbies. One goroutine reads each conn and one
// writes it from a queue, so a slow participant never holds the room up.
// See playbook 3.5.
package host

import (
	"context"
	"crypto/rand"
	"errors"
	"net"
	"sort"
	"sync"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/logging"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/control"
	"github.com/skycoin/skywire/pkg/skymeet/room"
	"github.com/skycoin/skywire/pkg/skymeet/seal"
	"github.com/skycoin/skywire/pkg/skymeet/sfu"
)

// Reasons the host gives that people read.
const (
	ReasonLink     = "This meeting link does not work on this visor."
	ReasonVersion  = "The host runs a different version of SkyMeet."
	ReasonTooMany  = "Too many attempts to join. Wait a minute and try again."
	ReasonEnded    = "The host ended the meeting."
	ReasonEmpty    = "The meeting ended after everyone left."
	ReasonShutdown = "The host's visor stopped."
)

// ErrRoomNotFound is returned for a room this visor does not host.
var ErrRoomNotFound = errors.New("no such meeting on this visor")

// Config sets up a host.
type Config struct {
	Self cipher.PubKey
	// Trusted says whether the contact book knows a key. Nil trusts nobody.
	Trusted func(cipher.PubKey) bool
	Log     logging.FieldLogger
	// ResumeWindow defaults to skymeet.ResumeWindow.
	ResumeWindow time.Duration
	// EmptyClose ends a room this long after the last person left. Zero keeps it open.
	EmptyClose time.Duration
	// HelloTimeout bounds the wait for hello. Default 30 s.
	HelloTimeout time.Duration
	// IdleTimeout closes a conn that sends nothing, pings included. Default 45 s.
	IdleTimeout time.Duration
	// KnockLimit is how many hellos one key may send in a minute. Default 6.
	KnockLimit int
}

// RoomOptions describes a new room.
type RoomOptions struct {
	Title   string
	Access  skymeet.AccessMode
	Invited []cipher.PubKey
}

// RoomSummary is one hosted room as the local API lists it.
type RoomSummary struct {
	Settings skymeet.RoomSettings `json:"room"`
	Invite   skymeet.Invite       `json:"-"`
	Link     string               `json:"link"`
	Present  int                  `json:"present"`
	Waiting  int                  `json:"waiting"`
}

// Rooms is every room this visor hosts.
type Rooms struct {
	cfg    Config
	mu     sync.Mutex
	rooms  map[skymeet.RoomID]*hosted
	knocks map[cipher.PubKey][]time.Time
	closed bool
}

type hosted struct {
	room       *room.Room
	peers      map[skymeet.ParticipantID]*peer
	away       map[skymeet.ParticipantID]*time.Timer
	emptyTimer *time.Timer
	ended      bool

	epoch uint8
	key   seal.EpochKey
	fwd   *sfu.Forwarder
	media map[skymeet.ParticipantID]*mediaConn
}

// RoomsNew returns a host with no rooms.
func RoomsNew(cfg Config) *Rooms {
	if cfg.ResumeWindow == 0 {
		cfg.ResumeWindow = skymeet.ResumeWindow
	}
	if cfg.HelloTimeout == 0 {
		cfg.HelloTimeout = 30 * time.Second
	}
	if cfg.IdleTimeout == 0 {
		cfg.IdleTimeout = 45 * time.Second
	}
	if cfg.KnockLimit == 0 {
		cfg.KnockLimit = 6
	}
	if cfg.Log == nil {
		cfg.Log = logging.MustGetLogger("skymeet_host")
	}
	return &Rooms{cfg: cfg, rooms: map[skymeet.RoomID]*hosted{}, knocks: map[cipher.PubKey][]time.Time{}}
}

// RoomOpen creates a room and returns its invite.
func (h *Rooms) RoomOpen(o RoomOptions) (skymeet.Invite, error) {
	id, err := skymeet.RoomIDNew()
	if err != nil {
		return skymeet.Invite{}, err
	}
	secret, err := skymeet.RoomSecretNew()
	if err != nil {
		return skymeet.Invite{}, err
	}
	access := o.Access
	if access == "" {
		access = skymeet.AccessTrusted
	}
	settings := skymeet.RoomSettings{ID: id, Title: o.Title, Access: access, Host: h.cfg.Self, Created: time.Now().UTC()}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return skymeet.Invite{}, errors.New("the meeting host is stopping")
	}
	key, err := seal.EpochKeyNew()
	if err != nil {
		return skymeet.Invite{}, err
	}
	h.rooms[id] = &hosted{
		room:  room.New(settings, secret, o.Invited),
		peers: map[skymeet.ParticipantID]*peer{},
		away:  map[skymeet.ParticipantID]*time.Timer{},
		key:   key,
		fwd:   sfu.ForwarderNew(),
		media: map[skymeet.ParticipantID]*mediaConn{},
	}
	h.cfg.Log.WithField("room", id).Info("SkyMeet room opened")
	return skymeet.Invite{Host: h.cfg.Self, Room: id, Secret: secret}, nil
}

// RoomEnd ends a room for everyone in it.
func (h *Rooms) RoomEnd(id skymeet.RoomID) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	hr := h.rooms[id]
	if hr == nil {
		return ErrRoomNotFound
	}
	h.endLocked(id, hr, ReasonEnded)
	return nil
}

// RoomList lists the hosted rooms, oldest first.
func (h *Rooms) RoomList() []RoomSummary {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]RoomSummary, 0, len(h.rooms))
	for id, hr := range h.rooms {
		inv := skymeet.Invite{Host: h.cfg.Self, Room: id, Secret: hr.room.Secret}
		out = append(out, RoomSummary{Settings: hr.room.Settings, Invite: inv, Link: inv.Link(), Present: hr.room.Present(), Waiting: len(hr.room.Lobby())})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Settings.Created.Before(out[j].Settings.Created) })
	return out
}

// Close ends every room and refuses new ones.
func (h *Rooms) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for id, hr := range h.rooms {
		h.endLocked(id, hr, ReasonShutdown)
	}
}

func (h *Rooms) knockAllowed(pk cipher.PubKey) bool {
	if pk == h.cfg.Self {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	if len(h.knocks) > knockKeysSweep {
		h.knockSweepLocked(now)
	}
	kept := h.knocks[pk][:0]
	for _, t := range h.knocks[pk] {
		if now.Sub(t) < time.Minute {
			kept = append(kept, t)
		}
	}
	if len(kept) >= h.cfg.KnockLimit {
		h.knocks[pk] = kept
		return false
	}
	h.knocks[pk] = append(kept, now)
	return true
}

// knockKeysSweep is how many keys the knock limiter holds before it drops the quiet ones.
const knockKeysSweep = 1024

// knockSweepLocked forgets keys that have not knocked within the last minute.
func (h *Rooms) knockSweepLocked(now time.Time) {
	for pk, times := range h.knocks {
		if len(times) == 0 || now.Sub(times[len(times)-1]) >= time.Minute {
			delete(h.knocks, pk)
		}
	}
}

// Serve runs one control conn from pk until it closes. The conn must already
// be authenticated as pk, as dmsg and skynet conns are.
func (h *Rooms) Serve(ctx context.Context, conn net.Conn, pk cipher.PubKey) {
	log := h.cfg.Log.WithField("peer", pk)
	if !h.knockAllowed(pk) {
		p := peerStart(conn, pk)
		p.sendFinal(control.Denied{Reason: ReasonTooMany})
		return
	}
	nonce := make([]byte, 16)
	if _, err := rand.Read(nonce); err != nil {
		_ = conn.Close() //nolint:errcheck
		return
	}
	_ = conn.SetDeadline(time.Now().Add(h.cfg.HelloTimeout)) //nolint:errcheck
	if err := control.MessageWrite(conn, control.Challenge{Nonce: nonce}); err != nil {
		_ = conn.Close() //nolint:errcheck
		return
	}
	r, err := control.MessageRead(conn)
	if err != nil || r.Kind != control.KindHello {
		log.WithError(err).Debug("SkyMeet: no hello")
		_ = conn.Close() //nolint:errcheck
		return
	}
	var hello control.Hello
	if err := r.Decode(&hello); err != nil {
		_ = conn.Close() //nolint:errcheck
		return
	}
	_ = conn.SetDeadline(time.Time{}) //nolint:errcheck
	p := peerStart(conn, pk)
	if hello.Version != control.Version {
		p.sendFinal(control.Denied{Reason: ReasonVersion})
		return
	}
	trusted := h.cfg.Trusted != nil && pk != h.cfg.Self && h.cfg.Trusted(pk)

	h.mu.Lock()
	hr := h.rooms[hello.Room]
	// One answer for an unknown room and a wrong proof, so the host is no
	// oracle for which rooms exist. Nothing is kept for a wrong proof.
	if hr == nil || hr.ended || !skymeet.JoinProofValid(hr.room.Secret, nonce, hello.Room, pk, hello.Proof) {
		h.mu.Unlock()
		log.Info("SkyMeet: refused a hello with a wrong link")
		p.sendFinal(control.Denied{Reason: ReasonLink})
		return
	}
	if part := hr.room.Resume(pk, hello.Resume); part != nil {
		h.attachLocked(hr, part, p)
		h.welcomeLocked(hr, part, p)
		h.broadcastLocked(hr, control.Roster{Changed: []skymeet.Member{part.Member()}}, part.ID)
		log.WithField("participant", part.ID).Info("SkyMeet: participant resumed")
	} else {
		v, reason := hr.room.Decide(pk, trusted)
		switch v {
		case room.VerdictEnter:
			part, former := hr.room.Enter(pk, hello.Name, hello.Companion)
			h.formerDropLocked(hr, former)
			h.attachLocked(hr, part, p)
			h.welcomeLocked(hr, part, p)
			h.broadcastLocked(hr, control.Roster{Joined: []skymeet.Member{part.Member()}}, part.ID)
			log.WithField("participant", part.ID).Info("SkyMeet: participant joined")
		case room.VerdictWait:
			part, pos := hr.room.Wait(pk, hello.Name, hello.Companion)
			if old := hr.peers[part.ID]; old != nil && old != p {
				old.close()
			}
			p.id = part.ID
			hr.peers[part.ID] = p
			p.send(control.Waiting{Position: pos})
			h.toModeratorsLocked(hr, control.Knock{Participant: part.ID, Name: part.Name, PublicKey: pk})
			h.toModeratorsLocked(hr, control.Lobby{Waiting: hr.room.Lobby()})
			log.WithField("participant", part.ID).Info("SkyMeet: someone asks to join")
		default:
			h.mu.Unlock()
			p.sendFinal(control.Denied{Reason: reason})
			return
		}
	}
	h.mu.Unlock()
	h.readLoop(ctx, hello.Room, p)
}

// attachLocked makes p the conn of an admitted participant.
func (h *Rooms) attachLocked(hr *hosted, part *room.Participant, p *peer) {
	if old := hr.peers[part.ID]; old != nil && old != p {
		old.close()
	}
	if t := hr.away[part.ID]; t != nil {
		t.Stop()
		delete(hr.away, part.ID)
	}
	if hr.emptyTimer != nil {
		hr.emptyTimer.Stop()
		hr.emptyTimer = nil
	}
	p.id = part.ID
	p.member = true
	hr.peers[part.ID] = p
}

func (h *Rooms) welcomeLocked(hr *hosted, part *room.Participant, p *peer) {
	w := control.Welcome{
		Participant: part.ID,
		Role:        part.Role,
		Room:        hr.room.Settings,
		Roster:      hr.room.Members(),
		Resume:      part.Resume,
		Epoch:       hr.epoch,
		Key:         append([]byte(nil), hr.key[:]...),
	}
	if part.Role.Moderator() {
		w.Lobby = hr.room.Lobby()
	}
	p.send(w)
}

// noOne skips nobody in broadcastLocked: participant IDs start at 1.
const noOne skymeet.ParticipantID = 0

// broadcastLocked sends m to every admitted participant but skip.
func (h *Rooms) broadcastLocked(hr *hosted, m control.Message, skip skymeet.ParticipantID) {
	for id, p := range hr.peers {
		if p.member && id != skip {
			p.send(m)
		}
	}
}

func (h *Rooms) toModeratorsLocked(hr *hosted, m control.Message) {
	for id, p := range hr.peers {
		if part := hr.room.Member(id); p.member && part != nil && part.Role.Moderator() {
			p.send(m)
		}
	}
}

func (h *Rooms) readLoop(ctx context.Context, id skymeet.RoomID, p *peer) {
	p.reading.Store(true)
	defer close(p.readDone)
	for {
		_ = p.conn.SetReadDeadline(time.Now().Add(h.cfg.IdleTimeout)) //nolint:errcheck
		r, err := control.MessageRead(p.conn)
		if err != nil || ctx.Err() != nil {
			h.connGone(id, p)
			return
		}
		if !h.handle(id, p, r) {
			return
		}
	}
}

// handle acts on one message. It returns false when the conn is done.
func (h *Rooms) handle(id skymeet.RoomID, p *peer, r control.Received) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	hr := h.rooms[id]
	if hr == nil || hr.ended || hr.peers[p.id] != p {
		p.close()
		return false
	}
	self := hr.room.Member(p.id)
	moderator := p.member && self != nil && self.Role.Moderator()
	log := h.cfg.Log.WithField("room", id).WithField("participant", p.id)
	switch r.Kind {
	case control.KindPing:
		var m control.Ping
		if r.Decode(&m) == nil {
			p.send(control.Pong(m))
		}
	case control.KindLeave:
		delete(hr.peers, p.id)
		if p.member {
			hr.room.Leave(p.id)
			h.mediaDropLocked(hr, p.id)
			h.broadcastLocked(hr, control.Roster{Left: []skymeet.ParticipantID{p.id}}, p.id)
			h.emptyCheckLocked(id, hr)
		} else {
			hr.room.LobbyLeave(p.id)
			h.toModeratorsLocked(hr, control.Lobby{Waiting: hr.room.Lobby()})
		}
		p.close()
		return false
	case control.KindParticipantAdmit:
		var m control.ParticipantAdmit
		if !moderator || r.Decode(&m) != nil {
			log.Info("SkyMeet: ignored an admit from someone who may not")
			break
		}
		part, former, err := hr.room.Admit(m.Participant)
		if err != nil {
			break
		}
		h.formerDropLocked(hr, former)
		target := hr.peers[part.ID]
		if target == nil {
			// Their conn closed while waiting. They ask again when they come back.
			hr.room.Leave(part.ID)
			break
		}
		h.attachLocked(hr, part, target)
		h.welcomeLocked(hr, part, target)
		h.broadcastLocked(hr, control.Roster{Joined: []skymeet.Member{part.Member()}}, part.ID)
		h.toModeratorsLocked(hr, control.Lobby{Waiting: hr.room.Lobby()})
	case control.KindParticipantDeny:
		var m control.ParticipantDeny
		if !moderator || r.Decode(&m) != nil {
			break
		}
		if part, err := hr.room.Deny(m.Participant); err == nil {
			if target := hr.peers[part.ID]; target != nil {
				delete(hr.peers, part.ID)
				go target.sendFinal(control.Denied{Reason: room.ReasonDenied})
			}
			h.toModeratorsLocked(hr, control.Lobby{Waiting: hr.room.Lobby()})
		}
	case control.KindParticipantRemove:
		var m control.ParticipantRemove
		if !moderator || r.Decode(&m) != nil {
			break
		}
		wasMember := hr.room.Member(m.Participant) != nil
		part, err := hr.room.Remove(m.Participant, m.Ban)
		if err != nil {
			break
		}
		if t := hr.away[part.ID]; t != nil {
			t.Stop()
			delete(hr.away, part.ID)
		}
		if target := hr.peers[part.ID]; target != nil {
			delete(hr.peers, part.ID)
			var final control.Message = control.Removed{Reason: room.ReasonRemoved}
			if !wasMember {
				final = control.Denied{Reason: room.ReasonDenied}
			}
			go target.sendFinal(final)
		}
		if wasMember {
			h.mediaDropLocked(hr, part.ID)
			h.broadcastLocked(hr, control.Roster{Left: []skymeet.ParticipantID{part.ID}}, part.ID)
			h.emptyCheckLocked(id, hr)
		} else {
			h.toModeratorsLocked(hr, control.Lobby{Waiting: hr.room.Lobby()})
		}
		log.WithField("removed", part.ID).WithField("ban", m.Ban).Info("SkyMeet: participant removed")
	case control.KindStateSet:
		var m control.StateSet
		if !p.member || self == nil || r.Decode(&m) != nil || m.Muted == nil || self.Muted == *m.Muted {
			break
		}
		self.Muted = *m.Muted
		h.broadcastLocked(hr, control.Roster{Changed: []skymeet.Member{self.Member()}}, noOne)
	case control.KindRoomEnd:
		if p.member && self != nil && self.Role == skymeet.RoleHost {
			h.endLocked(id, hr, ReasonEnded)
			return false
		}
	default:
		log.WithField("kind", r.Kind).Debug("SkyMeet: ignored a control message")
	}
	return true
}

// formerDropLocked ends a place that Enter or Admit gave up for a fresh one:
// its conns, its media, its away timer, and everyone's roster entry.
func (h *Rooms) formerDropLocked(hr *hosted, old *room.Participant) {
	if old == nil {
		return
	}
	if t := hr.away[old.ID]; t != nil {
		t.Stop()
		delete(hr.away, old.ID)
	}
	if p := hr.peers[old.ID]; p != nil {
		delete(hr.peers, old.ID)
		p.close()
	}
	h.mediaDropLocked(hr, old.ID)
	h.broadcastLocked(hr, control.Roster{Left: []skymeet.ParticipantID{old.ID}}, old.ID)
}

// connGone handles a conn that closed or went quiet without a leave.
func (h *Rooms) connGone(id skymeet.RoomID, p *peer) {
	p.close()
	h.mu.Lock()
	defer h.mu.Unlock()
	hr := h.rooms[id]
	if hr == nil || hr.ended || hr.peers[p.id] != p {
		return
	}
	delete(hr.peers, p.id)
	if !p.member {
		hr.room.LobbyLeave(p.id)
		h.toModeratorsLocked(hr, control.Lobby{Waiting: hr.room.Lobby()})
		return
	}
	part := hr.room.SetAway(p.id, time.Now())
	if part == nil {
		return
	}
	// Away hears nothing: media resumes with the control conn, under a fresh token.
	h.mediaDropLocked(hr, p.id)
	h.broadcastLocked(hr, control.Roster{Changed: []skymeet.Member{part.Member()}}, p.id)
	pid := p.id
	hr.away[pid] = time.AfterFunc(h.cfg.ResumeWindow, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.rooms[id] != hr || hr.ended || hr.peers[pid] != nil {
			return
		}
		delete(hr.away, pid)
		if q := hr.room.Member(pid); q != nil && q.Away {
			hr.room.Leave(pid)
			h.mediaDropLocked(hr, pid)
			h.broadcastLocked(hr, control.Roster{Left: []skymeet.ParticipantID{pid}}, pid)
			h.emptyCheckLocked(id, hr)
		}
	})
}

// emptyCheckLocked starts the empty timer when nobody is left, not even away.
func (h *Rooms) emptyCheckLocked(id skymeet.RoomID, hr *hosted) {
	if h.cfg.EmptyClose == 0 || len(hr.room.Members()) > 0 || hr.emptyTimer != nil {
		return
	}
	hr.emptyTimer = time.AfterFunc(h.cfg.EmptyClose, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.rooms[id] == hr && !hr.ended && len(hr.room.Members()) == 0 {
			h.endLocked(id, hr, ReasonEmpty)
		}
	})
}

func (h *Rooms) endLocked(id skymeet.RoomID, hr *hosted, reason string) {
	if hr.ended {
		return
	}
	hr.ended = true
	for _, t := range hr.away {
		t.Stop()
	}
	if hr.emptyTimer != nil {
		hr.emptyTimer.Stop()
	}
	for _, p := range hr.peers {
		go p.sendFinal(control.Ended{Reason: reason})
	}
	hr.peers = map[skymeet.ParticipantID]*peer{}
	for pid := range hr.media {
		h.mediaDropLocked(hr, pid)
	}
	hr.fwd.Close()
	delete(h.rooms, id)
	h.cfg.Log.WithField("room", id).WithField("reason", reason).Info("SkyMeet room ended")
}
