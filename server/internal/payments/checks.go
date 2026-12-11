package payments

import (
	"cmp"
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
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// maxRef is the longest receipt, as scanned, typed or read from a photo.
const maxRef = 512

// firstTryLasts is how long Goom Verify takes a first try's time
// (scanned_at), from which its 2-hour rule counts.
const firstTryLasts = 30 * time.Minute

var channels = []string{"qr", "photo", "typed"}

// errUsed is a receipt one of whose numbers already paid: the payment
// about to be written is not.
var errUsed = errors.New("payments: the receipt already paid")

// receiptCheck matches the ReceiptCheck schema.
type receiptCheck struct {
	ClientID string `json:"client_id"`
	Bank     string `json:"bank"`
	IntoBank string `json:"into_bank"`
	Channel  string `json:"channel"`
	QueryRef string `json:"query_ref"`
}

// aCheck is a check as the waiter sent it, read. bank is the receipt's,
// where the payer paid from; intoBank, for "Bank to bank", the bank of the
// cafe's account it went into. sentFirst is when the waiter app says the
// receipt was first tried, or nil. With owing, a payee that owes nothing
// is refused before Goom Verify is asked (nothing_to_pay), as the waiter
// app's contract has it: a receipt is not used up on a settled table.
type aCheck struct {
	clientID                          uuid.UUID
	bank, intoBank, channel, queryRef string
	sentFirst                         *time.Time
	owing                             bool
}

// read checks the body's shape. The receipt is kept as it was sent.
func (b receiptCheck) read() (aCheck, error) {
	var v valid.Fields
	c := aCheck{
		clientID: v.ID("client_id", b.ClientID, "the receipt, made by the phone"),
		bank:     b.Bank, intoBank: b.IntoBank, channel: b.Channel, queryRef: b.QueryRef,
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
	if b.IntoBank != "" && b.IntoBank == b.Bank {
		v.Add("into_bank", "invalid", `"Bank to bank" names the bank it went into, which is not the bank paid from.`)
	}
	return c, v.Err()
}

// checkBanks refuses a bank that Goom Verify does not check, and a bank
// paid into where neither the branch nor the cafe has an account. Without
// one, Goom Verify looks through the cafe's accounts itself.
func (c aCheck) checkBanks(ctx context.Context, q *paymentsdb.Queries, branch uuid.UUID) error {
	var v valid.Fields
	known, err := q.IsBank(ctx, c.bank)
	if err != nil {
		return err
	}
	if !known {
		v.Add("bank", "unknown_bank", "Not one of the banks Goom Verify checks (GET /branches/{branch_id}/banks).")
	}
	if c.intoBank != "" {
		ours, err := q.IsOurs(ctx, paymentsdb.IsOursParams{BranchID: branch, Bank: c.intoBank})
		if err != nil {
			return err
		}
		if !ours {
			v.Add("into_bank", "not_ours", "Not one of the branch's banks: a tile marked ours (GET /branches/{branch_id}/banks).")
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

// check is POST /visits/{visit_id}/checks, and the same for a pay group:
// find reads the payee.
func (p *Payments) check(find finder) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx := r.Context()
		var body receiptCheck
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			return err
		}
		c, err := body.read()
		if err != nil {
			return err
		}
		pe, err := find(ctx, paymentsdb.New(p.db), r)
		if err != nil {
			return err
		}
		answer, err := p.checkFor(ctx, pe, c)
		if err != nil {
			return err
		}
		return httpx.JSON(w, http.StatusOK, answer)
	}
}

// checkFor checks a receipt, for the payee, and answers what came of it.
func (p *Payments) checkFor(ctx context.Context, pe payee, c aCheck) (CheckAnswer, error) {
	by := actor.Must(ctx).StaffID
	q := paymentsdb.New(p.db)
	// The same receipt again, once it paid: its payment.
	switch pay, err := q.PaymentByClient(ctx, paymentsdb.PaymentByClientParams{TakenBy: by, ClientID: c.clientID}); {
	case err == nil:
		return p.answerPaid(ctx, pay)
	case !db.IsNoRows(err):
		return CheckAnswer{}, err
	}
	if err := pe.refusal(ctx, q); err != nil {
		return CheckAnswer{}, err
	}
	if c.owing {
		if due, _, err := pe.owes(ctx, q); err != nil || due <= 0 {
			return CheckAnswer{}, cmp.Or(err, nothingToPay())
		}
	}
	if err := c.checkBanks(ctx, q, pe.branchID); err != nil {
		return CheckAnswer{}, err
	}
	now := p.now()
	first, again, err := c.firstTry(ctx, q, by, now)
	if err != nil {
		return CheckAnswer{}, err
	}
	// The app's own first try counts when this server has none, as long as
	// Goom Verify still takes it.
	if s := c.sentFirst; !again && s != nil && !s.After(now) && now.Sub(*s) < firstTryLasts {
		first, again = s.Truncate(time.Microsecond), true
	}
	if wait, ok := p.perWaiter.Allow(by.String()); !ok {
		return CheckAnswer{}, apierr.RateLimited(wait)
	}

	scanned := (*time.Time)(nil)
	if again && now.Sub(first) < firstTryLasts {
		scanned = &first
	}
	answer, found := p.ask(ctx, pe.branchID, c, scanned)
	try := paymentsdb.AddTryParams{
		BranchID: pe.branchID, VisitID: pe.visitID(), PayGroupID: pe.groupID(), StaffID: by, ClientID: c.clientID,
		Bank: c.bank, IntoBank: orNil(c.intoBank), Channel: c.channel, QueryRef: c.queryRef, Result: answer.Result,
		FirstTryAt: first, At: p.now(),
	}
	if answer.Result != string(goomverify.Verified) {
		if err := q.AddTry(ctx, try); err != nil {
			return CheckAnswer{}, err
		}
		return p.answerFound(ctx, pe, answer)
	}

	out, err := p.pay(ctx, pe, c, found, try)
	switch {
	case err != nil:
		return CheckAnswer{}, err
	case out.refused != nil:
		return CheckAnswer{}, out.refused
	case out.used != nil:
		answer.Result, answer.AlreadyUsed = resultAlreadyUsed, out.used
		return p.answerFound(ctx, pe, answer)
	}
	return p.answerPaid(ctx, out.payment)
}

// ask asks Goom Verify about the receipt, for the branch. Every way it can
// end is an answer: Goom Verify's result, or the cafe's own when Goom
// Verify refused or did not answer. With a verified result, it returns
// what Goom Verify found.
func (p *Payments) ask(ctx context.Context, branch uuid.UUID, c aCheck, scanned *time.Time) (CheckAnswer, goomverify.CheckResult) {
	if p.gv == nil {
		return CheckAnswer{Result: resultChecksOff}, goomverify.CheckResult{}
	}
	found, err := p.gv.Check(ctx, goomverify.CheckRequest{
		BranchID: branch, FromBank: c.bank, ToBank: c.intoBank, Channel: c.channel, QueryRef: c.queryRef, ScannedAt: scanned,
	})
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
	refused error              // or why the payee could no longer be paid, once Goom Verify answered
}

// numbers are a receipt's numbers, by bank: its own, and its twin's.
type numbers struct{ banks, refs []string }

func numbersOf(c aCheck, found goomverify.CheckResult) numbers {
	n := numbers{banks: []string{c.bank}, refs: []string{found.Reference}}
	if found.Twin != nil {
		n.banks, n.refs = append(n.banks, found.Twin.Bank), append(n.refs, found.Twin.Reference)
	}
	return n
}

// pay saves a verified receipt's payment, with the tables locked: the
// receipt is taken, then the payment, and the try with it.
func (p *Payments) pay(ctx context.Context, pe payee, c aCheck, found goomverify.CheckResult, try paymentsdb.AddTryParams) (paid, error) {
	var out paid
	n := numbersOf(c, found)
	err := p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		if err := lockPayable(ctx, q, pe); err != nil {
			var refused *apierr.Error
			if !errors.As(err, &refused) {
				return err
			}
			out.refused = err
			return q.AddTry(ctx, try)
		}

		id := uuid.New()
		took, err := q.UseReceipt(ctx, paymentsdb.UseReceiptParams{Banks: n.banks, Refs: n.refs, PaymentID: id})
		if err != nil {
			return err
		}
		if took < int64(len(n.refs)) {
			// Nothing of this payment is kept, a number taken included.
			return errUsed
		}
		var into *string
		if found.ReceivedInto.Bank != c.bank {
			into = &found.ReceivedInto.Bank
		}
		var made []events.Event
		out.payment, made, err = p.take(ctx, tx, pe, paymentsdb.AddPaymentParams{
			ID: id, BranchID: pe.branchID, Kind: kindBankChecked, ClientID: &c.clientID,
			AmountCents: found.AmountCents, Bank: &c.bank, IntoBank: into, Reference: &found.Reference, PaidAt: found.PaidAt,
			PayerName: orNil(found.PayerName), TakenBy: try.StaffID, TakenAt: try.At,
		}, eventPaymentMade)
		if err != nil {
			return err
		}
		try.PaymentID = &out.payment.ID
		if err := q.AddTry(ctx, try); err != nil {
			return err
		}
		return p.record(ctx, tx, made)
	})
	if errors.Is(err, errUsed) {
		return out, p.used(ctx, paymentsdb.New(p.db), c, n, try, &out)
	}
	return out, err
}

