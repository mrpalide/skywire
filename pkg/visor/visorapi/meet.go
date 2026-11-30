// Package visorapi pkg/visor/visorapi/meet.go c3-vis-core
package visorapi

import "time"

// MeetControlTimeout bounds one MeetControl call. Joining a meeting dials the
// host over skynet, then dmsg, and waits for its answer.
const MeetControlTimeout = 90 * time.Second

// MeetRequest carries one call to the SkyMeet app's local API, appendix B of
// skymeet/skymeet-playbook.md. Path starts with /meet/.
type MeetRequest struct {
	Method string
	Path   string
	Body   []byte
}

// MeetReply is the app's answer: an HTTP status and a JSON body.
type MeetReply struct {
	Status int
	Body   []byte
}
