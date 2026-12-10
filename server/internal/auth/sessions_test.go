package auth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"goomcafe.et/server/internal/auth"
	"goomcafe.et/server/internal/platform/apierr"
)

// GOO-163: a waiter signs in on the app with the staff code and PIN, and the
// phone's own id; no join code.
func TestAWaiterSignsIn(t *testing.T) {
	w := newWorld(t)
	w.exec(`INSERT INTO buzz_settings (staff_id, setting) VALUES ($1, 'all')`, w.piassaHana)

	w.clock.Advance(time.Hour)
	a := w.signIn(phones["1042"], "1042", pin)
	if a.status != http.StatusOK {
		t.Fatalf("sign in: status %d body %s", a.status, a.body)
	}
	var in auth.SignIn
	if err := json.Unmarshal(a.body, &in); err != nil {
		t.Fatal(err)
	}
	want := auth.Waiter{ID: w.waiter, Name: "Dawit Bekele", StaffCode: "1042", Branch: "Bole", Buzz: "important", OnShift: false}
	if in.Token == "" || in.Waiter != want {
		t.Errorf("signed in as %+v, want %+v", in.Waiter, want)
	}
	if a := w.get("/probe/staff", in.Token); a.status != http.StatusOK {
		t.Errorf("the token: status %d", a.status)
	}
	// The phone he signed in on before is the same phone, seen now.
	var seen time.Time
	if err := w.db.QueryRow(context.Background(), `SELECT last_seen_at FROM staff_devices WHERE id = $1`, w.dawitsPhone).Scan(&seen); err != nil {
		t.Fatal(err)
	}
	if !seen.Equal(w.clock.Now()) {
		t.Errorf("the phone was last seen at %v, want %v", seen, w.clock.Now())
	}

	// Her setting and her "Ready for my shift" come with her.
	w.exec(`UPDATE staff SET on_shift = true WHERE id = $1`, w.piassaHana)
	if err := json.Unmarshal(w.signIn(phones["2077"], "2077", pin).body, &in); err != nil {
		t.Fatal(err)
	}
	if in.Waiter.Buzz != "all" || !in.Waiter.OnShift || in.Waiter.Branch != "Piassa" {
		t.Errorf("Hana: %+v", in.Waiter)
	}

	// A new phone is listed and logged; the first one stays signed in.
	first := w.token(w.signIn(phones["1042"], "1042", pin))
	second := w.token(w.signIn("dawits-new-phone", "1042", pin))
	for name, token := range map[string]string{"the first phone": first, "the second": second} {
		if a := w.get("/probe/staff", token); a.status != http.StatusOK {
			t.Errorf("%s: status %d", name, a.status)
		}
	}
	var phonesOfDawit, joined int
	if err := w.db.QueryRow(context.Background(), `SELECT count(*) FROM staff_devices WHERE staff_id = $1`, w.waiter).Scan(&phonesOfDawit); err != nil {
		t.Fatal(err)
	}
	if err := w.db.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_log WHERE action = 'device.joined' AND staff_id = $1 AND branch_id = $2`, w.waiter, w.bole).Scan(&joined); err != nil {
		t.Fatal(err)
	}
	if phonesOfDawit != 2 || joined != 1 {
		t.Errorf("Dawit has %d phones and %d joined in the log, want 2 and 1", phonesOfDawit, joined)
	}
}

// What the app's sign-in refuses, with the codes its screens know.
func TestWhatSignInRefuses(t *testing.T) {
	w := newWorld(t)
	for _, c := range []struct {
		name, phone, code, pin string
		want                   apierr.Code
	}{
		{"a code nobody has", "a-phone", "9999", pin, auth.CodeUnknownStaff},
		{"a manager's code", "a-phone", "M01", pin, auth.CodeUnknownStaff},
		{"a waiter switched off", "a-phone", "1050", pin, auth.CodeUnknownStaff},
		{"a wrong PIN", phones["1042"], "1042", "0000", auth.CodeWrongPIN},
		{"no phone", "", "1042", pin, apierr.CodeBadRequest},
		{"a phone's id too long", strings.Repeat("x", 129), "1042", pin, apierr.CodeBadRequest},
		{"a PIN that is not 4 digits", phones["1042"], "1042", "48", apierr.CodeBadRequest},
		{"no code", phones["1042"], " ", pin, apierr.CodeBadRequest},
	} {
		a := w.signIn(c.phone, c.code, c.pin)
		if a.status != http.StatusBadRequest || a.errorCode() != c.want {
			t.Errorf("%s: status %d body %s, want 400 %s", c.name, a.status, a.body, c.want)
		}
	}
	if a := w.do("POST", "/sessions", "", map[string]any{"staff_code": "1042", "pin": pin, "device_id": "x", "cookie": true}); a.errorCode() != apierr.CodeBadRequest {
		t.Errorf("a field the app does not send: status %d body %s", a.status, a.body)
	}
	// The staff pages' door lets no waiter in.
	if a := w.do("POST", "/auth/login/staff", "", map[string]string{"code": "1042", "pin": pin}); a.errorCode() != auth.CodeInvalidCredentials {
		t.Errorf("a waiter at the staff pages: status %d body %s", a.status, a.body)
	}
}

func TestSigningOut(t *testing.T) {
	w := newWorld(t)
	dawit := w.token(w.loginStaff("1042", pin))
	if a := w.do("DELETE", "/sessions/current", dawit, nil); a.status != http.StatusNoContent {
		t.Fatalf("sign out: status %d body %s", a.status, a.body)
	}
	if a := w.get("/probe/staff", dawit); a.status != http.StatusUnauthorized || a.errorCode() != apierr.CodeSignedOut {
		t.Errorf("after signing out: status %d body %s", a.status, a.body)
	}
	// Always 204: again, with no token, with one that is not a token.
	for name, token := range map[string]string{"again": dawit, "no token": "", "not a token": "nonsense"} {
		if a := w.do("DELETE", "/sessions/current", token, nil); a.status != http.StatusNoContent {
			t.Errorf("%s: status %d body %s", name, a.status, a.body)
		}
	}
	// Signing in again on the same phone works.
	again := w.token(w.loginStaff("1042", pin))
	if a := w.get("/probe/staff", again); a.status != http.StatusOK {
		t.Errorf("signed in again: status %d", a.status)
	}
}

// A manager signs a lost phone out: it is signed out at once, and only the
// PIN signs it in again.
func TestARemovedPhoneIsSignedOutAtOnce(t *testing.T) {
	w := newWorld(t)
	dawit := w.token(w.loginStaff("1042", pin))
	hana := w.token(w.loginStaff("2077", pin))

	w.exec(`UPDATE staff_devices SET removed_at = now(), removed_by = $2 WHERE id = $1`, w.dawitsPhone, w.manager)

	if a := w.get("/probe/staff", dawit); a.status != http.StatusUnauthorized || a.errorCode() != apierr.CodeSignedOut {
		t.Errorf("the next request: status %d body %s, want 401 signed_out", a.status, a.body)
	}
	if a := w.get("/probe/staff", hana); a.status != http.StatusOK {
		t.Errorf("Hana's phone: status %d", a.status)
	}
	if a := w.loginStaff("1042", "0000"); a.errorCode() != auth.CodeWrongPIN {
		t.Errorf("a wrong PIN on it: status %d body %s", a.status, a.body)
	}
	if a := w.get("/probe/staff", w.token(w.loginStaff("1042", pin))); a.status != http.StatusOK {
		t.Errorf("signed in again with the PIN: status %d", a.status)
	}
}

// A waiter changes their own PIN on their phone: this phone stays signed in,
// their other phones are signed out.
func TestChangingMyPIN(t *testing.T) {
	w := newWorld(t)
	other := w.token(w.signIn("dawits-old-phone", "1042", pin))
	dawit := w.token(w.loginStaff("1042", pin))
	change := func(token, current, next string) answer {
		return w.do("PUT", "/me/pin", token, map[string]string{"current_pin": current, "new_pin": next})
	}

	for _, c := range []struct {
		name, current, next string
		want                apierr.Code
	}{
		{"a wrong current PIN", "0000", "7305", auth.CodeWrongPIN},
		{"one digit four times", pin, "7777", auth.CodeWeakPIN},
		{"1234", pin, "1234", auth.CodeWeakPIN},
		{"not 4 digits", pin, "73051", apierr.CodeBadRequest},
	} {
		if a := change(dawit, c.current, c.next); a.status != http.StatusBadRequest || a.errorCode() != c.want {
			t.Errorf("%s: status %d body %s, want 400 %s", c.name, a.status, a.body, c.want)
		}
	}

	if a := change(dawit, pin, "7305"); a.status != http.StatusNoContent {
		t.Fatalf("change: status %d body %s", a.status, a.body)
	}
	if a := w.get("/probe/staff", dawit); a.status != http.StatusOK {
		t.Errorf("this phone after the change: status %d", a.status)
	}
	if a := w.get("/probe/staff", other); a.status != http.StatusUnauthorized {
		t.Errorf("his other phone after the change: status %d", a.status)
	}
	if a := w.loginStaff("1042", pin); a.errorCode() != auth.CodeWrongPIN {
		t.Errorf("the old PIN: status %d body %s", a.status, a.body)
	}
	if a := w.loginStaff("1042", "7305"); a.status != http.StatusOK {
		t.Errorf("the new PIN: status %d body %s", a.status, a.body)
	}
	var logged int
	if err := w.db.QueryRow(context.Background(),
		`SELECT count(*) FROM audit_log WHERE action = 'staff.pin_changed' AND thing_id = $1 AND staff_id = $1`, w.waiter).Scan(&logged); err != nil {
		t.Fatal(err)
	}
	if logged != 1 {
		t.Errorf("%d changes logged, want 1", logged)
	}

	// The staff pages have no phone: a manager changes no PIN here.
	sara := w.token(w.loginStaff("M01", pin))
	if a := change(sara, pin, "7305"); a.status != http.StatusForbidden {
		t.Errorf("the manager: status %d body %s", a.status, a.body)
	}
}
