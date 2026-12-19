// Package buzz is what makes a waiter's locked phone buzz: each person's
// setting, the phone's notification token, and sending through the buzz
// relay.
//
//	GET /api/v1/me/buzz         staff  my buzz setting
//	PUT /api/v1/me/buzz         staff  change it
//	PUT /api/v1/me/shift        staff  "Ready for my shift", on or off
//	PUT /api/v1/me/push-token   staff  the phone's notification token
//
// A buzz whose request is over (handled, confirmed, settled) is taken off the
// phone again: the app is told "done" for the table. One that is over before
// its turn is never sent.
//
// What buzzes (the contract, "Buzzes"). Buzzes.Run reads the events in
// order, from where it stopped, and turns those that are a waiter's into
// buzzes:
//
//   - A table's first order (one sent while the table has no visit) and
//     "bill please" are important: they buzz unless the setting is silent.
//   - A call, a later order and a second tap buzz only when the setting is
//     all.
//   - A third tap buzzes every waiter, whatever their setting.
//
// A request buzzes the table's waiter, or, when the table has none, every
// waiter of the open shift, each by their setting. A waiter who only helps
// at a table is not buzzed for it: its requests are its own waiter's.
//
// At most one buzz a minute goes to a person: the first at once, the later
// ones of the minute together at its end ("3 new things"). A buzz never
// holds up an order: it is read from the events after the order is saved.
// A relay that is down costs buzzes only, and each failure is logged.
package buzz

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/buzz/buzzdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// The settings, as the database and the contract write them.
const (
	settingAll       = "all"
	settingImportant = "important"
	settingSilent    = "silent"
)

// maxToken is the longest notification token the contract allows.
const maxToken = 4096

// Sender takes a buzz to one phone: the relay, or a stand-in in tests.
type Sender interface {
	// Send sends text, and data for the app to show it by: see [Data].
	Send(ctx context.Context, token, text string, data map[string]string) error
}

// Buzzes serves the buzz routes, and makes and sends the buzzes.
type Buzzes struct {
	db     *db.DB
	q      *buzzdb.Queries
	sender Sender
	log    *slog.Logger
	clock  clock.Clock
}

// New returns the buzzes. The sender may be nil when buzzes are off: the
// routes still keep settings and tokens, and Run must not be run. A nil
// clock means the real one.
func New(database *db.DB, sender Sender, log *slog.Logger, c clock.Clock) *Buzzes {
	if c == nil {
		c = clock.System()
	}
	return &Buzzes{db: database, q: buzzdb.New(database), sender: sender, log: log, clock: c}
}

// Register adds the buzz routes.
func (b *Buzzes) Register(api *access.Router) {
	api.Get(access.Staff, "/me/buzz", b.getSetting)
	api.Put(access.Staff, "/me/buzz", b.setSetting)
	api.Put(access.Staff, "/me/shift", b.setShift)
	api.Put(access.Staff, "/me/push-token", b.setPushToken)
}

// Setting matches the BuzzSetting schema in contract/openapi.yaml.
type Setting struct {
	Setting string `json:"setting"`
}

func (b *Buzzes) getSetting(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	setting, err := b.q.GetSetting(ctx, actor.Must(ctx).StaffID)
	if db.IsNoRows(err) {
		setting, err = settingImportant, nil
	}
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, Setting{Setting: setting})
}

// setSetting changes the caller's setting. It counts from the next buzz
// made. It answers 204, as the waiter app's contract has it.
func (b *Buzzes) setSetting(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var body Setting
	if err := httpx.DecodeApp(w, r, &body); err != nil {
		return err
	}
	switch body.Setting {
	case settingAll, settingImportant, settingSilent:
	default:
		return apierr.BadRequest(`The setting is "all", "important" or "silent".`)
	}
	err := b.q.SetSetting(ctx, buzzdb.SetSettingParams{StaffID: actor.Must(ctx).StaffID, Setting: body.Setting})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

type shift struct {
	OnShift *bool `json:"on_shift"`
}

// setShift is the waiter's "Ready for my shift" (Bisrat Beriso, 10 Dec
// 2026). Off, nothing buzzes their phone.
func (b *Buzzes) setShift(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	var body shift
	if err := httpx.DecodeApp(w, r, &body); err != nil {
		return err
	}
	if body.OnShift == nil {
		return apierr.BadRequest("Send on_shift, true or false.")
	}
	if err := b.q.SetOnShift(ctx, buzzdb.SetOnShiftParams{ID: actor.Must(ctx).StaffID, OnShift: *body.OnShift}); err != nil {
		return err
	}
	return httpx.NoContent(w)
}

type pushToken struct {
	Token string `json:"token"`
	// Clears says that the app takes a buzz away when it is told "done"
	// (contract 0.36.0): an older app would show it as one more buzz.
	Clears bool `json:"clears"`
}

// setPushToken keeps the token of the login's phone. Only a waiter's login
// comes from a phone.
func (b *Buzzes) setPushToken(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	if a.DeviceID == uuid.Nil {
		return apierr.Forbidden("Only a waiter signed in on their phone has a phone.")
	}
	var body pushToken
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	switch {
	case body.Token == "":
		v.Add("token", "required", "The phone's notification token is required.")
	case len(body.Token) > maxToken:
		v.Add("token", "too_long", "This is not a notification token.")
	}
	if err := v.Err(); err != nil {
		return err
	}
	err := b.db.InTx(ctx, func(tx db.Tx) error {
		q := buzzdb.New(tx)
		n, err := q.SetPushToken(ctx, buzzdb.SetPushTokenParams{Token: body.Token, Clears: body.Clears, DeviceID: a.DeviceID, StaffID: a.StaffID})
		if err != nil {
			return err
		}
		if n == 0 {
			// Removed after the login was checked.
			return apierr.Forbidden("This phone is signed out.")
		}
		return q.ForgetPushToken(ctx, buzzdb.ForgetPushTokenParams{Token: body.Token, DeviceID: a.DeviceID})
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}
