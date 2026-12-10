package keys_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"goomcafe.et/server/internal/keys"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/secretbox"
)

const (
	secret     = "the-secret-key-of-this-test-only-012345"
	partnerKey = "partner-key-of-the-test-0001"
	buzzKey    = "buzz-key-of-the-test-only-0123456789"
)

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestAStoredKeyIsReadBack(t *testing.T) {
	store := keys.New(dbtest.New(t), secretbox.New(secret))
	for _, name := range keys.Names {
		if _, err := store.Get(ctx(t), name); !errors.Is(err, keys.ErrNotStored) {
			t.Errorf("%s before any key is stored: err = %v, want ErrNotStored", name, err)
		}
	}
	if err := store.Set(ctx(t), keys.GoomVerify, partnerKey); err != nil {
		t.Fatal(err)
	}
	// One key stored, the other is still not.
	if _, err := store.Get(ctx(t), keys.Buzz); !errors.Is(err, keys.ErrNotStored) {
		t.Errorf("buzz, with only the other stored: err = %v, want ErrNotStored", err)
	}
	if err := store.Set(ctx(t), keys.Buzz, buzzKey); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[keys.Name]string{keys.GoomVerify: partnerKey, keys.Buzz: buzzKey} {
		got, err := store.Get(ctx(t), name)
		if err != nil {
			t.Fatal(err)
		}
		if got.Reveal() != want {
			t.Errorf("%s = another key", name)
		}
	}
	// Func reads the key at each call: a new key is used at once.
	read := store.Func(keys.Buzz)
	if err := store.Set(ctx(t), keys.Buzz, buzzKey+"-new"); err != nil {
		t.Fatal(err)
	}
	if got, err := read(ctx(t)); err != nil || got.Reveal() != buzzKey+"-new" {
		t.Errorf("Func after a new key: err = %v, or the key before", err)
	}
}

// The done-when of GOO-117: the database never holds a key in plain text.
func TestTheDatabaseHoldsNoKeyInPlainText(t *testing.T) {
	database := dbtest.New(t)
	store := keys.New(database, secretbox.New(secret))
	if err := store.Set(ctx(t), keys.GoomVerify, partnerKey); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx(t), keys.Buzz, buzzKey); err != nil {
		t.Fatal(err)
	}
	var gv, buzz []byte
	if err := database.QueryRow(ctx(t), `SELECT goomverify_key, buzz_key FROM cafe_keys`).Scan(&gv, &buzz); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{partnerKey, buzzKey} {
		if bytes.Contains(gv, []byte(key)) || bytes.Contains(buzz, []byte(key)) {
			t.Error("cafe_keys holds a key in plain text")
		}
	}
}

func TestAnotherSecretKeyCannotOpenTheKeys(t *testing.T) {
	database := dbtest.New(t)
	if err := keys.New(database, secretbox.New(secret)).Set(ctx(t), keys.Buzz, buzzKey); err != nil {
		t.Fatal(err)
	}
	_, err := keys.New(database, secretbox.New(secret+"-other")).Get(ctx(t), keys.Buzz)
	if !errors.Is(err, secretbox.ErrCannotOpen) {
		t.Errorf("err = %v, want ErrCannotOpen", err)
	}
	if err != nil && strings.Contains(err.Error(), buzzKey) {
		t.Error("the error repeats the key")
	}
}

// A key sealed for one place does not open in the other: a copied column
// gives nothing.
func TestAKeyCopiedToTheOtherColumnDoesNotOpen(t *testing.T) {
	database := dbtest.New(t)
	store := keys.New(database, secretbox.New(secret))
	if err := store.Set(ctx(t), keys.Buzz, buzzKey); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(ctx(t), `UPDATE cafe_keys SET goomverify_key = buzz_key`); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx(t), keys.GoomVerify); !errors.Is(err, secretbox.ErrCannotOpen) {
		t.Errorf("err = %v, want ErrCannotOpen", err)
	}
}

func TestWhatAKeyMayBe(t *testing.T) {
	for _, c := range []struct {
		name keys.Name
		key  string
		ok   bool
	}{
		{keys.GoomVerify, partnerKey, true},
		{keys.GoomVerify, "short-key", false},
		{keys.Buzz, buzzKey, true},
		{keys.Buzz, "a-key-of-twenty-chars", false},
		{keys.Buzz, strings.Repeat("k", 513), false},
		{keys.Buzz, "a key with spaces in it, long enough", false},
		{keys.Buzz, "a-key-with-an-é-in-it-long-enough-000", false},
		{keys.Buzz, "a-key-with-a-tab\tin-it-long-enough-000", false},
		{"printer", buzzKey, false},
	} {
		err := keys.Check(c.name, c.key)
		if (err == nil) != c.ok {
			t.Errorf("Check(%s, %d characters) = %v, want ok %v", c.name, len(c.key), err, c.ok)
		}
		if err != nil && len(c.key) > 8 && strings.Contains(err.Error(), c.key) {
			t.Errorf("Check(%s): the message repeats the key", c.name)
		}
	}
}
