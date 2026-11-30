// Package member pkg/skymeet/member/timing.go c3-app-meet
package member

import (
	"sort"
	"time"

	"github.com/skycoin/skywire/pkg/skymeet"
)

// FrameTime is when one microphone frame left this core or reached it. Two
// cores whose clocks agree pair them by number to measure delay (gate G2).
type FrameTime struct {
	Participant skymeet.ParticipantID `json:"participant"`
	Number      uint32                `json:"number"`
	At          int64                 `json:"at_us"` // Unix microseconds
}

// frameTimesKept is about 20 s of one speaker, or 7 s of three.
const frameTimesKept = 1024

type frameTimes struct {
	list []FrameTime
	next int
}

func (r *frameTimes) add(id skymeet.ParticipantID, number uint32) {
	t := FrameTime{Participant: id, Number: number, At: time.Now().UnixMicro()}
	if len(r.list) < frameTimesKept {
		r.list = append(r.list, t)
		return
	}
	r.list[r.next] = t
	r.next = (r.next + 1) % frameTimesKept
}

// FrameTimes returns the last microphone frames this core sent and heard.
func (s *Session) FrameTimes() (sent, heard []FrameTime) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]FrameTime(nil), s.sentTimes.list...), append([]FrameTime(nil), s.heardTimes.list...)
}

// FrameDelays pairs heard frames after since (Unix microseconds) with the
// same frames in sent, and returns the delays in milliseconds, sorted.
func FrameDelays(sent, heard []FrameTime, since int64) []float64 {
	type frameKey struct {
		id     skymeet.ParticipantID
		number uint32
	}
	at := make(map[frameKey]int64, len(sent))
	for _, t := range sent {
		at[frameKey{t.Participant, t.Number}] = t.At
	}
	var out []float64
	for _, h := range heard {
		if h.At <= since {
			continue
		}
		if s, ok := at[frameKey{h.Participant, h.Number}]; ok {
			out = append(out, float64(h.At-s)/1000)
		}
	}
	sort.Float64s(out)
	return out
}
