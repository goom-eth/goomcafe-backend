package reports_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/reports"
)

// fakeBills is paying, as the night report asks it: each visit's bill.
type fakeBills map[uuid.UUID]reports.Bill

func (f fakeBills) Bill(_ context.Context, _ db.Tx, visit uuid.UUID) (reports.Bill, error) {
	return f[visit], nil
}

// night is the test day with its night reports: Bole was made the day
// before it, and closes at midnight until a test says otherwise.
type night struct {
	testDay
	t       *testing.T
	db      *db.DB
	clock   *clock.Fake
	reports *reports.Reports
	manager *actor.Actor
}

func newNight(t *testing.T) *night {
	t.Helper()
	database := dbtest.New(t)
	n := &night{testDay: makeDay(t, database), t: t, db: database, clock: clock.NewFake(dayTo.Add(2 * time.Minute))}
	n.exec(`UPDATE branches SET created_at = $1`, dayFrom.Add(-12*time.Hour))
	// v4 is still open at midnight, with 300 paid and 120 to pay; v3 left
	// owing 250.
	n.reports = reports.New(database, audit.New(n.clock), fakeBills{n.v4: {Paid: 30000, Owed: 12000}, n.v3: {Owed: 25000}}, n.clock)
	n.manager = &actor.Actor{StaffID: n.testDay.manager, Role: actor.RoleManager, BranchID: n.bole}
	return n
}

func (n *night) exec(sql string, args ...any) {
	n.t.Helper()
	if _, err := n.db.Exec(context.Background(), sql, args...); err != nil {
		n.t.Fatalf("%s: %v", sql, err)
	}
}

type answer struct {
	status int
	body   []byte
}

func (a answer) code() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Code
}

// decode reads the answer into v, refusing any field v does not have.
func (a answer) decode(t *testing.T, v any) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(a.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		t.Fatalf("%v: %s", err, a.body)
	}
}

func (n *night) get(who *actor.Actor, path string) answer {
	n.t.Helper()
	root := httpx.NewRouter()
	n.reports.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)))
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v1"+path, nil))
	return answer{rr.Code, rr.Body.Bytes()}
}

func (n *night) stored() int {
	n.t.Helper()
	var count int
	if err := n.db.QueryRow(context.Background(), `SELECT count(*) FROM night_reports`).Scan(&count); err != nil {
		n.t.Fatal(err)
	}
	return count
}

