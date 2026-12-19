package cafe_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sort"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/cafe"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
)

// call asks for the branches as who (nil: nobody logged in).
func call(database *db.DB, who *actor.Actor) *httptest.ResponseRecorder {
	root := httpx.NewRouter()
	cafe.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)), database, audit.New(nil))
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v1/branches", nil))
	return rr
}

func branches(t *testing.T, rr *httptest.ResponseRecorder) []cafe.Branch {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rr.Code, rr.Body)
	}
	var list cafe.BranchList
	if err := json.Unmarshal(rr.Body.Bytes(), &list); err != nil {
		t.Fatalf("%v\n%s", err, rr.Body)
	}
	return list.Branches
}

func names(list []cafe.Branch) []string {
	out := make([]string, 0, len(list))
	for _, b := range list {
		out = append(out, b.Name)
	}
	return out
}

func TestListBranches(t *testing.T) {
	database := dbtest.New(t)
	bole, piassa, kazanchis := uuid.New(), uuid.New(), uuid.New()
	if _, err := database.Exec(ctx(t), `INSERT INTO branches (id, name, address, active) VALUES
		($1, 'Bole', 'Bole road, next to the stadium', true),
		($2, 'piassa', '', false),
		($3, 'Kazanchis', 'Kazanchis', true)`, bole, piassa, kazanchis); err != nil {
		t.Fatal(err)
	}
	owner := &actor.Actor{StaffID: uuid.New(), Role: actor.RoleOwner}

	// The owner: every branch, switched off or not, by name whatever its
	// capitals.
	all := branches(t, call(database, owner))
	if got, want := names(all), []string{"Bole", "Kazanchis", "piassa"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the owner gets %v, want %v", got, want)
	}
	if want := (cafe.Branch{ID: bole, Name: "Bole", Address: "Bole road, next to the stadium", Active: true, ClosingTime: "00:00"}); all[0] != want {
		t.Errorf("Bole = %+v, want %+v", all[0], want)
	}
	if want := (cafe.Branch{ID: piassa, Name: "piassa", Address: "", Active: false, ClosingTime: "00:00"}); all[2] != want {
		t.Errorf("the switched-off branch = %+v, want %+v", all[2], want)
	}

	// A manager and a waiter: their own branch, and nothing of another.
	for _, c := range []struct {
		who    string
		role   actor.Role
		branch uuid.UUID
		want   string
	}{
		{"Bole's manager", actor.RoleManager, bole, "Bole"},
		{"Bole's waiter", actor.RoleWaiter, bole, "Bole"},
		{"Kazanchis's waiter", actor.RoleWaiter, kazanchis, "Kazanchis"},
		// A switched-off branch is still theirs to see.
		{"the waiter of a switched-off branch", actor.RoleWaiter, piassa, "piassa"},
	} {
		rr := call(database, &actor.Actor{StaffID: uuid.New(), Role: c.role, BranchID: c.branch})
		got := branches(t, rr)
		if len(got) != 1 || got[0].ID != c.branch || got[0].Name != c.want {
			t.Errorf("%s gets %+v, want only %s", c.who, got, c.want)
		}
	}

	// A query in the address changes nothing: the branch comes from the login.
	root := httpx.NewRouter()
	waiter := &actor.Actor{StaffID: uuid.New(), Role: actor.RoleWaiter, BranchID: bole}
	cafe.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(waiter)), database, audit.New(nil))
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v1/branches?branch_id="+kazanchis.String()+"&all=true", nil))
	if got := branches(t, rr); len(got) != 1 || got[0].ID != bole {
		t.Errorf("a waiter who asks for another branch gets %+v", got)
	}
}

// The answer is exactly the contract's BranchList: these fields and no
// others. A column added to the table must not leak out by itself.
func TestListBranchesAnswersExactlyTheContract(t *testing.T) {
	database := dbtest.New(t)
	owner := &actor.Actor{StaffID: uuid.New(), Role: actor.RoleOwner}

	// No branch yet: an empty list, not null.
	if got := call(database, owner).Body.String(); got != `{"branches":[]}`+"\n" {
		t.Errorf("with no branches the body is %q", got)
	}

	if _, err := database.Exec(ctx(t), `INSERT INTO branches (name) VALUES ('Bole')`); err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Branches []map[string]json.RawMessage `json:"branches"`
	}
	rr := call(database, owner)
	if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil || len(raw.Branches) != 1 {
		t.Fatalf("%v\n%s", err, rr.Body)
	}
	var fields []string
	for name := range raw.Branches[0] {
		fields = append(fields, name)
	}
	sort.Strings(fields)
	if want := []string{"active", "address", "closing_time", "cover_url", "deleted", "id", "name", "name_am"}; !reflect.DeepEqual(fields, want) {
		t.Errorf("a branch has the fields %v, want %v", fields, want)
	}
	if got := rr.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type = %q", got)
	}
}

func TestListBranchesNeedsALogin(t *testing.T) {
	rr := call(dbtest.New(t), nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("nobody logged in: status %d, want 401", rr.Code)
	}
}
