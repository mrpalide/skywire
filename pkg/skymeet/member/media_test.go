package member_test

import (
	"bytes"
	"context"
	"net"
	"sync"
	"testing"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skyenv"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/control"
	"github.com/skycoin/skywire/pkg/skymeet/frame"
	"github.com/skycoin/skywire/pkg/skymeet/host"
	"github.com/skycoin/skywire/pkg/skymeet/member"
	"github.com/skycoin/skywire/pkg/skymeet/seal"
)

// heard collects the frames one participant receives.
type heard struct {
	mu   sync.Mutex
	from map[skymeet.ParticipantID][][]byte
}

func (h *heard) frame(hd frame.Header, p []byte) {
	h.mu.Lock()
	h.from[hd.Sender] = append(h.from[hd.Sender], p)
	h.mu.Unlock()
}

func (h *heard) count(id skymeet.ParticipantID) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.from[id])
}

func (h *heard) first(id skymeet.ParticipantID) []byte {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.from[id]) == 0 {
		return nil
	}
	return h.from[id][0]
}

func (r *rig) joinMedia(pk cipher.PubKey, name string, inv skymeet.Invite) (*member.Session, *heard) {
	r.t.Helper()
	h := &heard{from: map[skymeet.ParticipantID][][]byte{}}
	cfg := member.Config{Self: pk, Name: name, Dial: r.dialer(pk), ResumeWindow: 2 * time.Second, PingEvery: time.Second, Media: true, OnFrame: h.frame}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	s, err := member.SessionJoin(ctx, cfg, inv)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(s.Leave)
	eventually(r.t, name+"'s media conn", func() bool { return s.Snapshot().Media })
	return s, h
}

func voice(level uint8) frame.Header {
	return frame.Header{Kind: frame.KindMic, Flags: frame.FlagVoice, Level: level}
}

func TestAudioReachesTheOthers(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, err := r.rooms.RoomOpen(host.RoomOptions{Access: skymeet.AccessOpen})
	if err != nil {
		t.Fatal(err)
	}
	a, ha := r.joinMedia(r.hostPK, "Host", inv)
	b, hb := r.joinMedia(newPK(), "Bob", inv)
	c, hc := r.joinMedia(newPK(), "Cid", inv)
	eventually(t, "everyone to see three", func() bool { return len(a.Snapshot().Roster) == 3 && len(b.Snapshot().Roster) == 3 })
	for i := 0; i < 10; i++ {
		if err := b.Publish(voice(80), []byte("bob says hi")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	bob := b.Snapshot().Me
	eventually(t, "Bob's voice at the others", func() bool { return ha.count(bob) == 10 && hc.count(bob) == 10 })
	if !bytes.Equal(hc.first(bob), []byte("bob says hi")) {
		t.Fatalf("Cid heard %q", hc.first(bob))
	}
	time.Sleep(50 * time.Millisecond)
	if hb.count(bob) != 0 {
		t.Fatal("Bob heard himself")
	}
	if c.FramesDropped() != 0 {
		t.Fatalf("Cid dropped %d frames", c.FramesDropped())
	}
	sent, _ := b.FrameTimes()
	_, heardByCid := c.FrameTimes()
	d := member.FrameDelays(sent, heardByCid, 0)
	if len(sent) != 10 || len(d) != 10 || d[0] < 0 || d[9] > 5000 {
		t.Fatalf("frame times: %d sent, delays %v", len(sent), d)
	}
}

func TestMutedSendsNothing(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, _ := r.rooms.RoomOpen(host.RoomOptions{Access: skymeet.AccessOpen}) //nolint:errcheck
	a, ha := r.joinMedia(r.hostPK, "Host", inv)
	b, _ := r.joinMedia(newPK(), "Bob", inv)
	bob := b.Snapshot().Me
	if err := b.SetMuted(true); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 5; i++ {
		if err := b.Publish(voice(90), []byte("muted")); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the host to see Bob muted", func() bool {
		for _, m := range a.Snapshot().Roster {
			if m.Participant == bob {
				return m.Muted
			}
		}
		return false
	})
	time.Sleep(100 * time.Millisecond)
	if ha.count(bob) != 0 {
		t.Fatalf("a muted participant was heard %d times", ha.count(bob))
	}
	if err := b.SetMuted(false); err != nil {
		t.Fatal(err)
	}
	if err := b.Publish(voice(90), []byte("back")); err != nil {
		t.Fatal(err)
	}
	eventually(t, "Bob heard after unmuting", func() bool { return ha.count(bob) == 1 })
}

// rawMedia opens a media conn by hand with the given token.
func rawMedia(t *testing.T, r *rig, pk cipher.PubKey, inv skymeet.Invite, id skymeet.ParticipantID, tok string) (control.Received, func(frame.Header, []byte, seal.EpochKey)) {
	t.Helper()
	conn, err := r.dialer(pk)(context.Background(), r.hostPK, skyenv.SkymeetMediaPort)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() }) //nolint:errcheck,gosec
	if err := control.MessageWrite(conn, control.MediaHello{Room: inv.Room, Participant: id, Token: tok}); err != nil {
		t.Fatal(err)
	}
	ans, err := control.MessageRead(conn)
	if err != nil {
		t.Fatal(err)
	}
	send := func(h frame.Header, p []byte, key seal.EpochKey) {
		box, err := seal.BoxNew(key, pk, h.Sender)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := box.Seal(h, p)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Write(raw); err != nil {
			t.Fatal(err)
		}
	}
	return ans, send
}

