package sfu

import (
	"sync"
	"testing"
	"time"

	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/frame"
)

// clock is a fake time the tests move by hand.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// sink records the senders of the frames written to it, and can block.
type sink struct {
	mu      sync.Mutex
	from    map[skymeet.ParticipantID]int
	order   []frame.Kind
	blocked chan struct{}
}

func newSink() *sink { return &sink{from: map[skymeet.ParticipantID]int{}} }

func (s *sink) Write(b []byte) (int, error) {
	if s.blocked != nil {
		<-s.blocked
	}
	h, err := frame.HeaderParse(b)
	if err != nil {
		return 0, err
	}
	s.mu.Lock()
	s.from[h.Sender]++
	s.order = append(s.order, h.Kind)
	s.mu.Unlock()
	return len(b), nil
}

func (s *sink) count(id skymeet.ParticipantID) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.from[id]
}

func audio(from skymeet.ParticipantID, level uint8, n uint32) (frame.Header, []byte) {
	h := frame.Header{Kind: frame.KindMic, Sender: from, Level: level, Number: n, Fragments: 1}
	raw, _ := frame.Encode(h, []byte("opus")) //nolint:errcheck
	return h, raw
}

func newForwarder(c *clock) *Forwarder {
	f := ForwarderNew()
	f.now = c.now
	f.rank = SpeakerRankNew(Speakers)
	return f
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatalf("timed out waiting for %s", what)
}

func TestWrongSenderIsDropped(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	f := newForwarder(c)
	defer f.Close()
	r := newSink()
	f.ReceiverAdd(9, r)
	h, raw := audio(2, 50, 0)
	f.Frame(3, h, raw)
	if f.Stats.WrongSender.Load() != 1 || f.Stats.Forwarded.Load() != 0 {
		t.Fatalf("stats %d wrong, %d forwarded", f.Stats.WrongSender.Load(), f.Stats.Forwarded.Load())
	}
}

func TestOnlyTheLoudestThreeAreForwarded(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	f := newForwarder(c)
	defer f.Close()
	listener := newSink()
	f.ReceiverAdd(100, listener)
	levels := map[skymeet.ParticipantID]uint8{1: 10, 2: 20, 3: 60, 4: 80, 5: 100}
	for n := uint32(0); n < 50; n++ { // one second of 20 ms frames
		for id, lv := range levels {
			h, raw := audio(id, lv, n)
			f.Frame(id, h, raw)
		}
		c.add(20 * time.Millisecond)
	}
	eventually(t, "frames for the listener", func() bool { return listener.count(5) > 30 })
	for _, id := range []skymeet.ParticipantID{3, 4, 5} {
		if listener.count(id) < 30 {
			t.Errorf("speaker %d sent %d frames, want most of 50", id, listener.count(id))
		}
	}
	for _, id := range []skymeet.ParticipantID{1, 2} {
		if listener.count(id) > 10 {
			t.Errorf("quiet sender %d sent %d frames", id, listener.count(id))
		}
	}
	if f.Stats.NotSpeaking.Load() == 0 {
		t.Error("nothing was held back")
	}
}

func TestSenderDoesNotHearItself(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	f := newForwarder(c)
	defer f.Close()
	self, other := newSink(), newSink()
	f.ReceiverAdd(1, self)
	f.ReceiverAdd(2, other)
	h, raw := audio(1, 50, 0)
	f.Frame(1, h, raw)
	eventually(t, "the other receiver", func() bool { return other.count(1) == 1 })
	if self.count(1) != 0 {
		t.Fatal("a sender got its own frame back")
	}
}

func TestHoldKeepsASpeakerBriefly(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	r := SpeakerRankNew(1)
	for i := 0; i < 20; i++ {
		r.Update(1, 100, c.now())
		r.Update(2, 10, c.now())
		c.add(20 * time.Millisecond)
	}
	if !r.Audible(1, c.now()) || r.Audible(2, c.now()) {
		t.Fatal("the louder speaker is not the one chosen")
	}
	for i := 0; i < 60; i++ { // speaker 2 gets louder for 1.2 s
		r.Update(1, 0, c.now())
		r.Update(2, 120, c.now())
		c.add(20 * time.Millisecond)
		if i == 5 && !r.Audible(1, c.now()) {
			t.Fatal("the old speaker was cut off at once")
		}
	}
	if r.Audible(1, c.now()) || !r.Audible(2, c.now()) {
		t.Fatal("the speakers did not swap after the hold")
	}
}

func TestSlowReceiverDoesNotSlowOthers(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	f := newForwarder(c)
	f.queueNow = c.now // age the queues on the fake clock
	defer f.Close()
	slow, fast := newSink(), newSink()
	slow.blocked = make(chan struct{})
	qs := f.ReceiverAdd(10, slow)
	f.ReceiverAdd(11, fast)
	for n := uint32(0); n < 100; n++ {
		h, raw := audio(1, 50, n)
		f.Frame(1, h, raw)
	}
	eventually(t, "the fast receiver", func() bool { return fast.count(1) == 100 })
	c.add(time.Second)
	h, raw := audio(1, 50, 100)
	f.Frame(1, h, raw) // the 99 still waiting for the slow receiver are now too old
	if qs.Dropped.Load() < 98 {
		t.Fatalf("the slow receiver kept old audio, dropped %d", qs.Dropped.Load())
	}
	close(slow.blocked)
	eventually(t, "the slow receiver to get the fresh frame", func() bool { return slow.count(1) >= 1 })
	time.Sleep(20 * time.Millisecond)
	if got := slow.count(1); got > 2 {
		t.Fatalf("the slow receiver got %d frames, want only the one in flight and the fresh one", got)
	}
}

func TestAudioGoesFirst(t *testing.T) {
	c := &clock{t: time.Unix(1000, 0)}
	s := newSink()
	s.blocked = make(chan struct{})
	q := sendQueueStart(s, c.now)
	defer q.Close()
	video, _ := frame.Encode(frame.Header{Kind: frame.KindCamera, Fragments: 1}, []byte("v")) //nolint:errcheck
	voice, _ := frame.Encode(frame.Header{Kind: frame.KindMic, Fragments: 1}, []byte("a"))    //nolint:errcheck
	q.Push(ClassVideoHigh, video)                                                             // taken by the writer, which then blocks
	time.Sleep(20 * time.Millisecond)
	q.Push(ClassVideoHigh, video)
	q.Push(ClassVideoHigh, video)
	q.Push(ClassAudio, voice)
	close(s.blocked)
	eventually(t, "all four frames", func() bool { s.mu.Lock(); defer s.mu.Unlock(); return len(s.order) == 4 })
	if s.order[1] != frame.KindMic {
		t.Fatalf("write order %v, want the audio frame right after the one in flight", s.order)
	}
}
