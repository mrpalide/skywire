// Package seal pkg/skymeet/seal/seal.go c3-app-meet
//
// Room keys and frame sealing, playbook 3.9. The host makes a random key per
// epoch. Each sender seals with a key derived from it, its public key and its
// participant ID, and the frame header is the associated data.
package seal

import (
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"errors"

	"golang.org/x/crypto/chacha20poly1305"

	skycipher "github.com/skycoin/skywire/pkg/cipher"
	"github.com/skycoin/skywire/pkg/skymeet"
	"github.com/skycoin/skywire/pkg/skymeet/frame"
)

// EpochKey is one epoch's room key.
type EpochKey [32]byte

// EpochKeyNew returns a random epoch key.
func EpochKeyNew() (EpochKey, error) {
	var k EpochKey
	_, err := rand.Read(k[:])
	return k, err
}

// ErrOpen is returned for a frame that does not open: wrong key, sender or
// epoch, or a changed header or payload.
var ErrOpen = errors.New("skymeet seal: frame does not open")

// Overhead is how many bytes sealing adds to a payload.
const Overhead = chacha20poly1305.Overhead

// Box seals and opens the frames of one sender in one epoch.
type Box struct {
	aead cipher.AEAD
}

// BoxNew derives the sender key from the epoch key, the sender's public key
// and its participant ID.
func BoxNew(epoch EpochKey, sender skycipher.PubKey, id skymeet.ParticipantID) (*Box, error) {
	info := make([]byte, 0, 24+33+2)
	info = append(info, "skymeet sender key v1"...)
	info = append(info, sender[:]...)
	info = binary.BigEndian.AppendUint16(info, uint16(id))
	key, err := hkdf.Key(sha256.New, epoch[:], nil, string(info), chacha20poly1305.KeySize)
	if err != nil {
		return nil, err
	}
	aead, err := chacha20poly1305.New(key)
	if err != nil {
		return nil, err
	}
	return &Box{aead: aead}, nil
}

// nonce is unique per sender key as long as frame numbers never go back for
// one kind, track and layer.
func nonce(h frame.Header) []byte {
	n := make([]byte, chacha20poly1305.NonceSize)
	n[0], n[1], n[2], n[3] = byte(h.Kind), h.Track, h.Layer, h.Fragment
	binary.BigEndian.PutUint32(n[4:], h.Number)
	return n
}

// Seal returns the whole frame, header and sealed payload. It sets the
// header's payload length, which the associated data covers.
func (b *Box) Seal(h frame.Header, plain []byte) ([]byte, error) {
	if len(plain)+Overhead > frame.PayloadMax {
		return nil, frame.ErrTooLarge
	}
	h.PayloadLen = uint32(len(plain) + Overhead) //nolint:gosec // bounded by PayloadMax
	out := make([]byte, 0, frame.HeaderSize+int(h.PayloadLen))
	out = frame.HeaderAppend(out, h)
	return b.aead.Seal(out, nonce(h), plain, out[:frame.HeaderSize]), nil
}

// Open returns the payload of a whole frame as Read returns it.
func (b *Box) Open(raw []byte) ([]byte, error) {
	h, err := frame.HeaderParse(raw)
	if err != nil {
		return nil, err
	}
	if len(raw) != frame.HeaderSize+int(h.PayloadLen) {
		return nil, ErrOpen
	}
	plain, err := b.aead.Open(nil, nonce(h), raw[frame.HeaderSize:], raw[:frame.HeaderSize])
	if err != nil {
		return nil, ErrOpen
	}
	return plain, nil
}
