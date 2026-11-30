package control

import (
	"bytes"
	"encoding/binary"
	"errors"
	"strings"
	"testing"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skymeet"
)

func TestMessageRoundTrip(t *testing.T) {
	pk, _ := cipher.GenerateKeyPair()
	room, err := skymeet.RoomIDNew()
	if err != nil {
		t.Fatal(err)
	}
	msgs := []Message{
		Hello{Version: Version, Room: room, Name: "Alice", Proof: []byte{1, 2, 3}, Resume: "r"},
		Leave{},
		ParticipantRemove{Participant: 7, Ban: true},
		Welcome{Participant: 3, Role: skymeet.RoleHost, Room: skymeet.RoomSettings{ID: room, Title: "Weekly", Access: skymeet.AccessOpen, Host: pk},
			Roster: []skymeet.Member{{Participant: 3, PublicKey: pk, Name: "Alice", Role: skymeet.RoleHost}}, Resume: "tok"},
		Knock{Participant: 9, Name: "Bob", PublicKey: pk},
		Roster{Left: []skymeet.ParticipantID{4}},
	}
	var buf bytes.Buffer
	for _, m := range msgs {
		if err := MessageWrite(&buf, m); err != nil {
			t.Fatalf("write %T: %v", m, err)
		}
	}
	for _, want := range msgs {
		got, err := MessageRead(&buf)
		if err != nil {
			t.Fatalf("read: %v", err)
		}
		if got.Kind != want.MessageKind() {
			t.Fatalf("kind %s, want %s", got.Kind, want.MessageKind())
		}
	}
	// Decode fills the right struct and refuses the wrong one.
	b, err := MessageEncode(Hello{Version: Version, Room: room, Name: "Alice", Proof: []byte{9}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := MessageRead(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	var h Hello
	if err := r.Decode(&h); err != nil || h.Name != "Alice" || h.Room != room || !bytes.Equal(h.Proof, []byte{9}) {
		t.Fatalf("decode hello: %+v %v", h, err)
	}
	var w Welcome
	if err := r.Decode(&w); err == nil {
		t.Fatal("a hello decoded as a welcome")
	}
}

func TestMessageEmptyBody(t *testing.T) {
	b, err := MessageEncode(Leave{})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(b[4:]); got != `{"kind":"leave"}` {
		t.Fatalf("leave encodes as %s", got)
	}
}

func TestMessageSizeCap(t *testing.T) {
	big := strings.Repeat("x", MessageMax)
	if _, err := MessageEncode(Denied{Reason: big}); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("an oversized message was encoded: %v", err)
	}
	var lb [4]byte
	binary.BigEndian.PutUint32(lb[:], MessageMax+1)
	if _, err := MessageRead(bytes.NewReader(lb[:])); !errors.Is(err, ErrMessageTooLarge) {
		t.Fatalf("an oversized length was read: %v", err)
	}
}

func TestMessageUnknownKindIsKept(t *testing.T) {
	b := framed(`{"kind":"from_the_future","x":1}`)
	if err := MessageWrite(b, Ping{Clock: 5}); err != nil {
		t.Fatal(err)
	}
	r, err := MessageRead(b)
	if err != nil || r.Kind != "from_the_future" {
		t.Fatalf("unknown kind: %+v %v", r, err)
	}
	r, err = MessageRead(b)
	if err != nil || r.Kind != KindPing {
		t.Fatalf("the message after an unknown one: %+v %v", r, err)
	}
}

func TestMessageWithoutKindIsAnError(t *testing.T) {
	if _, err := MessageRead(framed(`{"x":1}`)); err == nil {
		t.Fatal("a message without a kind was accepted")
	}
}

// framed is body with its length prefix, written by hand.
func framed(body string) *bytes.Buffer {
	b := bytes.NewBuffer(binary.BigEndian.AppendUint32(nil, uint32(len(body)))) //nolint:gosec // test bodies are short
	b.WriteString(body)
	return b
}
