// Package keys keeps the cafe's two keys to the outside: its partner key at
// Goom Verify, for payment checks, and its key at the buzz relay. They are
// typed on the server with "goomcafe keys set", and kept in the table
// cafe_keys, sealed with the setting GOOMCAFE_SECRET_KEY (package
// platform/secretbox). Only this package reads that table.
//
// A key is read where it is used, at each use: a key stored while the
// server runs is used from the next check or buzz on, with no restart. It
// never goes into a log, an API answer, an event or a phone.
package keys

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"goomcafe.et/server/internal/keys/keysdb"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/logx"
	"goomcafe.et/server/internal/platform/secretbox"
)

// Name names one of the keys. It is also the place each is sealed for.
type Name string

const (
	// GoomVerify is the cafe's partner key at Goom Verify, made in Goom
	// Verify's admin console and shown there once.
	GoomVerify Name = "goomverify"
	// Buzz is the cafe's key at the buzz relay.
	Buzz Name = "buzz"
)

// Names lists the keys, in the order "goomcafe keys status" shows them.
var Names = []Name{GoomVerify, Buzz}

// The shortest key of each kind. The relay takes no shorter one either.
const (
	MinGoomVerifyLen = 16
	MinBuzzLen       = 32
	maxLen           = 512
)

var (
	// ErrUnknown is a name that is not one of Names.
	ErrUnknown = errors.New("there is no such key: use goomverify or buzz")
	// ErrNotStored is a key that was never stored.
	ErrNotStored = errors.New("the key is not stored")
)

// Store keeps the keys in the database.
type Store struct {
	db  *db.DB
	box *secretbox.Box
}

// New returns the keys of the database, sealed and opened with box.
func New(database *db.DB, box *secretbox.Box) *Store {
	return &Store{db: database, box: box}
}

// Check says what is wrong with a key typed for name, or nil. The message
// never repeats the key.
func Check(name Name, key string) error {
	min := 0
	switch name {
	case GoomVerify:
		min = MinGoomVerifyLen
	case Buzz:
		min = MinBuzzLen
	default:
		return ErrUnknown
	}
	if n := len(key); n < min || n > maxLen {
		return fmt.Errorf("the %s key has %d characters: it has %d to %d", name, n, min, maxLen)
	}
	if strings.IndexFunc(key, func(r rune) bool { return r > unicode.MaxASCII || !unicode.IsGraphic(r) || r == ' ' }) >= 0 {
		return fmt.Errorf("the %s key has a space, or a character that is not a letter, a digit or a sign", name)
	}
	return nil
}

// Set seals key and stores it as name, in place of the one before.
func (s *Store) Set(ctx context.Context, name Name, key string) error {
	if err := Check(name, key); err != nil {
		return err
	}
	sealed := s.box.Seal([]byte(key), string(name))
	q := keysdb.New(s.db)
	var err error
	switch name {
	case GoomVerify:
		err = q.StoreGoomVerifyKey(ctx, sealed)
	case Buzz:
		err = q.StoreBuzzKey(ctx, sealed)
	}
	if err != nil {
		return fmt.Errorf("store the %s key: %w", name, err)
	}
	return nil
}

// Get returns the key stored as name: ErrNotStored when none is, and
// secretbox.ErrCannotOpen when it was sealed with another
// GOOMCAFE_SECRET_KEY.
func (s *Store) Get(ctx context.Context, name Name) (logx.Secret, error) {
	stored, err := keysdb.New(s.db).StoredKeys(ctx)
	if db.IsNoRows(err) {
		return "", ErrNotStored
	}
	if err != nil {
		return "", fmt.Errorf("read the %s key: %w", name, err)
	}
	var sealed []byte
	switch name {
	case GoomVerify:
		sealed = stored.GoomverifyKey
	case Buzz:
		sealed = stored.BuzzKey
	default:
		return "", ErrUnknown
	}
	if sealed == nil {
		return "", ErrNotStored
	}
	plain, err := s.box.Open(sealed, string(name))
	if err != nil {
		return "", fmt.Errorf("the %s key: %w", name, err)
	}
	return logx.Secret(plain), nil
}

// Func returns Get for one key, as the clients that use it take it.
func (s *Store) Func(name Name) func(context.Context) (logx.Secret, error) {
	return func(ctx context.Context) (logx.Secret, error) { return s.Get(ctx, name) }
}
