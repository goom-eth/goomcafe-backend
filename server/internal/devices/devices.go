// Package devices is the waiters' phones: joining one with a one-time code,
// and removing one.
//
//	POST   /api/v1/staff/{staff_id}/join-codes   manager  a one-time code for a waiter's phone
//	POST   /api/v1/devices/join                  public   a phone joins with the code
//	GET    /api/v1/branches/{branch_id}/devices  manager  the phones of a branch
//	DELETE /api/v1/devices/{device_id}           manager  remove a phone
//
// How a phone joins (the contract, "Waiter phones"): the manager makes a
// code for one waiter and shows it as a QR. The app scans it and joins. The
// answer holds the phone's own secret, once; the app sends it with every
// login (package auth), and the login's token belongs to that phone. A
// removed phone is refused on its next request, whatever token it holds.
//
// What holds:
//
//   - A code works once, and for joinCodeLife only. A used code, an old
//     code and a wrong code get the same answer.
//   - A new code for a waiter ends his earlier codes that were not used.
//   - The server keeps only a hash of a code and of a phone's secret.
//   - Wrong codes from one address are slowed down, like wrong logins.
//
// Only a waiter who is switched on gets a code: managers and the owner use
// the staff pages, which need no phone.
package devices

import (
	"crypto/rand"
	"errors"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/devices/devicesdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/passhash"
	"goomcafe.et/server/internal/platform/ratelimit"
	"goomcafe.et/server/internal/platform/valid"
)

// CodeJoinCodeInvalid answers a code that is wrong, used or too old. It is
// in the API contract.
const CodeJoinCodeInvalid apierr.Code = "join_code_invalid"

// The audit actions of this package, as the contract lists them.
const (
	actionCodeCreated = "join_code.created"
	actionJoined      = "device.joined"
	actionRemoved     = "device.removed"
	thingStaff        = "staff"
	thingDevice       = "device"
)

// joinCodeLife is how long a code works: long enough to hand the phone over
// and scan, short enough that a code seen over a shoulder is soon useless.
const joinCodeLife = 10 * time.Minute

// A code is 12 characters in groups of 4, "Q7K2-M9PD-4XTN", from letters and
// digits that cannot be mistaken for one another (no 0 and O, no 1 and I).
const (
	codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
	codeLen      = 12
	codeGroup    = 4
)

// maxLabel is the longest name a phone may give itself (the contract).
const maxLabel = 60

// wrongCodes slows down an address that sends wrong codes: a cafe's people
// may share an address, and a code is long, so a guesser is soon waiting.
var wrongCodes = ratelimit.Rule{Free: 10, First: time.Second, Max: 15 * time.Minute, Forget: time.Hour}

// Options are what the package needs besides the database.
type Options struct {
	// PublicURL is the cafe's own address, which the QR of a code opens.
	PublicURL string
	// Proxies are where Caddy is, to know a phone's address.
	Proxies ratelimit.Proxies
	// Clock tells the time. Nil means the real clock.
	Clock clock.Clock
}

// Register adds the routes of the waiters' phones.
func Register(api *access.Router, database *db.DB, log *audit.Log, opts Options) {
	if opts.Clock == nil {
		opts.Clock = clock.System()
	}
	h := &handlers{
		db:         database,
		q:          devicesdb.New(database),
		audit:      log,
		opts:       opts,
		wrongCodes: ratelimit.NewBackoff(opts.Clock, wrongCodes),
	}
	api.Post(access.Manager, "/staff/{staff_id}/join-codes", h.createCode)
	api.Post(access.Public, "/devices/join", h.join)
	api.Get(access.Manager, "/branches/{branch_id}/devices", h.list)
	api.Delete(access.Manager, "/devices/{device_id}", h.remove)
}

type handlers struct {
	db         *db.DB
	q          *devicesdb.Queries
	audit      *audit.Log
	opts       Options
	wrongCodes *ratelimit.Backoff
}

// --- Join codes -----------------------------------------------------------------