func TestMediaNeedsTheResumeToken(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, _ := r.rooms.RoomOpen(host.RoomOptions{Access: skymeet.AccessOpen}) //nolint:errcheck
	r.joinMedia(r.hostPK, "Host", inv)
	eve := newPK()
	conn, err := r.dialer(eve)(context.Background(), r.hostPK, skyenv.SkymeetControlPort)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck
	if w := rawEnter(t, conn, inv, eve, "Eve"); w.Kind != control.KindWelcome {
		t.Fatal(w.Kind)
	}
	if ans, _ := rawMedia(t, r, eve, inv, 2, "not the token"); ans.Kind != control.KindDenied {
		t.Fatalf("a wrong token got %s", ans.Kind)
	}
	if ans, _ := rawMedia(t, r, newPK(), inv, 1, "whatever"); ans.Kind != control.KindDenied {
		t.Fatalf("someone else's participant ID got %s", ans.Kind)
	}
}

func TestForgedSenderAndWrongKeyAreDropped(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, _ := r.rooms.RoomOpen(host.RoomOptions{Access: skymeet.AccessOpen}) //nolint:errcheck
	a, ha := r.joinMedia(r.hostPK, "Host", inv)
	host1 := a.Snapshot().Me

	eve := newPK()
	conn, err := r.dialer(eve)(context.Background(), r.hostPK, skyenv.SkymeetControlPort)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close() //nolint:errcheck
	w := rawEnter(t, conn, inv, eve, "Eve")
	var welcome control.Welcome
	if w.Kind != control.KindWelcome || w.Decode(&welcome) != nil {
		t.Fatal("Eve was not let in")
	}
	go func() { // keep the control conn drained
		for {
			if _, err := control.MessageRead(conn); err != nil {
				return
			}
		}
	}()
	var key seal.EpochKey
	copy(key[:], welcome.Key)
	ans, send := rawMedia(t, r, eve, inv, welcome.Participant, welcome.Resume)
	if ans.Kind != control.KindMediaReady {
		t.Fatalf("Eve's media hello got %s", ans.Kind)
	}
	eventually(t, "the host to see Eve", func() bool { return len(a.Snapshot().Roster) == 2 })

	// Claiming to be the host: the host's forwarder drops it.
	forged := voice(100)
	forged.Sender, forged.Epoch, forged.Fragments = host1, welcome.Epoch, 1
	send(forged, []byte("I am the host"), key)
	eventually(t, "the forged frame to be counted", func() bool {
		_, _, wrong, _ := r.rooms.ForwardStats(inv.Room)
		return wrong == 1
	})

	// Her own ID but another key: forwarded, and the receiver cannot open it.
	other, _ := seal.EpochKeyNew() //nolint:errcheck
	own := voice(100)
	own.Sender, own.Epoch, own.Fragments = welcome.Participant, welcome.Epoch, 1
	send(own, []byte("sealed under a key the room does not use"), other)
	eventually(t, "the host to drop the frame that does not open", func() bool { return a.FramesDropped() == 1 })

	// And the right key opens.
	own.Number = 1
	send(own, []byte("hello"), key)
	eventually(t, "Eve heard", func() bool { return ha.count(welcome.Participant) == 1 })
}

// tapConn keeps every byte that crosses a conn, as a capture on the wire would.
type tapConn struct {
	net.Conn
	mu   sync.Mutex
	seen bytes.Buffer
}

func (c *tapConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	c.mu.Lock()
	c.seen.Write(p[:n])
	c.mu.Unlock()
	return n, err
}

func (c *tapConn) Write(p []byte) (int, error) {
	c.mu.Lock()
	c.seen.Write(p)
	c.mu.Unlock()
	return c.Conn.Write(p)
}

