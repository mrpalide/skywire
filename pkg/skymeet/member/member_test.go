package member_test

import (
	"context"
	"encoding/binary"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skyenv"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/control"
	"github.com/skycoin/skywire/pkg/skymeet/host"
	"github.com/skycoin/skywire/pkg/skymeet/member"
	"github.com/skycoin/skywire/pkg/skymeet/room"
)

// rig is a host and the pipes its participants dial it over.
type rig struct {
	t       *testing.T
	hostPK  cipher.PubKey
	rooms   *host.Rooms
	ctx     context.Context
	mu      sync.Mutex
	links   map[cipher.PubKey]net.Conn // the host side of each participant's latest conn
	offline map[cipher.PubKey]bool
}

func newRig(t *testing.T, cfg host.Config) *rig {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	pk, _ := cipher.GenerateKeyPair()
	cfg.Self = pk
	r := &rig{t: t, hostPK: pk, rooms: nil, ctx: ctx, links: map[cipher.PubKey]net.Conn{}, offline: map[cipher.PubKey]bool{}}
	r.rooms = host.RoomsNew(cfg)
	t.Cleanup(func() { r.rooms.Close(); cancel() })
	return r
}

func (r *rig) dialer(pk cipher.PubKey) member.Dialer {
	return func(ctx context.Context, h cipher.PubKey, port uint16) (net.Conn, error) {
		r.mu.Lock()
		off := r.offline[pk]
		r.mu.Unlock()
		if off || h != r.hostPK {
			return nil, errors.New("unreachable")
		}
		a, b := net.Pipe()
		if port == skyenv.SkymeetMediaPort {
			go r.rooms.MediaServe(r.ctx, b, pk)
			return a, nil
		}
		r.mu.Lock()
		r.links[pk] = b
		r.mu.Unlock()
		go r.rooms.Serve(r.ctx, b, pk)
		return a, nil
	}
}

// cut breaks pk's conn from the host side, as a dying transport would.
func (r *rig) cut(pk cipher.PubKey) {
	r.mu.Lock()
	c := r.links[pk]
	r.mu.Unlock()
	if c != nil {
		c.Close() //nolint:errcheck,gosec
	}
}

func (r *rig) setOffline(pk cipher.PubKey, off bool) {
	r.mu.Lock()
	r.offline[pk] = off
	r.mu.Unlock()
}

func (r *rig) join(pk cipher.PubKey, name string, inv skymeet.Invite) (*member.Session, error) {
	cfg := member.Config{Self: pk, Name: name, Dial: r.dialer(pk), ResumeWindow: 2 * time.Second, PingEvery: time.Second}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := member.SessionJoin(ctx, cfg, inv)
	if s != nil {
		r.t.Cleanup(s.Leave)
	}
	return s, err
}

func (r *rig) open(access skymeet.AccessMode, invited ...cipher.PubKey) (skymeet.Invite, *member.Session) {
	r.t.Helper()
	inv, err := r.rooms.RoomOpen(host.RoomOptions{Title: "Test", Access: access, Invited: invited})
	if err != nil {
		r.t.Fatal(err)
	}
	hs, err := r.join(r.hostPK, "Host", inv)
	if err != nil {
		r.t.Fatal(err)
	}
	if snap := hs.Snapshot(); snap.State != member.StateJoined || snap.Role != skymeet.RoleHost {
		r.t.Fatalf("the host joined as %+v", snap)
	}
	return inv, hs
}

func newPK() cipher.PubKey { pk, _ := cipher.GenerateKeyPair(); return pk }

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func rosterHas(s *member.Session, pk cipher.PubKey) bool {
	for _, m := range s.Snapshot().Roster {
		if m.PublicKey == pk && !m.Away {
			return true
		}
	}
	return false
}

func TestJoinOpenRoom(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, hs := r.open(skymeet.AccessOpen)
	a := newPK()
	s, err := r.join(a, "Ann", inv)
	if err != nil {
		t.Fatal(err)
	}
	if st := s.Snapshot(); st.State != member.StateJoined || st.Role != skymeet.RoleParticipant || len(st.Roster) != 2 {
		t.Fatalf("participant snapshot %+v", st)
	}
	eventually(t, "the host to see Ann", func() bool { return rosterHas(hs, a) })
	if err := s.Admit(1); !errors.Is(err, member.ErrNotModerator) {
		t.Fatalf("a plain participant's admit: %v", err)
	}
	if l := r.rooms.RoomList(); len(l) != 1 || l[0].Present != 2 {
		t.Fatalf("room list %+v", l)
	}
}

