package seal

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skymeet/frame"
)

func fixed(t *testing.T) (EpochKey, cipher.PubKey, frame.Header) {
	t.Helper()
	var k EpochKey
	for i := range k {
		k[i] = byte(i)
	}
	pk, _, err := cipher.GenerateDeterministicKeyPair([]byte("skymeet seal test sender"))
	if err != nil {
		t.Fatal(err)
	}
	h := frame.Header{Kind: frame.KindMic, Flags: frame.FlagVoice | frame.FlagLastFragment, Sender: 7, Epoch: 3,
		Number: 42, Time: 840, Fragments: 1, Level: 90}
	return k, pk, h
}

type vector struct {
	EpochKey string `json:"epoch_key"`
	Sender   string `json:"sender"`
	Plain    string `json:"plain"`
	Frame    string `json:"frame"`
}

// TestVector pins the sealed format. Write it again with SKYMEET_WRITE_VECTORS=1
// only on purpose: phones and future versions must open what this one seals.
func TestVector(t *testing.T) {
	k, pk, h := fixed(t)
	box, err := BoxNew(k, pk, h.Sender)
	if err != nil {
		t.Fatal(err)
	}
	plain := []byte("hello skymeet")
	sealed, err := box.Seal(h, plain)
	if err != nil {
		t.Fatal(err)
	}
	got := vector{EpochKey: hex.EncodeToString(k[:]), Sender: pk.Hex(), Plain: hex.EncodeToString(plain), Frame: hex.EncodeToString(sealed)}
	path := filepath.Join("testdata", "vector.json")
	if os.Getenv("SKYMEET_WRITE_VECTORS") == "1" {
		b, _ := json.MarshalIndent(got, "", "  ") //nolint:errcheck
		if err := os.WriteFile(path, append(b, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(path) //nolint:gosec // test data
	if err != nil {
		t.Fatal(err)
	}
	var want vector
	if err := json.Unmarshal(b, &want); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("sealed format changed:\n got %+v\nwant %+v", got, want)
	}
}

func TestSealOpen(t *testing.T) {
	k, pk, h := fixed(t)
	box, _ := BoxNew(k, pk, h.Sender) //nolint:errcheck
	plain := bytes.Repeat([]byte("opus"), 30)
	raw, err := box.Seal(h, plain)
	if err != nil {
		t.Fatal(err)
	}
	got, err := box.Open(raw)
	if err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("open: %v", err)
	}
	if hh, _ := frame.HeaderParse(raw); int(hh.PayloadLen) != len(plain)+Overhead { //nolint:errcheck
		t.Fatalf("payload length %d", hh.PayloadLen)
	}
}

func TestOpenRefuses(t *testing.T) {
	k, pk, h := fixed(t)
	box, _ := BoxNew(k, pk, h.Sender)             //nolint:errcheck
	raw, _ := box.Seal(h, []byte("secret words")) //nolint:errcheck

	otherEpoch, _ := EpochKeyNew() //nolint:errcheck
	otherPK, _ := cipher.GenerateKeyPair()
	for name, b := range map[string]*Box{
		"an old epoch key":  must(BoxNew(otherEpoch, pk, h.Sender)),
		"another sender":    must(BoxNew(k, otherPK, h.Sender)),
		"another sender ID": must(BoxNew(k, pk, h.Sender+1)),
	} {
		if _, err := b.Open(raw); err != ErrOpen {
			t.Errorf("%s opened the frame: %v", name, err)
		}
	}
	for _, at := range []int{3, 5, 9, 18, frame.HeaderSize + 1, len(raw) - 1} {
		bad := append([]byte(nil), raw...)
		bad[at] ^= 1
		if _, err := box.Open(bad); err == nil {
			t.Errorf("a frame changed at byte %d opened", at)
		}
	}
	if _, err := box.Open(raw[:len(raw)-1]); err == nil {
		t.Error("a short frame opened")
	}
}

func TestLayersDoNotShareNonces(t *testing.T) {
	k, pk, h := fixed(t)
	box, _ := BoxNew(k, pk, h.Sender) //nolint:errcheck
	a := h
	b := h
	b.Layer = 0x10
	ra, _ := box.Seal(a, []byte("same")) //nolint:errcheck
	rb, _ := box.Seal(b, []byte("same")) //nolint:errcheck
	if bytes.Equal(ra[frame.HeaderSize:], rb[frame.HeaderSize:]) {
		t.Fatal("two layers with the same frame number sealed to the same bytes")
	}
}

func must(b *Box, err error) *Box {
	if err != nil {
		panic(err)
	}
	return b
}
