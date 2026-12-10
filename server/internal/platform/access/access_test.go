package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/httpx"
)

func TestAllows(t *testing.T) {
	roles := []actor.Role{actor.RoleWaiter, actor.RoleManager, actor.RoleOwner}
	want := map[access.Level][]bool{
		//                waiter manager owner
		access.Public:  {true, true, true},
		access.Guest:   {false, false, false}, // a guest's phone, never staff
		access.Staff:   {true, true, true},
		access.Manager: {false, true, true},
		access.Owner:   {false, false, true},
	}
	for level, row := range want {
		for i, role := range roles {
			if got := access.Allows(level, role); got != row[i] {
				t.Errorf("%s may pass %s = %v, want %v", role, level, got, row[i])
			}
		}
		// Somebody with no role, or an unknown one, passes only public.
		if got := access.Allows(level, "cashier"); got != (level == access.Public) {
			t.Errorf("an unknown role passes %s = %v", level, got)
		}
	}
	if access.Allows(access.Level(0), actor.RoleOwner) || access.Allows(access.Level(99), actor.RoleOwner) {
		t.Error("a level that does not exist lets the owner through")
	}
}

func TestLevelNames(t *testing.T) {
	names := map[access.Level]string{
		access.Public: "public", access.Guest: "guest", access.Staff: "staff",
		access.Manager: "manager", access.Owner: "owner", access.Level(0): "invalid",
	}
	for level, want := range names {
		if level.String() != want {
			t.Errorf("Level(%d) = %q, want %q", int(level), level.String(), want)
		}
		if level.Valid() != (want != "invalid") {
			t.Errorf("Level(%d).Valid() = %v", int(level), level.Valid())
		}
	}
}

func ok(w http.ResponseWriter, r *http.Request) error { return httpx.NoContent(w) }

func call(h http.Handler, method, target string) int {
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, httptest.NewRequest(method, target, nil))
	return rr.Code
}

func TestRouterGuardsEveryRouteAndListsIt(t *testing.T) {
	waiter := actor.Actor{StaffID: uuid.New(), Role: actor.RoleWaiter, BranchID: uuid.New()}
	root := httpx.NewRouter()
	api := access.NewRouter(root.Group("/api/v1"), accesstest.As(&waiter))

	api.Get(access.Public, "/meta", ok)
	api.Get(access.Staff, "/me", ok)
	api.Post(access.Manager, "/tables", ok)
	api.Put(access.Manager, "/tables/{id}", ok)
	api.Patch(access.Manager, "/tables/{id}", ok)
	api.Delete(access.Owner, "/branches/{id}", ok)
	api.Group("/menus").Get(access.Staff, "/{id}", ok)

	for target, want := range map[string]int{
		"GET /api/v1/meta":          http.StatusNoContent,
		"GET /api/v1/me":            http.StatusNoContent,
		"GET /api/v1/menus/7":       http.StatusNoContent,
		"POST /api/v1/tables":       http.StatusForbidden,
		"PUT /api/v1/tables/7":      http.StatusForbidden,
		"PATCH /api/v1/tables/7":    http.StatusForbidden,
		"DELETE /api/v1/branches/7": http.StatusForbidden,
	} {
		method, path, _ := splitTarget(target)
		if got := call(root, method, path); got != want {
			t.Errorf("%s as a waiter = %d, want %d", target, got, want)
		}
	}

	got := api.Routes()
	want := []access.Route{
		{Method: "DELETE", Path: "/api/v1/branches/{id}", Level: access.Owner},
		{Method: "GET", Path: "/api/v1/me", Level: access.Staff},
		{Method: "GET", Path: "/api/v1/menus/{id}", Level: access.Staff},
		{Method: "GET", Path: "/api/v1/meta", Level: access.Public},
		{Method: "POST", Path: "/api/v1/tables", Level: access.Manager},
		{Method: "PATCH", Path: "/api/v1/tables/{id}", Level: access.Manager},
		{Method: "PUT", Path: "/api/v1/tables/{id}", Level: access.Manager},
	}
	if len(got) != len(want) {
		t.Fatalf("Routes = %+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("route %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// A Router made with On registers on another group, with that group's
// middleware, and its routes are listed with the first Router's.
func TestOnAnotherGroup(t *testing.T) {
	manager := actor.Actor{StaffID: uuid.New(), Role: actor.RoleManager, BranchID: uuid.New()}
	root := httpx.NewRouter()
	api := access.NewRouter(root.Group("/api/v1"), accesstest.As(&manager))
	api.Get(access.Staff, "/me", ok)
	marked := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Stream", "yes")
			next.ServeHTTP(w, r)
		})
	}
	stream := api.On(root.Group("/api/v1", marked))
	stream.Get(access.Staff, "/events", ok)
	stream.Get(access.Owner, "/owner-events", ok)

	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v1/events", nil))
	if rr.Code != http.StatusNoContent || rr.Header().Get("X-Stream") != "yes" {
		t.Errorf("GET /api/v1/events = %d, X-Stream %q", rr.Code, rr.Header().Get("X-Stream"))
	}
	if got := call(root, "GET", "/api/v1/owner-events"); got != http.StatusForbidden {
		t.Errorf("the guard does not hold on the other group: %d", got)
	}
	if got := call(root, "GET", "/api/v1/me"); got != http.StatusNoContent {
		t.Errorf("GET /api/v1/me = %d", got)
	}
	want := []access.Route{
		{Method: "GET", Path: "/api/v1/events", Level: access.Staff},
		{Method: "GET", Path: "/api/v1/me", Level: access.Staff},
		{Method: "GET", Path: "/api/v1/owner-events", Level: access.Owner},
	}
	if got := api.Routes(); len(got) != len(want) || got[0] != want[0] || got[1] != want[1] || got[2] != want[2] {
		t.Errorf("Routes = %+v", got)
	}
}

