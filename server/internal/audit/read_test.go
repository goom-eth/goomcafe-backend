package audit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
)

var piassa = uuid.MustParse("00000000-0000-0000-0000-0000000000b2")

// logged is a cafe whose log holds, oldest first:
//
//	1 cafe.updated       the owner   the whole cafe
//	2 branch.updated     the owner   Bole
//	3 table.created      Sara        Bole
//	4 table.created      Sara        Bole
//	5 branch.updated     the owner   Piassa
//	6 table.updated      Sara        Bole
func logged(t *testing.T) (*db.DB, *clock.Fake) {
	t.Helper()
	database := seed(t)
	if _, err := database.Exec(context.Background(), `INSERT INTO branches (id, name) VALUES ($1, 'Piassa')`, piassa); err != nil {
		t.Fatal(err)
	}
	clk := clock.NewFake(morning)
	log := audit.New(clk)
	asOwner := as(owner, actor.RoleOwner, uuid.Nil)
	asSara := as(sara, actor.RoleManager, bole)
	for _, step := range []struct {
		ctx context.Context
		e   audit.Entry
	}{
		{asOwner, audit.Entry{Action: "cafe.updated", ThingType: audit.ThingCafe, Details: audit.Details{}.Change("vat_rate_bp", 1500, 1000)}},
		{asOwner, audit.Entry{Action: "branch.updated", ThingType: "branch", ThingID: bole, BranchID: bole}},
		{asSara, audit.Entry{Action: "table.created", ThingType: "table", ThingID: item, BranchID: bole}},
		{asSara, audit.Entry{Action: "table.created", ThingType: "table", ThingID: item, BranchID: bole}},
		{asOwner, audit.Entry{Action: "branch.updated", ThingType: "branch", ThingID: piassa, BranchID: piassa}},
		{asSara, audit.Entry{Action: "table.updated", ThingType: "table", ThingID: item, BranchID: bole}},
	} {
		if err := record(t, step.ctx, database, log, step.e); err != nil {
			t.Fatal(err)
		}
		clk.Advance(time.Minute)
	}
	return database, clk
}

type reply struct {
	status int
	body   []byte
}

func read(t *testing.T, database *db.DB, who *actor.Actor, path string) reply {
	t.Helper()
	root := httpx.NewRouter()
	audit.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)), database)
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v1"+path, nil))
	return reply{rr.Code, rr.Body.Bytes()}
}

func (r reply) page(t *testing.T) audit.Page {
	t.Helper()
	if r.status != 200 {
		t.Fatalf("status %d: %s", r.status, r.body)
	}
	var p audit.Page
	dec := json.NewDecoder(bytes.NewReader(r.body))
	dec.DisallowUnknownFields() // exactly the contract's fields
	if err := dec.Decode(&p); err != nil {
		t.Fatalf("%v: %s", err, r.body)
	}
	return p
}

func (r reply) code() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(r.body, &e)
	return e.Code
}

func actions(p audit.Page) []string {
	var out []string
	for _, e := range p.Entries {
		out = append(out, e.Action)
	}
	return out
}

var (
	ownerActor = &actor.Actor{StaffID: owner, Role: actor.RoleOwner}
	saraActor  = &actor.Actor{StaffID: sara, Role: actor.RoleManager, BranchID: bole}
	dawitActor = &actor.Actor{StaffID: dawit, Role: actor.RoleWaiter, BranchID: bole}
)

func TestTheOwnerReadsTheWholeLogNewestFirst(t *testing.T) {
	database, _ := logged(t)
	p := read(t, database, ownerActor, "/audit-log").page(t)
	want := []string{"table.updated", "branch.updated", "table.created", "table.created", "branch.updated", "cafe.updated"}
	if got := actions(p); !reflect.DeepEqual(got, want) {
		t.Errorf("actions = %v, want %v", got, want)
	}
	if p.Next != nil {
		t.Errorf("next = %q on the only page", *p.Next)
	}

	// The oldest entry, whole: the whole cafe has no branch and no thing.
	first := p.Entries[5]
	if first.StaffID != owner || first.StaffName != "Hana Tesfaye" || first.StaffRole != actor.RoleOwner ||
		first.BranchID != nil || first.ThingID != nil || first.ThingType != "cafe" || !first.At.Equal(morning) {
		t.Errorf("the first entry = %+v", first)
	}
	var details map[string]any
	if err := json.Unmarshal(first.Details, &details); err != nil {
		t.Fatal(err)
	}
	if want := map[string]any{"vat_rate_bp": map[string]any{"from": 1500.0, "to": 1000.0}}; !reflect.DeepEqual(details, want) {
		t.Errorf("details = %s", first.Details)
	}
	if last := p.Entries[0]; last.StaffName != "Sara Haile" || *last.BranchID != bole || *last.ThingID != item {
		t.Errorf("the newest entry = %+v", last)
	}
}

