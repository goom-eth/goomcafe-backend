package main

import (
	"bytes"
	"strings"
	"testing"

	"goomcafe.et/server/internal/platform/dbtest"
)

const (
	testPartnerKey = "S3CRETKEY-partner-0001"
	testBuzzKey    = "S3CRETKEY-buzz-of-the-test-0123456789"
)

// keysCommand runs "goomcafe keys" on its own database, with stdin.
func keysCommand(t *testing.T, databaseURL, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	t.Chdir(t.TempDir()) // no .env here
	t.Setenv("GOOMCAFE_DATABASE_URL", databaseURL)
	var out, errOut bytes.Buffer
	code = keysCmd(args, strings.NewReader(stdin), &out, &errOut)
	return code, out.String(), errOut.String()
}

func TestKeysCommand(t *testing.T) {
	url := dbtest.NewURL(t)

	code, stdout, stderr := keysCommand(t, url, "", "status")
	if code != 0 || !strings.Contains(stdout, "goomverify  not stored: goomcafe keys set goomverify") ||
		!strings.Contains(stdout, "buzz        not stored") {
		t.Fatalf("status with no key: exit %d\n%s%s", code, stdout, stderr)
	}

	// Typed with the Enter of a Windows terminal; the spaces around it go.
	code, stdout, stderr = keysCommand(t, url, "  "+testPartnerKey+" \r\n", "set", "goomverify")
	if code != 0 || !strings.Contains(stdout, "The goomverify key is stored") {
		t.Fatalf("set goomverify: exit %d\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr = keysCommand(t, url, testBuzzKey, "set", "buzz")
	if code != 0 || !strings.Contains(stdout, "next buzz") {
		t.Fatalf("set buzz, with no Enter: exit %d\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr = keysCommand(t, url, "", "status")
	if code != 0 || !strings.Contains(stdout, "goomverify  stored") || !strings.Contains(stdout, "buzz        stored") {
		t.Errorf("status with both: exit %d\n%s%s", code, stdout, stderr)
	}
	if strings.Contains(stdout+stderr, "S3CRETKEY") {
		t.Error("status shows a key")
	}

	// Another secret key cannot open them: status says so, and fails.
	t.Setenv("GOOMCAFE_SECRET_KEY", "another-secret-key-0123456789abcdef")
	code, stdout, stderr = keysCommand(t, url, "", "status")
	if code != 1 || strings.Count(stdout, "does not open with this GOOMCAFE_SECRET_KEY") != 2 {
		t.Errorf("status with another secret key: exit %d\n%s%s", code, stdout, stderr)
	}
}

func TestKeysCommandRefusesBadInput(t *testing.T) {
	url := dbtest.NewURL(t)
	for _, c := range []struct {
		stdin string
		args  []string
		want  string
	}{
		{"", nil, "Usage:"},
		{"", []string{"set"}, "Usage:"},
		{"", []string{"show", "buzz"}, "Usage:"},
		{testBuzzKey, []string{"set", "printer"}, "no such key"},
		{"", []string{"set", "buzz"}, "no key was given"},
		{"\n" + testBuzzKey, []string{"set", "buzz"}, "no key was given"},
		{"S3CRETKEY-short", []string{"set", "buzz"}, "it has 32 to 512"},
		{strings.Repeat("S3CRETKEY", 200), []string{"set", "buzz"}, "longer than any key"},
	} {
		code, stdout, stderr := keysCommand(t, url, c.stdin, c.args...)
		if code != 2 || !strings.Contains(stderr, c.want) {
			t.Errorf("%v: exit %d, want 2 and %q\n%s%s", c.args, code, c.want, stdout, stderr)
		}
		if strings.Contains(stdout+stderr, "S3CRETKEY") {
			t.Errorf("%v: the output repeats the key", c.args)
		}
	}
	// None of them stored anything.
	if code, stdout, _ := keysCommand(t, url, "", "status"); code != 0 || strings.Contains(stdout, " stored\n") {
		t.Errorf("after refusals:\n%s", stdout)
	}
}

func TestKeysCommandHelp(t *testing.T) {
	var out, errOut bytes.Buffer
	if code := run([]string{"keys", "-h"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), "goomcafe keys set goomverify") {
		t.Errorf("keys -h: exit %d\n%s%s", code, out.String(), errOut.String())
	}
}
