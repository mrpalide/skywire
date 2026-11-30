// Package host pkg/skymeet/host/media.go c3-app-meet
package host

import (
	"context"
	"crypto/subtle"
	"net"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/control"
	"github.com/skycoin/skywire/pkg/skymeet/frame"
	"github.com/skycoin/skywire/pkg/skymeet/sfu"
)

// mediaHelloTimeout bounds the wait for a media conn's hello.
const mediaHelloTimeout = 15 * time.Second

// mediaConn is one participant's media conn on the host.
type mediaConn struct {
	conn  net.Conn
	queue *sfu.SendQueue
}

// deadlineWriter gives every write a deadline, so a stuck receiver ends its
// own queue rather than holding a goroutine forever.
type deadlineWriter struct{ c net.Conn }

func (d deadlineWriter) Write(b []byte) (int, error) {
	_ = d.c.SetWriteDeadline(time.Now().Add(writeTimeout)) //nolint:errcheck
	return d.c.Write(b)
}

// MediaServe runs one media conn from pk until it closes. The first message
// names the room, the participant and its current resume token.
func (h *Rooms) MediaServe(ctx context.Context, conn net.Conn, pk cipher.PubKey) {
	_ = conn.SetDeadline(time.Now().Add(mediaHelloTimeout)) //nolint:errcheck
	r, err := control.MessageRead(conn)
	var hello control.MediaHello
	if err != nil || r.Kind != control.KindMediaHello || r.Decode(&hello) != nil {
		_ = conn.Close() //nolint:errcheck
		return
	}
	h.mu.Lock()
	hr := h.rooms[hello.Room]
	valid := func() bool {
		if hr == nil || hr.ended {
			return false
		}
		p := hr.room.Member(hello.Participant)
		return p != nil && !p.Away && p.PK == pk && subtle.ConstantTimeCompare([]byte(p.Resume), []byte(hello.Token)) == 1
	}()
	if !valid {
		h.mu.Unlock()
		_ = control.MessageWrite(conn, control.Denied{Reason: ReasonLink}) //nolint:errcheck
		_ = conn.Close()                                                   //nolint:errcheck
		return
	}
	if err := control.MessageWrite(conn, control.MediaReady{}); err != nil {
		h.mu.Unlock()
		_ = conn.Close() //nolint:errcheck
		return
	}
	_ = conn.SetDeadline(time.Time{}) //nolint:errcheck
	id := hello.Participant
	if old := hr.media[id]; old != nil {
		_ = old.conn.Close() //nolint:errcheck
	}
	mc := &mediaConn{conn: conn, queue: hr.fwd.ReceiverAdd(id, deadlineWriter{conn})}
	hr.media[id] = mc
	fwd := hr.fwd
	h.mu.Unlock()
	h.cfg.Log.WithField("room", hello.Room).WithField("participant", id).Info("SkyMeet: media conn up")

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() }) //nolint:errcheck
	defer stop()
	for {
		hd, raw, err := frame.Read(conn)
		if err != nil {
			break
		}
		fwd.Frame(id, hd, raw)
	}
	h.mu.Lock()
	if hr.media[id] == mc {
		delete(hr.media, id)
	}
	h.mu.Unlock()
	fwd.ReceiverRemove(id, mc.queue)
	_ = conn.Close() //nolint:errcheck
}

// mediaDropLocked closes the media conn of someone who left the room.
func (h *Rooms) mediaDropLocked(hr *hosted, id skymeet.ParticipantID) {
	if mc := hr.media[id]; mc != nil {
		delete(hr.media, id)
		hr.fwd.ReceiverRemove(id, mc.queue)
		_ = mc.conn.Close() //nolint:errcheck
	}
}

// ForwardStats reports what a room's forwarder did, for tests and statistics.
func (h *Rooms) ForwardStats(id skymeet.RoomID) (forwarded, notSpeaking, wrongSender uint64, ok bool) {
	h.mu.Lock()
	hr := h.rooms[id]
	h.mu.Unlock()
	if hr == nil {
		return 0, 0, 0, false
	}
	s := &hr.fwd.Stats
	return s.Forwarded.Load(), s.NotSpeaking.Load(), s.WrongSender.Load(), true
}
