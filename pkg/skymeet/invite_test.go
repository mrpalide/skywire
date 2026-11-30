package skymeet

import (
	"strings"
	"testing"

	"github.com/skycoin/skywire/pkg/cipher"
)

func inviteSample(t *testing.T, relay bool) Invite {
	t.Helper()
	host, _ := cipher.GenerateKeyPair()
	room, err := RoomIDNew()
	if err != nil {
		t.Fatal(err)
	}
	secret, err := RoomSecretNew()
	if err != nil {
		t.Fatal(err)
	}
	inv := Invite{Host: host, Room: room, Secret: secret}
	if relay {
		inv.Relay, _ = cipher.GenerateKeyPair()
	}
	return inv
}

func TestInviteRoundTrip(t *testing.T) {
	for _, relay := range []bool{false, true} {
		inv := inviteSample(t, relay)
		tok := inv.String()
		if !strings.HasPrefix(tok, InvitePrefix) || strings.ToLower(tok) != tok {
			t.Fatalf("token %q is not lowercase with the prefix", tok)
		}
		for _, form := range []string{tok, inv.Link(), inv.WebLink("https://desk.example/"), "  " + inv.Link() + "\n"} {
			got, err := InviteParse(form)
			if err != nil {
				t.Fatalf("parse %q: %v", form, err)
			}
			if got != inv {
				t.Fatalf("round trip of %q gave %+v, want %+v", form, got, inv)
			}
		}
	}
}

func TestInviteDamagedIsRefused(t *testing.T) {
	tok := inviteSample(t, false).String()
	body := tok[len(InvitePrefix):]
	for i := 0; i < len(body); i++ {
		c := byte('a')
		if body[i] == 'a' {
			c = 'b'
		}
		damaged := InvitePrefix + body[:i] + string(c) + body[i+1:]
		if _, err := InviteParse(damaged); err == nil {
			t.Fatalf("a token damaged at %d was accepted", i)
		}
	}
	for _, bad := range []string{"", "sm1", "sm2" + body, tok[:len(tok)-1], tok + "a", "skymeet:", "https://x/#skymeet="} {
		if _, err := InviteParse(bad); err == nil {
			t.Fatalf("%q was accepted", bad)
		}
	}
}

func TestRoomIDText(t *testing.T) {
	id, err := RoomIDNew()
	if err != nil {
		t.Fatal(err)
	}
	if len(id.String()) != 16 {
		t.Fatalf("room ID %q is not 16 characters", id)
	}
	var back RoomID
	if err := back.UnmarshalText([]byte(id.String())); err != nil || back != id {
		t.Fatalf("room ID text round trip: %v %v", back, err)
	}
	if _, err := RoomIDParse("short"); err == nil {
		t.Fatal("a short room ID was accepted")
	}
}

func TestJoinProof(t *testing.T) {
	inv := inviteSample(t, false)
	joiner, _ := cipher.GenerateKeyPair()
	other, _ := cipher.GenerateKeyPair()
	nonce := []byte("0123456789abcdef")
	p := JoinProof(inv.Secret, nonce, inv.Room, joiner)
	if !JoinProofValid(inv.Secret, nonce, inv.Room, joiner, p) {
		t.Fatal("a good proof was refused")
	}
	var wrong RoomSecret
	if JoinProofValid(wrong, nonce, inv.Room, joiner, p) {
		t.Fatal("a proof made with another secret was accepted")
	}
	if JoinProofValid(inv.Secret, []byte("another nonce..."), inv.Room, joiner, p) {
		t.Fatal("a proof for another nonce was accepted")
	}
	if JoinProofValid(inv.Secret, nonce, inv.Room, other, p) {
		t.Fatal("a proof made for another key was accepted")
	}
}
