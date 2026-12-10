// Package devices is the waiters' phones, as the manager sees them.
//
//	GET    /api/v1/branches/{branch_id}/devices  manager  the phones of a branch
//	DELETE /api/v1/devices/{device_id}           manager  sign a phone out
//
// A waiter signs in on the app with the staff code and the PIN, and the
// phone sends its own random id (package auth, GOO-163; no join code since
// Bisrat Beriso's decision of 10 Dec 2026). Each phone a waiter signs in on
// is listed here, so that the manager sees which phones are used and signs
// a lost one out.
package devices

import (
	"net/http"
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
)

// The audit actions of this package, as the contract lists them.
const (
	actionRemoved = "device.removed"
	thingDevice   = "device"
)

// Register adds the routes of the waiters' phones. A nil clock is the real
// one.
func Register(api *access.Router, database *db.DB, log *audit.Log, c clock.Clock) {
	if c == nil {
		c = clock.System()
	}
	h := &handlers{db: database, q: devicesdb.New(database), audit: log, clock: c}
	api.Get(access.Manager, "/branches/{branch_id}/devices", h.list)
	api.Delete(access.Manager, "/devices/{device_id}", h.remove)
}

type handlers struct {
	db    *db.DB
	q     *devicesdb.Queries
	audit *audit.Log
	clock clock.Clock
}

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

// remove signs a phone out: its next request is signed out (package auth).
// The row stays, as the record. Signing in from it again, with the PIN,
// lists it again.
func (h *handlers) remove(w http.ResponseWriter, r *http.Request) error {
	id, err := access.PathID(r, "device_id")
	if err != nil {
		return err
	}
	ctx := r.Context()
	caller := actor.Must(ctx)
	now := h.clock.Now()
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
