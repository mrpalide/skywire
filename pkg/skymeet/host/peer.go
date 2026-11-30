// Package host pkg/skymeet/host/peer.go c3-app-meet
package host

import (
	"net"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/control"
)

// peerQueue is how many messages may wait for a slow conn before it is dropped.
const peerQueue = 128

// finalGrace is how long a final message waits for the peer to close first.
// On a skywire route group a close can overtake the last frame.
const finalGrace = 3 * time.Second

const writeTimeout = 10 * time.Second

// peer is one control conn on the host side. The host's lock guards id and member.
type peer struct {
	id     skymeet.ParticipantID
	pk     cipher.PubKey
	conn   net.Conn
	member bool

	out      chan []byte
	quit     chan struct{}
	quitOnce sync.Once
	// wmu keeps the writer and a final message from interleaving.
	wmu      sync.Mutex
	reading  atomic.Bool
	readDone chan struct{}
}

func peerStart(conn net.Conn, pk cipher.PubKey) *peer {
	p := &peer{pk: pk, conn: conn, out: make(chan []byte, peerQueue), quit: make(chan struct{}), readDone: make(chan struct{})}
	go p.writeLoop()
	return p
}

func (p *peer) writeLoop() {
	for {
		select {
		case b := <-p.out:
			p.wmu.Lock()
			_ = p.conn.SetWriteDeadline(time.Now().Add(writeTimeout)) //nolint:errcheck
			_, err := p.conn.Write(b)
			p.wmu.Unlock()
			if err != nil {
				p.close()
				return
			}
		case <-p.quit:
			return
		}
	}
}

// send queues m. A conn too slow to drain its queue is closed.
func (p *peer) send(m control.Message) {
	b, err := control.MessageEncode(m)
	if err != nil {
		return
	}
	select {
	case <-p.quit:
		return
	default:
	}
	select {
	case p.out <- b:
	default:
		p.close()
	}
}

func (p *peer) stopWriter() { p.quitOnce.Do(func() { close(p.quit) }) }

// close drops the conn at once.
func (p *peer) close() {
	p.stopWriter()
	_ = p.conn.Close() //nolint:errcheck
}

// sendFinal writes m after what is queued may be lost, then waits for the
// peer to close, up to finalGrace, and closes.
func (p *peer) sendFinal(m control.Message) {
	p.stopWriter()
	if b, err := control.MessageEncode(m); err == nil {
		p.wmu.Lock()
		_ = p.conn.SetWriteDeadline(time.Now().Add(writeTimeout)) //nolint:errcheck
		_, err = p.conn.Write(b)
		p.wmu.Unlock()
		if err == nil {
			p.awaitPeerClose()
		}
	}
	_ = p.conn.Close() //nolint:errcheck
}

func (p *peer) awaitPeerClose() {
	if p.reading.Load() {
		select {
		case <-p.readDone:
		case <-time.After(finalGrace):
		}
		return
	}
	_ = p.conn.SetReadDeadline(time.Now().Add(finalGrace)) //nolint:errcheck
	var buf [512]byte
	for {
		if _, err := p.conn.Read(buf[:]); err != nil {
			return
		}
	}
}
