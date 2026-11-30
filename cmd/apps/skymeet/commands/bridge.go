// Package commands cmd/apps/skymeet/commands/bridge.go c4-app-meet
//
// The media bridge between the UI and the core, playbook 3.11. The UI sends
// encoded frames to publish and gets opened frames back; the core seals and
// opens. One bridge at a time: a new one replaces the old.
package commands

import (
	"bufio"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"sync"

	"github.com/skycoin/skywire/pkg/skymeet/frame"
)

// Bridge message types, the first byte of each message.
const (
	bridgePublish = 1 // UI to core: header then encoded payload to publish
	bridgeFrame   = 2 // core to UI: header then opened payload
	bridgePing    = 7 // both ways: eight bytes of the sender's clock, echoed
)

// bridgeMessageMax bounds one bridge message.
const bridgeMessageMax = 1 + frame.HeaderSize + frame.PayloadMax

// rawUpgrade is the upgrade a desk page asks for over the desk's vnet stream,
// where a WebSocket cannot be opened. Messages are then a 4 byte length and the bytes.
const rawUpgrade = "skymeet-media"

// mediaBridge is the one UI the frames go to.
type mediaBridge struct {
	out  chan []byte
	done chan struct{}
	once sync.Once
}

func (b *mediaBridge) stop() { b.once.Do(func() { close(b.done) }) }

// deliverFrame passes an opened frame to the UI, or drops it when the UI is behind.
func (s *service) deliverFrame(h frame.Header, payload []byte) {
	s.mu.Lock()
	b := s.bridge
	s.mu.Unlock()
	if b == nil {
		return
	}
	msg := make([]byte, 0, 1+frame.HeaderSize+len(payload))
	msg = append(msg, bridgeFrame)
	msg = frame.HeaderAppend(msg, h)
	msg = append(msg, payload...)
	select {
	case b.out <- msg:
	default:
	}
}

// bridgeRun serves one bridge until read fails.
func (s *service) bridgeRun(read func() ([]byte, error), write func([]byte) error) {
	b := &mediaBridge{out: make(chan []byte, 512), done: make(chan struct{})}
	s.mu.Lock()
	old := s.bridge
	s.bridge = b
	s.mu.Unlock()
	if old != nil {
		old.stop()
	}
	go func() {
		for {
			select {
			case m := <-b.out:
				if write(m) != nil {
					b.stop()
					return
				}
			case <-b.done:
				return
			}
		}
	}()
	for {
		m, err := read()
		if err != nil {
			break
		}
		select {
		case <-b.done:
			return
		default:
		}
		s.bridgeHandle(b, m)
	}
	b.stop()
	s.mu.Lock()
	if s.bridge == b {
		s.bridge = nil
	}
	s.mu.Unlock()
}

func (s *service) bridgeHandle(b *mediaBridge, m []byte) {
	if len(m) == 0 {
		return
	}
	switch m[0] {
	case bridgePublish:
		if len(m) < 1+frame.HeaderSize {
			return
		}
		h, err := frame.HeaderParse(m[1:])
		if err != nil {
			return
		}
		if sess, err := s.current(); err == nil {
			_ = sess.Publish(h, m[1+frame.HeaderSize:]) //nolint:errcheck // a frame the core cannot send is dropped
		}
	case bridgePing:
		select {
		case b.out <- append([]byte(nil), m...):
		default:
		}
	}
}

// media serves GET /meet/media: a WebSocket for a browser tab, or the raw
// upgrade for a desk page.
func (s *service) media(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Upgrade") == rawUpgrade {
		s.mediaRaw(w, r)
		return
	}
	if !s.mediaWebSocket(w, r) {
		replyError(w, http.StatusUpgradeRequired, errors.New("the media bridge needs a WebSocket or the "+rawUpgrade+" upgrade"))
	}
}

func (s *service) mediaRaw(w http.ResponseWriter, _ *http.Request) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		replyError(w, http.StatusInternalServerError, errors.New("cannot take over the connection"))
		return
	}
	conn, rw, err := hj.Hijack()
	if err != nil {
		return
	}
	defer conn.Close() //nolint:errcheck
	if _, err := rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nUpgrade: " + rawUpgrade + "\r\nConnection: Upgrade\r\n\r\n"); err != nil {
		return
	}
	if err := rw.Flush(); err != nil {
		return
	}
	br := bufio.NewReader(rw)
	var wmu sync.Mutex
	s.bridgeRun(func() ([]byte, error) { return rawRead(br) }, func(m []byte) error {
		wmu.Lock()
		defer wmu.Unlock()
		b := binary.BigEndian.AppendUint32(make([]byte, 0, 4+len(m)), uint32(len(m))) //nolint:gosec // bounded by bridgeMessageMax
		_, err := conn.Write(append(b, m...))
		return err
	})
}

func rawRead(r io.Reader) ([]byte, error) {
	var lb [4]byte
	if _, err := io.ReadFull(r, lb[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(lb[:])
	if n > bridgeMessageMax {
		return nil, errors.New("bridge message too large")
	}
	m := make([]byte, n)
	_, err := io.ReadFull(r, m)
	return m, err
}
