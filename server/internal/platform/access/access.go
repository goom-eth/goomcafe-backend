// Package access is "who may call this route".
//
// Every API route is registered through a Router of this package, and its
// first argument is a Level. A route without a level therefore cannot exist
// (docs/BACKEND-PLAN.md, section 3.3, rule 1), and Routes lists every route
// with its level, for the test that compares them with the API contract and
// for the security review.
//
//	api.Get(access.Staff, "/me", h.me)
//	api.Post(access.Manager, "/branches/{branch_id}/tables", h.create)
//
// The level says which role passes. Which branch a thing belongs to is a
// second question, answered in the handler with RequireBranch.
package access

import (
	"context"
	"net/http"
	"sort"
	"sync"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/httpx"
)

// Level is who passes a route.
type Level int

// The five levels. Their names in the API contract (x-access-level) are the
// same words in small letters.
const (
	// Public: anyone, with no login.
	Public Level = iota + 1
	// Guest: a guest's phone, for its own visit only. Built in phase B3.
	Guest
	// Staff: anyone logged in. These are the waiter's actions; a manager and
	// the owner pass them too.
	Staff
	// Manager: a manager, or the owner.
	Manager
	// Owner: the owner.
	Owner
)

// String is the level's name in the API contract.
func (l Level) String() string {
	switch l {
	case Public:
		return "public"
	case Guest:
		return "guest"
	case Staff:
		return "staff"
	case Manager:
		return "manager"
	case Owner:
		return "owner"
	}
	return "invalid"
}

// Valid reports whether l is one of the five levels.
func (l Level) Valid() bool { return l >= Public && l <= Owner }

// Allows reports whether a logged-in person with that role passes the level.
// Public passes everyone. Guest is for guests' phones, not for staff.
func Allows(level Level, role actor.Role) bool {
	switch level {
	case Public:
		return true
	case Staff:
		return role.Valid()
	case Manager:
		return role == actor.RoleManager || role == actor.RoleOwner
	case Owner:
		return role == actor.RoleOwner
	}
	return false
}

// RequireBranch answers "may the caller touch a thing of this branch?". The
// branchID is the branch of the thing, as the database has it.
//
// A thing in another branch answers not_found, exactly as if it did not
// exist, so that nobody learns what another branch holds.
func RequireBranch(ctx context.Context, branchID uuid.UUID) error {
	if a, ok := actor.From(ctx); ok && a.InBranch(branchID) {
		return nil
	}
	return apierr.NotFound("There is no such thing in your branch.")
}

// PathID reads the ID named name from the request's path:
// "/branches/{branch_id}". An ID that is not a UUID answers not_found,
// exactly as an unknown one does (the contract's convention).
func PathID(r *http.Request, name string) (uuid.UUID, error) {
	raw := r.PathValue(name)
	// uuid.Parse also takes "{…}" and "urn:uuid:…"; the API takes only the
	// plain form, so that one thing has one address.
	if len(raw) != 36 {
		return uuid.Nil, apierr.NotFound("There is no such thing.")
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, apierr.NotFound("There is no such thing.")
	}
	return id, nil
}

// Guard returns the middleware that lets a request through when its caller
// passes the level, and puts the caller into the request's context. The
// login feature (internal/auth) provides it.
type Guard func(Level) httpx.Middleware

// Route is one registered route.
type Route struct {
	Method string
	Path   string // the full path, such as /api/v1/branches/{branch_id}
	Level  Level
}

// Router registers API routes, each with its level.
type Router struct {
	rt    *httpx.Router
	guard Guard
	reg   *registry
}

type registry struct {
	mu     sync.Mutex
	routes []Route
}

// NewRouter returns a Router that registers on rt, at rt's prefix and after
// rt's middleware.
func NewRouter(rt *httpx.Router, guard Guard) *Router {
	if guard == nil {
		panic("access: NewRouter needs a guard")
	}
	return &Router{rt: rt, guard: guard, reg: &registry{}}
}

// Group returns a Router for the paths under prefix, with more middleware.
// Its routes are listed together with the parent's.
func (r *Router) Group(prefix string, mws ...httpx.Middleware) *Router {
	return &Router{rt: r.rt.Group(prefix, mws...), guard: r.guard, reg: r.reg}
}

// On returns a Router that registers on rt instead: at rt's prefix, after
// rt's middleware, with the same guard. Its routes are listed together with
// r's. The open lines use it, to live outside the time limit of the API's
// group while still being checked against the contract.
func (r *Router) On(rt *httpx.Router) *Router {
	return &Router{rt: rt, guard: r.guard, reg: r.reg}
}

// Handle registers h for one method and path, for callers who pass level.
func (r *Router) Handle(level Level, method, path string, h httpx.HandlerFunc) {
	if !level.Valid() {
		panic("access: " + method + " " + path + " has no valid level")
	}
	// The guard runs last, after the group's own middleware (the time limit
	// then also covers the login check), and just before the handler.
	r.rt.With(r.guard(level)).Handle(method, path, h)

	r.reg.mu.Lock()
	r.reg.routes = append(r.reg.routes, Route{Method: method, Path: r.rt.Prefix() + path, Level: level})
	r.reg.mu.Unlock()
}

// Get registers a GET (and HEAD) route.
func (r *Router) Get(level Level, path string, h httpx.HandlerFunc) {
	r.Handle(level, http.MethodGet, path, h)
}

// Post registers a POST route.
func (r *Router) Post(level Level, path string, h httpx.HandlerFunc) {
	r.Handle(level, http.MethodPost, path, h)
}

// Put registers a PUT route.
func (r *Router) Put(level Level, path string, h httpx.HandlerFunc) {
	r.Handle(level, http.MethodPut, path, h)
}

// Patch registers a PATCH route.
func (r *Router) Patch(level Level, path string, h httpx.HandlerFunc) {
	r.Handle(level, http.MethodPatch, path, h)
}

// Delete registers a DELETE route.
func (r *Router) Delete(level Level, path string, h httpx.HandlerFunc) {
	r.Handle(level, http.MethodDelete, path, h)
}

// Routes returns every route registered through this Router and its groups,
// sorted by path and method.
func (r *Router) Routes() []Route {
	r.reg.mu.Lock()
	out := append([]Route(nil), r.reg.routes...)
	r.reg.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Path != out[j].Path {
			return out[i].Path < out[j].Path
		}
		return out[i].Method < out[j].Method
	})
	return out
}
