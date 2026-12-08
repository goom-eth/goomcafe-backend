package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCommands(t *testing.T) {
	cases := []struct {
		args       []string
		wantCode   int
		wantStdout string
		wantStderr string
	}{
		{[]string{"version"}, 0, "goomcafe-server", ""},
		{[]string{"help"}, 0, "Usage: goomcafe", ""},
		{[]string{"--help"}, 0, "Usage: goomcafe", ""},
		{[]string{"migrate-everything"}, 2, "", `unknown command "migrate-everything"`},
	}
	for _, c := range cases {
		var stdout, stderr bytes.Buffer
		code := run(c.args, &stdout, &stderr)
		if code != c.wantCode {
			t.Errorf("%v: exit code %d, want %d", c.args, code, c.wantCode)
		}
		if !strings.Contains(stdout.String(), c.wantStdout) {
			t.Errorf("%v: stdout = %q, want %q in it", c.args, stdout.String(), c.wantStdout)
		}
		if !strings.Contains(stderr.String(), c.wantStderr) {
			t.Errorf("%v: stderr = %q, want %q in it", c.args, stderr.String(), c.wantStderr)
		}
	}
}

func TestServeRefusesABadConfiguration(t *testing.T) {
	t.Chdir(t.TempDir()) // no .env here
	t.Setenv("GOOMCAFE_HTTP_ADDR", "not-an-address")
	t.Setenv("GOOMCAFE_LOG_LEVEL", "verbose")

	var stdout, stderr bytes.Buffer
	if code := run([]string{"serve"}, &stdout, &stderr); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	for _, want := range []string{"GOOMCAFE_HTTP_ADDR", "GOOMCAFE_LOG_LEVEL"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr does not name %s:\n%s", want, stderr.String())
		}
	}
}

func TestHealthcheckFailsWhenNothingListens(t *testing.T) {
	t.Chdir(t.TempDir())
	t.Setenv("GOOMCAFE_HTTP_ADDR", "127.0.0.1:1") // nothing listens on port 1

	var stdout, stderr bytes.Buffer
	if code := run([]string{"healthcheck"}, &stdout, &stderr); code != 1 {
		t.Errorf("exit code = %d, want 1", code)
	}
	if !strings.Contains(stderr.String(), "not alive") {
		t.Errorf("stderr = %q", stderr.String())
	}
}
