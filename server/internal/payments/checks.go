package payments

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/goomverify"
	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/money"
	"goomcafe.et/server/internal/platform/valid"
)

// maxRef is the longest receipt, as scanned, typed or read from a photo.
const maxRef = 512

// firstTryLasts is how long Goom Verify takes a first try's time
// (scanned_at), from which its 2-hour rule counts.
const firstTryLasts = 30 * time.Minute

var channels = []string{"qr", "photo", "typed"}

// receiptCheck matches the ReceiptCheck schema.
type receiptCheck struct {
	ClientID string `json:"client_id"`
	Bank     string `json:"bank"`
	Channel  string `json:"channel"`
	QueryRef string `json:"query_ref"`
	OCRRef   string `json:"ocr_ref"`
	FromBank string `json:"from_bank"`
}

// aCheck is a check as the waiter sent it, read.
type aCheck struct {
	clientID                                  uuid.UUID
	bank, channel, queryRef, ocrRef, fromBank string
}

// read checks the body's shape. The receipt is kept as it was sent.
func (b receiptCheck) read() (aCheck, error) {
	var v valid.Fields
	c := aCheck{
		clientID: v.ID("client_id", b.ClientID, "the receipt, made by the phone"),
		bank:     b.Bank, channel: b.Channel, queryRef: b.QueryRef, ocrRef: b.OCRRef, fromBank: b.FromBank,
	}
	if b.Bank == "" {
		v.Add("bank", "required", "This field is required.")
	}
	if !slices.Contains(channels, b.Channel) {
		v.Add("channel", "invalid", "Must be qr, photo or typed.")
	}
	if n := utf8.RuneCountInString(b.QueryRef); n == 0 || n > maxRef {
		v.Add("query_ref", "invalid", "What was scanned or typed, as it was: 1 to 512 characters.")
	}
	if utf8.RuneCountInString(b.OCRRef) > maxRef {
		v.Add("ocr_ref", "too_long", "At most 512 characters.")
	}
	if b.FromBank != "" && b.FromBank == b.Bank {
		v.Add("from_bank", "invalid", `"Bank to bank" names the bank paid from, which is not the bank paid into.`)
	}
	return c, v.Err()
}

// checkBanks refuses a bank where neither the branch nor the cafe has an
// account, and a bank paid from that Goom Verify does not check.
func (c aCheck) checkBanks(ctx context.Context, q *paymentsdb.Queries, branch uuid.UUID) error {
	var v valid.Fields
	ours, err := q.IsOurs(ctx, paymentsdb.IsOursParams{BranchID: branch, Bank: c.bank})
	if err != nil {
		return err
	}
	if !ours {
		v.Add("bank", "not_ours", "Not one of the branch's banks: a tile marked ours (GET /branches/{branch_id}/banks).")
	}
	if c.fromBank != "" {
		known, err := q.IsBank(ctx, c.fromBank)
		if err != nil {
			return err
		}
		if !known {
			v.Add("from_bank", "unknown_bank", "Not one of the banks Goom Verify checks.")
		}
	}
	return v.Err()
}

// firstTry is when the receipt of the client_id was first tried, and
// whether that was before this try. The same client_id with another
// receipt is refused.
func (c aCheck) firstTry(ctx context.Context, q *paymentsdb.Queries, by uuid.UUID, now time.Time) (time.Time, bool, error) {
	row, err := q.FirstTry(ctx, paymentsdb.FirstTryParams{StaffID: by, ClientID: c.clientID})
	if db.IsNoRows(err) {
		return now, false, nil
	}
	if err != nil {
		return time.Time{}, false, err
	}
	if row.QueryRef != c.queryRef {
		var v valid.Fields
		v.Add("client_id", "other_receipt", "This client_id was sent with another receipt: the phone makes one for each receipt.")
		return time.Time{}, false, v.Err()
	}
	return row.FirstTryAt, true, nil
}

