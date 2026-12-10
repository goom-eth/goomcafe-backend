package passhash

import (
	"errors"
	"strings"
	"testing"
)

func TestHashAndMatch(t *testing.T) {
	hash, err := Hash("4821")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(hash, "4821") || !strings.HasPrefix(hash, "$2") {
		t.Errorf("hash = %q, want a bcrypt hash that does not hold the PIN", hash)
	}
	if !Matches(hash, "4821") {
		t.Error("the right PIN does not match")
	}
	if Matches(hash, "4822") || Matches(hash, "") || Matches(hash, " 4821") {
		t.Error("a wrong PIN matches")
	}

	// The same secret hashes differently each time: two people with the same
	// PIN cannot be found by comparing hashes.
	again, _ := Hash("4821")
	if again == hash {
		t.Error("two hashes of one PIN are equal")
	}
}

func TestHashRefusesWhatBcryptCannotKeep(t *testing.T) {
	if _, err := Hash(""); !errors.Is(err, ErrEmpty) {
		t.Errorf("empty: err = %v", err)
	}
	if _, err := Hash(strings.Repeat("a", MaxLen+1)); !errors.Is(err, ErrTooLong) {
		t.Errorf("73 bytes: err = %v", err)
	}
	if _, err := Hash(strings.Repeat("a", MaxLen)); err != nil {
		t.Errorf("72 bytes should be accepted: %v", err)
	}
}

func TestADamagedHashNeverMatches(t *testing.T) {
	for _, hash := range []string{"", "x", "$2a$10$tooshort", "4821"} {
		if Matches(hash, "4821") {
			t.Errorf("Matches(%q) = true", hash)
		}
	}
	if Matches("$2a$10$abcdefghijklmnopqrstuuJ4n0rmF0Z3qd5m1UZ8e0q5pXq0o2y3K", strings.Repeat("a", MaxLen+1)) {
		t.Error("a secret over 72 bytes matched")
	}
}

func TestDecoyNeverMatches(t *testing.T) {
	for _, secret := range []string{"", "4821", "a secret nobody has"} {
		if Decoy(secret) {
			t.Errorf("Decoy(%q) = true", secret)
		}
	}
}

func TestSHA256(t *testing.T) {
	// The SHA-256 of "abc", from FIPS 180-2.
	if got, want := SHA256("abc"), "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"; got != want {
		t.Errorf("SHA256(abc) = %s, want %s", got, want)
	}
}
