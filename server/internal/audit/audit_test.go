package audit_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
)

var (
	bole    = uuid.MustParse("00000000-0000-0000-0000-0000000000b1")
	owner   = uuid.MustParse("00000000-0000-0000-0000-0000000000a0")
	sara    = uuid.MustParse("00000000-0000-0000-0000-0000000000a1") // Bole's manager
	dawit   = uuid.MustParse("00000000-0000-0000-0000-0000000000a2") // a waiter of Bole
	item    = uuid.MustParse("00000000-0000-0000-0000-0000000000c1")
	morning = time.Date(2026, 12, 8, 10, 49, 4, 0, time.UTC)
)

// seed makes a database with one branch, the owner, a manager and a waiter.
func seed(t *testing.T) *db.DB {
	t.Helper()
	database := dbtest.New(t)
	ctx := context.Background()
	if _, err := database.Exec(ctx, `INSERT INTO branches (id, name) VALUES ($1, 'Bole')`, bole); err != nil {
		t.Fatal(err)
	}
	_, err := database.Exec(ctx, `
		INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES
			($1, NULL, 'owner',   'Hana Tesfaye',  '+251911000000', 'x'),
			($2, $4,   'manager', 'Sara Haile',   '2001',          'x'),
			($3, $4,   'waiter',  'Dawit Bekele', '1042',          'x')`,
		owner, sara, dawit, bole)
	if err != nil {
		t.Fatal(err)
	}
	return database
}

func as(staffID uuid.UUID, role actor.Role, branch uuid.UUID) context.Context {
	return actor.With(context.Background(), actor.Actor{StaffID: staffID, Role: role, BranchID: branch})
}

