// Package idem reads the waiter app's Idempotency-Key. The app sends one
// key for each waiter action, and the same key again when it retries that
// action. A feature keeps the key's ID (ID) with what the action made, and
// answers a repeated key as it answered the first time, doing nothing
// twice.
package idem

import (
	"net/http"
	"unicode/utf8"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/apierr"
)

// Header is the header that carries the key.
const Header = "Idempotency-Key"

// MaxLen is the longest key, in characters. The app's draft says 80, but
// the app's own keys name the table and the order (81 characters), or
// carry the receipt checked, which may be a whole link; only the key's ID
// is kept, so a long key costs nothing.
const MaxLen = 1024

// Key is the request's key, or "" when it has none. A key that is too long
// is bad_request, as the waiter app's contract answers any request outside
// its schema.
func Key(r *http.Request) (string, error) {
	k := r.Header.Get(Header)
	if utf8.RuneCountInString(k) > MaxLen {
		return "", apierr.BadRequest("The Idempotency-Key is longer than 1024 characters.")
	}
	return k, nil
}

// ID is the ID of what a person's action makes, from its key: the same key
// of the same person always gives the same ID, and two people never share
// one. A feature that already sees a retry by its client ID uses it so.
func ID(person uuid.UUID, key string) uuid.UUID {
	return uuid.NewSHA1(person, []byte(key))
}
