package main

import (
	"bytes"
	"context"
	"regexp"
	"strings"
	"testing"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/passhash"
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
		{[]string{"migrate"}, 2, "", `"goomcafe migrate up"`},
		{[]string{"migrate", "sideways"}, 2, "", `"goomcafe migrate up"`},
		{[]string{"migrate", "up", "now"}, 2, "", `"goomcafe migrate up"`},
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

// command runs one command with the given database and returns what it
// printed.
func command(t *testing.T, databaseURL string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	t.Chdir(t.TempDir()) // no .env here
	t.Setenv("GOOMCAFE_DATABASE_URL", databaseURL)
	var out, errOut bytes.Buffer
	code = run(args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// The task's "done when", through the program's own commands: migrations run
// up and down on a clean database.
func TestMigrateCommands(t *testing.T) {
	url := dbtest.NewEmptyURL(t)

	code, stdout, stderr := command(t, url, "migrate", "status")
	if code != 0 || !strings.Contains(stdout, "pending") || !strings.Contains(stdout, "the database is at version 0") {
		t.Fatalf("status on a new database: exit %d\n%s%s", code, stdout, stderr)
	}

	code, stdout, stderr = command(t, url, "migrate", "up")
	if code != 0 || !strings.Contains(stdout, "applied  00001_") || strings.Contains(stdout, "at version 0;") {
		t.Fatalf("up: exit %d\n%s%s", code, stdout, stderr)
	}

	code, stdout, stderr = command(t, url, "migrate", "up")
	if code != 0 || !strings.Contains(stdout, "nothing to apply") {
		t.Errorf("a second up: exit %d\n%s%s", code, stdout, stderr)
	}

	code, stdout, stderr = command(t, url, "migrate", "status")
	if code != 0 || strings.Contains(stdout, "pending") || !strings.Contains(stdout, "applied 20") {
		t.Errorf("status after up: exit %d\n%s%s", code, stdout, stderr)
	}

	code, stdout, stderr = command(t, url, "migrate", "down")
	if code != 0 || !strings.Contains(stdout, "undone   0") {
		t.Errorf("down: exit %d\n%s%s", code, stdout, stderr)
	}
	code, stdout, _ = command(t, url, "migrate", "status")
	if code != 0 || strings.Count(stdout, "pending") != 1 {
		t.Errorf("status after one down should show one pending migration:\n%s", stdout)
	}
}

// Going down deletes what the migration created, data included. On the live
// database that is never a command away.
func TestMigrateDownIsRefusedInProd(t *testing.T) {
	url := dbtest.NewURL(t)
	t.Setenv("GOOMCAFE_ENV", "prod")

	code, stdout, stderr := command(t, url, "migrate", "down")
	if code != 1 || !strings.Contains(stderr, "refused in prod") {
		t.Errorf("down in prod: exit %d\n%s%s", code, stdout, stderr)
	}
	// Nothing was undone.
	code, stdout, _ = command(t, url, "migrate", "status")
	if code != 0 || strings.Contains(stdout, "pending") {
		t.Errorf("after the refusal every migration should still be applied:\n%s", stdout)
	}
	// Up is allowed in prod: it is how a release reaches the database.
	if code, stdout, stderr := command(t, url, "migrate", "up"); code != 0 {
		t.Errorf("up in prod: exit %d\n%s%s", code, stdout, stderr)
	}
}

// The server never migrates by itself, and never runs on a database of
// another version.
func TestServeRefusesADatabaseOfAnotherVersion(t *testing.T) {
	url := dbtest.NewEmptyURL(t) // version 0
	t.Setenv("GOOMCAFE_HTTP_ADDR", "127.0.0.1:0")

	code, stdout, stderr := command(t, url, "serve")
	if code != 1 || !strings.Contains(stdout, "goomcafe migrate up") {
		t.Errorf("serve on an unmigrated database: exit %d\n%s%s", code, stdout, stderr)
	}
	if strings.Contains(stdout, "server started") {
		t.Errorf("the server started on an unmigrated database:\n%s", stdout)
	}
}

// No database: stop at once, say so, and never print the password.
func TestCommandsFailWithoutADatabase(t *testing.T) {
	const nowhere = "postgres://cafe:S3CRETPW@127.0.0.1:1/cafe?sslmode=disable&connect_timeout=2"
	t.Setenv("GOOMCAFE_HTTP_ADDR", "127.0.0.1:0")

	for _, args := range [][]string{{"serve"}, {"migrate", "up"}, {"migrate", "status"}} {
		code, stdout, stderr := command(t, nowhere, args...)
		all := stdout + stderr
		if code != 1 || !strings.Contains(all, "cannot use the database") {
			t.Errorf("%v with no database: exit %d\n%s", args, code, all)
		}
		if strings.Contains(all, "S3CRETPW") {
			t.Errorf("%v: the output shows the password:\n%s", args, all)
		}
	}
}

func TestABadDatabaseAddressIsNeverRepeated(t *testing.T) {
	code, stdout, stderr := command(t, "mysql://cafe:S3CRETPW@db/cafe", "migrate", "up")
	all := stdout + stderr
	if code != 1 || !strings.Contains(all, "GOOMCAFE_DATABASE_URL") {
		t.Errorf("exit %d\n%s", code, all)
	}
	if strings.Contains(all, "S3CRETPW") {
		t.Errorf("the output shows the password:\n%s", all)
	}
}

func TestPercentToBasisPoints(t *testing.T) {
	good := map[string]int32{"15": 1500, "15%": 1500, " 15 % ": 1500, "15.5": 1550, "15.25": 1525, "0": 0, "0.5": 50, ".5": 50, "100": 10000}
	for in, want := range good {
		if got, err := percentToBasisPoints(in); err != nil || got != want {
			t.Errorf("percentToBasisPoints(%q) = %d, %v; want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "  ", "%", "fifteen", "-1", "15.123", "100.01", "101", "1e2", "15,5"} {
		if got, err := percentToBasisPoints(in); err == nil {
			t.Errorf("percentToBasisPoints(%q) = %d, want it refused", in, got)
		}
	}
}

var setupArgs = []string{"setup", "-cafe", "Entoto Cafe", "-calendar", "ethiopian", "-vat", "15.5", "-owner", "Almaz Tesfaye", "-phone", "0911 23 45 67"}

// "goomcafe setup" makes an empty installation usable, once, and shows the
// owner's first password.
func TestSetupCommand(t *testing.T) {
	url := dbtest.NewURL(t)

	code, stdout, stderr := command(t, url, setupArgs...)
	if code != 0 {
		t.Fatalf("setup: exit %d\n%s%s", code, stdout, stderr)
	}
	password := regexp.MustCompile(`password\s+(\S+)`).FindStringSubmatch(stdout)
	if !strings.Contains(stdout, "+251911234567") || password == nil || len(password[1]) != 19 {
		t.Fatalf("setup should print the login and the first password:\n%s", stdout)
	}

	database, err := db.Open(context.Background(), url, db.Options{MaxConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var vat int
	var hash string
	if err := database.QueryRow(context.Background(),
		"SELECT c.vat_rate_bp, s.secret_hash FROM cafe c, staff s WHERE s.role = 'owner'").Scan(&vat, &hash); err != nil {
		t.Fatal(err)
	}
	if vat != 1550 {
		t.Errorf("vat_rate_bp = %d, want 1550 for 15.5 percent", vat)
	}
	if !passhash.Matches(hash, password[1]) {
		t.Error("the printed password is not the one that was stored")
	}

	// Once only.
	code, stdout, stderr = command(t, url, setupArgs...)
	if code != 1 || !strings.Contains(stderr, "already set up") || strings.Contains(stdout, "password") {
		t.Errorf("a second setup: exit %d\n%s%s", code, stdout, stderr)
	}
}

func TestSetupCommandRefusesBadInput(t *testing.T) {
	url := dbtest.NewURL(t)
	with := func(flag, value string) []string {
		args := append([]string(nil), setupArgs...)
		for i := range args {
			if args[i] == flag {
				args[i+1] = value
			}
		}
		return args
	}
	cases := map[string][]string{
		"the calendar":     with("-calendar", "lunar"),
		"the VAT rate":     with("-vat", "a lot"),
		"is required":      with("-vat", ""),
		"phone number":     with("-phone", "1042"),
		"the cafe's name":  with("-cafe", " "),
		"not defined":      append(append([]string(nil), setupArgs...), "-password", "x"),
		"takes flags only": append(append([]string(nil), setupArgs...), "extra"),
	}
	for want, args := range cases {
		code, stdout, stderr := command(t, url, args...)
		if code != 2 || !strings.Contains(stderr, want) || strings.Contains(stdout, "password") {
			t.Errorf("%v: exit %d, want 2 and %q in:\n%s%s", args[1:], code, want, stdout, stderr)
		}
	}
	if code, _, stderr := command(t, url, "setup", "-h"); code != 0 || !strings.Contains(stderr, "Usage: goomcafe setup") {
		t.Errorf("setup -h: exit %d\n%s", code, stderr)
	}
}

func TestSetupNeedsAMigratedDatabase(t *testing.T) {
	code, stdout, stderr := command(t, dbtest.NewEmptyURL(t), setupArgs...)
	if code != 1 || !strings.Contains(stderr, "goomcafe migrate up") {
		t.Errorf("setup on an empty database: exit %d\n%s%s", code, stdout, stderr)
	}
}