func (c *tapConn) captured() []byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]byte(nil), c.seen.Bytes()...)
}

func TestMediaConnCarriesNoPlainAudio(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, err := r.rooms.RoomOpen(host.RoomOptions{Access: skymeet.AccessOpen})
	if err != nil {
		t.Fatal(err)
	}
	r.joinMedia(r.hostPK, "Host", inv)
	var mu sync.Mutex
	taps := map[cipher.PubKey]*tapConn{}
	join := func(name string) (*member.Session, *heard, cipher.PubKey) {
		pk := newPK()
		dial := r.dialer(pk)
		h := &heard{from: map[skymeet.ParticipantID][][]byte{}}
		cfg := member.Config{Self: pk, Name: name, ResumeWindow: 2 * time.Second, PingEvery: time.Second, Media: true, OnFrame: h.frame,
			Dial: func(ctx context.Context, to cipher.PubKey, port uint16) (net.Conn, error) {
				c, err := dial(ctx, to, port)
				if err != nil || port != skyenv.SkymeetMediaPort {
					return c, err
				}
				tc := &tapConn{Conn: c}
				mu.Lock()
				taps[pk] = tc
				mu.Unlock()
				return tc, nil
			}}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		s, err := member.SessionJoin(ctx, cfg, inv)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Leave)
		eventually(t, name+"'s media conn", func() bool { return s.Snapshot().Media })
		return s, h, pk
	}
	b, _, bobPK := join("Bob")
	_, hc, cidPK := join("Cid")
	plain := []byte("an Opus packet the host must never see")
	for i := 0; i < 5; i++ {
		if err := b.Publish(voice(80), plain); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	bob := b.Snapshot().Me
	eventually(t, "Cid hears Bob", func() bool { return hc.count(bob) == 5 })
	if !bytes.Equal(hc.first(bob), plain) {
		t.Fatalf("Cid heard %q", hc.first(bob))
	}
	mu.Lock()
	defer mu.Unlock()
	for name, pk := range map[string]cipher.PubKey{"Bob's": bobPK, "Cid's": cidPK} {
		c := taps[pk].captured()
		if len(c) < 5*len(plain) {
			t.Fatalf("%s media conn carried only %d bytes", name, len(c))
		}
		if bytes.Contains(c, plain) || bytes.Contains(c, plain[:16]) {
			t.Fatalf("%s media conn carries the audio in the clear", name)
		}
	}
}

// rosterOf returns the members s sees with key pk.
func rosterOf(s *member.Session, pk cipher.PubKey) []skymeet.Member {
	var out []skymeet.Member
	for _, m := range s.Snapshot().Roster {
		if m.PublicKey == pk {
			out = append(out, m)
		}
	}
	return out
}

