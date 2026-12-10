package actor

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/google/uuid"
)

func TestInBranch(t *testing.T) {
	bole, piassa := uuid.New(), uuid.New()
	owner := Actor{StaffID: uuid.New(), Role: RoleOwner}
	manager := Actor{StaffID: uuid.New(), Role: RoleManager, BranchID: bole}
	waiter := Actor{StaffID: uuid.New(), Role: RoleWaiter, BranchID: bole}

	for _, c := range []struct {
		who    Actor
		branch uuid.UUID
		want   bool
	}{
		{owner, bole, true}, {owner, piassa, true},
		{manager, bole, true}, {manager, piassa, false},
		{waiter, bole, true}, {waiter, piassa, false},
		// "No branch" is never a branch somebody works in: a thing without
		// one (the shared menu) is not reached through this check.
		{owner, uuid.Nil, false}, {waiter, uuid.Nil, false},
		{Actor{Role: RoleWaiter}, uuid.Nil, false},
	} {
		if got := c.who.InBranch(c.branch); got != c.want {
			t.Errorf("%s in branch %v = %v, want %v", c.who.Role, c.branch, got, c.want)
		}
	}
}

func TestRoles(t *testing.T) {
	for _, r := range []Role{RoleOwner, RoleManager, RoleWaiter} {
		if !r.Valid() {
			t.Errorf("%q should be valid", r)
		}
	}
	for _, r := range []Role{"", "cashier", "Owner", "admin"} {
		if r.Valid() {
			t.Errorf("%q should not be valid", r)
		}
	}
}

func TestContext(t *testing.T) {
	if _, ok := From(context.Background()); ok {
		t.Error("an empty context has a caller")
	}
	a := Actor{StaffID: uuid.New(), Role: RoleManager, BranchID: uuid.New()}
	ctx := With(context.Background(), a)
	if got, ok := From(ctx); !ok || got != a {
		t.Errorf("From = %+v, %v", got, ok)
	}
	if Must(ctx) != a {
		t.Error("Must did not return the caller")
	}

	defer func() {
		if recover() == nil {
			t.Error("Must without a caller should panic")
		}
	}()
	Must(context.Background())
}

func TestLogValueHoldsIDsOnly(t *testing.T) {
	a := Actor{StaffID: uuid.New(), Role: RoleWaiter, BranchID: uuid.New()}
	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", slog.Any("caller", a))
	out := buf.String()
	for _, want := range []string{a.StaffID.String(), a.BranchID.String(), `"role":"waiter"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the log line lacks %s: %s", want, out)
		}
	}
	buf.Reset()
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", slog.Any("caller", Actor{StaffID: uuid.New(), Role: RoleOwner}))
	if strings.Contains(buf.String(), "branch_id") {
		t.Errorf("the owner has no branch to log: %s", buf.String())
	}
}

func TestGuestContext(t *testing.T) {
	g := Guest{PhoneID: uuid.New(), BranchID: uuid.New(), TableID: uuid.New()}
	ctx := WithGuest(context.Background(), g)
	if got, ok := GuestFrom(ctx); !ok || got != g {
		t.Errorf("GuestFrom = %+v, %v", got, ok)
	}
	// A guest's phone is not a person of staff, and the other way round.
	if _, ok := From(ctx); ok {
		t.Error("a guest's phone counts as staff")
	}
	staff := With(context.Background(), Actor{StaffID: uuid.New(), Role: RoleOwner})
	if _, ok := GuestFrom(staff); ok {
		t.Error("the owner counts as a guest's phone")
	}
	if MustGuest(ctx) != g {
		t.Error("MustGuest did not return the phone")
	}
	defer func() {
		if recover() == nil {
			t.Error("MustGuest without a phone should panic")
		}
	}()
	MustGuest(staff)
}
