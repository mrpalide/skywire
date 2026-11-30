//go:build !js

// Package meetbot pkg/skymeet/meetbot/opus.go c3-app-meet
package meetbot

import (
	gopus "github.com/thesyncim/gopus"
)

type opusEncoder struct{ e *gopus.Encoder }

func encoderNew() (Encoder, error) {
	e, err := gopus.NewEncoder(gopus.EncoderConfig{SampleRate: SampleRate, Channels: 1, Application: gopus.ApplicationVoIP})
	if err != nil {
		return nil, err
	}
	if err := e.SetBitrate(24000); err != nil {
		return nil, err
	}
	return opusEncoder{e}, nil
}

func (o opusEncoder) Encode(pcm []int16) ([]byte, error) {
	buf := make([]byte, 1500)
	n, err := o.e.EncodeInt16(pcm, buf)
	if err != nil {
		return nil, err
	}
	return buf[:n], nil
}
