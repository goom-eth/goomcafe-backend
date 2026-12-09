// Package actor is the caller of a request: who is logged in, in which role,
// for which branch. The login middleware (internal/auth) puts it into the
// request's context; a handler reads it with From or Must.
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