// check is POST /visits/{visit_id}/checks.
func (p *Payments) check(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	by := actor.Must(ctx).StaffID
	id, err := access.PathID(r, "visit_id")
	if err != nil {
		return err
	}
	var body receiptCheck
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	c, err := body.read()
	if err != nil {
		return err
	}

	q := paymentsdb.New(p.db)
	v, err := findVisit(ctx, q, id)
	if err != nil {
		return err
	}
	// The same receipt again, once it paid: its payment.
	switch pay, err := q.PaymentByClient(ctx, paymentsdb.PaymentByClientParams{TakenBy: by, ClientID: c.clientID}); {
	case err == nil:
		return p.answerPaid(ctx, w, pay)
	case !db.IsNoRows(err):
		return err
	}
	if !payable(v.State) {
		return alreadySettled()
	}
	if err := c.checkBanks(ctx, q, v.BranchID); err != nil {
		return err
	}
	now := p.now()
	first, again, err := c.firstTry(ctx, q, by, now)
	if err != nil {
		return err
	}
	if wait, ok := p.perWaiter.Allow(by.String()); !ok {
		return apierr.RateLimited(wait)
	}

	scanned := (*time.Time)(nil)
	if again && now.Sub(first) < firstTryLasts {
		scanned = &first
	}
	answer, found := p.ask(ctx, v.BranchID, c, scanned)
	try := paymentsdb.AddTryParams{
		BranchID: v.BranchID, VisitID: v.ID, StaffID: by, ClientID: c.clientID, Bank: c.bank,
		FromBank: orNil(c.fromBank), Channel: c.channel, QueryRef: c.queryRef, Result: answer.Result,
		FirstTryAt: first, At: p.now(),
	}
	if answer.Result != string(goomverify.Verified) {
		if err := q.AddTry(ctx, try); err != nil {
			return err
		}
		return p.answerFound(ctx, w, v.ID, answer)
	}

	out, err := p.pay(ctx, v, c, found, try)
	switch {
	case err != nil:
		return err
	case out.closed:
		return alreadySettled()
	case out.used != nil:
		answer.Result, answer.AlreadyUsed = resultAlreadyUsed, out.used
		return p.answerFound(ctx, w, v.ID, answer)
	}
	return p.answerPaid(ctx, w, out.payment)
}

// ask asks Goom Verify about the receipt, for the branch. Every way it can
// end is an answer: Goom Verify's result, or the cafe's own when Goom
// Verify refused or did not answer. With a verified result, it returns
// what Goom Verify found.
func (p *Payments) ask(ctx context.Context, branch uuid.UUID, c aCheck, scanned *time.Time) (CheckAnswer, goomverify.CheckResult) {
	if p.gv == nil {
		return CheckAnswer{Result: resultChecksOff}, goomverify.CheckResult{}
	}
	req := goomverify.CheckRequest{
		BranchID: branch, Provider: c.bank, Channel: c.channel, QueryRef: c.queryRef, OCRRef: c.ocrRef, ScannedAt: scanned,
	}
	if c.fromBank != "" {
		req.FromBank, req.ToBank = c.fromBank, c.bank
	}
	found, err := p.gv.Check(ctx, req)
	var refused *goomverify.Refused
	switch {
	case err == nil:
		return CheckAnswer{
			Result: string(found.Result), PaidAt: whenOld(found), LandedBank: found.LandedBank, Message: found.Message,
		}, found
	case errors.As(err, &refused) && refused.Code == goomverify.OverLimit:
		p.log.LogAttrs(ctx, slog.LevelWarn, "the cafe used its checks at Goom Verify for this hour",
			slog.String("branch_id", branch.String()), slog.Duration("retry_after", refused.RetryAfter))
		seconds := int(math.Ceil(refused.RetryAfter.Seconds()))
		return CheckAnswer{Result: resultOverLimit, RetryAfterSeconds: &seconds}, found
	case errors.As(err, &refused) && refused.Code == goomverify.ValidationFailed:
		p.log.LogAttrs(ctx, slog.LevelError, "Goom Verify refused a check as not valid", slog.String("branch_id", branch.String()))
		message := "Goom Verify could not read this check."
		return CheckAnswer{Result: string(goomverify.Invalid), Message: &message}, found
	case errors.As(err, &refused):
		// The key was replaced, or is sent from another address: the owner
		// must store the right one.
		p.log.LogAttrs(ctx, slog.LevelError, "Goom Verify refused the cafe's partner key: payment checks are off",
			slog.String("code", refused.Code))
		return CheckAnswer{Result: resultChecksOff}, found
	case errors.Is(err, goomverify.ErrUnreachable):
		p.log.LogAttrs(ctx, slog.LevelWarn, "Goom Verify did not answer a check", slog.String("error", err.Error()))
		return CheckAnswer{Result: resultUnreachable}, found
	default:
		// No partner key is stored.
		p.log.LogAttrs(ctx, slog.LevelError, "a check was not sent: payment checks are off", slog.String("error", err.Error()))
		return CheckAnswer{Result: resultChecksOff}, found
	}
}

// whenOld is when an old receipt was paid, which the waiter is shown.
func whenOld(found goomverify.CheckResult) *time.Time {
	if found.Result != goomverify.OldReceipt {
		return nil
	}
	return found.PaidAt
}

// paid is what a verified receipt came to.
type paid struct {
	payment paymentsdb.Payment // the payment it made, or made before
	used    *AlreadyUsed       // or where it already paid
	closed  bool               // or the visit closed while Goom Verify was asked
}

