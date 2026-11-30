package meetbot

import (
	"context"
	"errors"
	"net"
	"sync"
	"testing"
	"time"

	gopus "github.com/thesyncim/gopus"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skyenv"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/frame"
	"github.com/skycoin/skywire/pkg/skymeet/host"
	"github.com/skycoin/skywire/pkg/skymeet/member"
)

func dialer(ctx context.Context, rooms *host.Rooms, hostPK, self cipher.PubKey) member.Dialer {
	return func(_ context.Context, h cipher.PubKey, port uint16) (net.Conn, error) {
		if h != hostPK {
			return nil, errors.New("unreachable")
		}
		a, b := net.Pipe()
		if port == skyenv.SkymeetMediaPort {
			go rooms.MediaServe(ctx, b, self)
		} else {
			go rooms.Serve(ctx, b, self)
		}
		return a, nil
	}
}

func TestLevel(t *testing.T) {
	cases := map[float64]uint8{0: 0, 1: 127, 0.1: 107, 1e-9: 0, 2: 127}
	for rms, want := range cases {
		if got := Level(rms); got != want {
			t.Errorf("Level(%g) = %d, want %d", rms, got, want)
		}
	}
}

// Five bots speak at once. A listener hears real Opus, from three of them at a time.
func TestBotsSpeakOpusAndOnlyThreeAreHeard(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	hostPK, _ := cipher.GenerateKeyPair()
	rooms := host.RoomsNew(host.Config{Self: hostPK})
	defer rooms.Close()
	inv, err := rooms.RoomOpen(host.RoomOptions{Access: skymeet.AccessOpen})
	if err != nil {
		t.Fatal(err)
	}

	dec, err := gopus.NewDecoder(gopus.DecoderConfig{SampleRate: SampleRate, Channels: 1})
	if err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	from := map[skymeet.ParticipantID]int{}
	decoded := 0
	listener := member.Config{Self: hostPK, Name: "Host", Dial: dialer(ctx, rooms, hostPK, hostPK), Media: true,
		OnFrame: func(h frame.Header, p []byte) {
			mu.Lock()
			defer mu.Unlock()
			from[h.Sender]++
			pcm := make([]int16, frameLen)
			if n, err := dec.DecodeInt16(p, pcm); err == nil && n == frameLen {
				decoded++
			}
		}}
	ls, err := member.SessionJoin(ctx, listener, inv)
	if err != nil {
		t.Fatal(err)
	}
	defer ls.Leave()

	bots := make([]*Bot, 5)
	for i := range bots {
		pk, _ := cipher.GenerateKeyPair()
		amp := 0.05 * float64(i+1) // the last three are the loudest
		b, err := BotRun(ctx, pk, inv, Options{Name: "Bot", Tone: 220 * float64(i+1), Amplitude: amp, Dial: dialer(ctx, rooms, hostPK, pk)})
		if err != nil {
			t.Fatal(err)
		}
		bots[i] = b
	}
	time.Sleep(1500 * time.Millisecond)
	cancel()

	mu.Lock()
	defer mu.Unlock()
	for i, b := range bots {
		id := b.Session.Snapshot().Me
		if b.Sent.Load() < 40 {
			t.Errorf("bot %d sent only %d frames", i, b.Sent.Load())
		}
		heard := from[id]
		if i >= 2 && heard < 30 {
			t.Errorf("loud bot %d was heard %d times", i, heard)
		}
		if i < 2 && heard > 25 {
			t.Errorf("quiet bot %d was heard %d times", i, heard)
		}
	}
	if decoded < 90 {
		t.Errorf("only %d frames decoded as Opus", decoded)
	}
}
