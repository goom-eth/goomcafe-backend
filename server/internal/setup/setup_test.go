package setup_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/passhash"
	"goomcafe.et/server/internal/setup"
)

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return c
}

func input() setup.Input {
	return setup.Input{
		CafeName: " Entoto Cafe ", CafeAddress: "Bole road", Calendar: "ethiopian", VATRateBP: 1500,
		OwnerName: "Almaz Tesfaye", OwnerPhone: "0911 23 45 67",
	}
}

func count(t *testing.T, database *db.DB, table string) int {
	t.Helper()
	var n int
	if err := database.QueryRow(ctx(t), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestRunCreatesTheCafeAndItsOwner(t *testing.T) {
	database := dbtest.New(t)
	res, err := setup.Run(ctx(t), database, input())
	if err != nil {
		t.Fatal(err)
	}
	if res.Login != "+251911234567" {
		t.Errorf("login = %q, want the number in its stored form", res.Login)
	}
	// A made password: four groups of four, from letters that cannot be
	// mistaken for each other.
	if !regexp.MustCompile(`^([A-HJKMNP-Z2-9]{4}-){3}[A-HJKMNP-Z2-9]{4}$`).MatchString(res.Password) {
		t.Errorf("the made password has an unexpected form (%d characters)", len(res.Password))
	}

	var name, address, calendar string
	var vat int
	if err := database.QueryRow(ctx(t), "SELECT name, address, calendar, vat_rate_bp FROM cafe WHERE id = $1", res.CafeID).
		Scan(&name, &address, &calendar, &vat); err != nil {
		t.Fatal(err)
	}
	if name != "Entoto Cafe" || address != "Bole road" || calendar != "ethiopian" || vat != 1500 {
		t.Errorf("cafe = %q, %q, %q, %d", name, address, calendar, vat)
	}

	var role, login, hash string
	var active, noBranch bool
	if err := database.QueryRow(ctx(t), "SELECT role, login, secret_hash, active, branch_id IS NULL FROM staff WHERE id = $1", res.OwnerID).
		Scan(&role, &login, &hash, &active, &noBranch); err != nil {
		t.Fatal(err)
	}
	if role != "owner" || login != "+251911234567" || !active || !noBranch {
		t.Errorf("owner = %q, %q, active %v, no branch %v", role, login, active, noBranch)
	}
	// Only the hash is kept, and it is the hash of the password handed out.
	if strings.Contains(hash, res.Password) || !passhash.Matches(hash, res.Password) {
		t.Error("the stored hash is not the hash of the password that was returned")
	}

	// The cafe menu starts with its four categories, in order, and no dish.
	rows, err := database.Query(ctx(t), `
		SELECT c.name, coalesce(c.name_am, '') FROM menu_categories c JOIN menus m ON m.id = c.menu_id
		WHERE m.cafe_menu AND c.active ORDER BY c.sort_order`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var n, am string
		if err := rows.Scan(&n, &am); err != nil {
			t.Fatal(err)
		}
		got = append(got, n+"/"+am)
	}
	if want := "Breakfast/ቁርስ Lunch/ምሳ Hot drinks/ትኩስ መጠጦች Cold drinks/ቀዝቃዛ መጠጦች"; strings.Join(got, " ") != want {
		t.Errorf("the cafe menu's categories = %v, want %s", got, want)
	}
	if n := count(t, database, "menu_items"); n != 0 {
		t.Errorf("a new cafe has %d dish(es), want none", n)
	}
}

func TestEveryMadePasswordIsDifferent(t *testing.T) {
	seen := map[string]bool{}
	for range 5 {
		res, err := setup.Run(ctx(t), dbtest.New(t), input())
		if err != nil {
			t.Fatal(err)
		}
		if seen[res.Password] {
			t.Fatal("the same password was made twice")
		}
		seen[res.Password] = true
	}
}

// It runs once. A second run changes nothing, whatever it is given.
func TestRunOnlyOnce(t *testing.T) {
	database := dbtest.New(t)
	first, err := setup.Run(ctx(t), database, input())
	if err != nil {
		t.Fatal(err)
	}
	second := input()
	second.CafeName, second.OwnerPhone = "Another Cafe", "0911000000"
	if _, err := setup.Run(ctx(t), database, second); !errors.Is(err, setup.ErrAlreadySetUp) {
		t.Errorf("a second run: err = %v, want ErrAlreadySetUp", err)
	}
	if count(t, database, "cafe") != 1 || count(t, database, "staff") != 1 {
		t.Errorf("after a second run: %d cafes, %d staff; want 1 and 1", count(t, database, "cafe"), count(t, database, "staff"))
	}
	var hash string
	if err := database.QueryRow(ctx(t), "SELECT secret_hash FROM staff").Scan(&hash); err != nil {
		t.Fatal(err)
	}
	if !passhash.Matches(hash, first.Password) {
		t.Error("the second run changed the owner's password")
	}
}

// The cafe and the owner are created together or not at all: a cafe that
// nobody can log in to would block every later attempt.
func TestRunIsAllOrNothing(t *testing.T) {
	database := dbtest.New(t)
	// Somebody already has the owner's phone number as a login.
	if _, err := database.Exec(ctx(t), `
		WITH b AS (INSERT INTO branches (name) VALUES ('Bole') RETURNING id)
		INSERT INTO staff (branch_id, role, name, login, secret_hash)
		SELECT id, 'waiter', 'Dawit', '+251911234567', 'x' FROM b`); err != nil {
		t.Fatal(err)
	}
	_, err := setup.Run(ctx(t), database, input())
	var bad *setup.InputError
	if !errors.As(err, &bad) || !strings.Contains(bad.Error(), "already somebody's login") {
		t.Fatalf("err = %v, want an input error about the phone number", err)
	}
	if n := count(t, database, "cafe"); n != 0 {
		t.Errorf("the owner was refused, but %d cafe row(s) stayed", n)
	}
	if n := count(t, database, "menus"); n != 0 {
		t.Errorf("the owner was refused, but %d menu(s) stayed", n)
	}
}

func TestRunChecksItsInput(t *testing.T) {
	database := dbtest.New(t)
	const secret = "S3CRET-pw"
	cases := map[string]func(*setup.Input){
		"the cafe's name":          func(in *setup.Input) { in.CafeName = "  " },
		"the owner's name":         func(in *setup.Input) { in.OwnerName = "" },
		"the calendar":             func(in *setup.Input) { in.Calendar = "lunar" },
		"the VAT rate":             func(in *setup.Input) { in.VATRateBP = 10001 },
		"the owner's phone number": func(in *setup.Input) { in.OwnerPhone = "1042" },
		"the password":             func(in *setup.Input) { in.Password = secret }, // too short
	}
	for field, breakIt := range cases {
		in := input()
		breakIt(&in)
		_, err := setup.Run(ctx(t), database, in)
		var bad *setup.InputError
		if !errors.As(err, &bad) || bad.Field != field {
			t.Errorf("%s: err = %v", field, err)
			continue
		}
		if strings.Contains(err.Error(), secret) {
			t.Errorf("%s: the error repeats the password: %v", field, err)
		}
	}
	long := input()
	long.Password = strings.Repeat("x", passhash.MaxLen+1)
	if _, err := setup.Run(ctx(t), database, long); err == nil {
		t.Error("a password longer than bcrypt keeps was accepted")
	}
	if n := count(t, database, "cafe"); n != 0 {
		t.Errorf("refused input created %d cafe row(s)", n)
	}

	// A password of the installer's own choosing is kept as given.
	in := input()
	in.Password = "chosen by the installer"
	res, err := setup.Run(ctx(t), database, in)
	if err != nil || res.Password != "chosen by the installer" {
		t.Errorf("a chosen password: %q, %v", res.Password, err)
	}
}
