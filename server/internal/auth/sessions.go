package auth

import (
	"net/http"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/auth/authdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/passhash"
)

// The waiter app's sign-in, as its contract draft has it (GOO-163):
//
//	POST   /api/v1/sessions          public  sign in with the staff code and PIN
//	DELETE /api/v1/sessions/current  public  sign this phone out
//	PUT    /api/v1/me/pin            staff   the waiter changes their own PIN
//
// No join code (Bisrat Beriso, 10 Dec 2026): the phone sends its own random
// id, so that the manager sees which phones are used and can sign a lost one
// out (package devices). The token belongs to that phone. A second phone
// signing in for the same waiter leaves the first one signed in.

// The refusals of the waiter app's sign-in, as its contract names them.
const (
	// CodeUnknownStaff: no waiter of the cafe has this code, or they are
	// switched off.
	CodeUnknownStaff apierr.Code = "unknown_staff"
	// CodeWrongPIN: the code is a waiter's, the PIN is not theirs.
	CodeWrongPIN apierr.Code = "wrong_pin"
	// CodeWeakPIN: a new PIN that is too easy to guess.
	CodeWeakPIN apierr.Code = "weak_pin"
)

// The audit actions of the sign-in.
const (
	actionPhoneJoined = "device.joined"
	actionPINChanged  = "staff.pin_changed"
)

// maxPhoneID is the longest id a phone may give itself.
const maxPhoneID = 128

var fourDigits = regexp.MustCompile(`^[0-9]{4}$`)

// Waiter matches the Waiter schema of the waiter app's contract.
type Waiter struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	StaffCode string    `json:"staff_code"`
	Branch    string    `json:"branch"`
	Buzz      string    `json:"buzz"`
	OnShift   bool      `json:"on_shift"`
}

// SignIn matches the SignIn schema of the waiter app's contract.
type SignIn struct {
	Token  string `json:"token"`
	Waiter Waiter `json:"waiter"`
}

type signInRequest struct {
	StaffCode string `json:"staff_code"`
	PIN       string `json:"pin"`
	DeviceID  string `json:"device_id"`
}

// signIn signs a waiter in from their phone. An unknown code and a wrong PIN
// take the same time, and both count against the code and the address.
func (s *Service) signIn(w http.ResponseWriter, r *http.Request) error {
	if err := refuseOtherSites(r); err != nil {
		return err
	}
	var req signInRequest
	if err := httpx.DecodeApp(w, r, &req); err != nil {
		return err
	}
	code := strings.TrimSpace(req.StaffCode)
	if code == "" || !fourDigits.MatchString(req.PIN) || req.DeviceID == "" || len(req.DeviceID) > maxPhoneID {
		return apierr.BadRequest("Send the staff code, a 4-digit PIN and the phone's id.")
	}
	waiter := func(row authdb.GetStaffByLoginRow) bool {
		return actor.Role(row.Role) == actor.RoleWaiter && row.BranchID != nil
	}
	row, ok, err := s.try(r, attempt{login: code, secret: req.PIN}, waiter)
	if err != nil {
		return err
	}
	if !ok {
		if row.ID == uuid.Nil || !row.Active || !waiter(row) {
			return apierr.New(http.StatusBadRequest, CodeUnknownStaff, "No waiter of this cafe has this code.")
		}
		return apierr.New(http.StatusBadRequest, CodeWrongPIN, "The PIN is wrong.")
	}

	ctx := r.Context()
	now := s.clock.Now()
	d := tokenData{StaffID: row.ID, Role: actor.RoleWaiter, BranchID: *row.BranchID, Version: row.TokenVersion}
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		phone, err := authdb.New(tx).SignInPhone(ctx, authdb.SignInPhoneParams{StaffID: row.ID, PhoneID: req.DeviceID, Now: now})
		if err != nil {
			return err
		}
		d.Device = phone.ID
		if !phone.Joined {
			return nil
		}
		return s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionPhoneJoined,
			ThingType: "device",
			ThingID:   phone.ID,
			BranchID:  d.BranchID,
			Details:   audit.Details{"staff_id": row.ID},
			By:        row.ID,
		})
	})
	if err != nil {
		return err
	}
	token, _, err := s.tokens.issue(d)
	if err != nil {
		return err
	}
	logCaller(ctx, d.actor())
	me, err := s.waiter(r, row.ID)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, SignIn{Token: token, Waiter: me})
}

