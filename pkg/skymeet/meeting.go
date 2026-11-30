// Package skymeet pkg/skymeet/meeting.go c3-app-meet
package skymeet

import (
	"fmt"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
)

// Role is what a participant may do in a room.
type Role string

// Roles, as they travel on the wire.
const (
	RoleHost        Role = "host"
	RoleCohost      Role = "cohost"
	RoleParticipant Role = "participant"
)

// Moderator says whether the role may admit, deny and remove people.
func (r Role) Moderator() bool { return r == RoleHost || r == RoleCohost }

// AccessMode decides who enters a room at once, who waits and who is refused.
type AccessMode string

// Access modes, as they travel on the wire.
const (
	// AccessOpen lets anyone with the link in.
	AccessOpen AccessMode = "open"
	// AccessTrusted lets contacts and invited keys in, and makes everyone else ask.
	AccessTrusted AccessMode = "trusted"
	// AccessRestricted lets only invited keys in and refuses everyone else.
	AccessRestricted AccessMode = "restricted"
)

// AccessModeParse reads an access mode, with trusted for an empty string.
func AccessModeParse(s string) (AccessMode, error) {
	switch m := AccessMode(s); m {
	case "":
		return AccessTrusted, nil
	case AccessOpen, AccessTrusted, AccessRestricted:
		return m, nil
	}
	return "", fmt.Errorf("skymeet: unknown access mode %q, want open, trusted or restricted", s)
}

// RoomSettings is what a participant is told about the room itself.
type RoomSettings struct {
	ID      RoomID        `json:"id"`
	Title   string        `json:"title"`
	Access  AccessMode    `json:"access"`
	Locked  bool          `json:"locked"`
	Host    cipher.PubKey `json:"host"`
	Created time.Time     `json:"created"`
}

// Member is one person in a room or in its lobby, as others see them.
type Member struct {
	Participant ParticipantID `json:"participant"`
	PublicKey   cipher.PubKey `json:"public_key"`
	Name        string        `json:"name"`
	Role        Role          `json:"role"`
	Companion   bool          `json:"companion,omitempty"`
	Muted       bool          `json:"muted,omitempty"`
	// Away is set while the host keeps the place of someone whose conn broke.
	Away bool `json:"away,omitempty"`
}

// NameMax is the longest display name a host keeps, in bytes.
const NameMax = 64

// NameClean trims a display name to NameMax bytes on a rune boundary.
func NameClean(name string) string {
	if len(name) <= NameMax {
		return name
	}
	cut := 0
	for i := range name {
		if i > NameMax {
			break
		}
		cut = i
	}
	return name[:cut]
}

// ResumeWindow is how long a host keeps the place of someone whose conn broke,
// and how long that participant keeps trying to get back. See call/resume.go.
const ResumeWindow = 30 * time.Second
