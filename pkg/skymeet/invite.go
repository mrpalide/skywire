// Package skymeet pkg/skymeet/invite.go c3-app-meet
//
// SkyMeet is a meeting app on Skywire. This package holds what every part of
// it shares: room and participant identifiers, the meeting link, and the
// proof that a joiner holds the link. See skymeet/skymeet-playbook.md 3.4.
package skymeet

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base32"
	"errors"
	"fmt"
	"strings"

	"github.com/skycoin/skywire/pkg/cipher"
)

// InvitePrefix starts every invite token. The digit is the token format.
const InvitePrefix = "sm1"

// InviteVersion is the first byte of an encoded invite.
const InviteVersion = 1

// InviteScheme is the link form apps and the phones open.
const InviteScheme = "skymeet:"

// InviteFragment carries the token in a web link. A fragment never reaches
// the server that hosts the desk page, so the room secret stays private.
const InviteFragment = "#skymeet="

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// ErrInviteInvalid is returned for a token that does not decode or check out.
var ErrInviteInvalid = errors.New("skymeet: invalid meeting link")

// RoomID names a room on its host.
type RoomID [10]byte

// RoomIDNew returns a random room ID.
func RoomIDNew() (RoomID, error) {
	var id RoomID
	_, err := rand.Read(id[:])
	return id, err
}

// String is the room ID in lowercase base32, 16 characters.
func (id RoomID) String() string { return strings.ToLower(b32.EncodeToString(id[:])) }

// RoomIDParse reads the form String writes.
func RoomIDParse(s string) (RoomID, error) {
	var id RoomID
	b, err := b32.DecodeString(strings.ToUpper(strings.TrimSpace(s)))
	if err != nil || len(b) != len(id) {
		return id, fmt.Errorf("skymeet: invalid room ID %q", s)
	}
	copy(id[:], b)
	return id, nil
}

// MarshalText implements encoding.TextMarshaler.
func (id RoomID) MarshalText() ([]byte, error) { return []byte(id.String()), nil }

// UnmarshalText implements encoding.TextUnmarshaler.
func (id *RoomID) UnmarshalText(b []byte) error {
	v, err := RoomIDParse(string(b))
	if err != nil {
		return err
	}
	*id = v
	return nil
}

// RoomSecret proves a joiner holds the link. It is never sent in the clear.
type RoomSecret [16]byte

// RoomSecretNew returns a random room secret.
func RoomSecretNew() (RoomSecret, error) {
	var s RoomSecret
	_, err := rand.Read(s[:])
	return s, err
}

// ParticipantID is the short ID a host gives each participant of a room. It is
// never reused within one room, so it can take part in nonces.
type ParticipantID uint16

// Invite is a meeting link.
type Invite struct {
	Host   cipher.PubKey
	Room   RoomID
	Secret RoomSecret
	// Relay is the visor that forwards the room's media, zero for the host itself.
	Relay cipher.PubKey
}

const (
	inviteFixed    = 1 + 33 + 10 + 16
	inviteChecksum = 4
)

// String is the token, InvitePrefix followed by lowercase base32 of
// version, host, room, secret, the relay when set, and a 4 byte checksum.
func (inv Invite) String() string {
	b := make([]byte, 0, inviteFixed+33+inviteChecksum)
	b = append(b, InviteVersion)
	b = append(b, inv.Host[:]...)
	b = append(b, inv.Room[:]...)
	b = append(b, inv.Secret[:]...)
	if !inv.Relay.Null() {
		b = append(b, inv.Relay[:]...)
	}
	sum := sha256.Sum256(b)
	b = append(b, sum[:inviteChecksum]...)
	return InvitePrefix + strings.ToLower(b32.EncodeToString(b))
}

// Link is the invite as a skymeet: link.
func (inv Invite) Link() string { return InviteScheme + inv.String() }

// WebLink is the invite as a link to a desk page at base.
func (inv Invite) WebLink(base string) string {
	return strings.TrimRight(base, "/#") + "/" + InviteFragment + inv.String()
}

// InviteParse reads a token, a skymeet: link, or a web link that carries one.
func InviteParse(s string) (Invite, error) {
	var inv Invite
	s = strings.TrimSpace(s)
	if i := strings.Index(s, InviteFragment); i >= 0 {
		s = s[i+len(InviteFragment):]
	}
	s = strings.TrimPrefix(s, InviteScheme)
	if !strings.HasPrefix(strings.ToLower(s), InvitePrefix) {
		return inv, ErrInviteInvalid
	}
	enc := strings.ToUpper(s[len(InvitePrefix):])
	b, err := b32.DecodeString(enc)
	// The decoder ignores the unused bits of the last character, so only the
	// canonical spelling is taken, or two links would name the same room.
	if err != nil || b32.EncodeToString(b) != enc {
		return inv, ErrInviteInvalid
	}
	if len(b) != inviteFixed+inviteChecksum && len(b) != inviteFixed+33+inviteChecksum {
		return inv, ErrInviteInvalid
	}
	body, sum := b[:len(b)-inviteChecksum], b[len(b)-inviteChecksum:]
	want := sha256.Sum256(body)
	if !hmac.Equal(sum, want[:inviteChecksum]) || body[0] != InviteVersion {
		return inv, ErrInviteInvalid
	}
	if inv.Host, err = cipher.NewPubKey(body[1:34]); err != nil {
		return inv, ErrInviteInvalid
	}
	copy(inv.Room[:], body[34:44])
	copy(inv.Secret[:], body[44:60])
	if len(body) > inviteFixed {
		if inv.Relay, err = cipher.NewPubKey(body[60:93]); err != nil {
			return inv, ErrInviteInvalid
		}
	}
	return inv, nil
}

// JoinProof is what a joiner sends to show it holds the room secret, bound to
// the host's nonce, the room and the joiner's own key so it cannot be replayed.
func JoinProof(secret RoomSecret, nonce []byte, room RoomID, joiner cipher.PubKey) []byte {
	key := sha256.Sum256(append([]byte("skymeet join proof v1"), secret[:]...))
	m := hmac.New(sha256.New, key[:])
	m.Write(nonce)
	m.Write(room[:])
	m.Write(joiner[:])
	return m.Sum(nil)
}

// JoinProofValid checks a proof in constant time.
func JoinProofValid(secret RoomSecret, nonce []byte, room RoomID, joiner cipher.PubKey, proof []byte) bool {
	return hmac.Equal(proof, JoinProof(secret, nonce, room, joiner))
}