func TestAwayHearsNothingAndMediaComesBack(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, err := r.rooms.RoomOpen(host.RoomOptions{Access: skymeet.AccessOpen})
	if err != nil {
		t.Fatal(err)
	}
	r.joinMedia(r.hostPK, "Host", inv)
	b, _ := r.joinMedia(newPK(), "Bob", inv)
	cidPK := newPK()
	_, hc := r.joinMedia(cidPK, "Cid", inv)
	bob := b.Snapshot().Me
	r.setOffline(cidPK, true)
	r.cut(cidPK)
	eventually(t, "Bob to see Cid away", func() bool {
		c := rosterOf(b, cidPK)
		return len(c) == 1 && c[0].Away
	})
	for i := 0; i < 5; i++ {
		if err := b.Publish(voice(80), []byte("while Cid is away")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if n := hc.count(bob); n != 0 {
		t.Fatalf("Cid heard %d frames while away", n)
	}
	r.setOffline(cidPK, false)
	eventually(t, "Cid to hear Bob again after resuming", func() bool {
		_ = b.Publish(voice(80), []byte("welcome back")) //nolint:errcheck
		time.Sleep(20 * time.Millisecond)
		return hc.count(bob) > 0
	})
}

func TestRemovedHearsNothing(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, err := r.rooms.RoomOpen(host.RoomOptions{Access: skymeet.AccessOpen})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := r.joinMedia(r.hostPK, "Host", inv)
	b, _ := r.joinMedia(newPK(), "Bob", inv)
	c, hc := r.joinMedia(newPK(), "Cid", inv)
	if err := a.Remove(c.Snapshot().Me, false); err != nil {
		t.Fatal(err)
	}
	eventually(t, "Cid to be out", func() bool { return c.Snapshot().State == member.StateEnded })
	for i := 0; i < 5; i++ {
		_ = b.Publish(voice(80), []byte("after Cid left")) //nolint:errcheck
		time.Sleep(20 * time.Millisecond)
	}
	time.Sleep(100 * time.Millisecond)
	if n := hc.count(b.Snapshot().Me); n != 0 {
		t.Fatalf("a removed participant heard %d frames", n)
	}
}

func TestJoiningAfreshEndsTheOldPlace(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, err := r.rooms.RoomOpen(host.RoomOptions{Access: skymeet.AccessOpen})
	if err != nil {
		t.Fatal(err)
	}
	r.joinMedia(r.hostPK, "Host", inv)
	b, _ := r.joinMedia(newPK(), "Bob", inv)
	cidPK := newPK()
	c1, _ := r.joinMedia(cidPK, "Cid", inv)
	old := c1.Snapshot().Me
	r.setOffline(cidPK, true)
	r.cut(cidPK)
	eventually(t, "Bob to see Cid away", func() bool {
		c := rosterOf(b, cidPK)
		return len(c) == 1 && c[0].Away
	})
	c1.Leave() // gives up locally; the host still keeps the place
	r.setOffline(cidPK, false)
	c2, hc := r.joinMedia(cidPK, "Cid", inv)
	if c2.Snapshot().Me == old {
		t.Fatal("a fresh join got the old participant number")
	}
	eventually(t, "Bob to see one Cid, not away", func() bool {
		c := rosterOf(b, cidPK)
		return len(c) == 1 && !c[0].Away && c[0].Participant == c2.Snapshot().Me
	})
	bob := b.Snapshot().Me
	eventually(t, "the new Cid to hear Bob", func() bool {
		_ = b.Publish(voice(80), []byte("hello again")) //nolint:errcheck
		time.Sleep(20 * time.Millisecond)
		return hc.count(bob) > 0
	})
}

func TestJoiningMutedTellsTheRoom(t *testing.T) {
	r := newRig(t, host.Config{})
	inv, err := r.rooms.RoomOpen(host.RoomOptions{Access: skymeet.AccessOpen})
	if err != nil {
		t.Fatal(err)
	}
	a, ha := r.joinMedia(r.hostPK, "Host", inv)
	bobPK := newPK()
	cfg := member.Config{Self: bobPK, Name: "Bob", Dial: r.dialer(bobPK), ResumeWindow: 2 * time.Second, PingEvery: time.Second, Media: true, Muted: true}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := member.SessionJoin(ctx, cfg, inv)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(b.Leave)
	eventually(t, "the host to see Bob muted", func() bool {
		m := rosterOf(a, bobPK)
		return len(m) == 1 && m[0].Muted
	})
	eventually(t, "Bob's media conn", func() bool { return b.Snapshot().Media })
	_ = b.Publish(voice(90), []byte("muted from the start")) //nolint:errcheck
	time.Sleep(100 * time.Millisecond)
	if n := ha.count(b.Snapshot().Me); n != 0 {
		t.Fatalf("the host heard %d frames from someone who joined muted", n)
	}
}

func TestAdmittedAfreshEndsTheOldPlace(t *testing.T) {
	r := newRig(t, host.Config{})
	cidPK, bobPK := newPK(), newPK()
	inv, a := r.open(skymeet.AccessTrusted, cidPK)
	c, err := r.join(cidPK, "Cid", inv)
	if err != nil {
		t.Fatal(err)
	}
	admit := func() *member.Session {
		s, err := r.join(bobPK, "Bob", inv)
		if err != nil {
			t.Fatal(err)
		}
		eventually(t, "Bob in the host's lobby", func() bool { return len(a.Snapshot().Lobby) == 1 })
		if err := a.Admit(a.Snapshot().Lobby[0].Participant); err != nil {
			t.Fatal(err)
		}
		eventually(t, "Bob let in", func() bool { return s.Snapshot().State == member.StateJoined })
		return s
	}
	b1 := admit()
	r.setOffline(bobPK, true)
	r.cut(bobPK)
	eventually(t, "the host to see Bob away", func() bool {
		m := rosterOf(a, bobPK)
		return len(m) == 1 && m[0].Away
	})
	b1.Leave() // gives up locally; the host still keeps the place
	r.setOffline(bobPK, false)
	b2 := admit()
	for name, s := range map[string]*member.Session{"the host": a, "Cid": c, "Bob": b2} {
		eventually(t, name+" to see one Bob, not away", func() bool {
			m := rosterOf(s, bobPK)
			return len(m) == 1 && !m[0].Away && m[0].Participant == b2.Snapshot().Me
		})
	}
}
