package tables_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/guest"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/tables"
)

const publicURL = "https://entoto.goomcafe.et"

// cafe is a small cafe, with no areas or tables yet:
//
//	the owner
//	Bole     Sara (manager), Dawit (waiter)
//	Piassa   Meron (manager)
type cafe struct {
	t      *testing.T
	db     *db.DB
	shifts *shiftsSeen

	bole, piassa                      uuid.UUID
	asOwner, asSara, asDawit, asMeron *actor.Actor
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	c := &cafe{t: t, db: dbtest.New(t), shifts: &shiftsSeen{}, bole: uuid.New(), piassa: uuid.New()}
	owner, sara, dawit, meron := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	c.exec(`INSERT INTO cafe (name, calendar, vat_rate_bp) VALUES ('Entoto Cafe', 'ethiopian', 1500)`)
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, c.bole, c.piassa)
	c.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES
		($1, NULL, 'owner',   'Almaz Tesfaye', '+251911234567', 'x'),
		($2, $5,   'manager', 'Sara Haile',    'M01',           'x'),
		($3, $5,   'waiter',  'Dawit Bekele',  '1042',          'x'),
		($4, $6,   'manager', 'Meron Ayele',   'M02',           'x')`,
		owner, sara, dawit, meron, c.bole, c.piassa)
	c.asOwner = &actor.Actor{StaffID: owner, Role: actor.RoleOwner}
	c.asSara = &actor.Actor{StaffID: sara, Role: actor.RoleManager, BranchID: c.bole}
	c.asDawit = &actor.Actor{StaffID: dawit, Role: actor.RoleWaiter, BranchID: c.bole}
	c.asMeron = &actor.Actor{StaffID: meron, Role: actor.RoleManager, BranchID: c.piassa}
	return c
}

func (c *cafe) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

type answer struct {
	t      *testing.T
	status int
	body   []byte
}

func (a answer) code() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Code
}

// fields returns the field codes of a validation_failed answer.
func (a answer) fields() map[string]string {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	out := map[string]string{}
	for _, f := range e.Fields {
		out[f.Field] = f.Code
	}
	return out
}

// decode reads the body into v, which must take exactly the body's fields:
// the contract's fields, no more.
func (a answer) decode(v any) {
	a.t.Helper()
	dec := json.NewDecoder(bytes.NewReader(a.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		a.t.Fatalf("%v: %s", err, a.body)
	}
}

// shiftsSeen stands for package shifts: it notes the tables it is asked to
// take off the shifts. What taking off does is tested in package shifts.
type shiftsSeen struct{ tables []uuid.UUID }

func (s *shiftsSeen) TakeTableOff(_ context.Context, _ db.Tx, table uuid.UUID) error {
	s.tables = append(s.tables, table)
	return nil
}

// do calls the routes of tables, and the guest's, as who (nil: nobody).
func (c *cafe) do(who *actor.Actor, method, path string, body any) answer {
	c.t.Helper()
	root := httpx.NewRouter()
	api := access.NewRouter(root.Group("/api/v1"), accesstest.As(who))
	tables.Register(api, c.db, audit.New(nil), publicURL, c.shifts)
	guest.Register(api, c.db)

	var buf bytes.Buffer
	if body != nil {
		if s, ok := body.(string); ok {
			buf.WriteString(s)
		} else if err := json.NewEncoder(&buf).Encode(body); err != nil {
			c.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "/api/v1"+path, &buf)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, req)
	return answer{c.t, rr.Code, rr.Body.Bytes()}
}

// must calls a route that must answer status.
func (c *cafe) must(who *actor.Actor, method, path string, body any, status int) answer {
	c.t.Helper()
	a := c.do(who, method, path, body)
	if a.status != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, a.status, status, a.body)
	}
	return a
}

func (c *cafe) area(who *actor.Actor, branch uuid.UUID, body any) tables.Area {
	c.t.Helper()
	var a tables.Area
	c.must(who, "POST", "/branches/"+branch.String()+"/areas", body, 201).decode(&a)
	return a
}

func (c *cafe) table(who *actor.Actor, branch, area uuid.UUID, number int) tables.Table {
	c.t.Helper()
	var t tables.Table
	c.must(who, "POST", "/branches/"+branch.String()+"/tables", map[string]any{"area_id": area, "number": number}, 201).decode(&t)
	return t
}

// stickerCode reads a table's code from the database: no answer of the API
// but a sticker's holds it.
func (c *cafe) stickerCode(table uuid.UUID) string {
	c.t.Helper()
	var code string
	if err := c.db.QueryRow(context.Background(), `SELECT sticker_code FROM tables WHERE id = $1`, table).Scan(&code); err != nil {
		c.t.Fatal(err)
	}
	return code
}

func (c *cafe) actions() []string {
	c.t.Helper()
	rows, err := c.db.Query(context.Background(), `SELECT action FROM audit_log ORDER BY seq`)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

func ptr(s string) *string { return &s }

// --- Areas ----------------------------------------------------------------------

func TestAreas(t *testing.T) {
	c := newCafe(t)
	bole := "/branches/" + c.bole.String() + "/areas"

	terrace := c.area(c.asSara, c.bole, map[string]any{"name": " Terrace ", "name_am": "በረንዳ"})
	want := tables.Area{ID: terrace.ID, BranchID: c.bole, Name: "Terrace", NameAm: ptr("በረንዳ"), SortOrder: 0, Active: true}
	if !reflect.DeepEqual(terrace, want) {
		t.Errorf("created %+v, want %+v", terrace, want)
	}
	// Without a sort order, after the last one.
	upstairs := c.area(c.asSara, c.bole, map[string]any{"name": "Upstairs", "name_am": "  "})
	if upstairs.SortOrder != 1 || upstairs.NameAm != nil {
		t.Errorf("Upstairs: sort order %d, Amharic name %v; want 1 and none", upstairs.SortOrder, upstairs.NameAm)
	}
	c.area(c.asOwner, c.bole, map[string]any{"name": "Garden", "sort_order": 0})

	// The name of an area that is switched on is taken, whatever its case.
	if a := c.do(c.asSara, "POST", bole, map[string]any{"name": "terrace"}); a.status != 409 || a.code() != tables.CodeNameTaken {
		t.Errorf("a second Terrace: %d %s", a.status, a.body)
	}
	// Another branch may have one.
	c.area(c.asMeron, c.piassa, map[string]any{"name": "Terrace"})

	a := c.do(c.asSara, "POST", bole, map[string]any{"name": "", "name_am": strings.Repeat("ሀ", 81), "sort_order": -1})
	wantFields := map[string]string{"name": "required", "name_am": "too_long", "sort_order": "out_of_range"}
	if a.status != 422 || !reflect.DeepEqual(a.fields(), wantFields) {
		t.Errorf("bad fields: %d %v, want 422 %v", a.status, a.fields(), wantFields)
	}

	// Everyone of the branch reads them, in the branch's order.
	var list tables.AreaList
	c.must(c.asDawit, "GET", bole, nil, 200).decode(&list)
	var names []string
	for _, a := range list.Areas {
		names = append(names, a.Name)
	}
	if want := []string{"Garden", "Terrace", "Upstairs"}; !reflect.DeepEqual(names, want) {
		t.Errorf("the areas are %v, want %v", names, want)
	}

	// Changes: the Amharic name is cleared with null, and the rest stays.
	var changed tables.Area
	c.must(c.asSara, "PATCH", "/areas/"+terrace.ID.String(), map[string]any{"name_am": nil, "sort_order": 9}, 200).decode(&changed)
	if changed.NameAm != nil || changed.SortOrder != 9 || changed.Name != "Terrace" {
		t.Errorf("after the change: %+v", changed)
	}
	if a := c.do(c.asSara, "PATCH", "/areas/"+upstairs.ID.String(), map[string]any{"name": "TERRACE"}); a.status != 409 || a.code() != tables.CodeNameTaken {
		t.Errorf("renaming to a taken name: %d %s", a.status, a.body)
	}
	if a := c.do(c.asSara, "PATCH", "/areas/"+upstairs.ID.String(), map[string]any{}); a.status != 422 {
		t.Errorf("an empty change: %d %s", a.status, a.body)
	}

	// Who may do what.
	c.must(c.asDawit, "POST", bole, map[string]any{"name": "Bar"}, 403)
	c.must(c.asDawit, "PATCH", "/areas/"+terrace.ID.String(), map[string]any{"name": "Bar"}, 403)
	c.must(c.asMeron, "GET", bole, nil, 404)
	c.must(c.asMeron, "POST", bole, map[string]any{"name": "Bar"}, 404)
	c.must(c.asMeron, "PATCH", "/areas/"+terrace.ID.String(), map[string]any{"name": "Bar"}, 404)
	c.must(c.asOwner, "GET", "/branches/"+uuid.NewString()+"/areas", nil, 404)
	c.must(c.asOwner, "PATCH", "/areas/"+uuid.NewString(), map[string]any{"name": "Bar"}, 404)

	if got, want := c.actions(), []string{"area.created", "area.created", "area.created", "area.created", "area.updated"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the log says %v, want %v", got, want)
	}
}

// --- Tables ---------------------------------------------------------------------

func TestTables(t *testing.T) {
	c := newCafe(t)
	bole := "/branches/" + c.bole.String() + "/tables"
	terrace := c.area(c.asSara, c.bole, map[string]any{"name": "Terrace"})
	upstairs := c.area(c.asSara, c.bole, map[string]any{"name": "Upstairs"})
	piassaArea := c.area(c.asMeron, c.piassa, map[string]any{"name": "Hall"})

	seven := c.table(c.asSara, c.bole, terrace.ID, 7)
	if want := (tables.Table{ID: seven.ID, BranchID: c.bole, AreaID: terrace.ID, Number: 7, Active: true}); seven != want {
		t.Errorf("created %+v, want %+v", seven, want)
	}
	if code := c.stickerCode(seven.ID); len(code) != 26 {
		t.Errorf("the sticker code %q has %d characters, want 26", code, len(code))
	}
	c.table(c.asOwner, c.bole, upstairs.ID, 2)
	// Piassa has its own table 7.
	c.table(c.asMeron, c.piassa, piassaArea.ID, 7)

	if a := c.do(c.asSara, "POST", bole, map[string]any{"area_id": upstairs.ID, "number": 7}); a.status != 409 || a.code() != tables.CodeNumberTaken {
		t.Errorf("a second table 7: %d %s", a.status, a.body)
	}
	for _, bad := range []struct {
		body any
		want map[string]string
	}{
		{map[string]any{}, map[string]string{"area_id": "required", "number": "required"}},
		{map[string]any{"area_id": "terrace", "number": 0}, map[string]string{"area_id": "invalid", "number": "out_of_range"}},
		{map[string]any{"area_id": terrace.ID, "number": 10000}, map[string]string{"number": "out_of_range"}},
		// An area of another branch is no area of this one.
		{map[string]any{"area_id": piassaArea.ID, "number": 8}, map[string]string{"area_id": "not_found"}},
	} {
		if a := c.do(c.asSara, "POST", bole, bad.body); a.status != 422 || !reflect.DeepEqual(a.fields(), bad.want) {
			t.Errorf("POST %v: %d %v, want 422 %v", bad.body, a.status, a.fields(), bad.want)
		}
	}

	// A move and a new number.
	var moved tables.Table
	c.must(c.asSara, "PATCH", "/tables/"+seven.ID.String(), map[string]any{"area_id": upstairs.ID, "number": 8}, 200).decode(&moved)
	if moved.AreaID != upstairs.ID || moved.Number != 8 {
		t.Errorf("after the move: %+v", moved)
	}
	if a := c.do(c.asSara, "PATCH", "/tables/"+seven.ID.String(), map[string]any{"area_id": piassaArea.ID}); a.status != 422 || a.fields()["area_id"] != "not_found" {
		t.Errorf("a move to another branch's area: %d %s", a.status, a.body)
	}

	// A number is free again once its table is switched off; the table that
	// had it cannot be switched back on while another has it. Switched off,
	// it leaves the shifts; a move or a new number does not.
	c.must(c.asSara, "PATCH", "/tables/"+seven.ID.String(), map[string]any{"active": false}, 200)
	other8 := c.table(c.asSara, c.bole, terrace.ID, 8)
	if a := c.do(c.asSara, "PATCH", "/tables/"+seven.ID.String(), map[string]any{"active": true}); a.status != 409 || a.code() != tables.CodeNumberTaken {
		t.Errorf("switching on a second table 8: %d %s", a.status, a.body)
	}
	if got := c.shifts.tables; len(got) != 1 || got[0] != seven.ID {
		t.Errorf("tables taken off the shifts: %v, want table 8 once", got)
	}

	// Everyone of the branch reads them, by number, switched off or not.
	var list tables.TableList
	c.must(c.asDawit, "GET", bole, nil, 200).decode(&list)
	var got []string
	for _, t := range list.Tables {
		got = append(got, fmtTable(t))
	}
	if want := []string{"2 on", "8 on", "8 off"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the tables are %v, want %v", got, want)
	}
	if list.Tables[1].ID != other8.ID {
		t.Errorf("the table 8 that is switched on is not listed first")
	}

	// Who may do what.
	c.must(c.asDawit, "POST", bole, map[string]any{"area_id": terrace.ID, "number": 9}, 403)
	c.must(c.asDawit, "PATCH", "/tables/"+other8.ID.String(), map[string]any{"number": 9}, 403)
	c.must(c.asMeron, "GET", bole, nil, 404)
	c.must(c.asMeron, "PATCH", "/tables/"+other8.ID.String(), map[string]any{"number": 9}, 404)
	c.must(c.asOwner, "PATCH", "/tables/"+uuid.NewString(), map[string]any{"number": 9}, 404)
}

// fmtTable is "8 on" for table 8, switched on.
func fmtTable(t tables.Table) string {
	state := "off"
	if t.Active {
		state = "on"
	}
	return fmt.Sprintf("%d %s", t.Number, state)
}

// A table that is switched on is in an area that is switched on.
func TestSwitchingAnAreaOff(t *testing.T) {
	c := newCafe(t)
	terrace := c.area(c.asSara, c.bole, map[string]any{"name": "Terrace"})
	one := c.table(c.asSara, c.bole, terrace.ID, 1)
	path := "/areas/" + terrace.ID.String()

	if a := c.do(c.asSara, "PATCH", path, map[string]any{"active": false}); a.status != 409 || a.code() != tables.CodeAreaInUse {
		t.Fatalf("switching off an area with a table: %d %s", a.status, a.body)
	}
	c.must(c.asSara, "PATCH", "/tables/"+one.ID.String(), map[string]any{"active": false}, 200)
	c.must(c.asSara, "PATCH", path, map[string]any{"active": false}, 200)

	// No table goes into it, or comes back on in it, while it is off.
	if a := c.do(c.asSara, "POST", "/branches/"+c.bole.String()+"/tables", map[string]any{"area_id": terrace.ID, "number": 2}); a.status != 422 || a.fields()["area_id"] != "switched_off" {
		t.Errorf("a table in an area that is off: %d %s", a.status, a.body)
	}
	if a := c.do(c.asSara, "PATCH", "/tables/"+one.ID.String(), map[string]any{"active": true}); a.status != 422 || a.fields()["area_id"] != "switched_off" {
		t.Errorf("a table switched on in an area that is off: %d %s", a.status, a.body)
	}
	// Its name is free for a new area.
	c.area(c.asSara, c.bole, map[string]any{"name": "Terrace"})
}

// A table with an unpaid bill is not switched off: 409 bill_open, until the
// visit is paid or closed unpaid. Nor is its area, which keeps it on.
func TestATableWithAnOpenBillStaysOn(t *testing.T) {
	c := newCafe(t)
	inside := c.area(c.asSara, c.bole, map[string]any{"name": "Inside"})
	seven := c.table(c.asSara, c.bole, inside.ID, 7)
	path := "/tables/" + seven.ID.String()
	visit := uuid.New()
	c.exec(`INSERT INTO table_visits (id, branch_id, table_id, opened_at, opened_by) VALUES ($1, $2, $3, now(), $4)`,
		visit, c.bole, seven.ID, c.asDawit.StaffID)

	for _, state := range []string{"open", "bill"} {
		c.exec(`UPDATE table_visits SET state = $2, bill_asked_at = CASE WHEN $2 = 'bill' THEN now() END WHERE id = $1`, visit, state)
		if a := c.do(c.asSara, "PATCH", path, map[string]any{"active": false}); a.status != 409 || a.code() != tables.CodeBillOpen {
			t.Errorf("a visit %s: %d %s", state, a.status, a.body)
		}
	}
	if a := c.do(c.asSara, "PATCH", "/areas/"+inside.ID.String(), map[string]any{"active": false}); a.status != 409 || a.code() != tables.CodeAreaInUse {
		t.Errorf("its area: %d %s", a.status, a.body)
	}
	// Anything else about it still changes.
	c.must(c.asSara, "PATCH", path, map[string]any{"number": 8}, 200)
	if len(c.shifts.tables) != 0 {
		t.Errorf("taken off the shifts: %v", c.shifts.tables)
	}

	// Once it is paid, it is switched off.
	c.exec(`UPDATE table_visits SET state = 'settled', closed_at = now(), closed_by = $2 WHERE id = $1`, visit, c.asSara.StaffID)
	var off tables.Table
	c.must(c.asSara, "PATCH", path, map[string]any{"active": false}, 200).decode(&off)
	if off.Active {
		t.Errorf("still on: %+v", off)
	}
}

// Guests who left without paying never keep a table on for good: a manager or
// the owner closes the visit unpaid (its waiter stays in the history), and the
// table is free to switch off.
func TestATableClosedUnpaidIsSwitchedOff(t *testing.T) {
	c := newCafe(t)
	inside := c.area(c.asSara, c.bole, map[string]any{"name": "Inside"})
	eight := c.table(c.asSara, c.bole, inside.ID, 8)
	path := "/tables/" + eight.ID.String()
	visit := uuid.New()
	c.exec(`INSERT INTO table_visits (id, branch_id, table_id, opened_at, opened_by, state, bill_asked_at) VALUES ($1, $2, $3, now(), $4, 'bill', now())`,
		visit, c.bole, eight.ID, c.asDawit.StaffID)
	if a := c.do(c.asSara, "PATCH", path, map[string]any{"active": false}); a.status != 409 || a.code() != tables.CodeBillOpen {
		t.Fatalf("with the bill open: %d %s", a.status, a.body)
	}

	c.exec(`UPDATE table_visits SET state = 'closed_unpaid', closed_at = now(), closed_by = $2 WHERE id = $1`, visit, c.asSara.StaffID)
	var off tables.Table
	c.must(c.asSara, "PATCH", path, map[string]any{"active": false}, 200).decode(&off)
	if off.Active {
		t.Errorf("still on: %+v", off)
	}
}

// --- Stickers -------------------------------------------------------------------

// GOO-123's "done when": an old sticker code stops working once it is
// replaced.
func TestReplacingASticker(t *testing.T) {
	c := newCafe(t)
	terrace := c.area(c.asSara, c.bole, map[string]any{"name": "Terrace", "name_am": "በረንዳ"})
	seven := c.table(c.asSara, c.bole, terrace.ID, 7)
	old := c.stickerCode(seven.ID)
	c.must(nil, "GET", "/guest/tables/"+old, nil, 200)

	var s tables.Sticker
	c.must(c.asSara, "POST", "/tables/"+seven.ID.String()+"/sticker", nil, 200).decode(&s)
	code := c.stickerCode(seven.ID)
	want := tables.Sticker{TableID: seven.ID, Number: 7, AreaID: terrace.ID, URL: publicURL + "/t/" + code}
	if s != want {
		t.Errorf("the new sticker is %+v, want %+v", s, want)
	}
	if code == old {
		t.Fatal("the code did not change")
	}

	if a := c.do(nil, "GET", "/guest/tables/"+old, nil); a.status != 404 {
		t.Errorf("the old code: %d %s, want 404", a.status, a.body)
	}
	c.must(nil, "GET", "/guest/tables/"+code, nil, 200)

	// Neither code is in the log.
	var details string
	if err := c.db.QueryRow(context.Background(),
		`SELECT coalesce(string_agg(details::text, ' '), '') FROM audit_log WHERE thing_id = $1`, seven.ID).Scan(&details); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(details, old) || strings.Contains(details, code) {
		t.Errorf("the log holds a sticker code: %s", details)
	}
	if got := c.actions(); got[len(got)-1] != "table.sticker_replaced" {
		t.Errorf("the last entry is %s, want table.sticker_replaced", got[len(got)-1])
	}

	c.must(c.asDawit, "POST", "/tables/"+seven.ID.String()+"/sticker", nil, 403)
	c.must(c.asMeron, "POST", "/tables/"+seven.ID.String()+"/sticker", nil, 404)
	if c.stickerCode(seven.ID) != code {
		t.Error("a refused request changed the code")
	}
}

// GOO-125, the server's part: the sheet lists a sticker for each table that
// is switched on, by number, and each one opens its own table.
func TestTheStickerSheet(t *testing.T) {
	c := newCafe(t)
	hall := c.area(c.asSara, c.bole, map[string]any{"name": "Hall"})
	for _, n := range []int{3, 1, 2} {
		c.table(c.asSara, c.bole, hall.ID, n)
	}
	off := c.table(c.asSara, c.bole, hall.ID, 4)
	c.must(c.asSara, "PATCH", "/tables/"+off.ID.String(), map[string]any{"active": false}, 200)
	piassaHall := c.area(c.asMeron, c.piassa, map[string]any{"name": "Hall"})
	c.table(c.asMeron, c.piassa, piassaHall.ID, 9)

	path := "/branches/" + c.bole.String() + "/stickers"
	var sheet tables.StickerList
	c.must(c.asSara, "GET", path, nil, 200).decode(&sheet)
	var numbers []int32
	for _, s := range sheet.Stickers {
		numbers = append(numbers, s.Number)
		if s.AreaID != hall.ID {
			t.Errorf("table %d: area %s, want the Hall", s.Number, s.AreaID)
		}
		code, found := strings.CutPrefix(s.URL, publicURL+"/t/")
		if !found || code != c.stickerCode(s.TableID) {
			t.Errorf("table %d: the sticker opens %s", s.Number, s.URL)
			continue
		}
		var opened guest.Table
		c.must(nil, "GET", "/guest/tables/"+code, nil, 200).decode(&opened)
		if opened.Table.Number != s.Number {
			t.Errorf("table %d's sticker opens table %d", s.Number, opened.Table.Number)
		}
	}
	if want := []int32{1, 2, 3}; !reflect.DeepEqual(numbers, want) {
		t.Errorf("the sheet has the tables %v, want %v", numbers, want)
	}

	// The codes are for managers.
	c.must(c.asDawit, "GET", path, nil, 403)
	c.must(c.asMeron, "GET", path, nil, 404)
	c.must(c.asOwner, "GET", path, nil, 200)

	// The PDF of "goomcafe stickers" prints the same addresses, by the
	// branch's name in any case; with two branches, it must be named.
	ctx := context.Background()
	printed, err := tables.StickerSheet(ctx, c.db, publicURL, " bole ")
	if err != nil {
		t.Fatal(err)
	}
	if printed.Cafe != "Entoto Cafe" || printed.Branch != "Bole" || !reflect.DeepEqual(printed.Languages, []string{"en", "am"}) ||
		len(printed.Tables) != len(sheet.Stickers) {
		t.Fatalf("the printed sheet: %+v", printed)
	}
	for i, s := range sheet.Stickers {
		if p := printed.Tables[i]; p.Number != s.Number || p.URL != s.URL {
			t.Errorf("sticker %d prints table %d, %s; the list says table %d, %s", i, p.Number, p.URL, s.Number, s.URL)
		}
	}
	for _, name := range []string{"", "Kazanchis"} {
		if _, err := tables.StickerSheet(ctx, c.db, publicURL, name); err == nil || !strings.Contains(err.Error(), "Bole, Piassa") {
			t.Errorf("the branch %q: %v", name, err)
		}
	}
	c.exec(`UPDATE branches SET active = false WHERE id = $1`, c.piassa)
	if one, err := tables.StickerSheet(ctx, c.db, publicURL, ""); err != nil || one.Branch != "Bole" {
		t.Errorf("the one branch switched on: %+v, %v", one, err)
	}
}

// Before "goomcafe setup", there is no sheet to print.
func TestNoStickerSheetBeforeSetup(t *testing.T) {
	if _, err := tables.StickerSheet(context.Background(), dbtest.New(t), publicURL, ""); !errors.Is(err, tables.ErrNoCafe) {
		t.Errorf("no cafe: %v", err)
	}
}
