package auth_test

import (
	"errors"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/auth"
	"goomcafe.et/server/internal/platform/apierr"
)

// approve is a manager's code and PIN typed on a waiter's phone, as
// package payments sends them for a discount.
func (w *world) approve(branch uuid.UUID, code, pin string) (uuid.UUID, error) {
	r := httptest.NewRequest("POST", "/api/v1/visits/x/discounts", nil)
	r.RemoteAddr = "192.0.2.1:1234"
	return w.svc.Approve(r, branch, code, pin)
}

func codeOf(err error) apierr.Code {
	var e *apierr.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

// Only an active manager of the branch approves, with the right PIN.
func TestAManagerApproves(t *testing.T) {
	w := newWorld(t)
	if id, err := w.approve(w.bole, " m01 ", pin); err != nil || id != w.manager {
		t.Fatalf("Sara at Bole: %v, %v", id, err)
	}
	for name, tc := range map[string]struct {
		branch    uuid.UUID
		code, pin string
	}{
		"a wrong PIN":           {w.bole, "M01", "0000"},
		"another branch":        {w.piassa, "M01", pin},
		"a waiter":              {w.bole, "1042", pin},
		"the owner":             {w.bole, "+251911234567", ownerPassword},
		"a person switched off": {w.bole, "1050", pin},
		"nobody":                {w.bole, "M99", pin},
		"no code":               {w.bole, "", pin},
	} {
		if id, err := w.approve(tc.branch, tc.code, tc.pin); codeOf(err) != auth.CodeApprovalInvalid || id != uuid.Nil {
			t.Errorf("%s: %v, %v", name, id, err)
		}
	}
}

// Wrong approvals count with the logins of the same code: an approval is no
// way around their limit.
func TestWrongApprovalsCountWithTheLogins(t *testing.T) {
	w := newWorld(t)
	for range 3 {
		w.approve(w.bole, "M01", "0000")
	}
	for range 2 {
		w.loginStaff("M01", "0000")
	}
	refused(t, "a login after five wrong tries", w.loginStaff("M01", pin), time.Second)
	if _, err := w.approve(w.bole, "M01", pin); codeOf(err) != apierr.CodeRateLimited {
		t.Errorf("an approval after five wrong tries: %v", err)
	}
}
