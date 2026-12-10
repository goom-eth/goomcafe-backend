// Package secretbox encrypts the few secrets the server keeps in its
// database: the cafe's key at Goom Verify and its key at the buzz relay. A
// copy of the database then does not give them away.
//
// It is AES-256-GCM, with a key made from the setting GOOMCAFE_SECRET_KEY
// by HKDF-SHA-256. A sealed value is the 12-byte nonce, then the ciphertext
// and its tag. Each value is sealed for its place (the column it is kept
// in): a value copied to another place does not open there.
package secretbox

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

// info tells this key apart from anything else made from the same setting.
const info = "goomcafe secretbox v1"

// ErrCannotOpen is a sealed value that does not open: it was sealed with
// another secret, or for another place, or it was changed.
var ErrCannotOpen = errors.New("secretbox: the value does not open with this secret key")

// Box seals and opens values with one secret.
type Box struct {
	aead cipher.AEAD
}

// New returns the box of the secret: GOOMCAFE_SECRET_KEY, which the
// settings check is long enough.
func New(secret string) *Box {
	key, err := hkdf.Key(sha256.New, []byte(secret), nil, info, 32)
	if err != nil {
		// Only for a key longer than HKDF can make, never for 32 bytes.
		panic("secretbox: " + err.Error())
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		panic("secretbox: " + err.Error())
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		panic("secretbox: " + err.Error())
	}
	return &Box{aead: aead}
}

// Seal encrypts plain for its place. Each call gives a different value.
func (b *Box) Seal(plain []byte, place string) []byte {
	nonce := make([]byte, b.aead.NonceSize(), b.aead.NonceSize()+len(plain)+b.aead.Overhead())
	// crypto/rand.Read never fails; it crashes the program instead.
	_, _ = rand.Read(nonce)
	return b.aead.Seal(nonce, nonce, plain, []byte(place))
}

// Open decrypts a value sealed for place, or returns ErrCannotOpen.
func (b *Box) Open(sealed []byte, place string) ([]byte, error) {
	n := b.aead.NonceSize()
	if len(sealed) < n+b.aead.Overhead() {
		return nil, ErrCannotOpen
	}
	plain, err := b.aead.Open(nil, sealed[:n], sealed[n:], []byte(place))
	if err != nil {
		return nil, ErrCannotOpen
	}
	return plain, nil
}
