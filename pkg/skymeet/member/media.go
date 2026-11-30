// Package member pkg/skymeet/member/media.go c3-app-meet
package member

import (
	"context"
	"errors"
	"fmt"
	"net"
	"time"

	"github.com/skycoin/skywire/pkg/skyenv"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/control"
	"github.com/skycoin/skywire/pkg/skymeet/frame"
	"github.com/skycoin/skywire/pkg/skymeet/seal"
	"github.com/skycoin/skywire/pkg/skymeet/sfu"
)

// ErrNoMedia is returned by Publish while the media conn is down.
var ErrNoMedia = errors.New("the media conn to the host is not up")

// keysKept is how many epochs a session can still open frames of.
const keysKept = 2

type boxID struct {
	epoch  uint8
	sender skymeet.ParticipantID
}

type counterID struct {
	kind  frame.Kind
	track uint8
	layer uint8
}

// deadlineWriter gives every write a deadline, so a stuck conn ends the send queue.
type deadlineWriter struct{ c net.Conn }

func (d deadlineWriter) Write(b []byte) (int, error) {
	_ = d.c.SetWriteDeadline(time.Now().Add(5 * time.Second)) //nolint:errcheck
	return d.c.Write(b)
}

// keyAddLocked keeps an epoch key and forgets the oldest past keysKept.
func (s *Session) keyAddLocked(epoch uint8, key []byte) {
	var k seal.EpochKey
	if len(key) != len(k) {
		return
	}
	copy(k[:], key)
	s.keys[epoch] = k
	s.epoch = epoch
	for e := range s.keys {
		if epoch-e >= keysKept { // uint8 wraps, as epochs do
			delete(s.keys, e)
			for id := range s.boxes {
				if id.epoch == e {
					delete(s.boxes, id)
				}
			}
		}
	}
}

// boxLocked returns the box for a sender in an epoch.
func (s *Session) boxLocked(epoch uint8, sender skymeet.ParticipantID) (*seal.Box, error) {
	id := boxID{epoch, sender}
	if b := s.boxes[id]; b != nil {
		return b, nil
	}
	key, ok := s.keys[epoch]
	if !ok {
		return nil, fmt.Errorf("no key for epoch %d", epoch)
	}
	m, ok := s.roster[sender]
	if !ok {
		return nil, fmt.Errorf("no participant %d", sender)
	}
	b, err := seal.BoxNew(key, m.PublicKey, sender)
	if err != nil {
		return nil, err
	}
	s.boxes[id] = b
	return b, nil
}

func (s *Session) wakeMedia() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// mediaLoop keeps a media conn to the host while the session is in the room.
func (s *Session) mediaLoop() {
	defer s.mediaClose(nil)
	for {
		s.mu.Lock()
		state, me, tok := s.state, s.me, s.resume
		s.mu.Unlock()
		if state == StateEnded {
			return
		}
		if state != StateJoined {
			if !s.mediaWait(time.Second) {
				return
			}
			continue
		}
		conn, err := s.mediaDial(me, tok)
		if err != nil {
			s.cfg.Log.WithError(err).Debug("SkyMeet: media conn failed")
			if !s.mediaWait(2 * time.Second) {
				return
			}
			continue
		}
		s.mu.Lock()
		s.media, s.sendQ = conn, sfu.SendQueueNew(deadlineWriter{conn})
		s.mu.Unlock()
		s.changed()
		s.mediaRead(conn)
		s.mediaClose(conn)
		s.changed()
		if !s.mediaWait(time.Second) {
			return
		}
	}
}

// mediaWait waits for a wake, the timeout or the end. It returns false at the end.
func (s *Session) mediaWait(d time.Duration) bool {
	select {
	case <-s.ctx.Done():
		return false
	case <-s.wake:
	case <-time.After(d):
	}
	return true
}

