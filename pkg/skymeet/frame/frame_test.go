package frame

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

func sample() Header {
	return Header{Kind: KindMic, Flags: FlagVoice | FlagLastFragment, Layer: 0x12, Sender: 513, Track: 2, Epoch: 9,
		Number: 1<<31 + 5, Time: 123456, Fragment: 0, Fragments: 1, Level: 99}
}

func TestHeaderRoundTrip(t *testing.T) {
	h := sample()
	h.PayloadLen = 7
	b := HeaderAppend(nil, h)
	if len(b) != HeaderSize {
		t.Fatalf("header is %d bytes", len(b))
	}
	got, err := HeaderParse(b)
	if err != nil || got != h {
		t.Fatalf("round trip %+v %v, want %+v", got, err, h)
	}
}

func TestReadWholeFrames(t *testing.T) {
	var stream bytes.Buffer
	payloads := [][]byte{[]byte("abc"), {}, bytes.Repeat([]byte{7}, 5000)}
	for i, p := range payloads {
		h := sample()
		h.Number = uint32(i)
		b, err := Encode(h, p)
		if err != nil {
			t.Fatal(err)
		}
		stream.Write(b)
	}
	for i, p := range payloads {
		h, raw, err := Read(&stream)
		if err != nil {
			t.Fatal(err)
		}
		if h.Number != uint32(i) || !bytes.Equal(raw[HeaderSize:], p) || len(raw) != HeaderSize+len(p) {
			t.Fatalf("frame %d: %v, %d bytes", i, h, len(raw))
		}
	}
	if _, _, err := Read(&stream); !errors.Is(err, io.EOF) {
		t.Fatalf("after the last frame: %v", err)
	}
}

func TestHeaderParseRefuses(t *testing.T) {
	good := HeaderAppend(nil, sample())
	cases := map[string]func([]byte){
		"version":   func(b []byte) { b[0] = 2 },
		"kind zero": func(b []byte) { b[1] = 0 },
		"kind 9":    func(b []byte) { b[1] = 9 },
		"too large": func(b []byte) { b[20], b[21], b[22], b[23] = 0x7f, 0, 0, 0 },
	}
	for name, change := range cases {
		b := append([]byte(nil), good...)
		change(b)
		if _, err := HeaderParse(b); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
	if _, err := HeaderParse(good[:10]); err == nil {
		t.Error("a short header was accepted")
	}
}

func TestLevelIsClamped(t *testing.T) {
	b := HeaderAppend(nil, sample())
	b[18] = 255
	h, err := HeaderParse(b)
	if err != nil || h.Level != LevelMax {
		t.Fatalf("level %d %v", h.Level, err)
	}
}