// pay saves a verified receipt's payment, with the table locked: the
// receipt is taken, the amount split against what is due, and at 0 the
// visit is settled. The try is saved with it.
func (p *Payments) pay(ctx context.Context, v visit, c aCheck, found goomverify.CheckResult, try paymentsdb.AddTryParams) (paid, error) {
	var out paid
	err := p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		if _, err := q.LockTable(ctx, v.TableID); err != nil {
			return err
		}
		state, err := q.VisitState(ctx, v.ID)
		if err != nil {
			return err
		}
		if !payable(state) {
			out.closed = true
			return q.AddTry(ctx, try)
		}

		id := uuid.New()
		took, err := q.UseReceipt(ctx, paymentsdb.UseReceiptParams{Bank: c.bank, Reference: found.Reference, PaymentID: id})
		if err != nil {
			return err
		}
		if took == 0 {
			return p.used(ctx, q, c, found, try, &out)
		}

		b, err := workOut(ctx, q, v)
		if err != nil {
			return err
		}
		split := money.SplitPayment(found.AmountCents, b.DueCents)
		out.payment, err = q.AddPayment(ctx, paymentsdb.AddPaymentParams{
			ID: id, BranchID: v.BranchID, VisitID: v.ID, Kind: kindBankChecked, ClientID: c.clientID,
			AmountCents: found.AmountCents, SalesCents: split.Sales, RoundingCents: split.Rounding, TipCents: split.Tip,
			Bank: &c.bank, Reference: &found.Reference, PaidAt: found.PaidAt, PayerName: orNil(found.PayerName),
			TakenBy: try.StaffID, TakenAt: try.At,
		})
		if err != nil {
			return err
		}
		try.PaymentID = &out.payment.ID
		if err := q.AddTry(ctx, try); err != nil {
			return err
		}
		return p.paymentMade(ctx, tx, v, try.StaffID, b.DueCents-split.Sales)
	})
	return out, err
}

// used answers a receipt that already paid: where. When it paid here, from
// this phone, with this client_id, it is the same check again (two sends
// that crossed), and its payment is the answer.
func (p *Payments) used(ctx context.Context, q *paymentsdb.Queries, c aCheck, found goomverify.CheckResult, try paymentsdb.AddTryParams, out *paid) error {
	where, err := q.WhereUsed(ctx, paymentsdb.WhereUsedParams{Bank: c.bank, Reference: found.Reference})
	if err != nil {
		return err
	}
	if where.TakenBy == try.StaffID && where.ClientID == c.clientID {
		if out.payment, err = q.PaymentByClient(ctx, paymentsdb.PaymentByClientParams{TakenBy: try.StaffID, ClientID: c.clientID}); err != nil {
			return err
		}
		try.PaymentID = &out.payment.ID
		return q.AddTry(ctx, try)
	}
	out.used = &AlreadyUsed{At: where.TakenAt, TableNumber: where.TableNumber, BranchName: where.BranchName}
	try.Result = resultAlreadyUsed
	return q.AddTry(ctx, try)
}

// paymentMade writes the events of a payment, last: payment.made, and at 0
// the visit settled, by the payment's taker.
func (p *Payments) paymentMade(ctx context.Context, tx db.Tx, v visit, by uuid.UUID, due int64) error {
	to, err := p.service.Audience(ctx, tx, v.TableID, v.ID)
	if err != nil {
		return err
	}
	list := []events.Event{{Kind: eventPaymentMade, BranchID: v.BranchID, TableID: v.TableID, VisitID: v.ID, To: to}}
	if due == 0 {
		settled, err := p.service.Settle(ctx, tx, v.ID, by)
		if err != nil {
			return err
		}
		list = append(list, settled...)
	}
	for _, e := range list {
		if err := p.events.Record(ctx, tx, e); err != nil {
			return err
		}
	}
	return nil
}

// answerPaid answers a payment saved: verified, and what its visit owes
// now.
func (p *Payments) answerPaid(ctx context.Context, w http.ResponseWriter, pay paymentsdb.Payment) error {
	b, err := p.readBill(ctx, pay.VisitID)
	if err != nil {
		return err
	}
	out := payment(pay)
	return httpx.JSON(w, http.StatusOK, CheckAnswer{
		Result: string(goomverify.Verified), Payment: &out, DueCents: b.DueCents, Settled: b.State == visitSettled,
	})
}

// answerFound answers a check that saved nothing, with what the visit owes.
func (p *Payments) answerFound(ctx context.Context, w http.ResponseWriter, visit uuid.UUID, answer CheckAnswer) error {
	b, err := p.readBill(ctx, visit)
	if err != nil {
		return err
	}
	answer.DueCents = b.DueCents
	return httpx.JSON(w, http.StatusOK, answer)
}

func orNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
