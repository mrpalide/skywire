// Package frame pkg/skymeet/frame/frame.go c3-app-meet
//
// The media frame: a 24 byte header in clear and a sealed payload. A host
// forwards by the header alone and never needs the payload. See playbook 3.6.
package frame

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/skycoin/skywire/pkg/skymeet"
)

// HeaderSize is the length of a header on the wire.
const HeaderSize = 24

// Version is the header format.
const Version = 1

// PayloadMax is the largest sealed payload a frame may carry.
const PayloadMax = 1 << 20

// Kind is what a track carries.
type Kind uint8

// Kinds.
const (
	KindMic         Kind = 1
	KindCamera      Kind = 2
	KindScreen      Kind = 3
	KindScreenAudio Kind = 4
)

// Audio says whether the kind carries sound.
func (k Kind) Audio() bool { return k == KindMic || k == KindScreenAudio }

// Flags mark a frame.
type Flags uint8

// Flags.
const (
	FlagKey          Flags = 1 << 0
	FlagDroppable    Flags = 1 << 1
	FlagVoice        Flags = 1 << 2
	FlagLastFragment Flags = 1 << 3
)

// LevelMax is the loudest audio level a header carries.
const LevelMax = 127

// Header is the clear part of a frame.
type Header struct {
	Kind  Kind
	Flags Flags
	// Layer holds the spatial layer in the high four bits and the temporal in the low.
	Layer  uint8
	Sender skymeet.ParticipantID
	Track  uint8
	Epoch  uint8
	// Number counts the frames of one kind, track and layer. It never goes back.
	Number uint32
	// Time is milliseconds since the track started.
	Time      uint32
	Fragment  uint8
	Fragments uint8
	// Level is the audio level, 0 to LevelMax, for picking the loudest speakers.
	Level      uint8
	PayloadLen uint32
}

// Errors reading a frame.
var (
	ErrVersion  = errors.New("skymeet frame: unknown version")
	ErrKind     = errors.New("skymeet frame: unknown kind")
	ErrTooLarge = errors.New("skymeet frame: payload too large")
)

// HeaderAppend appends h's wire form to b.
func HeaderAppend(b []byte, h Header) []byte {
	b = append(b, Version, byte(h.Kind), byte(h.Flags), h.Layer)
	b = binary.BigEndian.AppendUint16(b, uint16(h.Sender))
	b = append(b, h.Track, h.Epoch)
	b = binary.BigEndian.AppendUint32(b, h.Number)
	b = binary.BigEndian.AppendUint32(b, h.Time)
	b = append(b, h.Fragment, h.Fragments, h.Level, 0)
	return binary.BigEndian.AppendUint32(b, h.PayloadLen)
}

// HeaderParse reads a header from the first HeaderSize bytes of b.
func HeaderParse(b []byte) (Header, error) {
	if len(b) < HeaderSize {
		return Header{}, io.ErrUnexpectedEOF
	}
	if b[0] != Version {
		return Header{}, ErrVersion
	}
	h := Header{
		Kind:       Kind(b[1]),
		Flags:      Flags(b[2]),
		Layer:      b[3],
		Sender:     skymeet.ParticipantID(binary.BigEndian.Uint16(b[4:])),
		Track:      b[6],
		Epoch:      b[7],
		Number:     binary.BigEndian.Uint32(b[8:]),
		Time:       binary.BigEndian.Uint32(b[12:]),
		Fragment:   b[16],
		Fragments:  b[17],
		Level:      b[18],
		PayloadLen: binary.BigEndian.Uint32(b[20:]),
	}
	if h.Kind < KindMic || h.Kind > KindScreenAudio {
		return Header{}, ErrKind
	}
	if h.PayloadLen > PayloadMax {
		return Header{}, ErrTooLarge
	}
	if h.Level > LevelMax {
		h.Level = LevelMax
	}
	return h, nil
}

// Read reads one frame from a stream and returns its header and the whole
// frame as it came, header included, so a forwarder can pass it on unchanged.
func Read(r io.Reader) (Header, []byte, error) {
	buf := make([]byte, HeaderSize)
	if _, err := io.ReadFull(r, buf); err != nil {
		return Header{}, nil, err
	}
	h, err := HeaderParse(buf)
	if err != nil {
		return Header{}, nil, err
	}
	raw := make([]byte, HeaderSize+int(h.PayloadLen))
	copy(raw, buf)
	if _, err := io.ReadFull(r, raw[HeaderSize:]); err != nil {
		return Header{}, nil, err
	}
	return h, raw, nil
}

// Encode returns the wire form of a frame with payload, setting PayloadLen.
func Encode(h Header, payload []byte) ([]byte, error) {
	if len(payload) > PayloadMax {
		return nil, ErrTooLarge
	}
	h.PayloadLen = uint32(len(payload)) //nolint:gosec // bounded by PayloadMax
	b := make([]byte, 0, HeaderSize+len(payload))
	b = HeaderAppend(b, h)
	return append(b, payload...), nil
}

// String is a short form for logs.
func (h Header) String() string {
	return fmt.Sprintf("kind %d track %d layer %d from %d epoch %d #%d", h.Kind, h.Track, h.Layer, h.Sender, h.Epoch, h.Number)
}
