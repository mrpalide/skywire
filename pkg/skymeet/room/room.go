// Package room pkg/skymeet/room/room.go c3-app-meet
//
// The state of one meeting on its host: who is in, who waits in the lobby,
// who was removed or banned, and the rules that decide which. No network and
// no locking here; the host package serializes calls. See playbook 3.3.
package room

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sort"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skymeet"
)

// LobbyMax is how many people may wait at once.
const LobbyMax = 50

// Reasons a host gives when it refuses someone. People read them.
const (
	ReasonBanned     = "You cannot join this meeting."
	ReasonLocked     = "The meeting is locked."
	ReasonRestricted = "Only invited people can join this meeting."
	ReasonLobbyFull  = "Too many people are waiting to join. Try again later."
	ReasonPresent    = "This visor is already in the meeting."
	ReasonDenied     = "The host did not let you in."
	ReasonRemoved    = "The host removed you from the meeting."
)

// Errors for moderation of someone who is not there.
var (
	ErrNotFound = errors.New("no such participant")
	ErrHost     = errors.New("the host cannot be removed")
)

// Verdict is what happens to someone who asks to enter.
type Verdict int

// Verdicts.
const (
	VerdictEnter Verdict = iota + 1
	VerdictWait
	VerdictRefuse
)

// Participant is one person in the room or in its lobby.
type Participant struct {
	ID        skymeet.ParticipantID
	PK        cipher.PubKey
	Name      string
	Role      skymeet.Role
	Companion bool
	Muted     bool
	// Resume is the token that lets this participant take its place back.
	Resume    string
	Away      bool
	AwaySince time.Time
}

// Member is the participant as others see it.
func (p *Participant) Member() skymeet.Member {
	return skymeet.Member{Participant: p.ID, PublicKey: p.PK, Name: p.Name, Role: p.Role, Companion: p.Companion, Muted: p.Muted, Away: p.Away}
}

// Room is one meeting.
type Room struct {
	Settings skymeet.RoomSettings
	Secret   skymeet.RoomSecret

	invited map[cipher.PubKey]bool
	removed map[cipher.PubKey]bool
	banned  map[cipher.PubKey]bool
	members map[skymeet.ParticipantID]*Participant
	lobby   []*Participant
	nextID  skymeet.ParticipantID
}

// New returns an empty room.
func New(settings skymeet.RoomSettings, secret skymeet.RoomSecret, invited []cipher.PubKey) *Room {
	r := &Room{
		Settings: settings,
		Secret:   secret,
		invited:  map[cipher.PubKey]bool{},
		removed:  map[cipher.PubKey]bool{},
		banned:   map[cipher.PubKey]bool{},
		members:  map[skymeet.ParticipantID]*Participant{},
		nextID:   1,
	}
	for _, pk := range invited {
		r.invited[pk] = true
	}
	return r
}

// Invite lets pk in at once in trusted and restricted rooms.
func (r *Room) Invite(pk cipher.PubKey) { r.invited[pk] = true }

// Decide says what happens when pk asks to enter. trusted says the host's
// contact book knows pk.
func (r *Room) Decide(pk cipher.PubKey, trusted bool) (Verdict, string) {
	if pk == r.Settings.Host {
		return VerdictEnter, ""
	}
	if r.banned[pk] {
		return VerdictRefuse, ReasonBanned
	}
	if p := r.MemberByPK(pk); p != nil && !p.Away {
		return VerdictRefuse, ReasonPresent
	}
	if r.Settings.Locked {
		return VerdictRefuse, ReasonLocked
	}
	if r.inLobby(pk) != nil {
		return VerdictWait, ""
	}
	// Someone removed without a ban may only ask again.
	if r.removed[pk] {
		return r.wait()
	}
	switch r.Settings.Access {
	case skymeet.AccessOpen:
		return VerdictEnter, ""
	case skymeet.AccessRestricted:
		if r.invited[pk] {
			return VerdictEnter, ""
		}
		return VerdictRefuse, ReasonRestricted
	default:
		if trusted || r.invited[pk] {
			return VerdictEnter, ""
		}
		return r.wait()
	}
}

func (r *Room) wait() (Verdict, string) {
	if len(r.lobby) >= LobbyMax {
		return VerdictRefuse, ReasonLobbyFull
	}
	return VerdictWait, ""
}

func (r *Room) newParticipant(pk cipher.PubKey, name string, companion bool) *Participant {
	id := r.nextID
	r.nextID++
	return &Participant{ID: id, PK: pk, Name: skymeet.NameClean(name), Role: skymeet.RoleParticipant, Companion: companion}
}

