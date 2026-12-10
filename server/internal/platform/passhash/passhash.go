// Package passhash stores secrets as hashes: the secret itself cannot be
// read back by anyone, us included.
//
//   - A password or a PIN, which a person chose or must remember, is short
//     enough to guess: it gets a slow bcrypt hash (Hash, Matches).
//   - A secret the server made itself (a phone's secret, a join code) is
//     long and random: a fast hash is safe, and it lets the database find
//     the row by it (SHA256).
package passhash

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync"

	"golang.org/x/crypto/bcrypt"
)

// Cost is the bcrypt work factor: about 60 ms for one check on a small
// server. A login pays it once; other requests carry a token and never do.
const Cost = bcrypt.DefaultCost

// MaxLen is the longest secret bcrypt accepts, in bytes.
const MaxLen = 72

// ErrTooLong is returned by Hash for a secret over MaxLen bytes.
var ErrTooLong = errors.New("the password is longer than 72 bytes")

// ErrEmpty is returned by Hash for an empty secret.
var ErrEmpty = errors.New("the password is empty")

// SHA256 returns the hash to store, and to look up by, for a long random
// secret that the server made: hex, 64 characters. Never for a password or
// a PIN: see Hash.
func SHA256(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

// Hash returns the hash to store for a password or a PIN.
func Hash(secret string) (string, error) {
	if secret == "" {
		return "", ErrEmpty
	}
	if len(secret) > MaxLen {
		return "", ErrTooLong
	}
	h, err := bcrypt.GenerateFromPassword([]byte(secret), Cost)
	if err != nil {
		return "", err
	}
	return string(h), nil
}

// Matches reports whether secret is the one that hash was made from. A hash
// that is damaged simply does not match.
func Matches(hash, secret string) bool {
	if len(secret) > MaxLen {
		return false
	}
	return bcrypt.CompareHashAndPassword([]byte(hash), []byte(secret)) == nil
}

var (
	decoyOnce sync.Once
	decoyHash string
)

// Decoy spends the time of one real check and always answers false.
//
// A login for a name that does not exist calls it instead of Matches, so that
// "no such person" takes as long as "wrong PIN" and the two cannot be told
// apart with a stopwatch.
func Decoy(secret string) bool {
	decoyOnce.Do(func() {
		h, err := bcrypt.GenerateFromPassword([]byte("a secret nobody has"), Cost)
		if err != nil {
			panic("passhash: cannot make the decoy hash: " + err.Error())
		}
		decoyHash = string(h)
	})
	Matches(decoyHash, secret)
	return false
}
