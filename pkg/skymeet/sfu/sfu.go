// Package sfu pkg/skymeet/sfu/sfu.go c3-app-meet
//
// Forwarding on the meeting host, playbook 3.7. It passes each sealed frame
// on by its header alone: the three loudest speakers to everyone, each
// receiver through its own send queue, so a slow receiver never slows others.
package sfu

import (
	"io"
	"sync"
	"sync/atomic"
	"time"

	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/frame"
)

// Speakers is how many voices are forwarded at once.
const Speakers = 3

// Forwarder forwards the frames of one room.
type Forwarder struct {
	mu        sync.Mutex
	receivers map[skymeet.ParticipantID]*SendQueue
	rank      *SpeakerRank
	now       func() time.Time
	queueNow  func() time.Time
	// Stats counts what the forwarder did, for tests and the statistics view.
	Stats Stats
}

// Stats are cumulative counts.
type Stats struct {
	Forwarded   atomic.Uint64
	NotSpeaking atomic.Uint64
	WrongSender atomic.Uint64
}

// ForwarderNew returns a forwarder with no receivers.
func ForwarderNew() *Forwarder {
	return &Forwarder{receivers: map[skymeet.ParticipantID]*SendQueue{}, rank: SpeakerRankNew(Speakers), now: time.Now, queueNow: time.Now}
}

// ReceiverAdd starts forwarding to id through w, replacing any earlier conn.
// The queue writes w from its own goroutine until ReceiverRemove or Close.
func (f *Forwarder) ReceiverAdd(id skymeet.ParticipantID, w io.Writer) *SendQueue {
	q := sendQueueStart(w, f.queueNow)
	f.mu.Lock()
	old := f.receivers[id]
	f.receivers[id] = q
	f.mu.Unlock()
	if old != nil {
		old.Close()
	}
	return q
}

// ReceiverRemove stops forwarding to id. Only q is removed, so a newer conn
// that replaced it stays.
func (f *Forwarder) ReceiverRemove(id skymeet.ParticipantID, q *SendQueue) {
	f.mu.Lock()
	if f.receivers[id] == q {
		delete(f.receivers, id)
	}
	f.mu.Unlock()
	q.Close()
	f.rank.Forget(id)
}

// Frame forwards one frame that arrived on from's media conn. A frame that
// names another sender is dropped and counted.
func (f *Forwarder) Frame(from skymeet.ParticipantID, h frame.Header, raw []byte) {
	if h.Sender != from {
		f.Stats.WrongSender.Add(1)
		return
	}
	now := f.now()
	class := ClassVideoHigh
	switch {
	case h.Kind.Audio():
		f.rank.Update(h.Sender, h.Level, now)
		if !f.rank.Audible(h.Sender, now) {
			f.Stats.NotSpeaking.Add(1)
			return
		}
		class = ClassAudio
	case h.Kind == frame.KindScreen:
		class = ClassScreen
	case h.Layer>>4 == 0:
		class = ClassVideoLow
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for id, q := range f.receivers {
		if id != from {
			q.Push(class, raw)
		}
	}
	f.Stats.Forwarded.Add(1)
}

// Close stops every queue.
func (f *Forwarder) Close() {
	f.mu.Lock()
	qs := f.receivers
	f.receivers = map[skymeet.ParticipantID]*SendQueue{}
	f.mu.Unlock()
	for _, q := range qs {
		q.Close()
	}
}

// SpeakerRank keeps the loudest senders, smoothing levels over about 300 ms.
// A speaker chosen for a while is held a moment after dropping out, so voices do not flap.
type SpeakerRank struct {
	mu       sync.Mutex
	max      int
	senders  map[skymeet.ParticipantID]*speaker
	chosen   map[skymeet.ParticipantID]*span
	computed time.Time
}

// span is when a speaker first and last ranked in the top.
type span struct{ first, last time.Time }

type speaker struct {
	level float64
	seen  time.Time
}

const (
	rankEvery = 100 * time.Millisecond
	rankHold  = 600 * time.Millisecond
	// rankSettle is how long a speaker must rank in the top before the hold
	// protects them, so a blip, or the first frames of a meeting, does not.
	rankSettle = 300 * time.Millisecond
	rankQuiet  = time.Second
	// rankAlpha smooths 20 ms frames over about 300 ms.
	rankAlpha = 0.07
)

// SpeakerRankNew keeps the max loudest.
func SpeakerRankNew(max int) *SpeakerRank {
	return &SpeakerRank{max: max, senders: map[skymeet.ParticipantID]*speaker{}, chosen: map[skymeet.ParticipantID]*span{}}
}

// Update records one frame's level.
func (r *SpeakerRank) Update(id skymeet.ParticipantID, level uint8, now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.senders[id]
	if s == nil {
		s = &speaker{level: float64(level)}
		r.senders[id] = s
	}
	s.level += rankAlpha * (float64(level) - s.level)
	s.seen = now
}

// Forget drops a sender that left.
func (r *SpeakerRank) Forget(id skymeet.ParticipantID) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.senders, id)
	delete(r.chosen, id)
}

// Audible says whether id's audio is forwarded now.
func (r *SpeakerRank) Audible(id skymeet.ParticipantID, now time.Time) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if now.Sub(r.computed) >= rankEvery {
		r.recompute(now)
	}
	_, ok := r.chosen[id]
	return ok
}

func (r *SpeakerRank) recompute(now time.Time) {
	r.computed = now
	type entry struct {
		id    skymeet.ParticipantID
		level float64
	}
	active := make([]entry, 0, len(r.senders))
	for id, s := range r.senders {
		if now.Sub(s.seen) < rankQuiet {
			active = append(active, entry{id, s.level})
		}
	}
	// A short insertion sort: rooms are small.
	for i := 1; i < len(active); i++ {
		for j := i; j > 0 && (active[j].level > active[j-1].level || (active[j].level == active[j-1].level && active[j].id < active[j-1].id)); j-- {
			active[j], active[j-1] = active[j-1], active[j]
		}
	}
	top := map[skymeet.ParticipantID]bool{}
	for i := 0; i < len(active) && i < r.max; i++ {
		id := active[i].id
		top[id] = true
		if sp := r.chosen[id]; sp != nil {
			sp.last = now
		} else {
			r.chosen[id] = &span{first: now, last: now}
		}
	}
	for id, sp := range r.chosen {
		if top[id] {
			continue
		}
		if sp.last.Sub(sp.first) < rankSettle || now.Sub(sp.last) >= rankHold {
			delete(r.chosen, id)
		}
	}
}
