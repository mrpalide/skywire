package room

import (
	"testing"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skymeet"
)

func pk() cipher.PubKey { p, _ := cipher.GenerateKeyPair(); return p }

func newRoom(access skymeet.AccessMode, invited ...cipher.PubKey) (*Room, cipher.PubKey) {
	host := pk()
	id, err := skymeet.RoomIDNew()
	if err != nil {
		panic(err)
	}
	return New(skymeet.RoomSettings{ID: id, Access: access, Host: host}, skymeet.RoomSecret{}, invited), host
}

func TestDecideByAccessMode(t *testing.T) {
	stranger, contact, invited := pk(), pk(), pk()
	cases := []struct {
		access  skymeet.AccessMode
		who     cipher.PubKey
		trusted bool
		want    Verdict
	}{
		{skymeet.AccessOpen, stranger, false, VerdictEnter},
		{skymeet.AccessTrusted, stranger, false, VerdictWait},
		{skymeet.AccessTrusted, contact, true, VerdictEnter},
		{skymeet.AccessTrusted, invited, false, VerdictEnter},
		{skymeet.AccessRestricted, stranger, false, VerdictRefuse},
		{skymeet.AccessRestricted, contact, true, VerdictRefuse},
		{skymeet.AccessRestricted, invited, false, VerdictEnter},
	}
	for _, c := range cases {
		r, _ := newRoom(c.access, invited)
		if got, _ := r.Decide(c.who, c.trusted); got != c.want {
			t.Errorf("%s, trusted %v: got %v want %v", c.access, c.trusted, got, c.want)
		}
	}
}

func TestHostAlwaysEnters(t *testing.T) {
	for _, a := range []skymeet.AccessMode{skymeet.AccessOpen, skymeet.AccessTrusted, skymeet.AccessRestricted} {
		r, host := newRoom(a)
		r.Settings.Locked = true
		if v, _ := r.Decide(host, false); v != VerdictEnter {
			t.Fatalf("%s locked: the host got %v", a, v)
		}
		if p, _ := r.Enter(host, "Host", false); p.Role != skymeet.RoleHost {
			t.Fatalf("the host entered as %s", p.Role)
		}
	}
}

func TestLockedRefusesNewPeople(t *testing.T) {
	r, _ := newRoom(skymeet.AccessOpen)
	r.Settings.Locked = true
	if v, reason := r.Decide(pk(), true); v != VerdictRefuse || reason != ReasonLocked {
		t.Fatalf("locked room: %v %q", v, reason)
	}
}

func TestRemovedMustAskAgainAndBannedIsRefused(t *testing.T) {
	for _, ban := range []bool{false, true} {
		r, _ := newRoom(skymeet.AccessOpen)
		who := pk()
		p, _ := r.Enter(who, "Bob", false)
		if _, err := r.Remove(p.ID, ban); err != nil {
			t.Fatal(err)
		}
		v, _ := r.Decide(who, true)
		if ban && v != VerdictRefuse {
			t.Fatalf("a banned key got %v", v)
		}
		if !ban && v != VerdictWait {
			t.Fatalf("a removed key in an open room got %v, want to wait", v)
		}
		if !ban {
			q, _ := r.Wait(who, "Bob", false)
			if _, _, err := r.Admit(q.ID); err != nil {
				t.Fatal(err)
			}
			if r.MemberByPK(who) == nil {
				t.Fatal("an admitted key is not in the room")
			}
			if q.ID == p.ID {
				t.Fatal("a participant ID was reused")
			}
		}
	}
}

func TestHostCannotBeRemoved(t *testing.T) {
	r, host := newRoom(skymeet.AccessOpen)
	p, _ := r.Enter(host, "Host", false)
	if _, err := r.Remove(p.ID, true); err != ErrHost {
		t.Fatalf("removing the host: %v", err)
	}
}

