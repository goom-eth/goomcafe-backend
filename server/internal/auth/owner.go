package auth

import (
	"net/http"
	"unicode/utf8"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/auth/authdb"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/passhash"
	"goomcafe.et/server/internal/platform/phone"
	"goomcafe.et/server/internal/platform/valid"
)

// The owner's own: his password, and the settings that follow him from
// screen to screen.
//
//	PUT   /api/v1/me/password   owner
//	PUT   /api/v1/me/phone      owner
//	GET   /api/v1/me/settings   owner
//	PATCH /api/v1/me/settings   owner

// MinPasswordLen is the shortest password the owner may choose, in
// characters. The longest is passhash.MaxLen bytes, bcrypt's limit.
const MinPasswordLen = 10

// The audit actions of the owner's own, as the contract lists them.
const (
	actionPasswordChanged = "owner.password_changed"
	actionPhoneChanged    = "owner.phone_changed"
	actionSettingsUpdated = "owner.settings_updated"
	thingStaff            = "staff"
)

type passwordChange struct {
	CurrentPassword string `json:"current_password"`
	NewPassword     string `json:"new_password"`
}

// changePassword sets the owner's password. Every login the owner holds
// stops working; the answer is a new one, so the screen that asked stays
// logged in.
//
// A wrong current password answers invalid_credentials. The limit on wrong
// tries comes with the login limits (GOO-88); until then bcrypt's cost is
// the only brake, on a route that needs the owner's login already.
func (s *Service) changePassword(w http.ResponseWriter, r *http.Request) error {
	var req passwordChange
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	if req.CurrentPassword == "" {
		v.Add("current_password", "required", "This field is required.")
	}
	switch {
	case utf8.RuneCountInString(req.NewPassword) < MinPasswordLen:
		v.Add("new_password", "too_short", "At least 10 characters.")
	case len(req.NewPassword) > passhash.MaxLen:
		v.Add("new_password", "too_long", "At most 72 bytes: 72 letters of English, fewer of Amharic.")
	}
	if err := v.Err(); err != nil {
		return err
	}
	hash, err := passhash.Hash(req.NewPassword)
	if err != nil {
		return err
	}

	ctx := r.Context()
	caller := actor.Must(ctx)
	var owner authdb.GetOwnerForUpdateRow
	var version int32
	err = s.db.InTx(ctx, func(tx db.Tx) error {
		q := authdb.New(tx)
		var err error
		owner, err = q.GetOwnerForUpdate(ctx, caller.StaffID)
		if err != nil {
			// The guard has just loaded this owner; he cannot have gone.
			return err
		}
		if !passhash.Matches(owner.SecretHash, req.CurrentPassword) {
			return apierr.New(http.StatusBadRequest, CodeInvalidCredentials, "The current password is wrong.")
		}
		version, err = q.SetOwnerPassword(ctx, authdb.SetOwnerPasswordParams{ID: owner.ID, SecretHash: hash})
		if err != nil {
			return err
		}
		// The password is never in the log; the action says it changed.
		return s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionPasswordChanged,
			ThingType: thingStaff,
			ThingID:   owner.ID,
		})
	})
	if err != nil {
		return err
	}

	token, expiresAt, err := s.tokens.issue(tokenData{StaffID: owner.ID, Role: actor.RoleOwner, Version: version})
	if err != nil {
		return err
	}
	// A page logged in with a cookie gets its new login as a cookie too.
	_, _, byCookie := loginToken(r)
	return httpx.JSON(w, http.StatusOK, LoginResponse{
		Token:     s.hand(w, token, expiresAt, byCookie),
		ExpiresAt: expiresAt,
		Me:        Me{ID: owner.ID, Name: owner.Name, Role: actor.RoleOwner},
	})
}

// ConfirmOwner checks the password of the owner who makes the request, for
// something that cannot be undone. Wrong ones are limited like a login, and
// count with the logins, so that it is no way around their limit; a wrong one
// answers 400 invalid_credentials.
func (s *Service) ConfirmOwner(r *http.Request, password string) error {
	caller := actor.Must(r.Context())
	own, err := s.q.GetOwnerSettings(r.Context(), caller.StaffID)
	if err != nil {
		return err
	}
	_, ok, err := s.try(r, attempt{owner: true, login: own.Login, secret: password}, func(row authdb.GetStaffByLoginRow) bool {
		return row.ID == caller.StaffID
	})
	if err != nil {
		return err
	}
	if !ok {
		return apierr.New(http.StatusBadRequest, CodeInvalidCredentials, "The password is wrong.")
	}
	return nil
}

