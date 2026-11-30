// Package sfu pkg/skymeet/sfu/queue.go c3-app-meet
package sfu

import (
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// Class orders what a receiver gets first when its conn cannot keep up.
type Class int

// Classes, most important first.
const (
	ClassAudio Class = iota
	ClassScreen
	ClassVideoLow
	ClassVideoHigh
	classes
)

// Ages past which a queued frame is no use any more, playbook 3.7. Late
// audio would only be thrown away by the receiver's jitter buffer.
const (
	AudioAgeMax = 400 * time.Millisecond
	VideoAgeMax = 500 * time.Millisecond
)

// queueBytesMax bounds what one receiver may have waiting.
const queueBytesMax = 4 << 20

// SendQueue writes one receiver's frames in class order, dropping frames that
// waited too long rather than letting delay build.
type SendQueue struct {
	w      io.Writer
	mu     sync.Mutex
	cond   *sync.Cond
	items  [classes][]queued
	bytes  int
	closed bool
	now    func() time.Time

	// Dropped counts frames dropped for age or space; Written counts the rest.
	Dropped atomic.Uint64
	Written atomic.Uint64
	err     atomic.Value
}

type queued struct {
	raw []byte
	at  time.Time
}

// SendQueueNew starts a queue writing to w.
func SendQueueNew(w io.Writer) *SendQueue { return sendQueueStart(w, time.Now) }

func sendQueueStart(w io.Writer, now func() time.Time) *SendQueue {
	q := &SendQueue{w: w, now: now}
	q.cond = sync.NewCond(&q.mu)
	go q.writeLoop()
	return q
}

// Push queues raw. It never blocks on the conn.
func (q *SendQueue) Push(c Class, raw []byte) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	now := q.now()
	q.dropOldLocked(now)
	for q.bytes+len(raw) > queueBytesMax {
		if !q.dropLowestLocked(c) {
			break
		}
	}
	if q.bytes+len(raw) > queueBytesMax {
		q.Dropped.Add(1)
		return
	}
	q.items[c] = append(q.items[c], queued{raw: raw, at: now})
	q.bytes += len(raw)
	q.cond.Signal()
}

// dropOldLocked removes frames older than their class allows.
func (q *SendQueue) dropOldLocked(now time.Time) {
	for c := Class(0); c < classes; c++ {
		limit := VideoAgeMax
		if c == ClassAudio {
			limit = AudioAgeMax
		}
		n := 0
		for n < len(q.items[c]) && now.Sub(q.items[c][n].at) > limit {
			q.bytes -= len(q.items[c][n].raw)
			n++
		}
		if n > 0 {
			q.items[c] = q.items[c][n:]
			q.Dropped.Add(uint64(n)) //nolint:gosec // n is small
		}
	}
}

// dropLowestLocked drops the oldest frame of the least important class below
// or equal to c that has any. It reports whether it dropped one.
func (q *SendQueue) dropLowestLocked(c Class) bool {
	for d := classes - 1; d >= c; d-- {
		if len(q.items[d]) > 0 {
			q.bytes -= len(q.items[d][0].raw)
			q.items[d] = q.items[d][1:]
			q.Dropped.Add(1)
			return true
		}
	}
	return false
}

func (q *SendQueue) next() ([]byte, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	for {
		if q.closed {
			return nil, false
		}
		q.dropOldLocked(q.now())
		for c := Class(0); c < classes; c++ {
			if len(q.items[c]) > 0 {
				it := q.items[c][0]
				q.items[c] = q.items[c][1:]
				q.bytes -= len(it.raw)
				return it.raw, true
			}
		}
		q.cond.Wait()
	}
}

func (q *SendQueue) writeLoop() {
	for {
		raw, ok := q.next()
		if !ok {
			return
		}
		if _, err := q.w.Write(raw); err != nil {
			q.err.Store(err)
			q.Close()
			return
		}
		q.Written.Add(1)
	}
}

// Err returns the write error that stopped the queue, or nil.
func (q *SendQueue) Err() error {
	if e, ok := q.err.Load().(error); ok {
		return e
	}
	return nil
}

// Close stops the queue. Frames still waiting are dropped.
func (q *SendQueue) Close() {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.closed = true
	q.cond.Broadcast()
}
