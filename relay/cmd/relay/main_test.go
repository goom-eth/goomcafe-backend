package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"goomcafe.et/relay/buzzrelay"
)

func settings(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

// With nothing set, the relay serves the development cafe with the
// stand-in sender, from this machine and private networks only.
func TestTheDevelopmentCafe(t *testing.T) {
	opts, err := options(settings(nil), slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := opts.Sender.(buzzrelay.LogSender); !ok {
		t.Errorf("the sender: %T", opts.Sender)
	}
	if len(opts.Cafes) != 1 || opts.Cafes[0].KeySHA256 != buzzrelay.KeySHA256(DevKey) {
		t.Fatalf("the cafes: %+v", opts.Cafes)
	}
	for addr, want := range map[string]bool{"127.0.0.1": true, "172.29.68.20": true, "192.168.1.4": true, "203.0.113.5": false} {
		got := false
		for _, p := range opts.Cafes[0].From {
			got = got || p.Contains(netip.MustParseAddr(addr))
		}
		if got != want {
			t.Errorf("from %s: %v", addr, got)
		}
	}
}

// The stand-in sender drops every buzz: the relay warns at start that
// none is sent, whatever else is set; Google's sender does not.
func TestTheLogSenderWarnsThatNoBuzzIsSent(t *testing.T) {
	cafes := `[{"name":"entoto","key_sha256":"` + buzzrelay.KeySHA256("entoto-key") + `","from":["203.0.113.5/32"]}]`
	for _, sender := range []string{"", "log"} {
		var buf bytes.Buffer
		log := slog.New(slog.NewTextHandler(&buf, nil))
		if _, err := options(settings(map[string]string{"RELAY_SENDER": sender, "RELAY_CAFES": cafes}), log); err != nil {
			t.Fatal(err)
		}
		if out := buf.String(); !strings.Contains(out, "level=WARN") || !strings.Contains(out, "NOT sent") {
			t.Errorf("RELAY_SENDER=%q: no warning that buzzes are not sent: %s", sender, out)
		}
	}
}

func TestSettings(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	cafes := `[{"name":"entoto","key_sha256":"` + buzzrelay.KeySHA256("entoto-key") + `","from":["203.0.113.5/32"]}]`
	opts, err := options(settings(map[string]string{"RELAY_CAFES": cafes, "RELAY_TRUSTED_PROXY": "172.29.68.10/32, 10.0.0.0/8"}), log)
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Cafes) != 1 || opts.Cafes[0].Name != "entoto" || opts.Cafes[0].From[0] != netip.MustParsePrefix("203.0.113.5/32") ||
		len(opts.TrustedProxies) != 2 {
		t.Errorf("the options: %+v", opts)
	}
	if _, err := buzzrelay.New(opts); err != nil {
		t.Error(err)
	}

	// Google's sender needs a key file and the real cafes.
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "key.json")
	if err := os.WriteFile(keyFile, []byte(`{"type":"service_account"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, vars := range map[string]map[string]string{
		"an unknown sender":   {"RELAY_SENDER": "pigeon"},
		"fcm with no file":    {"RELAY_SENDER": "fcm", "RELAY_CAFES": cafes},
		"fcm with a bad file": {"RELAY_SENDER": "fcm", "RELAY_GOOGLE_KEY_FILE": keyFile, "RELAY_CAFES": cafes},
		"cafes not JSON":      {"RELAY_CAFES": "entoto"},
		"a bad proxy":         {"RELAY_TRUSTED_PROXY": "caddy"},
	} {
		if _, err := options(settings(vars), log); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// serviceAccountKey is a service account key file as Google makes them, with
// a private key made for the test.
func serviceAccountKey(t *testing.T) string {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(map[string]string{
		"type": "service_account", "project_id": "goom-cafe", "client_email": "relay@goom-cafe.iam.gserviceaccount.com",
		"private_key": string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})),
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// Google's key comes from its file, or, where a host gives settings and not
// files (Railway), from its contents: one of them, never both.
func TestTheGoogleKeyFromAFileOrASetting(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	cafes := `[{"name":"entoto","key_sha256":"` + buzzrelay.KeySHA256("entoto-key") + `","from":["203.0.113.5/32"]}]`
	key := serviceAccountKey(t)
	keyFile := filepath.Join(t.TempDir(), "key.json")
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, vars := range map[string]map[string]string{
		"the file":    {"RELAY_GOOGLE_KEY_FILE": keyFile},
		"the setting": {"RELAY_GOOGLE_KEY": key},
	} {
		vars["RELAY_SENDER"], vars["RELAY_CAFES"] = "fcm", cafes
		opts, err := options(settings(vars), log)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		if _, ok := opts.Sender.(*buzzrelay.FCM); !ok {
			t.Errorf("%s: the sender is %T", name, opts.Sender)
		}
	}
	for name, vars := range map[string]map[string]string{
		"both":                {"RELAY_GOOGLE_KEY_FILE": keyFile, "RELAY_GOOGLE_KEY": key},
		"neither":             {},
		"a setting not a key": {"RELAY_GOOGLE_KEY": `{"type":"service_account"}`},
	} {
		vars["RELAY_SENDER"], vars["RELAY_CAFES"] = "fcm", cafes
		_, err := options(settings(vars), log)
		if err == nil {
			t.Errorf("%s: accepted", name)
		} else if strings.Contains(err.Error(), "PRIVATE KEY") {
			t.Errorf("%s: the error holds the key: %v", name, err)
		}
	}
}

func TestAnUnknownCommand(t *testing.T) {
	if code := run([]string{"dance"}, settings(nil), io.Discard); code != 2 {
		t.Errorf("exit %d", code)
	}
}