func TestTheNightReportOfATestDay(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	// Abebe's guest gave 4 stars that day.
	n.exec(`INSERT INTO ratings (branch_id, visit_id, guest_device_id, waiter_id, stars, rated_at)
	        SELECT branch_id, visit_id, id, $2, 4, $3 FROM guest_devices WHERE visit_id = $1`, n.v1, n.abebe, at(11, 30))

	a := n.get(n.manager, "/branches/"+n.bole.String()+"/night-reports/2026-06-04")
	if a.status != 200 {
		t.Fatalf("%d %s", a.status, a.body)
	}
	var rep reports.NightReport
	a.decode(t, &rep)

	if rep.BranchID != n.bole || rep.BranchName != "Bole" || !rep.Final || !rep.ProducedAt.Equal(n.clock.Now()) {
		t.Errorf("report: %s %s final %v made %s", rep.BranchID, rep.BranchName, rep.Final, rep.ProducedAt)
	}
	// 4 June 2026 is Ginbot 27, 2018.
	if want := (reports.ReportDay{Date: "2026-06-04", Ethiopian: "2018-09-27", StartsAt: dayFrom, EndsAt: dayTo}); !sameDay(rep.Day, want) {
		t.Errorf("day: %+v, want %+v", rep.Day, want)
	}

	// Sales by payment type, which balance: 1555 taken, less 40 of tips, is
	// 1515 of sales, the 5 of rounding in it.
	if want := (reports.MoneyTotals{Payments: 3, TakenCents: 155500, BankCents: 90000, CashCents: 65500,
		TipCents: 4000, SalesCents: 151500, RoundingCents: 500, Balanced: true}); rep.Totals != want {
		t.Errorf("totals: %+v, want %+v", rep.Totals, want)
	}
	telebirr := "telebirr"
	wantMoney := []reports.ReportMoneyLine{
		{Kind: "bank_checked", Bank: &telebirr, Payments: 1, AmountCents: 90000, TipCents: 4000, SalesCents: 86000},
		{Kind: "cash", Payments: 2, AmountCents: 65500, SalesCents: 65500, RoundingCents: 500},
	}
	if !reflect.DeepEqual(rep.Money, wantMoney) {
		t.Errorf("money: %+v", rep.Money)
	}
	var sales int64
	for _, l := range rep.Money {
		if l.AmountCents-l.TipCents != l.SalesCents {
			t.Errorf("a line that does not balance: %+v", l)
		}
		sales += l.SalesCents
	}
	if sales != rep.Totals.SalesCents {
		t.Errorf("the lines' sales are %d, the totals' %d", sales, rep.Totals.SalesCents)
	}

	if len(rep.Discounts) != 1 || rep.Discounts[0].VisitID != n.v2 || rep.Discounts[0].AmountCents != 5000 ||
		rep.Discounts[0].GivenByName != "Meron" || rep.Discounts[0].AskedByName != "Bethel" {
		t.Errorf("discounts: %+v", rep.Discounts)
	}
	if len(rep.ReceiptDifferences) != 1 || rep.ReceiptDifferences[0].VisitID != n.v2 || rep.ReceiptDifferences[0].DifferenceCents != -4000 {
		t.Errorf("receipt differences: %+v", rep.ReceiptDifferences)
	}
	if len(rep.OpenTables) != 1 || rep.OpenTables[0].VisitID != n.v4 || rep.OpenTables[0].TableNumber != 2 ||
		rep.OpenTables[0].PaidCents != 30000 || rep.OpenTables[0].OwedCents != 12000 || rep.OpenTables[0].OpenedByName != "Bethel" {
		t.Errorf("open tables: %+v", rep.OpenTables)
	}
	if len(rep.ClosedUnpaid) != 1 || rep.ClosedUnpaid[0].VisitID != n.v3 || rep.ClosedUnpaid[0].OwedCents != 25000 ||
		!rep.ClosedUnpaid[0].ClosedAt.Equal(at(15, 0)) || rep.ClosedUnpaid[0].ClosedBy != n.testDay.manager || rep.ClosedUnpaid[0].ClosedByName != "Meron" {
		t.Errorf("closed unpaid: %+v", rep.ClosedUnpaid)
	}

	four := 4.0
	wantPeople := []reports.PersonNumbers{
		{BranchID: n.bole, StaffID: n.abebe, Name: "Abebe", Role: "waiter", OrdersConfirmed: 1, ConfirmedCents: 86000,
			AverageConfirmSeconds: 120, TablesSettled: 1, CalledAgain: 1, Payments: 2, AmountCents: 110000, TipCents: 4000,
			CashCents: 20000, Ratings: 1, StarsAverage: &four},
		{BranchID: n.bole, StaffID: n.bethel, Name: "Bethel", Role: "waiter", OrdersConfirmed: 1, ConfirmedCents: 54000,
			TablesSettled: 1, Payments: 1, AmountCents: 45500, CashCents: 45500},
	}
	if !reflect.DeepEqual(rep.People, wantPeople) {
		t.Errorf("people:\n got %+v\nwant %+v", rep.People, wantPeople)
	}

	// It is kept as it was made: the day before too, and nothing more.
	// Asked again, later, it is the same.
	if got := n.stored(); got != 2 {
		t.Errorf("%d reports kept, want the 3rd and the 4th", got)
	}
	n.clock.Advance(time.Hour)
	if again := n.get(n.manager, "/branches/"+n.bole.String()+"/night-reports/2026-06-04"); !bytes.Equal(again.body, a.body) {
		t.Errorf("asked again:\n%s\nfirst:\n%s", again.body, a.body)
	}
	_, err := n.db.Exec(context.Background(), `UPDATE night_reports SET produced_at = now()`)
	if pg := (*pgconn.PgError)(nil); !errors.As(err, &pg) || pg.Code != "23001" {
		t.Errorf("a night report was changed: %v", err)
	}
}

func sameDay(a, b reports.ReportDay) bool {
	return a.Date == b.Date && a.Ethiopian == b.Ethiopian && a.StartsAt.Equal(b.StartsAt) && a.EndsAt.Equal(b.EndsAt)
}

