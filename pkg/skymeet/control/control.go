// Package control pkg/skymeet/control/control.go c3-app-meet
//
// The control plane between a participant and a meeting host: one reliable
// conn per participant, each message a 4 byte big endian length and a JSON
// object whose "kind" names it. Appendix A of skymeet/skymeet-playbook.md
// lists every message. A reader keeps a message of an unknown kind, so a
// newer peer can add kinds without breaking an older one.
package control

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skymeet"
)

// MessageMax is the largest message body, in bytes.
const MessageMax = 256 << 10

// Version is the control protocol version a participant states in hello.
const Version = 1

// Kind names a control message on the wire.
type Kind string

// Message kinds. Participant to host first, then host to participant.
const (
	KindHello             Kind = "hello"
	KindLeave             Kind = "leave"
	KindParticipantAdmit  Kind = "participant_admit"
	KindParticipantDeny   Kind = "participant_deny"
	KindParticipantRemove Kind = "participant_remove"
	KindRoomEnd           Kind = "room_end"
	KindPing              Kind = "ping"
	KindStateSet          Kind = "state_set"
	KindMediaHello        Kind = "media_hello"

	KindChallenge  Kind = "challenge"
	KindWelcome    Kind = "welcome"
	KindWaiting    Kind = "waiting"
	KindDenied     Kind = "denied"
	KindRoster     Kind = "roster"
	KindLobby      Kind = "lobby"
	KindKnock      Kind = "knock"
	KindRemoved    Kind = "removed"
	KindEnded      Kind = "ended"
	KindPong       Kind = "pong"
	KindKey        Kind = "key"
	KindMediaReady Kind = "media_ready"
)

// Message is any control message.
type Message interface {
	MessageKind() Kind
}

// Hello asks to enter a room. It answers the host's Challenge.
type Hello struct {
	Version   int            `json:"version"`
	Room      skymeet.RoomID `json:"room"`
	Name      string         `json:"name"`
	Proof     []byte         `json:"proof"`
	Resume    string         `json:"resume,omitempty"`
	Companion bool           `json:"companion,omitempty"`
}

// Leave says the participant is going.
type Leave struct{}

// ParticipantAdmit lets someone in from the lobby. Moderators only.
type ParticipantAdmit struct {
	Participant skymeet.ParticipantID `json:"participant"`
}

// ParticipantDeny turns someone in the lobby away. Moderators only.
type ParticipantDeny struct {
	Participant skymeet.ParticipantID `json:"participant"`
}

// ParticipantRemove sends someone out of the room. With Ban they cannot ask
// again. Without it they may ask, and wait for a moderator. Moderators only.
type ParticipantRemove struct {
	Participant skymeet.ParticipantID `json:"participant"`
	Ban         bool                  `json:"ban,omitempty"`
}

// RoomEnd ends the meeting for everyone. The host only.
type RoomEnd struct{}

// Ping asks for a Pong carrying the same clock.
type Ping struct {
	Clock int64 `json:"clock"`
}

// Challenge is the first message a host sends on a new conn.
type Challenge struct {
	Nonce []byte `json:"nonce"`
}

// Welcome says the participant is in the room.
type Welcome struct {
	Participant skymeet.ParticipantID `json:"participant"`
	Role        skymeet.Role          `json:"role"`
	Room        skymeet.RoomSettings  `json:"room"`
	Roster      []skymeet.Member      `json:"roster"`
	// Lobby is filled for moderators only.
	Lobby  []skymeet.Member `json:"lobby,omitempty"`
	Resume string           `json:"resume"`
	// Epoch and Key are the room key frames are sealed under now. The control
	// conn is end to end encrypted between the two visors, which keeps the key private.
	Epoch uint8  `json:"epoch"`
	Key   []byte `json:"key"`
}

// StateSet tells the host this participant's own state. A field left out
// stays as it was, so a later field never resets muted.
type StateSet struct {
	Muted *bool `json:"muted,omitempty"`
}

// MediaHello opens a media conn. Token is the participant's current resume token.
type MediaHello struct {
	Room        skymeet.RoomID        `json:"room"`
	Participant skymeet.ParticipantID `json:"participant"`
	Token       string                `json:"token"`
}

// MediaReady accepts a media conn. Frames follow in both directions.
type MediaReady struct{}

// Key starts a new epoch. Frames sealed under the old one still open for a moment.
type Key struct {
	Epoch uint8  `json:"epoch"`
	Key   []byte `json:"key"`
}

// Waiting says the participant is in the lobby until a moderator answers.
type Waiting struct {
	Position int `json:"position"`
}

// Denied refuses a hello. The host closes the conn after it.
type Denied struct {
	Reason string `json:"reason"`
}

// Roster tells who joined, left or changed.
type Roster struct {
	Joined  []skymeet.Member        `json:"joined,omitempty"`
	Left    []skymeet.ParticipantID `json:"left,omitempty"`
	Changed []skymeet.Member        `json:"changed,omitempty"`
}

