// Package secretcrypto seals opaque control-plane values without depending on
// configuration, persistence or gateway handlers.
package secretcrypto

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
)

var ErrInvalid = errors.New("encrypted value cannot be authenticated")
var magic = []byte{0x89, 'G', 'W', 'S', 'E', 'A', 'L', 0x0a}

const headerSize = 8 + 1 + 16

type member struct {
	aead cipher.AEAD
	ref  [16]byte
	// derive is a one-way subkey for keyed digests (Derive); the raw key
	// is never kept.
	derive [32]byte
}

// Ring is immutable after construction and safe for concurrent use. Only the
// current member can write; the optional previous member is read-only.
type Ring struct {
	current         member
	previous        *member
	versionedWrites bool
}

func New(current, previous []byte, versionedWrites bool) (*Ring, error) {
	if len(current) != 32 || (len(previous) != 0 && len(previous) != 32) || (len(previous) != 0 && bytes.Equal(current, previous)) {
		return nil, errors.New("keyring requires distinct 32-byte keys")
	}
	makeMember := func(key []byte) (member, error) {
		block, e := aes.NewCipher(key)
		if e != nil {
			return member{}, e
		}
		aead, e := cipher.NewGCM(block)
		if e != nil {
			return member{}, e
		}
		mac := hmac.New(sha256.New, key)
		_, _ = mac.Write([]byte("gateway-provider-key-ref:v1"))
		var ref [16]byte
		copy(ref[:], mac.Sum(nil))
		sub := hmac.New(sha256.New, key)
		_, _ = sub.Write([]byte("gateway-derived-key:v1"))
		var derive [32]byte
		copy(derive[:], sub.Sum(nil))
		return member{aead: aead, ref: ref, derive: derive}, nil
	}
	cur, e := makeMember(current)
	if e != nil {
		return nil, e
	}
	r := &Ring{current: cur, versionedWrites: versionedWrites}
	if len(previous) != 0 {
		prev, e := makeMember(previous)
		if e != nil {
			return nil, e
		}
		if cur.ref == prev.ref {
			return nil, errors.New("keyring references must differ")
		}
		r.previous = &prev
	}
	return r, nil
}
func (r *Ring) CurrentRef() string {
	if r == nil {
		return ""
	}
	return hex.EncodeToString(r.current.ref[:])
}
func (r *Ring) PreviousRef() string {
	if r == nil || r.previous == nil {
		return ""
	}
	return hex.EncodeToString(r.previous.ref[:])
}

// Derive returns a 32-byte key for label from the current member, for keyed
// digests that every replica sharing the keyring must compute alike (for
// example routing pin IDs). It changes when the current key rotates.
func (r *Ring) Derive(label string) []byte {
	if r == nil {
		return nil
	}
	mac := hmac.New(sha256.New, r.current.derive[:])
	_, _ = mac.Write([]byte(label))
	return mac.Sum(nil)
}

func (r *Ring) Seal(label string, plain []byte) ([]byte, error) {
	if r == nil {
		return nil, ErrInvalid
	}
	return r.seal(label, plain, r.versionedWrites, rand.Reader)
}
func (r *Ring) seal(label string, plain []byte, versioned bool, random io.Reader) ([]byte, error) {
	if r == nil {
		return nil, ErrInvalid
	}
	nonce := make([]byte, r.current.aead.NonceSize())
	if _, e := io.ReadFull(random, nonce); e != nil {
		return nil, e
	}
	if !versioned {
		return r.current.aead.Seal(nonce, nonce, plain, []byte(label)), nil
	}
	header := make([]byte, headerSize)
	copy(header, magic)
	header[8] = 1
	copy(header[9:], r.current.ref[:])
	out := append(header, nonce...)
	return r.current.aead.Seal(out, nonce, plain, envelopeAAD(label, header)), nil
}
func envelopeAAD(label string, header []byte) []byte {
	out := append([]byte("gateway-provider-envelope:v1\x00"), make([]byte, 4)...)
	binary.BigEndian.PutUint32(out[len(out)-4:], uint32(len(label))) // #nosec G115 -- labels are bounded identifiers (a provider ID, a native MFA record key)
	out = append(out, label...)
	return append(out, header...)
}
func (r *Ring) Open(label string, encrypted []byte) ([]byte, error) {
	plain, _, e := r.open(label, encrypted)
	return plain, e
}
func (r *Ring) open(label string, encrypted []byte) ([]byte, bool, error) {
	if r == nil {
		return nil, false, ErrInvalid
	}
	if len(encrypted) >= headerSize && bytes.Equal(encrypted[:8], magic) && encrypted[8] == 1 {
		header := encrypted[:headerSize]
		var keyRef [16]byte
		copy(keyRef[:], header[9:])
		var selected *member
		if keyRef == r.current.ref {
			selected = &r.current
		} else if r.previous != nil && keyRef == r.previous.ref {
			selected = r.previous
		}
		if selected != nil && len(encrypted) >= headerSize+selected.aead.NonceSize()+selected.aead.Overhead() {
			nonce := encrypted[headerSize : headerSize+selected.aead.NonceSize()]
			if plain, e := selected.aead.Open(nil, nonce, encrypted[headerSize+len(nonce):], envelopeAAD(label, header)); e == nil {
				return plain, keyRef == r.current.ref, nil
			}
		}
	}
	// Legacy nonces are arbitrary bytes, including the envelope magic. Classify
	// only after authentication: the fallback authenticates the ENTIRE original
	// value under its original AAD, never a stripped or downgraded envelope.
	for _, m := range []*member{&r.current, r.previous} {
		if m == nil || len(encrypted) < m.aead.NonceSize()+m.aead.Overhead() {
			continue
		}
		n := m.aead.NonceSize()
		if plain, e := m.aead.Open(nil, encrypted[:n], encrypted[n:], []byte(label)); e == nil {
			return plain, false, nil
		}
	}
	return nil, false, ErrInvalid
}

// Reencrypt authenticates every value, including one claiming the current
// reference. A current envelope is unchanged; every other valid value is sealed
// under the current key with the versioned format.
func (r *Ring) Reencrypt(label string, encrypted []byte) ([]byte, bool, error) {
	plain, current, e := r.open(label, encrypted)
	if e != nil {
		return nil, false, e
	}
	defer clear(plain)
	if current {
		return encrypted, true, nil
	}
	next, e := r.seal(label, plain, true, rand.Reader)
	return next, false, e
}