// The day so far is the night report of the day in progress, made now and
// not kept.
func TestTheDaySoFar(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	// Bethel's guest rated at one in the morning, after the day ended.
	phone := uuid.New()
	n.exec(`INSERT INTO guest_devices (id, code_hash, branch_id, table_id, sticker_code, visit_id, seen_at)
	        VALUES ($1, 'hash-2', $2, $3, 'sticker-bole-2', $4, $5)`, phone, n.bole, n.t2, n.v2, at(12, 0))
	n.exec(`INSERT INTO ratings (branch_id, visit_id, guest_device_id, waiter_id, stars, rated_at) VALUES ($1, $2, $3, $4, 5, $5)`,
		n.bole, n.v2, phone, n.bethel, dayTo.Add(time.Hour))
	n.clock.Set(dayTo.Add(3 * time.Hour))

	var rep reports.NightReport
	n.get(n.manager, "/branches/"+n.bole.String()+"/today").decode(t, &rep)
	if rep.Final || !rep.ProducedAt.Equal(n.clock.Now()) || rep.Day.Date != "2026-06-05" ||
		!rep.Day.StartsAt.Equal(dayTo) || !rep.Day.EndsAt.Equal(dayTo.AddDate(0, 0, 1)) {
		t.Errorf("today: final %v made %s day %+v", rep.Final, rep.ProducedAt, rep.Day)
	}
	if rep.Totals != (reports.MoneyTotals{Balanced: true}) || len(rep.Money) != 0 {
		t.Errorf("nothing was paid yet: %+v %+v", rep.Totals, rep.Money)
	}
	if len(rep.OpenTables) != 1 || rep.OpenTables[0].VisitID != n.v4 {
		t.Errorf("open now: %+v", rep.OpenTables)
	}
	// A person given stars who did nothing else that day has a line.
	five := 5.0
	if want := []reports.PersonNumbers{{BranchID: n.bole, StaffID: n.bethel, Name: "Bethel", Role: "waiter", Ratings: 1, StarsAverage: &five}}; !reflect.DeepEqual(rep.People, want) {
		t.Errorf("people: %+v", rep.People)
	}
	if got := n.stored(); got != 0 {
		t.Errorf("%d reports kept by the day so far", got)
	}
}

func TestADayThatHasNotEnded(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	bole := "/branches/" + n.bole.String() + "/night-reports/"
	for _, c := range []struct {
		date   string
		status int
		code   apierr.Code
	}{
		{"2026-06-05", 409, reports.CodeDayNotEnded}, // in progress
		{"2027-01-01", 409, reports.CodeDayNotEnded},
		{"2026-06-02", 404, "not_found"}, // before Bole was made
		{"2026-06-31", 404, "not_found"},
		{"yesterday", 404, "not_found"},
	} {
		if a := n.get(n.manager, bole+c.date); a.status != c.status || a.code() != c.code {
			t.Errorf("%s: %d %s, want %d %s", c.date, a.status, a.code(), c.status, c.code)
		}
	}
	// Until the minute after its end, the 4th has not ended either.
	n2 := newNight(t)
	n2.clock.Set(dayTo.Add(30 * time.Second))
	if a := n2.get(n2.manager, "/branches/"+n2.bole.String()+"/night-reports/2026-06-04"); a.status != 409 {
		t.Errorf("half a minute after the end: %d %s", a.status, a.body)
	}
}

func TestOnlyTheBranchsManagersReadIt(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	waiter := &actor.Actor{StaffID: n.abebe, Role: actor.RoleWaiter, BranchID: n.bole}
	piassas := &actor.Actor{StaffID: uuid.New(), Role: actor.RoleManager, BranchID: n.piassa}
	owner := &actor.Actor{StaffID: uuid.New(), Role: actor.RoleOwner}
	for _, path := range []string{"/today", "/night-reports", "/night-reports/2026-06-04"} {
		bole := "/branches/" + n.bole.String() + path
		for _, c := range []struct {
			who    *actor.Actor
			path   string
			status int
		}{
			{waiter, bole, 403},
			{piassas, bole, 404},
			{owner, "/branches/" + uuid.New().String() + path, 404},
			{owner, bole, 200},
			{n.manager, bole, 200},
		} {
			if a := n.get(c.who, c.path); a.status != c.status {
				t.Errorf("%s as %s: %d, want %d", c.path, c.who.Role, a.status, c.status)
			}
		}
	}
}

