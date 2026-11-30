package commands

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/skycoin/skywire/pkg/skymeet/frame"
)

// rawBridge opens the bridge the way a desk page does, over a plain stream.
func rawBridge(t *testing.T, v *visor) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", strings.TrimPrefix(v.srv.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() }) //nolint:errcheck,gosec
	if _, err := c.Write([]byte("GET /meet/media HTTP/1.1\r\nHost: skymeet\r\nUpgrade: " + rawUpgrade + "\r\nConnection: Upgrade\r\n\r\n")); err != nil {
		t.Fatal(err)
	}
	br := bufio.NewReader(c)
	res, err := http.ReadResponse(br, nil)
	if err != nil || res.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("raw upgrade: %v %v", res, err)
	}
	return c, br
}

func rawSend(t *testing.T, c net.Conn, m []byte) {
	t.Helper()
	b := binary.BigEndian.AppendUint32(nil, uint32(len(m))) //nolint:gosec // test messages are small
	if _, err := c.Write(append(b, m...)); err != nil {
		t.Fatal(err)
	}
}

func publishMessage(level uint8, payload string) []byte {
	m := []byte{bridgePublish}
	m = frame.HeaderAppend(m, frame.Header{Kind: frame.KindMic, Flags: frame.FlagVoice, Level: level})
	return append(m, payload...)
}

func TestBridgeCarriesAudioBothWays(t *testing.T) {
	vs := visors(t, 2)
	a, b := vs[0], vs[1]
	var st stateReply
	if code := call(t, a, "POST", "/meet/rooms", `{"access":"open","name":"Alice"}`, &st); code != 200 {
		t.Fatalf("create %d", code)
	}
	if code := call(t, b, "POST", "/meet/join", `{"link":"`+st.Link+`","name":"Bob"}`, nil); code != 200 {
		t.Fatalf("join %d", code)
	}
	waitFor(t, "both media conns", func() bool {
		var sa, sb stateReply
		call(t, a, "GET", "/meet/state", "", &sa)
		call(t, b, "GET", "/meet/state", "", &sb)
		return sa.Meeting.Media && sb.Meeting.Media && len(sb.Meeting.Roster) == 2
	})

	// Bob listens over a WebSocket, as a browser tab does.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, strings.Replace(b.srv.URL, "http", "ws", 1)+"/meet/media", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow() //nolint:errcheck

	// Alice speaks over the raw upgrade, as a desk page does.
	ac, ar := rawBridge(t, a)
	waitFor(t, "both bridges", func() bool {
		a.svc.mu.Lock()
		b.svc.mu.Lock()
		ok := a.svc.bridge != nil && b.svc.bridge != nil
		b.svc.mu.Unlock()
		a.svc.mu.Unlock()
		return ok
	})
	for i := 0; i < 5; i++ {
		rawSend(t, ac, publishMessage(90, "alice speaks"))
	}
	for got := 0; got < 5; {
		_, m, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("Bob's bridge: %v after %d frames", err, got)
		}
		if m[0] != bridgeFrame {
			continue
		}
		h, err := frame.HeaderParse(m[1:])
		if err != nil || h.Kind != frame.KindMic || !bytes.Equal(m[1+frame.HeaderSize:], []byte("alice speaks")) {
			t.Fatalf("Bob got %v %q %v", h, m[1+frame.HeaderSize:], err)
		}
		if h.Number != uint32(got) || h.Sender != st.Meeting.Me {
			t.Fatalf("frame %d came as number %d from %d", got, h.Number, h.Sender)
		}
		got++
	}

	// The ping comes back unchanged.
	ping := append([]byte{bridgePing}, 1, 2, 3, 4, 5, 6, 7, 8)
	rawSend(t, ac, ping)
	_ = ac.SetReadDeadline(time.Now().Add(5 * time.Second)) //nolint:errcheck
	for {
		m, err := rawRead(ar)
		if err != nil {
			t.Fatal(err)
		}
		if m[0] == bridgePing {
			if !bytes.Equal(m, ping) {
				t.Fatalf("ping came back as %v", m)
			}
			break
		}
	}

	// Muting through the API stops Alice's frames at the core.
	if code := call(t, a, "POST", "/meet/self", `{"muted":true}`, nil); code != 200 {
		t.Fatalf("mute %d", code)
	}
	rawSend(t, ac, publishMessage(90, "should not be heard"))
	rctx, rcancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer rcancel()
	for {
		_, m, err := ws.Read(rctx)
		if err != nil {
			break // nothing more came: good
		}
		if m[0] == bridgeFrame && bytes.Contains(m, []byte("should not be heard")) {
			t.Fatal("a muted participant was heard")
		}
	}
	var sb stateReply
	waitFor(t, "Bob to see Alice muted", func() bool {
		call(t, b, "GET", "/meet/state", "", &sb)
		for _, m := range sb.Meeting.Roster {
			if m.Participant == st.Meeting.Me {
				return m.Muted
			}
		}
		return false
	})
}
