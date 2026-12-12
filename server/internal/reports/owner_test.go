package reports_test

import (
	"bytes"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/reports"
)

func owner() *actor.Actor { return &actor.Actor{StaffID: uuid.New(), Role: actor.RoleOwner} }

// logPrice writes an entry of the log, as package menus would.
func (n *night) logPrice(at time.Time, action, details string) {
	n.t.Helper()
	n.exec(`INSERT INTO audit_log (at, staff_id, staff_name, staff_role, branch_id, action, thing_type, thing_id, details)
	        VALUES ($1, $2, 'Meron', 'manager', $3, $4, split_part($4, '.', 1), gen_random_uuid(), $5::jsonb)`,
		at, n.testDay.manager, n.bole, action, details)
}

// At four in the afternoon of the test day, the owner sees Bole and
// Piassa, each on its own day, and the total.
func TestTheOwnersToday(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	n.exec(`INSERT INTO branches (name, active) VALUES ('Closed', false)`)
	// Two prices changed today; a rename, a new item and yesterday's change
	// are not counted.
	n.logPrice(at(9, 0), "menu_item.updated", `{"price_cents": {"from": 43000, "to": 45000}}`)
	n.logPrice(at(10, 0), "item_option.updated", `{"extra_price_cents": {"from": 0, "to": 500}}`)
	n.logPrice(at(10, 0), "menu_item.updated", `{"name": {"from": "Tibs", "to": "Special tibs"}}`)
	n.logPrice(at(11, 0), "menu_item.created", `{"price_cents": {"from": null, "to": 9000}}`)
	n.logPrice(dayFrom.Add(-time.Hour), "item_size.updated", `{"price_cents": {"from": 3000, "to": 3500}}`)
	n.clock.Set(at(16, 0))

	var today reports.CafeToday
	n.get(owner(), "/reports/today").decode(t, &today)
	if len(today.Branches) != 2 || today.Branches[0].BranchID != n.bole || today.Branches[1].BranchID != n.piassa {
		t.Fatalf("branches: %+v", today.Branches)
	}
	bole, piassa := today.Branches[0], today.Branches[1]
	if bole.BranchName != "Bole" || bole.Day.Date != "2026-06-04" || !bole.Day.StartsAt.Equal(dayFrom) || !bole.Day.EndsAt.Equal(dayTo) {
		t.Errorf("Bole's day: %+v", bole)
	}
	// v3 was closed unpaid at three, owing 250; v4 opens only at eight.
	if want := (reports.MoneyTotals{Payments: 3, TakenCents: 155500, BankCents: 90000, CashCents: 65500,
		TipCents: 4000, SalesCents: 151500, RoundingCents: 500, Balanced: true}); bole.Totals != want ||
		bole.OpenTables != 0 || bole.OpenOwedCents != 0 || bole.ClosedUnpaid != 1 || bole.ClosedUnpaidCents != 25000 ||
		bole.DiscountCents != 5000 || bole.ReceiptDifferences != 1 {
		t.Errorf("Bole: %+v", bole)
	}
	if want := (reports.MoneyTotals{Payments: 1, TakenCents: 7000, CashCents: 7000, SalesCents: 7000, Balanced: true}); piassa.Totals != want {
		t.Errorf("Piassa: %+v", piassa)
	}
	if want := (reports.MoneyTotals{Payments: 4, TakenCents: 162500, BankCents: 90000, CashCents: 72500,
		TipCents: 4000, SalesCents: 158500, RoundingCents: 500, Balanced: true}); today.Total != want {
		t.Errorf("total: %+v, want %+v", today.Total, want)
	}
	if today.PriceChanges != 2 {
		t.Errorf("%d price changes today, want 2", today.PriceChanges)
	}

	// Once v4 opens, it is open now, with what it owes.
	n.clock.Set(at(21, 0))
	n.get(owner(), "/reports/today").decode(t, &today)
	if b := today.Branches[0]; b.OpenTables != 1 || b.OpenOwedCents != 12000 {
		t.Errorf("Bole at nine: %+v", b)
	}
	// The next day, nothing yet; yesterday's price changes are not today's.
	n.clock.Set(dayTo.Add(time.Hour))
	n.get(owner(), "/reports/today").decode(t, &today)
	if today.Branches[0].Day.Date != "2026-06-05" || today.Total != (reports.MoneyTotals{Balanced: true}) || today.PriceChanges != 0 {
		t.Errorf("the next day: %+v", today)
	}
}

