package secretbox_test

import (
	"bytes"
	"errors"
	"testing"

	"goomcafe.et/server/internal/platform/secretbox"
)

const secret = "a-secret-key-of-the-test-only-0123456789"

func TestASealedValueOpens(t *testing.T) {
	box := secretbox.New(secret)
	plain := []byte("the partner key")
	sealed := box.Seal(plain, "goomverify_key")
	if bytes.Contains(sealed, plain) {
		t.Fatal("the sealed value holds the plain text")
	}
	got, err := box.Open(sealed, "goomverify_key")
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(plain) {
		t.Errorf("opened %q, want %q", got, plain)
	}
	// Another box of the same secret opens it too: after a restart.
	if _, err := secretbox.New(secret).Open(sealed, "goomverify_key"); err != nil {
		t.Errorf("another box of the same secret: %v", err)
	}
}

func TestEachSealDiffers(t *testing.T) {
	box := secretbox.New(secret)
	if bytes.Equal(box.Seal([]byte("k"), "p"), box.Seal([]byte("k"), "p")) {
		t.Error("two seals of the same value are the same: the nonce is not new")
	}
}

func TestWhatDoesNotOpen(t *testing.T) {
	box := secretbox.New(secret)
	sealed := box.Seal([]byte("the buzz key"), "buzz_key")
	changed := bytes.Clone(sealed)
	changed[len(changed)-1] ^= 1

	for name, open := range map[string]func() ([]byte, error){
		"another secret": func() ([]byte, error) { return secretbox.New(secret+"x").Open(sealed, "buzz_key") },
		"another place":  func() ([]byte, error) { return box.Open(sealed, "goomverify_key") },
		"changed":        func() ([]byte, error) { return box.Open(changed, "buzz_key") },
		"too short":      func() ([]byte, error) { return box.Open(sealed[:20], "buzz_key") },
		"empty":          func() ([]byte, error) { return box.Open(nil, "buzz_key") },
	} {
		if _, err := open(); !errors.Is(err, secretbox.ErrCannotOpen) {
			t.Errorf("%s: err = %v, want ErrCannotOpen", name, err)
		}
	}
}
