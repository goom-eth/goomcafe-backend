package buzzrelay

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"
)

// TestGoogleForReal sends through our real Google project. It runs only
// when RELAY_TEST_GOOGLE_KEY_FILE names the service account's key file
// (relay/README.md), never in the ordinary tests:
//
//	RELAY_TEST_GOOGLE_KEY_FILE=~/goom-cafe-relay.json go test -run TestGoogleForReal -v ./buzzrelay
//
// Google must give the relay an access token (the key works, and the
// account may send), and answer a made-up token as "not a phone's", which
// it does only after it has accepted the request. With
// RELAY_TEST_PHONE_TOKEN, a phone's real token, that phone is buzzed too.
func TestGoogleForReal(t *testing.T) {
	file := os.Getenv("RELAY_TEST_GOOGLE_KEY_FILE")
	if file == "" {
		t.Skip("RELAY_TEST_GOOGLE_KEY_FILE is not set")
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	f, err := NewFCM(raw)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if _, err := f.accessToken(ctx); err != nil {
		t.Fatalf("Google gives no access token: %v", err)
	}
	t.Logf("Google gave project %s's service account an access token", f.project)

	if err := f.Send(ctx, "a-made-up-token-of-no-phone", "Goom Cafe test", nil); !errors.Is(err, ErrUnregistered) {
		t.Fatalf("a made-up token: %v, not ErrUnregistered", err)
	}
	t.Log("Google took the message, and refused the made-up token as no phone's")

	if phone := os.Getenv("RELAY_TEST_PHONE_TOKEN"); phone != "" {
		if err := f.Send(ctx, phone, "Goom Cafe test: a buzz from the relay", nil); err != nil {
			t.Fatalf("to the phone: %v", err)
		}
		t.Log("Google took a buzz for the phone: it should show now")
	}
}