// CodePhoneTaken: someone else already logs in with that number.
const CodePhoneTaken apierr.Code = "phone_taken"

type phoneChange struct {
	CurrentPassword string `json:"current_password"`
	Phone           string `json:"phone"`
}

// changePhone sets the mobile number the owner logs in with, in any form
// people type it (0911234567, +251 91 123 4567…); it is stored as
// +2519XXXXXXXX. The current password proves it is the owner. His logins go
// on: the password is the same. The answer is his settings, with the number.
func (s *Service) changePhone(w http.ResponseWriter, r *http.Request) error {
	var req phoneChange
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	if req.CurrentPassword == "" {
		v.Add("current_password", "required", "This field is required.")
	}
	login, ok := phone.Normalize(req.Phone)
	switch {
	case req.Phone == "":
		v.Add("phone", "required", "This field is required.")
	case !ok:
		v.Add("phone", "invalid", "Not an Ethiopian mobile number, such as 0911234567.")
	}
	if err := v.Err(); err != nil {
		return err
	}

	ctx := r.Context()
	caller := actor.Must(ctx)
	settings := OwnerSettings{Phone: login}
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := authdb.New(tx)
		owner, err := q.GetOwnerForUpdate(ctx, caller.StaffID)
		if err != nil {
			return err
		}
		if !passhash.Matches(owner.SecretHash, req.CurrentPassword) {
			return apierr.New(http.StatusBadRequest, CodeInvalidCredentials, "The current password is wrong.")
		}
		settings.ShowSetupTools = owner.ShowSetupTools
		if owner.Login == login {
			return nil
		}
		if err := q.SetOwnerPhone(ctx, authdb.SetOwnerPhoneParams{ID: owner.ID, Login: login}); err != nil {
			if db.IsUnique(err, "staff_login_key") {
				return apierr.New(http.StatusConflict, CodePhoneTaken, "Someone else logs in with this number.")
			}
			return err
		}
		return s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionPhoneChanged,
			ThingType: thingStaff,
			ThingID:   owner.ID,
			Details:   audit.Details{}.Change("phone", owner.Login, login),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, settings)
}

// OwnerSettings matches the OwnerSettings schema in contract/openapi.yaml.
type OwnerSettings struct {
	ShowSetupTools bool `json:"show_setup_tools"`
	// Phone is the number the owner logs in with, +2519XXXXXXXX; changed only
	// with PUT /me/phone.
	Phone string `json:"phone"`
}

func (s *Service) getSettings(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	row, err := s.q.GetOwnerSettings(ctx, actor.Must(ctx).StaffID)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, OwnerSettings{ShowSetupTools: row.ShowSetupTools, Phone: row.Login})
}

type settingsUpdate struct {
	ShowSetupTools httpx.Optional[bool] `json:"show_setup_tools"`
}

func (s *Service) updateSettings(w http.ResponseWriter, r *http.Request) error {
	var req settingsUpdate
	if err := httpx.DecodePatch(w, r, &req); err != nil {
		return err
	}
	ctx := r.Context()
	caller := actor.Must(ctx)
	settings := OwnerSettings{}
	err := s.db.InTx(ctx, func(tx db.Tx) error {
		q := authdb.New(tx)
		old, err := q.GetOwnerForUpdate(ctx, caller.StaffID)
		if err != nil {
			return err
		}
		settings.ShowSetupTools, settings.Phone = old.ShowSetupTools, old.Login
		if req.ShowSetupTools.Set {
			settings.ShowSetupTools = req.ShowSetupTools.Value
		}
		if err := q.SetOwnerSettings(ctx, authdb.SetOwnerSettingsParams{ID: old.ID, ShowSetupTools: settings.ShowSetupTools}); err != nil {
			return err
		}
		return s.audit.Record(ctx, tx, audit.Entry{
			Action:    actionSettingsUpdated,
			ThingType: thingStaff,
			ThingID:   old.ID,
			Details:   audit.Details{}.Change("show_setup_tools", old.ShowSetupTools, settings.ShowSetupTools),
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, settings)
}