func (s *Service) waiter(r *http.Request, id uuid.UUID) (Waiter, error) {
	row, err := s.q.GetWaiter(r.Context(), id)
	if err != nil {
		return Waiter{}, err
	}
	return Waiter{ID: row.ID, Name: row.Name, StaffCode: row.Login, Branch: row.Branch, Buzz: row.Buzz, OnShift: row.OnShift}, nil
}

// signOut signs the phone of the token out. It answers 204 whatever the
// token: one that no longer works has nothing left to end.
func (s *Service) signOut(w http.ResponseWriter, r *http.Request) error {
	raw, ok := bearer(r.Header.Get("Authorization"))
	if !ok {
		return httpx.NoContent(w)
	}
	d, err := s.tokens.parse(raw)
	if err != nil || d.Device == uuid.Nil {
		return httpx.NoContent(w)
	}
	at := s.clock.Now()
	err = s.q.SignOutPhone(r.Context(), authdb.SignOutPhoneParams{At: at, StaffID: d.StaffID, DeviceID: d.Device})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

type pinChange struct {
	CurrentPIN string `json:"current_pin"`
	NewPIN     string `json:"new_pin"`
}

// changePIN is a waiter changing their own PIN on their phone. A wrong
// current PIN counts as a wrong login. This phone stays signed in; the
// waiter's other phones are signed out.
func (s *Service) changePIN(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	caller := actor.Must(ctx)
	if caller.DeviceID == uuid.Nil {
		return apierr.Forbidden("Only a waiter signed in on their phone changes their PIN here.")
	}
	var req pinChange
	if err := httpx.DecodeApp(w, r, &req); err != nil {
		return err
	}
	if !fourDigits.MatchString(req.CurrentPIN) || !fourDigits.MatchString(req.NewPIN) {
		return apierr.BadRequest("Send the current PIN and the new one, 4 digits each.")
	}
	me, err := s.q.GetWaiter(ctx, caller.StaffID)
	if err != nil {
		return err
	}
	_, ok, err := s.try(r, attempt{login: me.Login, secret: req.CurrentPIN}, func(row authdb.GetStaffByLoginRow) bool {
		return row.ID == caller.StaffID
	})
	if err != nil {
		return err
	}
	if !ok {
		return apierr.New(http.StatusBadRequest, CodeWrongPIN, "The current PIN is wrong.")
	}
	if weakPIN(req.NewPIN) {
		return apierr.New(http.StatusBadRequest, CodeWeakPIN, "This PIN is too easy to guess.")
	}
	hash, err := passhash.Hash(req.NewPIN)
	if err != nil {
		return err
	}
	at := s.clock.Now()
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := authdb.New(tx)
		if err := q.SetOwnPIN(ctx, authdb.SetOwnPINParams{ID: caller.StaffID, SecretHash: hash}); err != nil {
			return err
		}
		if err := q.SignOutOtherPhones(ctx, authdb.SignOutOtherPhonesParams{At: at, StaffID: caller.StaffID, DeviceID: caller.DeviceID}); err != nil {
			return err
		}
		// The PIN itself is never in the log; the action says it changed.
		return s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionPINChanged,
			ThingType: "staff",
			ThingID:   caller.StaffID,
			BranchID:  caller.BranchID,
		})
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// weakPIN is a PIN anyone would try first: one digit four times, or 1234.
func weakPIN(pin string) bool {
	return pin == "1234" || strings.Count(pin, pin[:1]) == len(pin)
}

// registerSessions adds the waiter app's sign-in routes.
func (s *Service) registerSessions(api *access.Router) {
	api.Post(access.Public, "/sessions", s.signIn)
	api.Delete(access.Public, "/sessions/current", s.signOut)
	api.Put(access.Staff, "/me/pin", s.changePIN)
}