func TestTheLogIsReadInPages(t *testing.T) {
	database, clk := logged(t)

	p1 := read(t, database, ownerActor, "/audit-log?limit=4").page(t)
	if got := actions(p1); !reflect.DeepEqual(got, []string{"table.updated", "branch.updated", "table.created", "table.created"}) || p1.Next == nil {
		t.Fatalf("page 1 = %v, next %v", got, p1.Next)
	}

	// An entry written between two pages comes first on a fresh read; it
	// does not shift the page that follows.
	if err := record(t, as(sara, actor.RoleManager, bole), database, audit.New(clk),
		audit.Entry{Action: "table.sticker_replaced", ThingType: "table", ThingID: item, BranchID: bole}); err != nil {
		t.Fatal(err)
	}
	p2 := read(t, database, ownerActor, "/audit-log?limit=4&before="+*p1.Next).page(t)
	if got := actions(p2); !reflect.DeepEqual(got, []string{"branch.updated", "cafe.updated"}) || p2.Next != nil {
		t.Errorf("page 2 = %v, next %v; want the last two and no next", got, p2.Next)
	}

	// A page that ends exactly at the oldest entry says there is no next.
	p := read(t, database, ownerActor, "/audit-log?limit=7").page(t)
	if len(p.Entries) != 7 || p.Next != nil {
		t.Errorf("7 entries, limit 7: %d entries, next %v", len(p.Entries), p.Next)
	}
}

func TestAManagerReadsHisOwnBranch(t *testing.T) {
	database, _ := logged(t)

	// Bole's part, and nothing of the whole cafe or of Piassa.
	p := read(t, database, saraActor, "/branches/"+bole.String()+"/audit-log").page(t)
	if got := actions(p); !reflect.DeepEqual(got, []string{"table.updated", "table.created", "table.created", "branch.updated"}) {
		t.Errorf("Bole's log = %v", got)
	}
	// Paged the same way.
	p = read(t, database, saraActor, "/branches/"+bole.String()+"/audit-log?limit=3").page(t)
	if p.Next == nil {
		t.Fatal("no next page")
	}
	p = read(t, database, saraActor, "/branches/"+bole.String()+"/audit-log?limit=3&before="+*p.Next).page(t)
	if got := actions(p); !reflect.DeepEqual(got, []string{"branch.updated"}) || p.Next != nil {
		t.Errorf("page 2 of Bole = %v, next %v", got, p.Next)
	}

	// The owner reads any branch.
	p = read(t, database, ownerActor, "/branches/"+piassa.String()+"/audit-log").page(t)
	if got := actions(p); !reflect.DeepEqual(got, []string{"branch.updated"}) {
		t.Errorf("Piassa's log = %v", got)
	}
}

func TestWhoMayReadTheLog(t *testing.T) {
	database, _ := logged(t)
	for _, c := range []struct {
		who  *actor.Actor
		path string
		want int
	}{
		{saraActor, "/audit-log", 403},                                    // the whole log is the owner's
		{dawitActor, "/branches/" + bole.String() + "/audit-log", 403},    // a waiter reads no log
		{saraActor, "/branches/" + piassa.String() + "/audit-log", 404},   // another branch
		{ownerActor, "/branches/" + uuid.NewString() + "/audit-log", 404}, // no such branch
		{ownerActor, "/branches/Bole/audit-log", 404},                     // not an ID
		{nil, "/audit-log", 401},
	} {
		if got := read(t, database, c.who, c.path); got.status != c.want {
			t.Errorf("%s: %d, want %d", c.path, got.status, c.want)
		}
	}
}

func TestPagesAreChecked(t *testing.T) {
	database, _ := logged(t)
	for _, query := range []string{
		"limit=0", "limit=201", "limit=ten", "limit=-1",
		"before=nonsense", "before=" + "MTI", // base64 of "12", without the prefix
		"before=YTEuMA", // "a1.0"
	} {
		got := read(t, database, ownerActor, "/audit-log?"+query)
		if got.status != 422 || got.code() != apierr.CodeValidationFailed {
			t.Errorf("%s: %d %s, want 422 validation_failed", query, got.status, got.code())
		}
	}
	if p := read(t, database, ownerActor, "/audit-log?limit=200").page(t); len(p.Entries) != 6 {
		t.Errorf("limit=200: %d entries", len(p.Entries))
	}
}

