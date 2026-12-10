package auth_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"goomcafe.et/server/internal/auth"
	"goomcafe.et/server/internal/platform/apierr"
)

// GOO-88's "done when", in part: a waiter logs in only from a phone that
// joined, and a removed phone is refused.
func TestAWaiterLogsInOnlyFromAJoinedPhone(t *testing.T) {
	w := newWorld(t)
	// A phone of his that was removed.
	w.exec(`INSERT INTO staff_devices (staff_id, secret_hash, removed_at, removed_by)
		SELECT $1, encode(sha256('OLDPHONEOLDPHONEOLDPHONEOL'::bytea), 'hex'), now(), $2`, w.waiter, w.manager)

	for _, c := range []struct {
		name, phone, code, pin string
		want                   string
	}{
		{"no phone", "", "1042", pin, string(auth.CodeInvalidCredentials)},
		{"his phone and a wrong PIN", phones["1042"], "1042", "0000", string(auth.CodeInvalidCredentials)},
		{"a phone nobody joined", "NOBODYSPHONENOBODYSPHONENO", "1042", pin, string(auth.CodeDeviceRemoved)},
		{"another waiter's phone", phones["2077"], "1042", pin, string(auth.CodeDeviceRemoved)},
		{"his phone that was removed", "OLDPHONEOLDPHONEOLDPHONEOL", "1042", pin, string(auth.CodeDeviceRemoved)},
	} {
		a := w.loginFrom(c.phone, c.code, c.pin)
		if a.status != http.StatusBadRequest || string(a.errorCode()) != c.want {
			t.Errorf("%s: status %d body %s, want 400 %s", c.name, a.status, a.body, c.want)
		}
	}

	// From his phone he logs in, and the phone is seen.
	w.clock.Advance(time.Hour)
	if a := w.loginFrom(phones["1042"], "1042", pin); a.status != http.StatusOK {
		t.Fatalf("from his phone: status %d body %s", a.status, a.body)
	}
	var seen time.Time
	if err := w.db.QueryRow(context.Background(), `SELECT last_seen_at FROM staff_devices WHERE id = $1`, w.dawitsPhone).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if !seen.Equal(w.clock.Now()) {
		t.Errorf("the phone was last seen at %v, want %v", seen, w.clock.Now())
	}

	// A manager needs no phone, and a phone's secret sent with his login is
	// not used.
	for _, phone := range []string{"", phones["1042"], "NOBODYSPHONENOBODYSPHONENO"} {
		if a := w.loginFrom(phone, "M01", pin); a.status != http.StatusOK {
			t.Errorf("the manager with the phone %q: status %d body %s", phone, a.status, a.body)
		}
	}

	if a := w.loginFrom(string(make([]byte, 129)), "1042", pin); a.status != http.StatusUnprocessableEntity {
		t.Errorf("a secret too long: status %d body %s", a.status, a.body)
	}
}

func TestARemovedPhoneIsRefusedAtOnce(t *testing.T) {
	w := newWorld(t)
	dawit := w.token(w.loginStaff("1042", pin))
	hana := w.token(w.loginStaff("2077", pin))
	if a := w.get("/probe/staff", dawit); a.status != http.StatusOK {
		t.Fatalf("before: status %d", a.status)
	}

	w.exec(`UPDATE staff_devices SET removed_at = now(), removed_by = $2 WHERE id = $1`, w.dawitsPhone, w.manager)

	// Whatever his token, the phone is signed out, and must join again.
	a := w.get("/probe/staff", dawit)
	if a.status != http.StatusUnauthorized || a.errorCode() != apierr.CodeSignedOut {
		t.Errorf("the next request: status %d body %s, want 401 signed_out", a.status, a.body)
	}
	if a := w.loginStaff("1042", pin); a.errorCode() != auth.CodeDeviceRemoved {
		t.Errorf("logging in again: status %d body %s, want device_removed", a.status, a.body)
	}
	// Nobody else's phone is touched.
	if a := w.get("/probe/staff", hana); a.status != http.StatusOK {
		t.Errorf("Hana's phone: status %d", a.status)
	}
}