func splitTarget(s string) (method, path string, ok bool) {
	for i := range s {
		if s[i] == ' ' {
			return s[:i], s[i+1:], true
		}
	}
	return "", "", false
}

func TestNobodyLoggedIn(t *testing.T) {
	root := httpx.NewRouter()
	api := access.NewRouter(root.Group("/api/v1"), accesstest.As(nil))
	api.Get(access.Public, "/meta", ok)
	api.Get(access.Staff, "/me", ok)
	if got := call(root, "GET", "/api/v1/meta"); got != http.StatusNoContent {
		t.Errorf("a public route = %d", got)
	}
	if got := call(root, "GET", "/api/v1/me"); got != http.StatusUnauthorized {
		t.Errorf("a staff route with nobody logged in = %d, want 401", got)
	}
}

func TestARouteWithoutALevelCannotExist(t *testing.T) {
	api := access.NewRouter(httpx.NewRouter(), accesstest.As(nil))
	for _, level := range []access.Level{0, -1, 6} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("a route with level %d was registered", int(level))
				}
			}()
			api.Get(level, "/x", ok)
		}()
	}
	if len(api.Routes()) != 0 {
		t.Errorf("Routes = %+v, want none", api.Routes())
	}

	defer func() {
		if recover() == nil {
			t.Error("a router without a guard was made")
		}
	}()
	access.NewRouter(httpx.NewRouter(), nil)
}

func TestRequireBranch(t *testing.T) {
	bole, piassa := uuid.New(), uuid.New()
	as := func(a actor.Actor) context.Context { return actor.With(context.Background(), a) }
	owner := as(actor.Actor{StaffID: uuid.New(), Role: actor.RoleOwner})
	waiter := as(actor.Actor{StaffID: uuid.New(), Role: actor.RoleWaiter, BranchID: bole})

	if err := access.RequireBranch(waiter, bole); err != nil {
		t.Errorf("a waiter in his own branch: %v", err)
	}
	if err := access.RequireBranch(owner, piassa); err != nil {
		t.Errorf("the owner in any branch: %v", err)
	}
	// Another branch, no branch, nobody logged in: all "not found", so that
	// nothing is learned about what another branch holds.
	for name, err := range map[string]error{
		"a waiter in another branch": access.RequireBranch(waiter, piassa),
		"a thing with no branch":     access.RequireBranch(waiter, uuid.Nil),
		"nobody logged in":           access.RequireBranch(context.Background(), bole),
	} {
		if e := apierr.From(err); err == nil || e.Code != apierr.CodeNotFound {
			t.Errorf("%s: err = %v, want not_found", name, err)
		}
	}
}

func TestPathID(t *testing.T) {
	id := uuid.MustParse("2a4c6e80-1b3d-4f5a-9c7e-0b2d4f6a8c1e")
	for raw, want := range map[string]uuid.UUID{
		"2a4c6e80-1b3d-4f5a-9c7e-0b2d4f6a8c1e":          id,
		"2A4C6E80-1B3D-4F5A-9C7E-0B2D4F6A8C1E":          id,
		"{2a4c6e80-1b3d-4f5a-9c7e-0b2d4f6a8c1e}":        uuid.Nil,
		"urn:uuid:2a4c6e80-1b3d-4f5a-9c7e-0b2d4f6a8c1e": uuid.Nil,
		"2a4c6e801b3d4f5a9c7e0b2d4f6a8c1e":              uuid.Nil,
		"2a4c6e80-1b3d-4f5a-9c7e-0b2d4f6a8c1x":          uuid.Nil,
		"7":                                             uuid.Nil,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.SetPathValue("branch_id", raw)
		got, err := access.PathID(r, "branch_id")
		if want == uuid.Nil {
			if e := apierr.From(err); err == nil || e.Code != apierr.CodeNotFound {
				t.Errorf("%q: err = %v, want not_found", raw, err)
			}
			continue
		}
		if err != nil || got != want {
			t.Errorf("%q = %s, %v; want %s", raw, got, err, want)
		}
	}
}