// Reading the log changes nothing, and so writes nothing to it.
func TestReadingWritesNothing(t *testing.T) {
	database, _ := logged(t)
	for range 3 {
		read(t, database, ownerActor, "/audit-log")
	}
	if got := rows(t, database); len(got) != 6 {
		t.Errorf("%d entries after reading, want 6", len(got))
	}
}

// The log is filtered by branch, person, day and action (GOO-134), and the
// filters are sent again with "before". Half past midnight in Addis is the
// next day, though it is still the day before in UTC.
func TestTheLogIsFiltered(t *testing.T) {
	database, clk := logged(t)
	clk.Set(time.Date(2026, 12, 8, 21, 30, 0, 0, time.UTC))
	if err := record(t, as(sara, actor.RoleManager, bole), database, audit.New(clk),
		audit.Entry{Action: "table.sticker_replaced", ThingType: "table", ThingID: item, BranchID: bole}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		query string
		want  []string
	}{
		{"branch_id=" + bole.String(), []string{"table.sticker_replaced", "table.updated", "table.created", "table.created", "branch.updated"}},
		{"branch_id=" + piassa.String(), []string{"branch.updated"}},
		{"branch_id=" + uuid.NewString(), nil},
		{"staff_id=" + sara.String(), []string{"table.sticker_replaced", "table.updated", "table.created", "table.created"}},
		{"staff_id=" + owner.String() + "&branch_id=" + bole.String(), []string{"branch.updated"}},
		{"from=2026-12-09", []string{"table.sticker_replaced"}},
		{"to=2026-12-08", []string{"table.updated", "branch.updated", "table.created", "table.created", "branch.updated", "cafe.updated"}},
		{"from=2026-12-08&to=2026-12-08&action=table", []string{"table.updated", "table.created", "table.created"}},
		{"from=2026-12-10", nil},
		{"action=table", []string{"table.sticker_replaced", "table.updated", "table.created", "table.created"}},
		{"action=table.created", []string{"table.created", "table.created"}},
		{"action=branch.updated&branch_id=" + piassa.String(), []string{"branch.updated"}},
		{"action=branch.created", nil},
		{"action=tab", nil},
	} {
		if got := actions(read(t, database, ownerActor, "/audit-log?"+c.query).page(t)); !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: %v, want %v", c.query, got, c.want)
		}
	}

	// Pages of a filter.
	p1 := read(t, database, ownerActor, "/audit-log?action=table&limit=3").page(t)
	if got := actions(p1); !reflect.DeepEqual(got, []string{"table.sticker_replaced", "table.updated", "table.created"}) || p1.Next == nil {
		t.Fatalf("page 1: %v, next %v", got, p1.Next)
	}
	p2 := read(t, database, ownerActor, "/audit-log?action=table&limit=3&before="+*p1.Next).page(t)
	if got := actions(p2); !reflect.DeepEqual(got, []string{"table.created"}) || p2.Next != nil {
		t.Errorf("page 2: %v, next %v", got, p2.Next)
	}

	// A branch's log has the same filters, but for the branch.
	if got := actions(read(t, database, saraActor, "/branches/"+bole.String()+"/audit-log?staff_id="+owner.String()).page(t)); !reflect.DeepEqual(got, []string{"branch.updated"}) {
		t.Errorf("Bole's changes by the owner: %v", got)
	}
	if got := actions(read(t, database, saraActor, "/branches/"+bole.String()+"/audit-log?from=2026-12-09&action=table.sticker_replaced").page(t)); !reflect.DeepEqual(got, []string{"table.sticker_replaced"}) {
		t.Errorf("Bole's stickers of the 9th: %v", got)
	}
}

func TestFiltersAreChecked(t *testing.T) {
	database, _ := logged(t)
	for _, query := range []string{
		"branch_id=bole", "staff_id=" + sara.String() + "0", "staff_id={" + sara.String() + "}",
		"from=2026-13-01", "to=8-12-2026", "from=2026-12-09&to=2026-12-08",
		"action=Table", "action=table.created.again", "action=table.", "action=" + strings.Repeat("a", 81),
	} {
		got := read(t, database, ownerActor, "/audit-log?"+query)
		if got.status != 422 || got.code() != apierr.CodeValidationFailed {
			t.Errorf("%s: %d %s, want 422 validation_failed", query, got.status, got.code())
		}
	}
	if got := read(t, database, saraActor, "/branches/"+bole.String()+"/audit-log?action=*"); got.status != 422 {
		t.Errorf("a branch's log, action=*: %d %s", got.status, got.body)
	}
}