func (s *Session) mediaDial(me skymeet.ParticipantID, tok string) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(s.ctx, 30*time.Second)
	defer cancel()
	conn, err := s.cfg.Dial(ctx, s.inv.Host, skyenv.SkymeetMediaPort)
	if err != nil {
		return nil, err
	}
	_ = conn.SetDeadline(time.Now().Add(15 * time.Second)) //nolint:errcheck
	if err := control.MessageWrite(conn, control.MediaHello{Room: s.inv.Room, Participant: me, Token: tok}); err != nil {
		_ = conn.Close() //nolint:errcheck
		return nil, err
	}
	r, err := control.MessageRead(conn)
	if err != nil || r.Kind != control.KindMediaReady {
		_ = conn.Close() //nolint:errcheck
		if err == nil {
			err = fmt.Errorf("the host answered the media hello with %s", r.Kind)
		}
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{}) //nolint:errcheck
	return conn, nil
}

func (s *Session) mediaRead(conn net.Conn) {
	for {
		h, raw, err := frame.Read(conn)
		if err != nil {
			return
		}
		s.mu.Lock()
		box, err := s.boxLocked(h.Epoch, h.Sender)
		s.mu.Unlock()
		var plain []byte
		if err == nil {
			plain, err = box.Open(raw)
		}
		if err != nil {
			s.mu.Lock()
			s.dropped++
			s.mu.Unlock()
			continue
		}
		if h.Kind == frame.KindMic {
			s.mu.Lock()
			s.heardTimes.add(h.Sender, h.Number)
			s.mu.Unlock()
		}
		if s.cfg.OnFrame != nil {
			s.cfg.OnFrame(h, plain)
		}
	}
}

// mediaClose drops the media conn, or only conn when given.
func (s *Session) mediaClose(conn net.Conn) {
	s.mu.Lock()
	if conn != nil && s.media != conn {
		s.mu.Unlock()
		_ = conn.Close() //nolint:errcheck
		return
	}
	c, q := s.media, s.sendQ
	s.media, s.sendQ = nil, nil
	s.mu.Unlock()
	if q != nil {
		q.Close()
	}
	if c != nil {
		_ = c.Close() //nolint:errcheck
	}
}

// Publish seals and queues one frame of this participant's own media, filling
// sender, epoch and number. While muted it drops microphone frames.
func (s *Session) Publish(h frame.Header, payload []byte) error {
	s.mu.Lock()
	if s.state != StateJoined {
		s.mu.Unlock()
		return ErrNotJoined
	}
	if s.muted && h.Kind == frame.KindMic {
		s.mu.Unlock()
		return nil
	}
	q := s.sendQ
	if q == nil {
		s.mu.Unlock()
		return ErrNoMedia
	}
	box, err := s.ownBoxLocked()
	if err != nil {
		s.mu.Unlock()
		return err
	}
	ck := counterID{h.Kind, h.Track, h.Layer}
	h.Sender, h.Epoch, h.Number = s.me, s.epoch, s.counters[ck]
	s.counters[ck]++
	if h.Kind == frame.KindMic {
		s.sentTimes.add(s.me, h.Number)
	}
	s.mu.Unlock()
	if h.Fragments == 0 {
		h.Fragments, h.Flags = 1, h.Flags|frame.FlagLastFragment
	}
	raw, err := box.Seal(h, payload)
	if err != nil {
		return err
	}
	class := sfu.ClassVideoHigh
	switch {
	case h.Kind.Audio():
		class = sfu.ClassAudio
	case h.Kind == frame.KindScreen:
		class = sfu.ClassScreen
	case h.Layer>>4 == 0:
		class = sfu.ClassVideoLow
	}
	q.Push(class, raw)
	return nil
}

// ownBoxLocked is the box this participant seals with in the current epoch.
func (s *Session) ownBoxLocked() (*seal.Box, error) {
	id := boxID{s.epoch, s.me}
	if b := s.boxes[id]; b != nil {
		return b, nil
	}
	key, ok := s.keys[s.epoch]
	if !ok {
		return nil, fmt.Errorf("no key for epoch %d", s.epoch)
	}
	b, err := seal.BoxNew(key, s.cfg.Self, s.me)
	if err != nil {
		return nil, err
	}
	s.boxes[id] = b
	return b, nil
}

// SetMuted turns this participant's microphone frames off or on and tells the room.
func (s *Session) SetMuted(muted bool) error {
	s.mu.Lock()
	s.muted = muted
	s.mu.Unlock()
	s.changed()
	return s.send(control.StateSet{Muted: &muted})
}

// FramesDropped counts frames that arrived and did not open.
func (s *Session) FramesDropped() uint64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropped
}
