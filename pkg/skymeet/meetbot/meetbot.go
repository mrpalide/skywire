// Package meetbot pkg/skymeet/meetbot/meetbot.go c3-app-meet
//
// A synthetic participant for tests and load, playbook section 8. A bot joins
// with its own key like anyone else, speaks a tone as real Opus, and counts
// what it hears. The host cannot tell it from a person.
package meetbot

import (
	"context"
	"errors"
	"math"
	"sync/atomic"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/logging"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/frame"
	"github.com/skycoin/skywire/pkg/skymeet/member"
)

// Audio framing, the same as SkyChat calls: 48 kHz mono, 20 ms frames.
const (
	SampleRate  = 48000
	FrameMillis = 20
	frameLen    = SampleRate / 1000 * FrameMillis
)

// ErrNoOpus is returned where the build has no Opus encoder, the browser build.
var ErrNoOpus = errors.New("this build has no Opus encoder for bots")

// Encoder turns one 20 ms frame of samples into a packet.
type Encoder interface {
	Encode(pcm []int16) ([]byte, error)
}

// Options describe one bot.
type Options struct {
	Name string
	// Tone is the pitch in Hz. Zero joins without sending audio.
	Tone float64
	// Amplitude is 0 to 1 of full scale. Its level in the header follows from it.
	Amplitude float64
	// Dial reaches the host. Each bot needs its own key and its own way out.
	Dial member.Dialer
	Log  logging.FieldLogger
}

// Bot is one running synthetic participant.
type Bot struct {
	PK      cipher.PubKey
	Session *member.Session
	// Sent and Heard count frames.
	Sent  atomic.Uint64
	Heard atomic.Uint64
}

// BotRun joins as pk and speaks until ctx ends. It returns once the bot is in
// the room or its lobby; the speaking goes on in the background.
func BotRun(ctx context.Context, pk cipher.PubKey, inv skymeet.Invite, o Options) (*Bot, error) {
	b := &Bot{PK: pk}
	var enc Encoder
	if o.Tone > 0 {
		var err error
		if enc, err = encoderNew(); err != nil {
			return nil, err
		}
	}
	cfg := member.Config{
		Self:    pk,
		Name:    o.Name,
		Dial:    o.Dial,
		Log:     o.Log,
		Media:   true,
		OnFrame: func(frame.Header, []byte) { b.Heard.Add(1) },
	}
	jctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	s, err := member.SessionJoin(jctx, cfg, inv)
	if err != nil {
		return nil, err
	}
	b.Session = s
	context.AfterFunc(ctx, s.Leave)
	if enc != nil {
		go b.speak(ctx, enc, o)
	}
	return b, nil
}

// speak sends one tone frame every 20 ms while in the room.
func (b *Bot) speak(ctx context.Context, enc Encoder, o Options) {
	amp := o.Amplitude
	if amp <= 0 || amp > 1 {
		amp = 0.3
	}
	level := Level(amp / math.Sqrt2)
	pcm := make([]int16, frameLen)
	start := time.Now()
	t := time.NewTicker(FrameMillis * time.Millisecond)
	defer t.Stop()
	n := 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.Session.Done():
			return
		case <-t.C:
		}
		for i := range pcm {
			x := float64(n*frameLen+i) / SampleRate
			pcm[i] = int16(amp * 32767 * math.Sin(2*math.Pi*o.Tone*x))
		}
		n++
		packet, err := enc.Encode(pcm)
		if err != nil {
			continue
		}
		h := frame.Header{Kind: frame.KindMic, Flags: frame.FlagVoice, Level: level, Time: uint32(time.Since(start).Milliseconds())} //nolint:gosec // a meeting is shorter than 49 days
		if b.Session.Publish(h, packet) == nil {
			b.Sent.Add(1)
		}
	}
}

// Level maps an RMS of 0 to 1 of full scale to the header's 0 to 127, higher
// louder: 127 plus the level in dBFS, so silence below -127 dBFS is 0.
func Level(rms float64) uint8 {
	if rms <= 0 {
		return 0
	}
	db := 20 * math.Log10(rms)
	v := math.Round(float64(frame.LevelMax) + db)
	switch {
	case v < 0:
		return 0
	case v > frame.LevelMax:
		return frame.LevelMax
	}
	return uint8(v)
}