// Enter adds pk to the room. Call it after Decide said VerdictEnter. A place
// pk left behind while away is given up and returned as former.
func (r *Room) Enter(pk cipher.PubKey, name string, companion bool) (p, former *Participant) {
	if former = r.MemberByPK(pk); former != nil {
		delete(r.members, former.ID)
	}
	p = r.newParticipant(pk, name, companion)
	if pk == r.Settings.Host {
		p.Role = skymeet.RoleHost
	}
	p.Resume = token()
	r.members[p.ID] = p
	return p, former
}

// Wait puts pk in the lobby, or returns its place there, and its position from 1.
func (r *Room) Wait(pk cipher.PubKey, name string, companion bool) (*Participant, int) {
	if p := r.inLobby(pk); p != nil {
		return p, r.position(p.ID)
	}
	p := r.newParticipant(pk, name, companion)
	r.lobby = append(r.lobby, p)
	return p, len(r.lobby)
}

func (r *Room) inLobby(pk cipher.PubKey) *Participant {
	for _, p := range r.lobby {
		if p.PK == pk {
			return p
		}
	}
	return nil
}

func (r *Room) position(id skymeet.ParticipantID) int {
	for i, p := range r.lobby {
		if p.ID == id {
			return i + 1
		}
	}
	return 0
}

func (r *Room) takeFromLobby(id skymeet.ParticipantID) *Participant {
	for i, p := range r.lobby {
		if p.ID == id {
			r.lobby = append(r.lobby[:i], r.lobby[i+1:]...)
			return p
		}
	}
	return nil
}

// Admit moves someone from the lobby into the room. A place the same key
// left behind while away is given up and returned as former.
func (r *Room) Admit(id skymeet.ParticipantID) (p, former *Participant, err error) {
	if p = r.takeFromLobby(id); p == nil {
		return nil, nil, ErrNotFound
	}
	delete(r.removed, p.PK)
	if former = r.MemberByPK(p.PK); former != nil {
		delete(r.members, former.ID)
	}
	p.Resume = token()
	r.members[p.ID] = p
	return p, former, nil
}

// Deny turns someone in the lobby away.
func (r *Room) Deny(id skymeet.ParticipantID) (*Participant, error) {
	p := r.takeFromLobby(id)
	if p == nil {
		return nil, ErrNotFound
	}
	return p, nil
}

// LobbyLeave drops someone from the lobby, as when their conn closes.
func (r *Room) LobbyLeave(id skymeet.ParticipantID) { r.takeFromLobby(id) }

// Remove sends someone out of the room. With ban they are refused from then
// on. Without it they may ask again and wait for a moderator.
func (r *Room) Remove(id skymeet.ParticipantID, ban bool) (*Participant, error) {
	p := r.members[id]
	if p == nil {
		if q := r.takeFromLobby(id); q != nil {
			p = q
		} else {
			return nil, ErrNotFound
		}
	} else {
		if p.Role == skymeet.RoleHost {
			return nil, ErrHost
		}
		delete(r.members, id)
	}
	r.removed[p.PK] = true
	if ban {
		r.banned[p.PK] = true
	}
	return p, nil
}

// Leave takes someone out of the room for good.
func (r *Room) Leave(id skymeet.ParticipantID) *Participant {
	p := r.members[id]
	delete(r.members, id)
	return p
}

// SetAway keeps the place of someone whose conn broke.
func (r *Room) SetAway(id skymeet.ParticipantID, now time.Time) *Participant {
	p := r.members[id]
	if p != nil {
		p.Away, p.AwaySince = true, now
	}
	return p
}

// Resume gives pk its place back when the token matches. A new token is issued.
func (r *Room) Resume(pk cipher.PubKey, tok string) *Participant {
	if tok == "" {
		return nil
	}
	p := r.MemberByPK(pk)
	if p == nil || p.Resume != tok {
		return nil
	}
	p.Away = false
	p.AwaySince = time.Time{}
	p.Resume = token()
	return p
}

// Member returns a participant in the room, or nil.
func (r *Room) Member(id skymeet.ParticipantID) *Participant { return r.members[id] }

// MemberByPK returns the participant pk is in the room as, or nil.
func (r *Room) MemberByPK(pk cipher.PubKey) *Participant {
	for _, p := range r.members {
		if p.PK == pk {
			return p
		}
	}
	return nil
}

// Members lists the room in join order.
func (r *Room) Members() []skymeet.Member {
	out := make([]skymeet.Member, 0, len(r.members))
	for _, p := range r.members {
		out = append(out, p.Member())
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Participant < out[j].Participant })
	return out
}

// Lobby lists who waits, first come first.
func (r *Room) Lobby() []skymeet.Member {
	out := make([]skymeet.Member, 0, len(r.lobby))
	for _, p := range r.lobby {
		out = append(out, p.Member())
	}
	return out
}

// Present counts participants whose conns are up.
func (r *Room) Present() int {
	n := 0
	for _, p := range r.members {
		if !p.Away {
			n++
		}
	}
	return n
}

func token() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
