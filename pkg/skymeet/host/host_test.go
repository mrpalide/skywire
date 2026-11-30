package host

import (
	"testing"
	"time"

	"github.com/skycoin/skywire/pkg/cipher"
)

func TestKnockLimiterForgetsQuietKeys(t *testing.T) {
	self, _ := cipher.GenerateKeyPair()
	h := RoomsNew(Config{Self: self, KnockLimit: 2})
	old := time.Now().Add(-2 * time.Minute)
	for i := 0; i <= knockKeysSweep; i++ {
		pk, _ := cipher.GenerateKeyPair()
		h.knocks[pk] = []time.Time{old}
	}
	recent, _ := cipher.GenerateKeyPair()
	h.knocks[recent] = []time.Time{time.Now()}

	who, _ := cipher.GenerateKeyPair()
	if !h.knockAllowed(who) {
		t.Fatal("a first knock was refused")
	}
	if len(h.knocks) != 2 {
		t.Fatalf("the limiter kept %d keys, want the recent one and the new one", len(h.knocks))
	}
	if !h.knockAllowed(who) || h.knockAllowed(who) {
		t.Fatal("the limit of 2 a minute does not hold")
	}
	if !h.knockAllowed(self) {
		t.Fatal("the host's own key was limited")
	}
}
