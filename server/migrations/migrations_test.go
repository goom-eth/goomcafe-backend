package migrations_test

import (
	"context"
	"fmt"
	"io/fs"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/migrate"
	"goomcafe.et/server/migrations"
)

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	return c
}

func files(t *testing.T) []string {
	t.Helper()
	names, err := fs.Glob(migrations.FS, "*.sql")
	if err != nil {
		t.Fatal(err)
	}
	sort.Strings(names)
	if len(names) == 0 {
		t.Fatal("no migrations are built in")
	}
	return names
}

// Three people add migrations. Numbers must run 1, 2, 3… with no gap and no
// number used twice; whoever merges second renumbers.
func TestFilesAreNumberedInOrder(t *testing.T) {
	name := regexp.MustCompile(`^(\d{5})_[a-z0-9_]+\.sql$`)
	for i, f := range files(t) {
		m := name.FindStringSubmatch(f)
		if m == nil {
			t.Errorf("%s: a migration is named 00012_what_it_does.sql", f)
			continue
		}
		if n, _ := strconv.Atoi(m[1]); n != i+1 {
			t.Errorf("%s: its number should be %05d (numbers run without gaps or repeats)", f, i+1)
		}
	}
}

func TestEveryFileHasAnUpAndADown(t *testing.T) {
	for _, f := range files(t) {
		body, err := fs.ReadFile(migrations.FS, f)
		if err != nil {
			t.Fatal(err)
		}
		up := strings.Index(string(body), "-- +goose Up")
		down := strings.Index(string(body), "-- +goose Down")
		if up < 0 || down < up {
			t.Errorf("%s: needs \"-- +goose Up\" and then \"-- +goose Down\"", f)
			continue
		}
		if strings.TrimSpace(stripComments(string(body)[down:])) == "" {
			t.Errorf("%s: the Down part is empty; it must undo the Up part", f)
		}
	}
}

func stripComments(sql string) string {
	var out []string
	for line := range strings.SplitSeq(sql, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			out = append(out, line)
		}
	}
	return strings.Join(out, "\n")
}

