package auth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"goomcafe.et/server/internal/auth"
	"goomcafe.et/server/internal/platform/apierr"
)

// actions reads the audit log's actions, oldest first.
func (w *world) actions() []string {
	w.t.Helper()
	rows, err := w.db.Query(context.Background(), `SELECT action FROM audit_log ORDER BY seq`)
	if err != nil {
		w.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			w.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

func fieldCodes(a answer) map[string]string {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	out := map[string]string{}
	for _, f := range e.Fields {
		out[f.Field] = f.Code
	}
	return out
}

func TestTheOwnerChangesHisPassword(t *testing.T) {
	w := newWorld(t)
	old := w.token(w.loginOwner("0911234567", ownerPassword))
	const newPassword = "ቡና and a longer password"

	a := w.do("PUT", "/me/password", old, map[string]string{"current_password": ownerPassword, "new_password": newPassword})
	if a.status != http.StatusOK {
		t.Fatalf("%d %s", a.status, a.body)
	}
	var res auth.LoginResponse
	if err := json.Unmarshal(a.body, &res); err != nil {
		t.Fatal(err)
	}
	if res.Me.ID != w.owner || res.Me.Name != "Almaz Tesfaye" || res.Me.BranchID != nil {
		t.Errorf("me = %+v", res.Me)
	}

	// The screen that asked stays logged in with the new login; every other
	// login the owner held stops at once.
	if got := w.get("/me", *res.Token); got.status != http.StatusOK {
		t.Errorf("the new login: %d", got.status)
	}
	if got := w.get("/me", old); got.status != http.StatusUnauthorized {
		t.Errorf("the old login: %d, want 401", got.status)
	}
	// The new password logs in; the old one does not.
	if got := w.loginOwner("0911234567", newPassword); got.status != http.StatusOK {
		t.Errorf("log in with the new password: %d", got.status)
	}
	if got := w.loginOwner("0911234567", ownerPassword); got.status != http.StatusBadRequest {
		t.Errorf("log in with the old password: %d", got.status)
	}

	if got := w.actions(); len(got) != 1 || got[0] != "owner.password_changed" {
		t.Errorf("audit = %v", got)
	}
	var details string
	if err := w.db.QueryRow(context.Background(), `SELECT details::text FROM audit_log`).Scan(&details); err != nil {
		t.Fatal(err)
	}
	if details != "{}" || strings.Contains(details, newPassword) {
		t.Errorf("details = %s; a password is never in the log", details)
	}
}

func TestAPasswordChangeNeedsTheCurrentPassword(t *testing.T) {
	w := newWorld(t)
	token := w.token(w.loginOwner("0911234567", ownerPassword))

	a := w.do("PUT", "/me/password", token, map[string]string{"current_password": "not it", "new_password": "a new long password"})
	if a.status != http.StatusBadRequest || a.errorCode() != auth.CodeInvalidCredentials {
		t.Errorf("a wrong current password: %d %s", a.status, a.errorCode())
	}
	// Nothing changed: the login still works, and so does the password.
	if got := w.get("/me", token); got.status != http.StatusOK {
		t.Errorf("after a refused change the login answers %d", got.status)
	}
	if got := w.loginOwner("0911234567", ownerPassword); got.status != http.StatusOK {
		t.Errorf("after a refused change the password answers %d", got.status)
	}

	for _, c := range []struct {
		current, next string
		want          map[string]string
	}{
		{"", "a new long password", map[string]string{"current_password": "required"}},
		{ownerPassword, "too short", map[string]string{"new_password": "too_short"}},
		{ownerPassword, strings.Repeat("ቡ", 25), map[string]string{"new_password": "too_long"}}, // 75 bytes
	} {
		a := w.do("PUT", "/me/password", token, map[string]string{"current_password": c.current, "new_password": c.next})
		if a.status != 422 || !reflect.DeepEqual(fieldCodes(a), c.want) {
			t.Errorf("%q → %q: %d %v, want 422 %v", c.current, c.next, a.status, fieldCodes(a), c.want)
		}
	}
	if got := w.actions(); len(got) != 0 {
		t.Errorf("audit = %v for refused changes", got)
	}
}

func TestTheOwnerChangesHisPhone(t *testing.T) {
	w := newWorld(t)
	token := w.token(w.loginOwner("0911234567", ownerPassword))

	// His settings say which number he logs in with.
	var settings auth.OwnerSettings
	if err := json.Unmarshal(w.get("/me/settings", token).body, &settings); err != nil || settings.Phone != "+251911234567" {
		t.Fatalf("settings = %+v, %v", settings, err)
	}

	// Typed as people type it; stored as +2519XXXXXXXX.
	a := w.do("PUT", "/me/phone", token, map[string]string{"current_password": ownerPassword, "phone": "+251 92 222-3333"})
	if a.status != http.StatusOK {
		t.Fatalf("%d %s", a.status, a.body)
	}
	if err := json.Unmarshal(a.body, &settings); err != nil || settings.Phone != "+251922223333" {
		t.Errorf("answer = %+v, %v", settings, err)
	}
	// The new number logs in, the old one not; his login goes on.
	if got := w.loginOwner("0922223333", ownerPassword); got.status != http.StatusOK {
		t.Errorf("log in with the new number: %d", got.status)
	}
	if got := w.loginOwner("0911234567", ownerPassword); got.status != http.StatusBadRequest {
		t.Errorf("log in with the old number: %d", got.status)
	}
	if got := w.get("/me", token); got.status != http.StatusOK {
		t.Errorf("his login after the change: %d", got.status)
	}
	if got := w.actions(); len(got) != 1 || got[0] != "owner.phone_changed" {
		t.Errorf("audit = %v", got)
	}

	// The same number again changes nothing and logs nothing.
	if a := w.do("PUT", "/me/phone", token, map[string]string{"current_password": ownerPassword, "phone": "0922223333"}); a.status != http.StatusOK {
		t.Errorf("the same number: %d", a.status)
	}
	if got := w.actions(); len(got) != 1 {
		t.Errorf("audit after the same number = %v", got)
	}

	// A wrong password, a number that is not one, and nothing at all.
	if a := w.do("PUT", "/me/phone", token, map[string]string{"current_password": "not it", "phone": "0933334444"}); a.status != http.StatusBadRequest || a.errorCode() != auth.CodeInvalidCredentials {
		t.Errorf("a wrong password: %d %s", a.status, a.errorCode())
	}
	for _, c := range []struct {
		current, phone string
		want           map[string]string
	}{
		{ownerPassword, "12345", map[string]string{"phone": "invalid"}},
		{"", "", map[string]string{"current_password": "required", "phone": "required"}},
	} {
		a := w.do("PUT", "/me/phone", token, map[string]string{"current_password": c.current, "phone": c.phone})
		if a.status != 422 || !reflect.DeepEqual(fieldCodes(a), c.want) {
			t.Errorf("%q %q: %d %v, want 422 %v", c.current, c.phone, a.status, fieldCodes(a), c.want)
		}
	}
	if got := w.loginOwner("0922223333", ownerPassword); got.status != http.StatusOK {
		t.Errorf("after refused changes the number answers %d", got.status)
	}
}

func TestOnlyTheOwnerHasOwnerSettings(t *testing.T) {
	w := newWorld(t)
	manager := w.token(w.loginStaff("M01", pin))
	for _, c := range []struct{ method, path, body string }{
		{"PUT", "/me/password", `{"current_password":"4821","new_password":"a new long password"}`},
		{"PUT", "/me/phone", `{"current_password":"4821","phone":"0911111111"}`},
		{"GET", "/me/settings", ""},
		{"PATCH", "/me/settings", `{"show_setup_tools":true}`},
	} {
		var body any
		if c.body != "" {
			body = c.body
		}
		if a := w.do(c.method, c.path, manager, body); a.status != http.StatusForbidden {
			t.Errorf("a manager: %s %s = %d, want 403", c.method, c.path, a.status)
		}
	}
}

func TestTheOwnersSettingsFollowHim(t *testing.T) {
	w := newWorld(t)
	token := w.token(w.loginOwner("0911234567", ownerPassword))

	if a := w.get("/me/settings", token); a.status != 200 || string(a.body) != `{"show_setup_tools":false,"phone":"+251911234567"}`+"\n" {
		t.Errorf("at first: %d %s", a.status, a.body)
	}
	if a := w.do("PATCH", "/me/settings", token, map[string]bool{"show_setup_tools": true}); a.status != 200 || string(a.body) != `{"show_setup_tools":true,"phone":"+251911234567"}`+"\n" {
		t.Errorf("switch on: %d %s", a.status, a.body)
	}
	// Another screen, another login: the same setting.
	other := w.token(w.loginOwner("0911234567", ownerPassword))
	if a := w.get("/me/settings", other); string(a.body) != `{"show_setup_tools":true,"phone":"+251911234567"}`+"\n" {
		t.Errorf("from another screen: %s", a.body)
	}
	if got := w.actions(); len(got) != 1 || got[0] != "owner.settings_updated" {
		t.Errorf("audit = %v", got)
	}

	for body, want := range map[string]string{`{}`: "nothing_to_change", `{"show_setup_tools":null}`: "null_not_allowed"} {
		a := w.do("PATCH", "/me/settings", token, body)
		if a.status != 422 || !strings.Contains(string(a.body), want) {
			t.Errorf("%s: %d %s", body, a.status, a.body)
		}
	}
}