func TestTheStaffNumbers(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	numbers := func(query string) reports.StaffNumbers {
		t.Helper()
		var out reports.StaffNumbers
		n.get(owner(), "/reports/staff"+query).decode(t, &out)
		return out
	}
	who := func(s reports.StaffNumbers) []string {
		var names []string
		for _, p := range s.People {
			names = append(names, p.Name)
		}
		return names
	}
	// Each branch's people by name; the branches as in the night report.
	both := []string{"Abebe", "Bethel", "Chala"}
	if bytes.Compare(n.piassa[:], n.bole[:]) < 0 {
		both = []string{"Chala", "Abebe", "Bethel"}
	}

	day := numbers("?from=2026-06-04&to=2026-06-04")
	if day.From != "2026-06-04" || day.To != "2026-06-04" || !equal(who(day), both) {
		t.Errorf("the 4th: %s to %s, %v", day.From, day.To, who(day))
	}
	for _, p := range day.People {
		if p.Name == "Abebe" && (p.Payments != 2 || p.CashCents != 20000) || p.Name == "Chala" && (p.BranchID != n.piassa || p.CashCents != 7000) {
			t.Errorf("%s: %+v", p.Name, p)
		}
	}
	// Bole alone.
	if got := who(numbers("?branch_id=" + n.bole.String() + "&from=2026-06-04&to=2026-06-04")); !equal(got, []string{"Abebe", "Bethel"}) {
		t.Errorf("Bole's: %v", got)
	}
	// Three days hold the cash Abebe took the day before too; days that
	// have not come yet hold nothing.
	for _, p := range numbers("?from=2026-06-03&to=2026-06-10").People {
		if p.Name == "Abebe" && (p.Payments != 3 || p.CashCents != 21000) {
			t.Errorf("Abebe over the days: %+v", p)
		}
	}
	// Left out, the range is the day in progress, the 5th: nobody yet.
	if today := numbers(""); today.From != "2026-06-05" || today.To != "2026-06-05" || len(today.People) != 0 {
		t.Errorf("today: %+v", today)
	}
}

func TestTheReceiptsThatDiffer(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	var list reports.ReceiptDifferenceList
	n.get(owner(), "/reports/receipt-differences?from=2026-06-04&to=2026-06-04").decode(t, &list)
	if len(list.Receipts) != 1 || list.Receipts[0].VisitID != n.v2 || list.Receipts[0].DifferenceCents != -4000 {
		t.Errorf("the 4th: %+v", list.Receipts)
	}
	n.get(owner(), "/reports/receipt-differences?branch_id="+n.piassa.String()+"&from=2026-06-04&to=2026-06-04").decode(t, &list)
	if len(list.Receipts) != 0 {
		t.Errorf("Piassa's: %+v", list.Receipts)
	}
}

func TestOnlyTheOwnerReadsTheCafesNumbers(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	for _, path := range []string{"/reports/today", "/reports/staff", "/reports/receipt-differences"} {
		if a := n.get(n.manager, path); a.status != 403 {
			t.Errorf("%s as a manager: %d", path, a.status)
		}
	}
	for query, want := range map[string]int{
		"?branch_id=bole":                                    422,
		"?branch_id=" + uuid.New().String():                  404,
		"?from=2026-06-05&to=2026-06-04":                     422,
		"?from=2025-01-01&to=2026-06-04":                     422,
		"?from=4%20June":                                     422,
		"?from=2025-06-04&to=2026-06-04":                     200, // 366 days
		"?branch_id=" + n.piassa.String() + "&to=2026-06-05": 200,
	} {
		for _, path := range []string{"/reports/staff", "/reports/receipt-differences"} {
			if a := n.get(owner(), path+query); a.status != want {
				t.Errorf("%s%s: %d %s, want %d", path, query, a.status, a.body, want)
			}
		}
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