func TestAccessModes(t *testing.T) {
	contact, invited, stranger := newPK(), newPK(), newPK()
	trusted := func(pk cipher.PubKey) bool { return pk == contact }
	cases := []struct {
		access skymeet.AccessMode
		who    cipher.PubKey
		want   member.State // "" means refused
	}{
		{skymeet.AccessOpen, stranger, member.StateJoined},
		{skymeet.AccessTrusted, contact, member.StateJoined},
		{skymeet.AccessTrusted, invited, member.StateJoined},
		{skymeet.AccessTrusted, stranger, member.StateWaiting},
		{skymeet.AccessRestricted, invited, member.StateJoined},
		{skymeet.AccessRestricted, contact, ""},
		{skymeet.AccessRestricted, stranger, ""},
	}
	for _, c := range cases {
		r := newRig(t, host.Config{Trusted: trusted})
		inv, _ := r.open(c.access, invited)
		s, err := r.join(c.who, "x", inv)
		if c.want == "" {
			var d member.DeniedError
			if !errors.As(err, &d) || d.Reason != room.ReasonRestricted {
				t.Fatalf("%s: want a refusal, got %v %v", c.access, s, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("%s: %v", c.access, err)
		}
		if got := s.Snapshot().State; got != c.want {
			t.Fatalf("%s: state %s, want %s", c.access, got, c.want)
		}
	}
}

func TestLobbyAdmitAndDeny(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, hs := r.open(skymeet.AccessTrusted)
	a, b := newPK(), newPK()
	sa, err := r.join(a, "Ann", inv)
	if err != nil || sa.Snapshot().State != member.StateWaiting || sa.Snapshot().Position != 1 {
		t.Fatalf("Ann: %v %+v", err, sa)
	}
	sb, err := r.join(b, "Bob", inv)
	if err != nil || sb.Snapshot().Position != 2 {
		t.Fatalf("Bob: %v %+v", err, sb)
	}
	if room := sb.Snapshot().Room; room.ID != inv.Room || room.Host != inv.Host {
		t.Fatalf("a waiting session does not know its room: %+v", room)
	}
	eventually(t, "the host to see two waiting", func() bool { return len(hs.Snapshot().Lobby) == 2 })
	lobby := hs.Snapshot().Lobby
	if err := hs.Admit(lobby[0].Participant); err != nil {
		t.Fatal(err)
	}
	if err := hs.Deny(lobby[1].Participant); err != nil {
		t.Fatal(err)
	}
	eventually(t, "Ann to be in", func() bool { return sa.Snapshot().State == member.StateJoined })
	eventually(t, "Bob to be turned away", func() bool { return sb.Snapshot().State == member.StateEnded })
	if got := sb.Snapshot().Reason; got != room.ReasonDenied {
		t.Fatalf("Bob's reason %q", got)
	}
	eventually(t, "the host to see Ann and an empty lobby", func() bool {
		return rosterHas(hs, a) && len(hs.Snapshot().Lobby) == 0
	})
}

func TestNonModeratorCannotModerate(t *testing.T) {
	r := newRig(t, host.Config{})
	eve := newPK()
	inv, hs := r.open(skymeet.AccessTrusted, eve)
	bob := newPK()
	sb, err := r.join(bob, "Bob", inv)
	if err != nil || sb.Snapshot().State != member.StateWaiting {
		t.Fatalf("Bob should wait: %v", err)
	}
	eventually(t, "the host to see Bob waiting", func() bool { return len(hs.Snapshot().Lobby) == 1 })
	bobID := hs.Snapshot().Lobby[0].Participant

	// The client refuses first.
	sa, err := r.join(newPK(), "Ann", inv)
	if err != nil {
		t.Fatal(err)
	}
	if err := sa.Admit(bobID); !errors.Is(err, member.ErrNotJoined) {
		t.Fatalf("a waiting person's admit: %v", err)
	}

	// Past the client, the host refuses too. Eve is invited, so she enters as a
	// plain participant, and sends the raw message.
	conn, err := r.dialer(eve)(context.Background(), r.hostPK, skyenv.SkymeetControlPort)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck
	if ans := rawEnter(t, conn, inv, eve, "Eve"); ans.Kind != control.KindWelcome {
		t.Fatalf("Eve got %s", ans.Kind)
	}
	go func() { // drain what the host sends Eve
		for {
			if _, err := control.MessageRead(conn); err != nil {
				return
			}
		}
	}()
	for _, m := range []control.Message{
		control.ParticipantAdmit{Participant: bobID},
		control.ParticipantRemove{Participant: hs.Snapshot().Me, Ban: true},
		control.RoomEnd{},
	} {
		if err := control.MessageWrite(conn, m); err != nil {
			t.Fatal(err)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if sb.Snapshot().State != member.StateWaiting {
		t.Fatal("a plain participant admitted someone")
	}
	if hs.Snapshot().State != member.StateJoined || len(r.rooms.RoomList()) != 1 {
		t.Fatal("a plain participant removed the host or ended the room")
	}
}

// rawEnter answers the challenge on conn by hand, as pk, and returns the host's answer.
func rawEnter(t *testing.T, conn net.Conn, inv skymeet.Invite, pk cipher.PubKey, name string) control.Received {
	t.Helper()
	r, err := control.MessageRead(conn)
	if err != nil || r.Kind != control.KindChallenge {
		t.Fatalf("challenge: %v %v", r.Kind, err)
	}
	var ch control.Challenge
	if err := r.Decode(&ch); err != nil {
		t.Fatal(err)
	}
	proof := skymeet.JoinProof(inv.Secret, ch.Nonce, inv.Room, pk)
	if err := control.MessageWrite(conn, control.Hello{Version: control.Version, Room: inv.Room, Name: name, Proof: proof}); err != nil {
		t.Fatal(err)
	}
	ans, err := control.MessageRead(conn)
	if err != nil {
		t.Fatalf("answer: %v", err)
	}
	return ans
}

func TestWrongProofKeepsNothing(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, hs := r.open(skymeet.AccessTrusted)
	bad := inv
	bad.Secret[0] ^= 1
	_, err := r.join(newPK(), "Mallory", bad)
	var d member.DeniedError
	if !errors.As(err, &d) || d.Reason != host.ReasonLink {
		t.Fatalf("a wrong secret: %v", err)
	}
	unknown := inv
	unknown.Room[0] ^= 1
	if _, err := r.join(newPK(), "Mallory", unknown); !errors.As(err, &d) || d.Reason != host.ReasonLink {
		t.Fatalf("an unknown room: %v", err)
	}
	time.Sleep(100 * time.Millisecond)
	if n := len(hs.Snapshot().Lobby); n != 0 {
		t.Fatalf("a wrong proof left %d in the lobby", n)
	}
	if l := r.rooms.RoomList(); l[0].Waiting != 0 || l[0].Present != 1 {
		t.Fatalf("a wrong proof changed the room: %+v", l[0])
	}
}

func TestRemoveThenRejoin(t *testing.T) {
	for _, ban := range []bool{false, true} {
		r := newRig(t, host.Config{})
		inv, hs := r.open(skymeet.AccessOpen)
		ann := newPK()
		sa, err := r.join(ann, "Ann", inv)
		if err != nil {
			t.Fatal(err)
		}
		id := sa.Snapshot().Me
		eventually(t, "the host to see Ann", func() bool { return rosterHas(hs, ann) })
		if err := hs.Remove(id, ban); err != nil {
			t.Fatal(err)
		}
		eventually(t, "Ann to be removed", func() bool { return sa.Snapshot().State == member.StateEnded })
		if got := sa.Snapshot().Reason; got != room.ReasonRemoved {
			t.Fatalf("Ann's reason %q", got)
		}
		eventually(t, "the host to drop Ann", func() bool { return !rosterHas(hs, ann) })
		again, err := r.join(ann, "Ann", inv)
		if ban {
			var d member.DeniedError
			if !errors.As(err, &d) || d.Reason != room.ReasonBanned {
				t.Fatalf("a banned key rejoined: %v", err)
			}
			continue
		}
		if err != nil || again.Snapshot().State != member.StateWaiting {
			t.Fatalf("a removed key in an open room should wait: %v %+v", err, again)
		}
	}
}

func TestResumeKeepsThePlace(t *testing.T) {
	r := newRig(t, host.Config{ResumeWindow: 2 * time.Second})
	inv, hs := r.open(skymeet.AccessOpen)
	ann := newPK()
	sa, err := r.join(ann, "Ann", inv)
	if err != nil {
		t.Fatal(err)
	}
	id := sa.Snapshot().Me
	eventually(t, "the host to see Ann", func() bool { return rosterHas(hs, ann) })
	r.cut(ann)
	eventually(t, "Ann back", func() bool {
		st := sa.Snapshot()
		return st.State == member.StateJoined && rosterHas(hs, ann)
	})
	if sa.Snapshot().Me != id {
		t.Fatalf("Ann came back as %d, was %d", sa.Snapshot().Me, id)
	}
	if n := len(hs.Snapshot().Roster); n != 2 {
		t.Fatalf("roster has %d after a resume", n)
	}
}

func TestResumeWindowRunsOut(t *testing.T) {
	r := newRig(t, host.Config{ResumeWindow: time.Second})
	inv, hs := r.open(skymeet.AccessOpen)
	ann := newPK()
	sa, err := r.join(ann, "Ann", inv)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the host to see Ann", func() bool { return rosterHas(hs, ann) })
	r.setOffline(ann, true)
	r.cut(ann)
	eventually(t, "Ann to give up", func() bool { return sa.Snapshot().State == member.StateEnded })
	if got := sa.Snapshot().Reason; got != member.ReasonLost {
		t.Fatalf("Ann's reason %q", got)
	}
	eventually(t, "the host to drop Ann", func() bool {
		for _, m := range hs.Snapshot().Roster {
			if m.PublicKey == ann {
				return false
			}
		}
		return true
	})
}

func TestEndForEveryone(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, hs := r.open(skymeet.AccessOpen)
	sa, err := r.join(newPK(), "Ann", inv)
	if err != nil {
		t.Fatal(err)
	}
	if err := sa.End(); err == nil {
		t.Fatal("a participant ended the meeting")
	}
	if err := hs.End(); err != nil {
		t.Fatal(err)
	}
	for _, s := range []*member.Session{hs, sa} {
		eventually(t, "the session to end", func() bool { return s.Snapshot().State == member.StateEnded })
		if got := s.Snapshot().Reason; got != host.ReasonEnded {
			t.Fatalf("reason %q", got)
		}
	}
	if l := r.rooms.RoomList(); len(l) != 0 {
		t.Fatalf("the ended room is still listed: %+v", l)
	}
}

func TestLeave(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, hs := r.open(skymeet.AccessOpen)
	ann := newPK()
	sa, err := r.join(ann, "Ann", inv)
	if err != nil {
		t.Fatal(err)
	}
	eventually(t, "the host to see Ann", func() bool { return rosterHas(hs, ann) })
	sa.Leave()
	if st := sa.Snapshot(); st.State != member.StateEnded || st.Reason != member.ReasonLeft {
		t.Fatalf("after leave %+v", st)
	}
	eventually(t, "the host to drop Ann at once", func() bool {
		for _, m := range hs.Snapshot().Roster {
			if m.PublicKey == ann {
				return false
			}
		}
		return true
	})
}

func TestUnknownKindIsIgnored(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, _ := r.open(skymeet.AccessOpen)
	pk := newPK()
	conn, err := r.dialer(pk)(context.Background(), r.hostPK, skyenv.SkymeetControlPort)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck
	if w := rawEnter(t, conn, inv, pk, "Ann"); w.Kind != control.KindWelcome {
		t.Fatalf("welcome: %v", w.Kind)
	}
	future := `{"kind":"from_the_future","x":1}`
	if _, err := conn.Write(append(binary.BigEndian.AppendUint32(nil, uint32(len(future))), future...)); err != nil { //nolint:gosec // a short constant
		t.Fatal(err)
	}
	if err := control.MessageWrite(conn, control.Ping{Clock: 42}); err != nil {
		t.Fatal(err)
	}
	for {
		if err := conn.SetReadDeadline(time.Now().Add(3 * time.Second)); err != nil {
			t.Fatal(err)
		}
		m, err := control.MessageRead(conn)
		if err != nil {
			t.Fatalf("no pong after an unknown kind: %v", err)
		}
		if m.Kind == control.KindPong {
			var p control.Pong
			if err := m.Decode(&p); err != nil {
				t.Fatal(err)
			}
			if p.Clock != 42 {
				t.Fatalf("pong clock %d", p.Clock)
			}
			return
		}
	}
}

func TestKnockLimit(t *testing.T) {
	r := newRig(t, host.Config{KnockLimit: 3})
	inv, _ := r.open(skymeet.AccessTrusted)
	who := newPK()
	bad := inv
	bad.Secret[0] ^= 1
	for i := 0; i < 3; i++ {
		if _, err := r.join(who, "x", bad); err == nil {
			t.Fatal("a wrong link was accepted")
		}
	}
	_, err := r.join(who, "x", inv)
	var d member.DeniedError
	if !errors.As(err, &d) || d.Reason != host.ReasonTooMany {
		t.Fatalf("the fourth hello in a minute: %v", err)
	}
}
