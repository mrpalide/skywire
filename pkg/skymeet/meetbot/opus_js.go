//go:build js

// Package meetbot pkg/skymeet/meetbot/opus_js.go c3-app-meet
package meetbot

// encoderNew has no Opus in the browser build, where a tab encodes with WebCodecs.
func encoderNew() (Encoder, error) { return nil, ErrNoOpus }