// Lobby is the whole lobby, sent to moderators whenever it changes.
type Lobby struct {
	Waiting []skymeet.Member `json:"waiting"`
}

// Knock tells moderators that someone asks to join.
type Knock struct {
	Participant skymeet.ParticipantID `json:"participant"`
	Name        string                `json:"name"`
	PublicKey   cipher.PubKey         `json:"public_key"`
}

// Removed tells a participant a moderator sent them out.
type Removed struct {
	Reason string `json:"reason"`
}

// Ended tells everyone the meeting is over.
type Ended struct {
	Reason string `json:"reason"`
}

// Pong answers a Ping.
type Pong struct {
	Clock int64 `json:"clock"`
}

// MessageKind implementations.
func (Hello) MessageKind() Kind             { return KindHello }
func (Leave) MessageKind() Kind             { return KindLeave }
func (ParticipantAdmit) MessageKind() Kind  { return KindParticipantAdmit }
func (ParticipantDeny) MessageKind() Kind   { return KindParticipantDeny }
func (ParticipantRemove) MessageKind() Kind { return KindParticipantRemove }
func (RoomEnd) MessageKind() Kind           { return KindRoomEnd }
func (Ping) MessageKind() Kind              { return KindPing }
func (StateSet) MessageKind() Kind          { return KindStateSet }
func (MediaHello) MessageKind() Kind        { return KindMediaHello }
func (MediaReady) MessageKind() Kind        { return KindMediaReady }
func (Key) MessageKind() Kind               { return KindKey }
func (Challenge) MessageKind() Kind         { return KindChallenge }
func (Welcome) MessageKind() Kind           { return KindWelcome }
func (Waiting) MessageKind() Kind           { return KindWaiting }
func (Denied) MessageKind() Kind            { return KindDenied }
func (Roster) MessageKind() Kind            { return KindRoster }
func (Lobby) MessageKind() Kind             { return KindLobby }
func (Knock) MessageKind() Kind             { return KindKnock }
func (Removed) MessageKind() Kind           { return KindRemoved }
func (Ended) MessageKind() Kind             { return KindEnded }
func (Pong) MessageKind() Kind              { return KindPong }

// ErrMessageTooLarge is returned for a length prefix above MessageMax.
var ErrMessageTooLarge = errors.New("skymeet control: message too large")

// MessageEncode returns the wire form of m: length prefix and JSON body.
func MessageEncode(m Message) ([]byte, error) {
	body, err := json.Marshal(m)
	if err != nil {
		return nil, err
	}
	if len(body) < 2 || body[0] != '{' {
		return nil, fmt.Errorf("skymeet control: %T does not encode as an object", m)
	}
	var b bytes.Buffer
	b.Grow(4 + len(body) + 32)
	b.Write([]byte{0, 0, 0, 0})
	b.WriteString(`{"kind":"`)
	b.WriteString(string(m.MessageKind()))
	b.WriteByte('"')
	if len(body) > 2 {
		b.WriteByte(',')
	}
	b.Write(body[1:])
	out := b.Bytes()
	if len(out)-4 > MessageMax {
		return nil, ErrMessageTooLarge
	}
	binary.BigEndian.PutUint32(out, uint32(len(out)-4)) //nolint:gosec // bounded by MessageMax
	return out, nil
}

// MessageWrite writes m to w in one Write.
func MessageWrite(w io.Writer, m Message) error {
	b, err := MessageEncode(m)
	if err != nil {
		return err
	}
	_, err = w.Write(b)
	return err
}

// Received is one message as read: its kind and its JSON body.
type Received struct {
	Kind Kind
	Body []byte
}

// MessageRead reads one message. A message of an unknown kind is returned
// like any other, so the caller decides to skip it.
func MessageRead(r io.Reader) (Received, error) {
	var lb [4]byte
	if _, err := io.ReadFull(r, lb[:]); err != nil {
		return Received{}, err
	}
	n := binary.BigEndian.Uint32(lb[:])
	if n > MessageMax {
		return Received{}, ErrMessageTooLarge
	}
	body := make([]byte, n)
	if _, err := io.ReadFull(r, body); err != nil {
		return Received{}, err
	}
	var head struct {
		Kind Kind `json:"kind"`
	}
	if err := json.Unmarshal(body, &head); err != nil {
		return Received{}, fmt.Errorf("skymeet control: %w", err)
	}
	if head.Kind == "" {
		return Received{}, errors.New("skymeet control: message without a kind")
	}
	return Received{Kind: head.Kind, Body: body}, nil
}

// Decode fills m from the body. m must be of the received kind.
func (r Received) Decode(m Message) error {
	if m.MessageKind() != r.Kind {
		return fmt.Errorf("skymeet control: decoding %s as %s", r.Kind, m.MessageKind())
	}
	return json.Unmarshal(r.Body, m)
}
