// Package actor is the caller of a request: who is logged in, in which role,
// for which branch. The login middleware (internal/auth) puts it into the
// request's context; a handler reads it with From or Must. A guest's phone
// is a caller too, of another kind: Guest, read with GuestFrom or MustGuest.
//
// It holds IDs only. A name never travels in the context, so it cannot reach
// a log line by accident.
package actor

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
)

// Role is what a member of staff may do.
type Role string

// The three roles of the product.
const (
	RoleOwner   Role = "owner"
	RoleManager Role = "manager"
	RoleWaiter  Role = "waiter"
)

// Valid reports whether r is one of the three roles.
func (r Role) Valid() bool {
	return r == RoleOwner || r == RoleManager || r == RoleWaiter
}

// Actor is the logged-in person a request acts for.
type Actor struct {
	StaffID uuid.UUID
	Role    Role
	// BranchID is the branch a manager or a waiter works in. It is uuid.Nil
	// for the owner, who belongs to no branch and reaches all of them.
	BranchID uuid.UUID
	// DeviceID is the joined phone the login came from (staff_devices): a
	// waiter's. It is uuid.Nil for a login with no phone, a manager's or the
	// owner's.
	DeviceID uuid.UUID
}

// IsOwner reports whether the caller is the owner.
func (a Actor) IsOwner() bool { return a.Role == RoleOwner }

// InBranch reports whether the caller may touch things of that branch: the
// owner may for every branch, everyone else for their own only.
//
// The branch always comes from the thing being touched, as the database has
// it, never from the request (docs/BACKEND-PLAN.md, section 3.3, rule 2).
func (a Actor) InBranch(branchID uuid.UUID) bool {
	if branchID == uuid.Nil {
		return false
	}
	return a.IsOwner() || a.BranchID == branchID
}

// LogValue lets an Actor be logged whole: IDs and the role, nothing else.
func (a Actor) LogValue() slog.Value {
	attrs := []slog.Attr{
		slog.String("staff_id", a.StaffID.String()),
		slog.String("role", string(a.Role)),
	}
	if a.BranchID != uuid.Nil {
		attrs = append(attrs, slog.String("branch_id", a.BranchID.String()))
	}
	return slog.GroupValue(attrs...)
}

type key struct{}

// With returns a context that carries the caller.
func With(ctx context.Context, a Actor) context.Context {
	return context.WithValue(ctx, key{}, a)
}

// From returns the caller, and false when nobody is logged in (a public
// route).
func From(ctx context.Context) (Actor, bool) {
	a, ok := ctx.Value(key{}).(Actor)
	return a, ok
}

// Must returns the caller. It panics when there is none: a handler behind
// the staff, manager or owner level always has one, so a panic here means a
// route was registered as public by mistake. The panic becomes a 500.
func Must(ctx context.Context) Actor {
	a, ok := From(ctx)
	if !ok {
		panic("actor: no caller in the context; is the route registered as public?")
	}
	return a
}

// Guest is a guest's phone: the caller of a route of the guest level. It
// holds IDs only, like Actor. The guest guard (internal/service) puts it
// into the request's context.
type Guest struct {
	// PhoneID is the phone's row (guest_devices).
	PhoneID uuid.UUID
	// BranchID and TableID are the table whose sticker the phone opened.
	BranchID uuid.UUID
	TableID  uuid.UUID
}

// LogValue lets a Guest be logged whole: IDs only.
func (g Guest) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("guest_phone_id", g.PhoneID.String()),
		slog.String("branch_id", g.BranchID.String()),
		slog.String("table_id", g.TableID.String()),
	)
}

type guestKey struct{}

// WithGuest returns a context that carries the guest's phone.
func WithGuest(ctx context.Context, g Guest) context.Context {
	return context.WithValue(ctx, guestKey{}, g)
}

// GuestFrom returns the guest's phone, and false when the caller is none.
func GuestFrom(ctx context.Context) (Guest, bool) {
	g, ok := ctx.Value(guestKey{}).(Guest)
	return g, ok
}

// MustGuest returns the guest's phone. It panics when there is none: a
// handler behind the guest level always has one.
func MustGuest(ctx context.Context) Guest {
	g, ok := GuestFrom(ctx)
	if !ok {
		panic("actor: no guest phone in the context; is the route registered as guest?")
	}
	return g
}