func TestPresentKeyIsRefusedAwayKeyMayReturn(t *testing.T) {
	r, _ := newRoom(skymeet.AccessOpen)
	who := pk()
	p, _ := r.Enter(who, "Ann", false)
	if v, reason := r.Decide(who, false); v != VerdictRefuse || reason != ReasonPresent {
		t.Fatalf("second entry while present: %v %q", v, reason)
	}
	r.SetAway(p.ID, time.Now())
	if v, _ := r.Decide(who, false); v != VerdictEnter {
		t.Fatalf("entry while away: %v", v)
	}
}

func TestResume(t *testing.T) {
	r, _ := newRoom(skymeet.AccessOpen)
	who := pk()
	p, _ := r.Enter(who, "Ann", false)
	old := p.Resume
	r.SetAway(p.ID, time.Now())
	if r.Resume(who, "wrong") != nil || r.Resume(pk(), old) != nil || r.Resume(who, "") != nil {
		t.Fatal("a resume with a wrong token or key was accepted")
	}
	q := r.Resume(who, old)
	if q == nil || q.ID != p.ID || q.Away {
		t.Fatalf("resume: %+v", q)
	}
	if q.Resume == old {
		t.Fatal("the resume token was not replaced")
	}
}

func TestLobbyOrderCapAndDeny(t *testing.T) {
	r, _ := newRoom(skymeet.AccessTrusted)
	var first *Participant
	for i := 0; i < LobbyMax; i++ {
		who := pk()
		if v, _ := r.Decide(who, false); v != VerdictWait {
			t.Fatalf("knock %d: %v", i, v)
		}
		p, pos := r.Wait(who, "x", false)
		if pos != i+1 {
			t.Fatalf("position %d, want %d", pos, i+1)
		}
		if first == nil {
			first = p
		}
	}
	if v, reason := r.Decide(pk(), false); v != VerdictRefuse || reason != ReasonLobbyFull {
		t.Fatalf("a full lobby gave %v %q", v, reason)
	}
	if again, pos := r.Wait(first.PK, "x", false); again.ID != first.ID || pos != 1 {
		t.Fatal("asking twice gave a new place")
	}
	if _, err := r.Deny(first.ID); err != nil {
		t.Fatal(err)
	}
	if len(r.Lobby()) != LobbyMax-1 {
		t.Fatalf("lobby has %d after a deny", len(r.Lobby()))
	}
	if _, _, err := r.Admit(first.ID); err != ErrNotFound {
		t.Fatalf("admitting a denied participant: %v", err)
	}
}

func TestMembersInJoinOrder(t *testing.T) {
	r, host := newRoom(skymeet.AccessOpen)
	r.Enter(host, "Host", false)
	for i := 0; i < 5; i++ {
		r.Enter(pk(), "p", false)
	}
	m := r.Members()
	for i := 1; i < len(m); i++ {
		if m[i].Participant <= m[i-1].Participant {
			t.Fatal("members are not in join order")
		}
	}
	if r.Present() != 6 {
		t.Fatalf("present %d", r.Present())
	}
}

func TestFreshPlaceReturnsTheFormerOne(t *testing.T) {
	r, _ := newRoom(skymeet.AccessTrusted)
	who := pk()
	old, _ := r.Enter(who, "Ann", false)
	r.SetAway(old.ID, time.Now())
	if _, former := r.Enter(who, "Ann", false); former == nil || former.ID != old.ID {
		t.Fatalf("Enter gave up %v, want the away place %d", former, old.ID)
	}

	again := r.MemberByPK(who)
	r.SetAway(again.ID, time.Now())
	waiting, _ := r.Wait(who, "Ann", false)
	p, former, err := r.Admit(waiting.ID)
	if err != nil || former == nil || former.ID != again.ID || p.ID == again.ID {
		t.Fatalf("Admit: %v, former %v, want the away place %d", err, former, again.ID)
	}
	if len(r.Members()) != 1 {
		t.Fatalf("%d members, want one Ann", len(r.Members()))
	}
}