// used answers a receipt that already paid: where. When it paid here, from
// this phone, with this client_id, it is the same check again (two sends
// that crossed), and its payment is the answer.
func (p *Payments) used(ctx context.Context, q *paymentsdb.Queries, c aCheck, n numbers, try paymentsdb.AddTryParams, out *paid) error {
	where, err := q.WhereUsed(ctx, paymentsdb.WhereUsedParams{Banks: n.banks, Refs: n.refs})
	if err != nil {
		return err
	}
	if where.TakenBy == try.StaffID && where.ClientID != nil && *where.ClientID == c.clientID {
		if out.payment, err = q.PaymentByClient(ctx, paymentsdb.PaymentByClientParams{TakenBy: try.StaffID, ClientID: c.clientID}); err != nil {
			return err
		}
		try.PaymentID = &out.payment.ID
		return q.AddTry(ctx, try)
	}
	out.used = &AlreadyUsed{
		At: where.TakenAt, TableNumber: where.TableNumber, BranchName: where.BranchName,
		branchID: where.BranchID, tableName: where.TableName,
	}
	try.Result = resultAlreadyUsed
	return q.AddTry(ctx, try)
}

// answerPaid answers a receipt's payment: verified, and what its visit or
// group owes now.
func (p *Payments) answerPaid(ctx context.Context, pay paymentsdb.Payment) (CheckAnswer, error) {
	due, settled, err := p.left(ctx, pay.VisitID, pay.PayGroupID)
	if err != nil {
		return CheckAnswer{}, err
	}
	out := payment(pay)
	return CheckAnswer{Result: string(goomverify.Verified), Payment: &out, DueCents: due, Settled: settled}, nil
}

// answerFound answers a check that saved nothing, with what the payee
// owes.
func (p *Payments) answerFound(ctx context.Context, pe payee, answer CheckAnswer) (CheckAnswer, error) {
	due, _, err := p.left(ctx, pe.visitID(), pe.groupID())
	answer.DueCents = due
	return answer, err
}

func orNil(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
