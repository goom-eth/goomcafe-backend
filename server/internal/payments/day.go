package payments

import (
	"context"
	"net/http"
	"time"

	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
)

// A waiter's day, as the waiter app's "My day" shows it: the cafe's day,
// today or yesterday, from midnight to midnight in Addis Ababa. Its
// payments are the ones the caller took, each where it stands now.

// recentPayments is how many of the day's payments My day lists.
const recentPayments = 5

// DayPayment matches the WaiterDayPayment schema.
type DayPayment struct {
	TableName string  `json:"table_name"`
	Method    string  `json:"method"`
	Bank      *string `json:"bank"`
	IntoBank  *string `json:"into_bank"`
	Reference *string `json:"reference"`
	// Payer is the payer's name as the bank gives it: the row's title in the
	// app, as in Goom Verify (0.27.2).
	Payer  *string   `json:"payer"`
	Amount int64     `json:"amount"`
	Tip    int64     `json:"tip"`
	At     time.Time `json:"at"`
	By     *string   `json:"by"`
}

// MyDay matches the WaiterMyDay schema. Its stars are the ones guests gave
// the caller in the day (GOO-55), to one decimal: null before the first.
type MyDay struct {
	Sales                 int64        `json:"sales"`
	Tips                  int64        `json:"tips"`
	TablesSettled         int32        `json:"tables_settled"`
	Stars                 *float64     `json:"stars"`
	Ratings               int32        `json:"ratings"`
	AverageConfirmSeconds int32        `json:"average_confirm_seconds"`
	CalledAgain           int32        `json:"called_again"`
	VerifiedCount         int32        `json:"verified_count"`
	CashCount             int32        `json:"cash_count"`
	NotCheckedCount       int32        `json:"not_checked_count"`
	Recent                []DayPayment `json:"recent"`
}

// theDay is the day the request asks for: today or yesterday, today when
// it names none. The owner, who has no branch, has no day of payments.
func (p *Payments) theDay(r *http.Request) (actor.Actor, time.Time, time.Time, error) {
	a := actor.Must(r.Context())
	if a.Role == actor.RoleOwner {
		return a, time.Time{}, time.Time{}, apierr.Forbidden("The owner has no branch: read the reports.")
	}
	back := 0
	switch r.URL.Query().Get("day") {
	case "", "today":
	case "yesterday":
		back = 1
	default:
		return a, time.Time{}, time.Time{}, apierr.BadRequest("day is today or yesterday.")
	}
	from, to := clock.Day(p.now(), back)
	return a, from, to, nil
}

// dayPayments are the caller's payments of the day, newest first.
func dayPayments(ctx context.Context, q *paymentsdb.Queries, a actor.Actor, from, to time.Time) ([]DayPayment, error) {
	rows, err := q.MyPayments(ctx, paymentsdb.MyPaymentsParams{TakenBy: a.StaffID, BranchID: a.BranchID, Since: from, Until: to})
	if err != nil {
		return nil, err
	}
	out := make([]DayPayment, len(rows))
	for i, row := range rows {
		out[i] = DayPayment{
			TableName: row.TableName, Method: methods[row.Kind], Bank: row.Bank, IntoBank: row.IntoBank,
			Reference: row.Reference, Payer: row.PayerName, Amount: row.AmountCents, Tip: row.TipCents, At: row.TakenAt, By: &row.TakenByName,
		}
	}
	return out, nil
}

// myPayments is GET /me/payments: every payment of the day.
func (p *Payments) myPayments(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, from, to, err := p.theDay(r)
	if err != nil {
		return err
	}
	var out []DayPayment
	err = p.db.InSnapshot(ctx, func(tx db.Tx) error {
		out, err = dayPayments(ctx, paymentsdb.New(tx), a, from, to)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// myDay is GET /me/day: the caller's numbers of the day, and its last
// payments.
func (p *Payments) myDay(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a, from, to, err := p.theDay(r)
	if err != nil {
		return err
	}
	var out MyDay
	err = p.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		list, err := dayPayments(ctx, q, a, from, to)
		if err != nil {
			return err
		}
		work, err := q.MyWork(ctx, paymentsdb.MyWorkParams{StaffID: a.StaffID, BranchID: a.BranchID, Since: from, Until: to})
		if err != nil {
			return err
		}
		out = MyDay{
			Sales: work.SalesCents, TablesSettled: work.TablesSettled, AverageConfirmSeconds: work.AverageConfirmSeconds,
			CalledAgain: work.CalledAgain, Ratings: work.Ratings, Recent: list[:min(len(list), recentPayments)],
		}
		if work.Ratings > 0 {
			out.Stars = &work.StarsAverage
		}
		for _, pay := range list {
			out.Tips += pay.Tip
			switch pay.Method {
			case methods[kindBankChecked]:
				out.VerifiedCount++
			case kindCash:
				out.CashCount++
			case kindNotChecked:
				out.NotCheckedCount++
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}