// JoinCode matches the JoinCode schema in contract/openapi.yaml.
type JoinCode struct {
	Code      string    `json:"code"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

// createCode makes a one-time code for a waiter's phone. It is in this
// answer only.
func (h *handlers) createCode(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "staff_id")
	if err != nil {
		return err
	}
	code, err := newJoinCode()
	if err != nil {
		return err
	}
	ctx := r.Context()
	now := h.opts.Clock.Now()
	expires := now.Add(joinCodeLife)
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := devicesdb.New(tx)
		person, err := q.GetStaffForUpdate(ctx, id)
		if db.IsNoRows(err) {
			return apierr.NotFound("There is no such person.")
		}
		if err != nil {
			return err
		}
		// The owner belongs to no branch: a manager does not reach him.
		if person.BranchID != nil {
			if err := access.RequireBranch(ctx, *person.BranchID); err != nil {
				return err
			}
		} else if !actor.Must(ctx).IsOwner() {
			return apierr.NotFound("There is no such person.")
		}
		if actor.Role(person.Role) != actor.RoleWaiter || !person.Active {
			return apierr.Conflict(apierr.CodeConflict, "Only a waiter who is switched on gets a code: managers use the staff pages.")
		}

		if err := q.EndUnusedCodes(ctx, person.ID); err != nil {
			return err
		}
		err = q.CreateJoinCode(ctx, devicesdb.CreateJoinCodeParams{
			BranchID:  *person.BranchID,
			StaffID:   person.ID,
			CodeHash:  passhash.SHA256(normalize(code)),
			CreatedBy: actor.Must(ctx).StaffID,
			CreatedAt: now,
			ExpiresAt: expires,
		})
		if err != nil {
			return err
		}
		// The code itself is never written down.
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionCodeCreated,
			ThingType: thingStaff,
			ThingID:   person.ID,
			BranchID:  *person.BranchID,
			Details:   audit.Details{"expires_at": expires},
		})
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, JoinCode{Code: code, URL: h.opts.PublicURL + "/join/" + code, ExpiresAt: expires})
}

// newJoinCode returns a new code, "Q7K2-M9PD-4XTN": 12 characters of 31,
// about 59 bits. Guessing one in its few minutes, through the limit on
// wrong codes, is hopeless.
func newJoinCode() (string, error) {
	var b strings.Builder
	for i := range codeLen {
		if i > 0 && i%codeGroup == 0 {
			b.WriteByte('-')
		}
		n, err := rand.Int(rand.Reader, big.NewInt(int64(len(codeAlphabet))))
		if err != nil {
			return "", err
		}
		b.WriteByte(codeAlphabet[n.Int64()])
	}
	return b.String(), nil
}

// normalize is a code as the server hashes it: what a person might add or
// change when typing it (dashes, spaces, small letters) does not count.
func normalize(code string) string {
	code = strings.ToUpper(code)
	return strings.Map(func(r rune) rune {
		if r == '-' || r == ' ' {
			return -1
		}
		return r
	}, code)
}

// --- Joining --------------------------------------------------------------------

type joinRequest struct {
	Code  string `json:"code"`
	Label string `json:"label"`
}

// JoinResponse matches the JoinResponse schema in the contract.
type JoinResponse struct {
	DeviceID     uuid.UUID   `json:"device_id"`
	DeviceSecret string      `json:"device_secret"`
	Staff        JoinedStaff `json:"staff"`
}

// JoinedStaff matches the JoinedStaff schema in the contract.
type JoinedStaff struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
	Code string    `json:"code"`
}

// errCodeInvalid stops the transaction of a join whose code does not work.
var errCodeInvalid = errors.New("devices: the join code does not work")

// join joins a phone with a code: the code is used up, the phone is the
// waiter's, and its secret is in the answer, once.
func (h *handlers) join(w http.ResponseWriter, r *http.Request) error {
	addr := h.opts.Proxies.Addr(r)
	if wait := h.wrongCodes.Wait(addr); wait > 0 {
		return apierr.RateLimited(wait)
	}
	var req joinRequest
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	var v valid.Fields
	if strings.TrimSpace(req.Code) == "" {
		v.Add("code", "required", "This field is required.")
	}
	label := v.Text("label", req.Label, maxLabel)
	if err := v.Err(); err != nil {
		return err
	}

	secret := rand.Text()
	ctx := r.Context()
	now := h.opts.Clock.Now()
	var res JoinResponse
	err := h.db.InTx(ctx, func(tx db.Tx) error {
		q := devicesdb.New(tx)
		code, err := q.TakeJoinCode(ctx, devicesdb.TakeJoinCodeParams{CodeHash: passhash.SHA256(normalize(req.Code)), Now: now})
		if db.IsNoRows(err) {
			return errCodeInvalid
		}
		if err != nil {
			return err
		}
		// The waiter must still be the one the code was made for: switched
		// on, a waiter, in the same branch.
		person, err := q.GetStaffForUpdate(ctx, code.StaffID)
		if err != nil {
			return err
		}
		if !person.Active || actor.Role(person.Role) != actor.RoleWaiter || person.BranchID == nil || *person.BranchID != code.BranchID {
			return errCodeInvalid
		}

		device, err := q.CreateDevice(ctx, devicesdb.CreateDeviceParams{
			StaffID:    person.ID,
			SecretHash: passhash.SHA256(secret),
			Label:      label,
			CreatedAt:  now,
		})
		if err != nil {
			return err
		}
		if err := q.UseJoinCode(ctx, devicesdb.UseJoinCodeParams{ID: code.ID, UsedAt: &now, DeviceID: &device}); err != nil {
			return err
		}
		res = JoinResponse{
			DeviceID:     device,
			DeviceSecret: secret,
			Staff:        JoinedStaff{ID: person.ID, Name: person.Name, Code: person.Login},
		}
		details := audit.Details{"staff_id": person.ID}
		if label != "" {
			details["label"] = label
		}
		// Nobody is logged in: the entry names the waiter whose phone it is.
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionJoined,
			ThingType: thingDevice,
			ThingID:   device,
			BranchID:  code.BranchID,
			Details:   details,
			By:        person.ID,
		})
	})
	if errors.Is(err, errCodeInvalid) {
		h.wrongCodes.Fail(addr)
		return apierr.New(http.StatusUnauthorized, CodeJoinCodeInvalid, "This code does not work. Ask the manager for a new one.")
	}
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusCreated, res)
}

// --- A branch's phones ----------------------------------------------------------

// Device matches the Device schema in the contract.
type Device struct {
	ID         uuid.UUID  `json:"id"`
	StaffID    uuid.UUID  `json:"staff_id"`
	Label      string     `json:"label"`
	JoinedAt   time.Time  `json:"joined_at"`
	LastSeenAt *time.Time `json:"last_seen_at"`
}

// DeviceList matches the DeviceList schema in the contract.
type DeviceList struct {
	Devices []Device `json:"devices"`
}

func (h *handlers) list(w http.ResponseWriter, r *http.Request) error {
	branch, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	if err := access.RequireBranch(ctx, branch); err != nil {
		return err
	}
	exists, err := h.q.BranchExists(ctx, branch)
	if err != nil {
		return err
	}
	if !exists {
		return apierr.NotFound("There is no such branch.")
	}
	rows, err := h.q.ListDevices(ctx, &branch)
	if err != nil {
		return err
	}
	list := DeviceList{Devices: make([]Device, 0, len(rows))}
	for _, d := range rows {
		list.Devices = append(list.Devices, Device{ID: d.ID, StaffID: d.StaffID, Label: d.Label, JoinedAt: d.CreatedAt, LastSeenAt: d.LastSeenAt})
	}
	return httpx.JSON(w, http.StatusOK, list)
}

// remove removes a phone: its next request is refused (package auth). The
// row stays, as the record.
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "device_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	caller := actor.Must(ctx)
	now := h.opts.Clock.Now()
	err = h.db.InTx(ctx, func(tx db.Tx) error {
		q := devicesdb.New(tx)
		device, err := q.GetDeviceForUpdate(ctx, id)
		if db.IsNoRows(err) || (err == nil && device.BranchID == nil) {
			return apierr.NotFound("There is no such phone.")
		}
		if err != nil {
			return err
		}
		if err := access.RequireBranch(ctx, *device.BranchID); err != nil {
			return err
		}
		if err := q.RemoveDevice(ctx, devicesdb.RemoveDeviceParams{ID: device.ID, RemovedAt: &now, RemovedBy: &caller.StaffID}); err != nil {
			return err
		}
		return h.audit.Record(ctx, tx, audit.Entry{
			Action:    actionRemoved,
			ThingType: thingDevice,
			ThingID:   device.ID,
			BranchID:  *device.BranchID,
			Details:   audit.Details{"staff_id": device.StaffID},
		})
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}
