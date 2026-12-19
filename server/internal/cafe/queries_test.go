package cafe_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/cafe/cafedb"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
)

func ctx(t *testing.T) context.Context {
	t.Helper()
	c, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return c
}

func TestGetCafe(t *testing.T) {
	database := dbtest.New(t)
	q := cafedb.New(database)

	// Before "goomcafe setup" there is no cafe row.
	if _, err := q.GetCafe(ctx(t)); !db.IsNoRows(err) {
		t.Fatalf("GetCafe on a new database: err = %v, want no rows", err)
	}

	if _, err := database.Exec(ctx(t),
		`INSERT INTO cafe (name, address, calendar, vat_rate_bp) VALUES ('Entoto Cafe', 'Bole road', 'ethiopian', 1500)`); err != nil {
		t.Fatal(err)
	}
	cafe, err := q.GetCafe(ctx(t))
	if err != nil {
		t.Fatal(err)
	}
	if cafe.ID == uuid.Nil {
		t.Error("the cafe has no ID")
	}
	if cafe.Name != "Entoto Cafe" || cafe.Address != "Bole road" || cafe.Calendar != "ethiopian" || cafe.VatRateBp != 1500 {
		t.Errorf("cafe = %+v", cafe)
	}
	if len(cafe.Languages) != 2 || cafe.Languages[0] != "en" || cafe.Languages[1] != "am" {
		t.Errorf("languages = %v, want [en am]", cafe.Languages)
	}
	if cafe.CreatedAt.Location() != time.UTC || time.Since(cafe.CreatedAt) > time.Minute {
		t.Errorf("created_at = %v, want now, in UTC", cafe.CreatedAt)
	}
}

func TestBranches(t *testing.T) {
	database := dbtest.New(t)
	q := cafedb.New(database)

	// No branches is an empty list, never null: it goes straight into JSON.
	list, err := q.ListBranches(ctx(t), false)
	if err != nil {
		t.Fatal(err)
	}
	if list == nil || len(list) != 0 {
		t.Errorf("ListBranches on a new database = %#v, want an empty list", list)
	}

	piassa, err := q.CreateBranch(ctx(t), cafedb.CreateBranchParams{Name: "Piassa", Address: "Churchill avenue"})
	if err != nil {
		t.Fatal(err)
	}
	if piassa.ID == uuid.Nil || !piassa.Active || piassa.Name != "Piassa" {
		t.Errorf("a new branch = %+v, want an ID and active", piassa)
	}
	if _, err := q.CreateBranch(ctx(t), cafedb.CreateBranchParams{Name: "bole"}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(ctx(t), `INSERT INTO branches (name, active) VALUES ('CMC', false)`); err != nil {
		t.Fatal(err)
	}

	// By name, whatever the letters' case, switched-off branches included.
	list, err = q.ListBranches(ctx(t), false)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, b := range list {
		names = append(names, b.Name)
	}
	if len(names) != 3 || names[0] != "bole" || names[1] != "CMC" || names[2] != "Piassa" {
		t.Errorf("ListBranches = %v, want [bole CMC Piassa]", names)
	}
	if list[1].Active {
		t.Error("CMC should be listed as switched off")
	}

	got, err := q.GetBranch(ctx(t), piassa.ID)
	if err != nil || got != piassa {
		t.Errorf("GetBranch = %+v, %v; want %+v", got, err, piassa)
	}
	if _, err := q.GetBranch(ctx(t), uuid.New()); !db.IsNoRows(err) {
		t.Errorf("GetBranch of an unknown ID: err = %v, want no rows", err)
	}

	// The database decides who is first: the second "Piassa" is refused by
	// name, and the caller can tell which rule refused it.
	_, err = q.CreateBranch(ctx(t), cafedb.CreateBranchParams{Name: "PIASSA"})
	if !db.IsUnique(err, "branches_name_key") {
		t.Errorf("a second Piassa: err = %v, want the unique index branches_name_key", err)
	}
}

// The same generated queries run inside a transaction, so one feature's
// change can be committed together with another's, or not at all.
func TestQueriesInsideATransaction(t *testing.T) {
	database := dbtest.New(t)
	boom := errors.New("a later step failed")

	err := database.InTx(ctx(t), func(tx db.Tx) error {
		q := cafedb.New(tx)
		if _, err := q.CreateBranch(ctx(t), cafedb.CreateBranchParams{Name: "Bole"}); err != nil {
			return err
		}
		// Inside the transaction the new branch is there.
		if list, err := q.ListBranches(ctx(t), false); err != nil || len(list) != 1 {
			t.Errorf("inside the transaction: %d branches, %v; want 1", len(list), err)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	if list, _ := cafedb.New(database).ListBranches(ctx(t), false); len(list) != 0 {
		t.Errorf("after the failure there are %d branches, want 0", len(list))
	}

	err = database.InTx(ctx(t), func(tx db.Tx) error {
		_, err := cafedb.New(tx).CreateBranch(ctx(t), cafedb.CreateBranchParams{Name: "Bole"})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if list, _ := cafedb.New(database).ListBranches(ctx(t), false); len(list) != 1 {
		t.Errorf("after the commit there are %d branches, want 1", len(list))
	}
}