// record writes entries in one transaction, as a handler does.
func record(t *testing.T, ctx context.Context, database *db.DB, log *audit.Log, entries ...audit.Entry) error {
	t.Helper()
	return database.InTx(ctx, func(tx db.Tx) error {
		for _, e := range entries {
			if err := log.Record(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
}

type row struct {
	At        time.Time
	StaffID   uuid.UUID
	StaffName string
	StaffRole string
	BranchID  *uuid.UUID
	Action    string
	ThingType string
	ThingID   *uuid.UUID
	Details   map[string]any
}

// rows reads the whole log, oldest first.
func rows(t *testing.T, database *db.DB) []row {
	t.Helper()
	rs, err := database.Query(context.Background(), `
		SELECT at, staff_id, staff_name, staff_role, branch_id, action, thing_type, thing_id, details
		FROM audit_log ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rs.Close()
	var out []row
	for rs.Next() {
		var r row
		var raw []byte
		if err := rs.Scan(&r.At, &r.StaffID, &r.StaffName, &r.StaffRole, &r.BranchID, &r.Action, &r.ThingType, &r.ThingID, &raw); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &r.Details); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rs.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRecordWritesWhoWhatWhenAndWhere(t *testing.T) {
	database := seed(t)
	log := audit.New(clock.NewFake(morning))

	err := record(t, as(sara, actor.RoleManager, bole), database, log, audit.Entry{
		Action:    "menu_item.updated",
		ThingType: "menu_item",
		ThingID:   item,
		BranchID:  bole,
		Details: audit.Details{}.
			Change("price_cents", 4500, 5000).
			Change("name", "Macchiato", "Macchiato"), // unchanged: left out
	})
	if err != nil {
		t.Fatal(err)
	}

	got := rows(t, database)
	if len(got) != 1 {
		t.Fatalf("%d rows, want 1", len(got))
	}
	r := got[0]
	if !r.At.Equal(morning) {
		t.Errorf("at = %v, want the clock's %v", r.At, morning)
	}
	if r.StaffID != sara || r.StaffName != "Sara Haile" || r.StaffRole != "manager" {
		t.Errorf("who = %s %q %q, want Sara, the manager", r.StaffID, r.StaffName, r.StaffRole)
	}
	if r.BranchID == nil || *r.BranchID != bole {
		t.Errorf("branch = %v, want Bole", r.BranchID)
	}
	if r.Action != "menu_item.updated" || r.ThingType != "menu_item" || r.ThingID == nil || *r.ThingID != item {
		t.Errorf("what = %s %s %v", r.Action, r.ThingType, r.ThingID)
	}
	want := map[string]any{"price_cents": map[string]any{"from": 4500.0, "to": 5000.0}}
	if !reflect.DeepEqual(r.Details, want) {
		t.Errorf("details = %v, want %v", r.Details, want)
	}
}

func TestRecordForTheWholeCafe(t *testing.T) {
	database := seed(t)
	log := audit.New(clock.NewFake(morning))

	err := record(t, as(owner, actor.RoleOwner, uuid.Nil), database, log, audit.Entry{
		Action:    "cafe.updated",
		ThingType: audit.ThingCafe,
		Details:   audit.Details{}.Change("vat_rate_bp", 1500, 1500),
	})
	if err != nil {
		t.Fatal(err)
	}
	r := rows(t, database)[0]
	if r.BranchID != nil || r.ThingID != nil {
		t.Errorf("branch %v, thing %v; want both null for the cafe", r.BranchID, r.ThingID)
	}
	if r.StaffRole != "owner" || len(r.Details) != 0 {
		t.Errorf("role %q, details %v; want the owner, and {}", r.StaffRole, r.Details)
	}
}

// The name and the role are the ones of that moment. Renaming somebody, or
// making a waiter a manager, does not rewrite what they did before.
func TestTheLogKeepsTheNameOfThatMoment(t *testing.T) {
	database := seed(t)
	log := audit.New(clock.NewFake(morning))
	ctx := as(dawit, actor.RoleWaiter, bole)
	entry := audit.Entry{Action: "table.updated", ThingType: "table", ThingID: item, BranchID: bole}

	if err := record(t, ctx, database, log, entry); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(context.Background(),
		`UPDATE staff SET name = 'Dawit B. Bekele', role = 'manager' WHERE id = $1`, dawit); err != nil {
		t.Fatal(err)
	}
	if err := record(t, ctx, database, log, entry); err != nil {
		t.Fatal(err)
	}

	got := rows(t, database)
	if got[0].StaffName != "Dawit Bekele" || got[0].StaffRole != "waiter" {
		t.Errorf("the first entry now says %q, %q", got[0].StaffName, got[0].StaffRole)
	}
	if got[1].StaffName != "Dawit B. Bekele" || got[1].StaffRole != "manager" {
		t.Errorf("the second entry says %q, %q", got[1].StaffName, got[1].StaffRole)
	}
}

// One action, one transaction: a change that is undone leaves no entry.
func TestAnUndoneChangeLeavesNoEntry(t *testing.T) {
	database := seed(t)
	log := audit.New(clock.NewFake(morning))
	ctx := as(sara, actor.RoleManager, bole)
	failed := errors.New("the change failed after its entry was written")

	err := database.InTx(ctx, func(tx db.Tx) error {
		if err := log.Record(ctx, tx, audit.Entry{Action: "branch.updated", ThingType: "branch", ThingID: bole, BranchID: bole}); err != nil {
			return err
		}
		return failed
	})
	if !errors.Is(err, failed) {
		t.Fatalf("InTx = %v", err)
	}
	if got := rows(t, database); len(got) != 0 {
		t.Errorf("%d entries of an undone change", len(got))
	}
}

// The log is only added to: the database itself refuses the rest, whoever
// asks.
func TestTheDatabaseRefusesToChangeTheLog(t *testing.T) {
	database := seed(t)
	log := audit.New(clock.NewFake(morning))
	ctx := as(sara, actor.RoleManager, bole)
	if err := record(t, ctx, database, log, audit.Entry{Action: "branch.updated", ThingType: "branch", ThingID: bole, BranchID: bole}); err != nil {
		t.Fatal(err)
	}
	before := rows(t, database)

	for _, stmt := range []string{
		`UPDATE audit_log SET staff_name = 'Somebody else'`,
		`UPDATE audit_log SET details = '{}'`,
		`DELETE FROM audit_log`,
		`TRUNCATE audit_log`,
	} {
		_, err := database.Exec(context.Background(), stmt)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "23001" || !strings.Contains(pgErr.Message, "only added to") {
			t.Errorf("%s: err = %v, want restrict_violation", stmt, err)
		}
	}
	if after := rows(t, database); !reflect.DeepEqual(after, before) {
		t.Errorf("the log changed:\nbefore %+v\nafter  %+v", before, after)
	}
}

// Nothing in the details may be a secret: the owner reads them.
func TestRecordRefusesASecret(t *testing.T) {
	database := seed(t)
	log := audit.New(clock.NewFake(morning))
	ctx := as(sara, actor.RoleManager, bole)

	for _, details := range []audit.Details{
		{"pin": "4821"},
		{"new_pin": "4821"},
		{"PIN": "4821"},
		{"password": "x"},
		{"current_password": "x"},
		{"device_secret": "x"},
		{"secret_hash": "x"},
		{"join_code": "x"},
		{"token": "x"},
		{"staff": map[string]any{"pin": map[string]any{"from": "1111", "to": "2222"}}},
		{"changes": []any{map[string]any{"password": "x"}}},
		audit.Details{}.Change("pin", "1111", "2222"),
	} {
		err := record(t, ctx, database, log, audit.Entry{
			Action: "staff.updated", ThingType: "staff", ThingID: dawit, BranchID: bole, Details: details,
		})
		if err == nil || !strings.Contains(err.Error(), "secret") {
			t.Errorf("%v: err = %v, want it refused as a secret", details, err)
		}
	}
	if got := rows(t, database); len(got) != 0 {
		t.Errorf("%d entries were written", len(got))
	}

	// Words that only contain those letters are not secrets.
	err := record(t, ctx, database, log, audit.Entry{
		Action: "menu_item.updated", ThingType: "menu_item", ThingID: item, BranchID: bole,
		Details: audit.Details{"shipping_cents": 1, "opinion": "x", "spinach": true, "code": "1042"},
	})
	if err != nil {
		t.Errorf("ordinary keys: %v", err)
	}
}

func TestRecordNeedsAPerson(t *testing.T) {
	database := seed(t)
	log := audit.New(clock.NewFake(morning))
	entry := audit.Entry{Action: "device.joined", ThingType: "device", ThingID: item, BranchID: bole}

	// A route with no login, and nobody named.
	if err := record(t, context.Background(), database, log, entry); err == nil {
		t.Error("an entry with nobody: no error")
	}
	// Somebody who does not exist.
	entry.By = uuid.New()
	if err := record(t, context.Background(), database, log, entry); err == nil {
		t.Error("an entry by nobody known: no error")
	}
	// A route with no login names the person.
	entry.By = dawit
	if err := record(t, context.Background(), database, log, entry); err != nil {
		t.Fatal(err)
	}
	if got := rows(t, database); len(got) != 1 || got[0].StaffID != dawit || got[0].StaffName != "Dawit Bekele" {
		t.Errorf("rows = %+v, want one by Dawit", got)
	}
}

func TestRecordRefusesAnEntryTheProgramGotWrong(t *testing.T) {
	database := seed(t)
	log := audit.New(clock.NewFake(morning))
	ctx := as(sara, actor.RoleManager, bole)

	for name, e := range map[string]audit.Entry{
		"no action":                    {ThingType: "branch", ThingID: bole},
		"an action without a verb":     {Action: "branch", ThingType: "branch", ThingID: bole},
		"an action in capitals":        {Action: "Branch.Created", ThingType: "branch", ThingID: bole},
		"an action with spaces":        {Action: "branch.was created", ThingType: "branch", ThingID: bole},
		"no thing type":                {Action: "branch.created", ThingID: bole},
		"a thing without an ID":        {Action: "branch.created", ThingType: "branch"},
		"the cafe with an ID":          {Action: "cafe.updated", ThingType: audit.ThingCafe, ThingID: bole},
		"details that are not JSON":    {Action: "branch.created", ThingType: "branch", ThingID: bole, Details: audit.Details{"f": func() {}}},
		"a branch that does not exist": {Action: "branch.created", ThingType: "branch", ThingID: bole, BranchID: uuid.New()},
	} {
		if err := record(t, ctx, database, log, e); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	if got := rows(t, database); len(got) != 0 {
		t.Errorf("%d entries were written", len(got))
	}
}

// Entries keep the order they were written in, even within one second.
func TestTheLogKeepsItsOrder(t *testing.T) {
	database := seed(t)
	log := audit.New(clock.NewFake(morning))
	ctx := as(sara, actor.RoleManager, bole)

	var want []string
	var entries []audit.Entry
	for _, action := range []string{"table.created", "table.updated", "table.sticker_replaced", "area.updated"} {
		want = append(want, action)
		entries = append(entries, audit.Entry{Action: action, ThingType: strings.Split(action, ".")[0], ThingID: item, BranchID: bole})
	}
	if err := record(t, ctx, database, log, entries...); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range rows(t, database) {
		got = append(got, r.Action)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("order %v, want %v", got, want)
	}
}

func TestChange(t *testing.T) {
	var none audit.Details
	d := none.Change("name", "Bole", "Bole")
	if d == nil || len(d) != 0 {
		t.Errorf("an unchanged field on a nil Details: %v, want an empty one", d)
	}

	d = audit.Details{}.
		Change("name", "Bole", "Bole Medhanialem").
		Change("active", true, false).
		Change("address", "", "").
		Change("languages", []string{"am", "en"}, []string{"am", "en"}).
		Change("calendar", nil, "ethiopian")
	want := audit.Details{
		"name":     map[string]any{"from": "Bole", "to": "Bole Medhanialem"},
		"active":   map[string]any{"from": true, "to": false},
		"calendar": map[string]any{"from": nil, "to": "ethiopian"},
	}
	if !reflect.DeepEqual(d, want) {
		t.Errorf("Change = %v, want %v", d, want)
	}
}