// objects lists everything in the public schema: tables, indexes, functions,
// triggers, types and sequences.
func objects(t *testing.T, database *db.DB) []string {
	t.Helper()
	rows, err := database.Query(ctx(t), `
		SELECT 'relation ' || c.relname FROM pg_class c
		  JOIN pg_namespace n ON n.oid = c.relnamespace WHERE n.nspname = 'public'
		UNION ALL
		SELECT 'function ' || p.proname FROM pg_proc p
		  JOIN pg_namespace n ON n.oid = p.pronamespace WHERE n.nspname = 'public'
		UNION ALL
		SELECT 'trigger ' || tgname FROM pg_trigger WHERE NOT tgisinternal
		UNION ALL
		SELECT 'type ' || t.typname FROM pg_type t
		  JOIN pg_namespace n ON n.oid = t.typnamespace
		 WHERE n.nspname = 'public' AND t.typtype IN ('e', 'd')
		ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		// goose's own table (and what belongs to it) stays after a full Down.
		if !strings.Contains(s, "goose_db_version") {
			out = append(out, s)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// The task's "done when": migrations run up and down on a clean database.
// Going down must leave nothing behind, and going up again must give exactly
// the same database.
func TestUpDownUp(t *testing.T) {
	database := dbtest.NewEmpty(t)
	m, err := migrate.New(database.Pool(), migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	total := len(files(t))

	if v, _ := m.Version(ctx(t)); v != 0 {
		t.Fatalf("a new database is at version %d, want 0", v)
	}
	if err := m.Check(ctx(t)); !migrate.IsVersionError(err) {
		t.Errorf("Check on a new database = %v, want a version error", err)
	}

	steps, err := m.Up(ctx(t))
	if err != nil {
		t.Fatalf("up: %v", err)
	}
	if len(steps) != total {
		t.Errorf("up applied %d migrations, want %d", len(steps), total)
	}
	if err := m.Check(ctx(t)); err != nil {
		t.Errorf("Check after up: %v", err)
	}
	first := objects(t, database)
	if len(first) == 0 {
		t.Fatal("up created nothing")
	}

	if steps, err := m.Up(ctx(t)); err != nil || len(steps) != 0 {
		t.Errorf("a second up applied %d migrations, err %v; want nothing to do", len(steps), err)
	}

	steps, err = m.DownAll(ctx(t))
	if err != nil {
		t.Fatalf("down: %v", err)
	}
	if len(steps) != total {
		t.Errorf("down undid %d migrations, want %d", len(steps), total)
	}
	if left := objects(t, database); len(left) != 0 {
		t.Errorf("down left these behind:\n  %s", strings.Join(left, "\n  "))
	}

	if _, err := m.Up(ctx(t)); err != nil {
		t.Fatalf("up again: %v", err)
	}
	if second := objects(t, database); strings.Join(first, "\n") != strings.Join(second, "\n") {
		t.Errorf("up, down, up does not give the same database:\nfirst:\n  %s\nsecond:\n  %s",
			strings.Join(first, "\n  "), strings.Join(second, "\n  "))
	}
}

// Each migration alone: applying it and undoing it must leave the database
// as it was before, so that "down" can be trusted one step at a time.
func TestEachDownUndoesItsUp(t *testing.T) {
	database := dbtest.NewEmpty(t)
	m, err := migrate.New(database.Pool(), migrations.FS)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := m.Up(ctx(t)); err != nil {
		t.Fatal(err)
	}

	states, err := m.Status(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	// Walk down from the newest. After undoing migration N, the database
	// must hold exactly what migrations 1 to N-1 create.
	for i := len(states) - 1; i >= 0; i-- {
		step, undone, err := m.Down(ctx(t))
		if err != nil || !undone {
			t.Fatalf("down from %s: undone %v, err %v", states[i].Name, undone, err)
		}
		if step.Name != states[i].Name {
			t.Fatalf("down undid %s, want %s", step.Name, states[i].Name)
		}
		got := objects(t, database)
		want := objectsAfter(t, i)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("after undoing %s the database is not what migrations 1 to %d create:\ngot:\n  %s\nwant:\n  %s",
				states[i].Name, i, strings.Join(got, "\n  "), strings.Join(want, "\n  "))
		}
	}
	if _, undone, err := m.Down(ctx(t)); err != nil || undone {
		t.Errorf("down on an empty database: undone %v, err %v; want nothing to undo", undone, err)
	}
}

// objectsAfter builds a database with only the first n migrations and lists
// what it holds.
func objectsAfter(t *testing.T, n int) []string {
	t.Helper()
	if n == 0 {
		return nil
	}
	sub := fstest.MapFS{}
	for _, f := range files(t)[:n] {
		body, err := fs.ReadFile(migrations.FS, f)
		if err != nil {
			t.Fatal(err)
		}
		sub[f] = &fstest.MapFile{Data: body}
	}
	database := dbtest.NewEmpty(t)
	m, err := migrate.New(database.Pool(), sub)
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if _, err := m.Up(ctx(t)); err != nil {
		t.Fatal(err)
	}
	return objects(t, database)
}

// A program must not run on a database that a newer program has migrated.
func TestCheckRefusesANewerDatabase(t *testing.T) {
	database := dbtest.New(t) // every migration applied
	all := files(t)
	if len(all) < 2 {
		t.Skip("needs at least two migrations")
	}

	// An older program: built with the first migration only.
	body, err := fs.ReadFile(migrations.FS, all[0])
	if err != nil {
		t.Fatal(err)
	}
	older, err := migrate.New(database.Pool(), fstest.MapFS{all[0]: &fstest.MapFile{Data: body}})
	if err != nil {
		t.Fatal(err)
	}
	defer older.Close()

	err = older.Check(ctx(t))
	if !migrate.IsVersionError(err) || !strings.Contains(err.Error(), "newer than this program") {
		t.Errorf("Check = %v, want \"newer than this program\"", err)
	}
}

// --- The rules the database itself enforces --------------------------------
//
// These hold whatever the Go code does, so they are tested against the
// database directly. docs/BACKEND-PLAN.md lists them per phase.

type rule struct {
	name string
	sql  string
	// The constraint that must refuse the statement; "" means it must work.
	refusedBy string
	kind      func(error, string) bool
}

func runRules(t *testing.T, database *db.DB, rules []rule) {
	t.Helper()
	for _, r := range rules {
		_, err := database.Exec(ctx(t), r.sql)
		switch {
		case r.refusedBy == "" && err != nil:
			t.Errorf("%s: should work, got %v", r.name, err)
		case r.refusedBy != "" && err == nil:
			t.Errorf("%s: should be refused by %s, but it worked", r.name, r.refusedBy)
		case r.refusedBy != "" && !r.kind(err, r.refusedBy):
			t.Errorf("%s: should be refused by %s, got %v", r.name, r.refusedBy, err)
		}
	}
}

const (
	bole   = "'00000000-0000-0000-0000-0000000000b1'"
	piassa = "'00000000-0000-0000-0000-0000000000b2'"
)

func seedBranches(t *testing.T, database *db.DB) {
	t.Helper()
	_, err := database.Exec(ctx(t), fmt.Sprintf(
		"INSERT INTO branches (id, name) VALUES (%s, 'Bole'), (%s, 'Piassa')", bole, piassa))
	if err != nil {
		t.Fatal(err)
	}
}

func TestCafeRules(t *testing.T) {
	database := dbtest.New(t)
	runRules(t, database, []rule{
		{"no calendar chosen", `INSERT INTO cafe (name, vat_rate_bp) VALUES ('Entoto', 1500)`, "23502", isCode},
		{"an unknown calendar", `INSERT INTO cafe (name, calendar, vat_rate_bp) VALUES ('Entoto', 'lunar', 1500)`, "cafe_calendar_check", db.IsCheck},
		{"a VAT rate above 100%", `INSERT INTO cafe (name, calendar, vat_rate_bp) VALUES ('Entoto', 'ethiopian', 10001)`, "cafe_vat_rate_bp_check", db.IsCheck},
		{"an unknown language", `INSERT INTO cafe (name, calendar, vat_rate_bp, languages) VALUES ('Entoto', 'ethiopian', 1500, ARRAY['en','fr'])`, "cafe_languages_check", db.IsCheck},
		{"no language at all", `INSERT INTO cafe (name, calendar, vat_rate_bp, languages) VALUES ('Entoto', 'ethiopian', 1500, ARRAY[]::text[])`, "cafe_languages_check", db.IsCheck},
		{"an empty name", `INSERT INTO cafe (name, calendar, vat_rate_bp) VALUES (' ', 'ethiopian', 1500)`, "cafe_name_check", db.IsCheck},
		{"the cafe", `INSERT INTO cafe (name, calendar, vat_rate_bp) VALUES ('Entoto', 'ethiopian', 1500)`, "", nil},
		{"a second cafe", `INSERT INTO cafe (name, calendar, vat_rate_bp) VALUES ('Another', 'gregorian', 0)`, "cafe_only_one_row", db.IsUnique},
	})

	var languages []string
	if err := database.QueryRow(ctx(t), "SELECT languages FROM cafe").Scan(&languages); err != nil {
		t.Fatal(err)
	}
	if strings.Join(languages, ",") != "en,am" {
		t.Errorf("default languages = %v, want English and Amharic", languages)
	}
}

func isCode(err error, code string) bool {
	return err != nil && strings.Contains(err.Error(), "SQLSTATE "+code)
}

func TestStaffRules(t *testing.T) {
	database := dbtest.New(t)
	seedBranches(t, database)
	staff := func(branch, role, login string) string {
		return fmt.Sprintf(`INSERT INTO staff (branch_id, role, name, login, secret_hash) VALUES (%s, '%s', 'Someone', '%s', 'hash')`,
			branch, role, login)
	}
	runRules(t, database, []rule{
		{"the owner, of no branch", staff("NULL", "owner", "0911000000"), "", nil},
		{"an owner tied to a branch", staff(bole, "owner", "0911000001"), "staff_only_the_owner_has_no_branch", db.IsCheck},
		{"a manager of a branch", staff(bole, "manager", "M01"), "", nil},
		{"a waiter of a branch", staff(bole, "waiter", "1042"), "", nil},
		{"a waiter of no branch", staff("NULL", "waiter", "1043"), "staff_only_the_owner_has_no_branch", db.IsCheck},
		{"a manager of no branch", staff("NULL", "manager", "M02"), "staff_only_the_owner_has_no_branch", db.IsCheck},
		{"an unknown role", staff(bole, "cashier", "C01"), "staff_role_check", db.IsCheck},
		{"a login already taken", staff(piassa, "waiter", "1042"), "staff_login_key", db.IsUnique},
		{"the same login in other letters", staff(piassa, "manager", "m01"), "staff_login_key", db.IsUnique},
		{"an unknown buzz setting", `UPDATE staff SET buzz_setting = 'loud' WHERE login = '1042'`, "staff_buzz_setting_check", db.IsCheck},
		{"a token version of zero", `UPDATE staff SET token_version = 0 WHERE login = '1042'`, "staff_token_version_check", db.IsCheck},
		// A login stays taken after its owner is switched off.
		{"switch a waiter off", `UPDATE staff SET active = false WHERE login = '1042'`, "", nil},
		{"reuse a switched-off login", staff(bole, "waiter", "1042"), "staff_login_key", db.IsUnique},
	})

	var setting string
	var version int
	if err := database.QueryRow(ctx(t), "SELECT buzz_setting, token_version FROM staff WHERE login = 'M01'").Scan(&setting, &version); err != nil {
		t.Fatal(err)
	}
	if setting != "important" || version != 1 {
		t.Errorf("defaults: buzz_setting %q, token_version %d; want important, 1", setting, version)
	}
}

func TestUpdatedAtFollowsEveryChange(t *testing.T) {
	database := dbtest.New(t)
	c := ctx(t)
	// Start from a row that says it was last changed long ago.
	if _, err := database.Exec(c, `INSERT INTO branches (name, created_at, updated_at) VALUES ('Bole', '2020-01-01', '2020-01-01')`); err != nil {
		t.Fatal(err)
	}
	// The UPDATE does not mention updated_at at all.
	if _, err := database.Exec(c, `UPDATE branches SET address = 'Bole road' WHERE name = 'Bole'`); err != nil {
		t.Fatal(err)
	}
	var created, updated time.Time
	if err := database.QueryRow(c, "SELECT created_at, updated_at FROM branches").Scan(&created, &updated); err != nil {
		t.Fatal(err)
	}
	if time.Since(updated) > time.Minute {
		t.Errorf("updated_at = %v, want now: the trigger did not run", updated)
	}
	if created.Year() != 2020 {
		t.Errorf("created_at = %v: it must not move", created)
	}
}

func TestDeviceAndJoinCodeRules(t *testing.T) {
	database := dbtest.New(t)
	seedBranches(t, database)
	const (
		dawit   = "'00000000-0000-0000-0000-0000000000a1'"
		manager = "'00000000-0000-0000-0000-0000000000a2'"
		phone   = "'00000000-0000-0000-0000-0000000000d1'"
	)
	if _, err := database.Exec(ctx(t), fmt.Sprintf(`
		INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES
		  (%s, %s, 'waiter', 'Dawit', '1042', 'h'),
		  (%s, %s, 'manager', 'Sara', 'M01', 'h')`, dawit, bole, manager, bole)); err != nil {
		t.Fatal(err)
	}
	code := func(hash, extra string) string {
		return fmt.Sprintf(`INSERT INTO join_codes (branch_id, staff_id, code_hash, created_by, expires_at%s) VALUES (%s, %s, '%s', %s, now() + interval '5 minutes'%s)`,
			extraCols(extra), bole, dawit, hash, manager, extraVals(extra))
	}
	runRules(t, database, []rule{
		{"a phone joins", fmt.Sprintf(`INSERT INTO staff_devices (id, staff_id, secret_hash) VALUES (%s, %s, 'secret-1')`, phone, dawit), "", nil},
		{"two phones with one secret", fmt.Sprintf(`INSERT INTO staff_devices (staff_id, secret_hash) VALUES (%s, 'secret-1')`, dawit), "staff_devices_secret_hash_key", db.IsUnique},
		{"a phone of nobody", `INSERT INTO staff_devices (staff_id, secret_hash) VALUES (gen_random_uuid(), 'secret-2')`, "staff_devices_staff_id_fkey", db.IsForeignKey},
		{"removed, but by nobody", fmt.Sprintf(`UPDATE staff_devices SET removed_at = now() WHERE id = %s`, phone), "staff_devices_removed_together", db.IsCheck},
		{"removed by the manager", fmt.Sprintf(`UPDATE staff_devices SET removed_at = now(), removed_by = %s WHERE id = %s`, manager, phone), "", nil},

		{"a join code", code("code-1", ""), "", nil},
		{"the same code twice", code("code-1", ""), "join_codes_code_hash_key", db.IsUnique},
		{"a code that is already over", fmt.Sprintf(`INSERT INTO join_codes (branch_id, staff_id, code_hash, created_by, expires_at) VALUES (%s, %s, 'code-2', %s, now() - interval '1 minute')`, bole, dawit, manager), "join_codes_expire_after_creation", db.IsCheck},
		{"used, but by no phone", `UPDATE join_codes SET used_at = now() WHERE code_hash = 'code-1'`, "join_codes_used_together", db.IsCheck},
		{"used by the phone", fmt.Sprintf(`UPDATE join_codes SET used_at = now(), device_id = %s WHERE code_hash = 'code-1' AND used_at IS NULL`, phone), "", nil},
	})

	// "A code works once": the second request finds nothing left to take.
	tag, err := database.Exec(ctx(t), fmt.Sprintf(
		`UPDATE join_codes SET used_at = now(), device_id = %s WHERE code_hash = 'code-1' AND used_at IS NULL`, phone))
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 0 {
		t.Errorf("a used code was taken again (%d rows)", tag.RowsAffected())
	}
}

func extraCols(s string) string {
	if s == "" {
		return ""
	}
	return ", " + strings.SplitN(s, "=", 2)[0]
}

func extraVals(s string) string {
	if s == "" {
		return ""
	}
	return ", " + strings.SplitN(s, "=", 2)[1]
}

func TestAreaAndTableRules(t *testing.T) {
	database := dbtest.New(t)
	seedBranches(t, database)
	const (
		terrace = "'00000000-0000-0000-0000-0000000000e1'" // in Bole
		garden  = "'00000000-0000-0000-0000-0000000000e2'" // in Piassa
	)
	table := func(branch, area string, number int, code string) string {
		return fmt.Sprintf(`INSERT INTO tables (branch_id, area_id, number, sticker_code) VALUES (%s, %s, %d, '%s')`,
			branch, area, number, code)
	}
	runRules(t, database, []rule{
		{"an area in Bole", fmt.Sprintf(`INSERT INTO areas (id, branch_id, name) VALUES (%s, %s, 'Terrace')`, terrace, bole), "", nil},
		{"an area in Piassa", fmt.Sprintf(`INSERT INTO areas (id, branch_id, name) VALUES (%s, %s, 'Garden')`, garden, piassa), "", nil},
		{"the same area name in one branch", fmt.Sprintf(`INSERT INTO areas (branch_id, name) VALUES (%s, 'terrace')`, bole), "areas_branch_name_key", db.IsUnique},
		{"the same area name in another branch", fmt.Sprintf(`INSERT INTO areas (branch_id, name) VALUES (%s, 'Terrace')`, piassa), "", nil},

		{"table 7 in Bole", table(bole, terrace, 7, "k3v9x2m7q4w8t1"), "", nil},
		{"a second table 7 in Bole", table(bole, terrace, 7, "p5n8b2c6z1r4y7"), "tables_branch_number_key", db.IsUnique},
		{"table 7 in Piassa", table(piassa, garden, 7, "h2j6d9f3s7a1g5"), "", nil},
		{"a Bole table in a Piassa area", table(bole, garden, 8, "u8i4o1e5l9k2j6"), "tables_area_in_same_branch", db.IsForeignKey},
		{"a sticker code used twice", table(bole, terrace, 9, "k3v9x2m7q4w8t1"), "tables_sticker_code_key", db.IsUnique},
		{"a sticker code short enough to guess", table(bole, terrace, 10, "abc123"), "tables_sticker_code_check", db.IsCheck},
		{"table zero", table(bole, terrace, 0, "m1n2b3v4c5x6z7"), "tables_number_check", db.IsCheck},

		// A lost sticker: the table gets a new code, and the old one is free
		// of any table from that moment.
		{"replace the sticker", `UPDATE tables SET sticker_code = 'w9q8e7r6t5y4u3' WHERE sticker_code = 'k3v9x2m7q4w8t1'`, "", nil},
		// A table that is switched off frees its number.
		{"switch table 7 off", fmt.Sprintf(`UPDATE tables SET active = false WHERE branch_id = %s AND number = 7`, bole), "", nil},
		{"a new table 7 in Bole", table(bole, terrace, 7, "q1w2e3r4t5y6u7"), "", nil},
	})

	var n int
	if err := database.QueryRow(ctx(t), "SELECT count(*) FROM tables WHERE sticker_code = 'k3v9x2m7q4w8t1'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Errorf("the replaced sticker code still opens %d table(s)", n)
	}
}

func TestMenuRules(t *testing.T) {
	database := dbtest.New(t)
	seedBranches(t, database)
	const (
		shared     = "'00000000-0000-0000-0000-0000000000c0'"
		boleMenu   = "'00000000-0000-0000-0000-0000000000c1'"
		piassaMenu = "'00000000-0000-0000-0000-0000000000c2'"
		boleFood   = "'00000000-0000-0000-0000-0000000000f1'"
		piassaFood = "'00000000-0000-0000-0000-0000000000f2'"
		boleTibs   = "'00000000-0000-0000-0000-000000000071'"
	)
	runRules(t, database, []rule{
		{"a shared menu", fmt.Sprintf(`INSERT INTO menus (id, name) VALUES (%s, 'Entoto menu')`, shared), "", nil},
		{"a second shared menu", `INSERT INTO menus (name) VALUES ('Fasting menu')`, "", nil},
		{"Bole's copy", fmt.Sprintf(`INSERT INTO menus (id, branch_id, source_menu_id, name) VALUES (%s, %s, %s, 'Entoto menu')`, boleMenu, bole, shared), "", nil},
		{"Piassa's own menu", fmt.Sprintf(`INSERT INTO menus (id, branch_id, name) VALUES (%s, %s, 'Piassa menu')`, piassaMenu, piassa), "", nil},
		{"a second menu for Bole", fmt.Sprintf(`INSERT INTO menus (branch_id, name) VALUES (%s, 'Another')`, bole), "menus_branch_id_key", db.IsUnique},
		{"a shared menu with a source", fmt.Sprintf(`INSERT INTO menus (source_menu_id, name) VALUES (%s, 'Copy of nothing')`, shared), "menus_only_a_copy_has_a_source", db.IsCheck},

		{"a category in Bole's menu", fmt.Sprintf(`INSERT INTO menu_categories (id, menu_id, name, name_am) VALUES (%s, %s, 'Food', 'ምግብ')`, boleFood, boleMenu), "", nil},
		{"a category in Piassa's menu", fmt.Sprintf(`INSERT INTO menu_categories (id, menu_id, name) VALUES (%s, %s, 'Food')`, piassaFood, piassaMenu), "", nil},

		{"tibs in Bole", fmt.Sprintf(`INSERT INTO menu_items (id, menu_id, category_id, name, name_am, price_cents) VALUES (%s, %s, %s, 'Tibs', 'ጥብስ', 48000)`, boleTibs, boleMenu, boleFood), "", nil},
		{"a Bole item in a Piassa category", fmt.Sprintf(`INSERT INTO menu_items (menu_id, category_id, name, price_cents) VALUES (%s, %s, 'Shiro', 20000)`, boleMenu, piassaFood), "menu_items_category_in_same_menu", db.IsForeignKey},
		{"a price below zero", fmt.Sprintf(`INSERT INTO menu_items (menu_id, category_id, name, price_cents) VALUES (%s, %s, 'Shiro', -1)`, boleMenu, boleFood), "menu_items_price_cents_check", db.IsCheck},
		{"a free item", fmt.Sprintf(`INSERT INTO menu_items (menu_id, category_id, name, price_cents) VALUES (%s, %s, 'Water', 0)`, boleMenu, boleFood), "", nil},

		{"a size", fmt.Sprintf(`INSERT INTO item_sizes (menu_id, item_id, name, price_cents) VALUES (%s, %s, 'Large', 60000)`, boleMenu, boleTibs), "", nil},
		{"a size filed under another menu", fmt.Sprintf(`INSERT INTO item_sizes (menu_id, item_id, name, price_cents) VALUES (%s, %s, 'Large', 60000)`, piassaMenu, boleTibs), "item_sizes_item_in_same_menu", db.IsForeignKey},
		{"an option that costs nothing", fmt.Sprintf(`INSERT INTO item_options (menu_id, item_id, name) VALUES (%s, %s, 'No onion')`, boleMenu, boleTibs), "", nil},
		{"an option that pays the guest", fmt.Sprintf(`INSERT INTO item_options (menu_id, item_id, name, extra_price_cents) VALUES (%s, %s, 'Discount', -500)`, boleMenu, boleTibs), "item_options_extra_price_cents_check", db.IsCheck},
		{"an option filed under another menu", fmt.Sprintf(`INSERT INTO item_options (menu_id, item_id, name) VALUES (%s, %s, 'Extra injera')`, piassaMenu, boleTibs), "item_options_item_in_same_menu", db.IsForeignKey},
	})

	// Editing a branch's copy changes neither the shared menu nor another
	// branch: they are separate rows.
	var soldOut bool
	var amharic string
	if err := database.QueryRow(ctx(t), "SELECT sold_out, name_am FROM menu_items WHERE name = 'Tibs'").Scan(&soldOut, &amharic); err != nil {
		t.Fatal(err)
	}
	if soldOut || amharic != "ጥብስ" {
		t.Errorf("tibs: sold_out %v, name_am %q; want not sold out, and the Amharic name kept as written", soldOut, amharic)
	}
}

func TestShiftRules(t *testing.T) {
	database := dbtest.New(t)
	seedBranches(t, database)
	const (
		hall       = "'00000000-0000-0000-0000-0000000000e1'" // in Bole
		garden     = "'00000000-0000-0000-0000-0000000000e2'" // in Piassa
		boleT1     = "'00000000-0000-0000-0000-0000000000a1'"
		piassaT1   = "'00000000-0000-0000-0000-0000000000a2'"
		dawit      = "'00000000-0000-0000-0000-0000000000d1'" // a Bole waiter
		evening    = "'00000000-0000-0000-0000-0000000000f1'" // a Bole shift
		piassaEve  = "'00000000-0000-0000-0000-0000000000f2'"
		boleMorrow = "'00000000-0000-0000-0000-0000000000f3'"
		boleNight  = "'00000000-0000-0000-0000-0000000000f4'"
	)
	for _, sql := range []string{
		fmt.Sprintf(`INSERT INTO areas (id, branch_id, name) VALUES (%s, %s, 'Hall'), (%s, %s, 'Garden')`, hall, bole, garden, piassa),
		fmt.Sprintf(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code) VALUES
			(%s, %s, %s, 1, 'k3v9x2m7q4w8t1'), (%s, %s, %s, 1, 'h2j6d9f3s7a1g5')`, boleT1, bole, hall, piassaT1, piassa, garden),
		fmt.Sprintf(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash) VALUES (%s, %s, 'waiter', 'Dawit Bekele', '1042', 'x')`, dawit, bole),
	} {
		if _, err := database.Exec(ctx(t), sql); err != nil {
			t.Fatal(err)
		}
	}
	assign := func(shift, branch, table string) string {
		return fmt.Sprintf(`INSERT INTO shift_assignments (shift_id, branch_id, table_id, staff_id) VALUES (%s, %s, %s, %s)`, shift, branch, table, dawit)
	}
	runRules(t, database, []rule{
		{"Bole's evening", fmt.Sprintf(`INSERT INTO shifts (id, branch_id, name) VALUES (%s, %s, 'Evening')`, evening, bole), "", nil},
		{"Piassa's evening", fmt.Sprintf(`INSERT INTO shifts (id, branch_id, name) VALUES (%s, %s, 'Evening')`, piassaEve, piassa), "", nil},
		{"Bole's next morning", fmt.Sprintf(`INSERT INTO shifts (id, branch_id, name) VALUES (%s, %s, 'Morning')`, boleMorrow, bole), "", nil},
		{"a shift with no name", fmt.Sprintf(`INSERT INTO shifts (branch_id, name) VALUES (%s, ' ')`, bole), "shifts_name_check", db.IsCheck},
		{"a planned shift that says it opened", fmt.Sprintf(`INSERT INTO shifts (branch_id, name, opened_at) VALUES (%s, 'Night', now())`, bole), "shifts_times_follow_state", db.IsCheck},
		{"open with no time", fmt.Sprintf(`UPDATE shifts SET state = 'open' WHERE id = %s`, evening), "shifts_times_follow_state", db.IsCheck},

		{"T1 to Dawit in the evening", assign(evening, bole, boleT1), "", nil},
		{"T1 to Dawit twice", assign(evening, bole, boleT1), "shift_assignments_pkey", db.IsUnique},
		{"a Piassa table in a Bole shift", assign(evening, bole, piassaT1), "shift_assignments_table_in_branch", db.IsForeignKey},
		{"a Bole shift filed under Piassa", assign(evening, piassa, piassaT1), "shift_assignments_shift_in_branch", db.IsForeignKey},

		{"open the evening", fmt.Sprintf(`UPDATE shifts SET state = 'open', opened_at = now() WHERE id = %s`, evening), "", nil},
		{"open Piassa's evening too", fmt.Sprintf(`UPDATE shifts SET state = 'open', opened_at = now() WHERE id = %s`, piassaEve), "", nil},
		{"a second open shift in Bole", fmt.Sprintf(`UPDATE shifts SET state = 'open', opened_at = now() WHERE id = %s`, boleMorrow), "shifts_one_open_per_branch", db.IsUnique},
		{"close the evening", fmt.Sprintf(`UPDATE shifts SET state = 'closed', closed_at = now() WHERE id = %s`, evening), "", nil},
		{"then open the morning", fmt.Sprintf(`UPDATE shifts SET state = 'open', opened_at = now() WHERE id = %s`, boleMorrow), "", nil},
		{"Bole's night, not needed after all", fmt.Sprintf(`INSERT INTO shifts (id, branch_id, name) VALUES (%s, %s, 'Night')`, boleNight, bole), "", nil},
		{"close it, never opened", fmt.Sprintf(`UPDATE shifts SET state = 'closed', closed_at = now() WHERE id = %s`, boleNight), "", nil},
	})
}