func TestTheListOfNightReports(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	// Bole closes at 23:00 for the 4th; once it has ended, at 02:00. The
	// 5th then runs from 23:00 on the 4th to 02:00 on the 6th.
	n.exec(`UPDATE branches SET closing_minute = 23 * 60 WHERE id = $1`, n.bole)
	path := "/branches/" + n.bole.String() + "/night-reports"
	var list reports.NightReportList
	n.get(n.manager, path).decode(t, &list)
	n.exec(`UPDATE branches SET closing_minute = 2 * 60 WHERE id = $1`, n.bole)
	n.clock.Set(time.Date(2026, 6, 6, 12, 0, 0, 0, time.UTC)) // the 6th, in progress
	n.get(n.manager, path).decode(t, &list)

	type day struct {
		Date      string    `json:"date"`
		Ethiopian string    `json:"ethiopian"`
		StartsAt  time.Time `json:"starts_at"`
		EndsAt    time.Time `json:"ends_at"`
	}
	var got []day
	for _, r := range list.Reports {
		var d day
		if err := json.Unmarshal(r.Day, &d); err != nil {
			t.Fatal(err)
		}
		got = append(got, d)
		var totals reports.MoneyTotals
		if err := json.Unmarshal(r.Totals, &totals); err != nil || !totals.Balanced {
			t.Errorf("%s: totals %s %v", d.Date, r.Totals, err)
		}
	}
	addis := func(day, hour int) time.Time { return time.Date(2026, 6, day, hour, 0, 0, 0, clock.CafeZone).UTC() }
	want := []day{
		{"2026-06-05", "2018-09-28", addis(4, 23), addis(6, 2)},
		{"2026-06-04", "2018-09-27", addis(3, 23), addis(4, 23)},
		{"2026-06-03", "2018-09-26", addis(2, 23), addis(3, 23)},
	}
	if len(got) != len(want) {
		t.Fatalf("days: %+v", got)
	}
	for i := range want {
		if got[i].Date != want[i].Date || got[i].Ethiopian != want[i].Ethiopian || !got[i].StartsAt.Equal(want[i].StartsAt) || !got[i].EndsAt.Equal(want[i].EndsAt) {
			t.Errorf("day %d: %+v, want %+v", i, got[i], want[i])
		}
	}

	// A range of days, both included.
	n.get(n.manager, path+"?from=2026-06-04&to=2026-06-04").decode(t, &list)
	if len(list.Reports) != 1 {
		t.Errorf("the 4th alone: %d reports", len(list.Reports))
	}
	for _, query := range []string{"?from=2026-06-05&to=2026-06-04", "?from=2025-06-01&to=2026-06-04", "?to=soon"} {
		if a := n.get(n.manager, path+query); a.status != 422 {
			t.Errorf("%s: %d %s", query, a.status, a.body)
		}
	}
}

// The job makes every branch's ended days, once, a minute after they end.
func TestTheJobMakesTheNights(t *testing.T) {
	t.Parallel()
	n := newNight(t)
	n.exec(`INSERT INTO branches (name, active, created_at) VALUES ('Closed', false, $1)`, dayFrom)
	n.clock.Set(dayTo.Add(30 * time.Second))
	ctx := context.Background()
	if err := n.reports.MakeDue(ctx); err != nil {
		t.Fatal(err)
	}
	// Bole and Piassa have the 3rd; the 4th is not yet a minute old.
	if got := n.stored(); got != 2 {
		t.Errorf("%d reports, want Bole's and Piassa's 3rd", got)
	}
	n.clock.Set(dayTo.Add(time.Minute))
	for range 2 {
		if err := n.reports.MakeDue(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if got := n.stored(); got != 4 {
		t.Errorf("%d reports, want the 3rd and 4th of Bole and Piassa", got)
	}
	var piassa int64
	if err := n.db.QueryRow(ctx, `SELECT (report -> 'totals' ->> 'cash_cents')::bigint FROM night_reports WHERE branch_id = $1 AND day = '2026-06-04'`,
		n.piassa).Scan(&piassa); err != nil || piassa != 7000 {
		t.Errorf("Piassa's cash on the 4th: %d %v", piassa, err)
	}
}
