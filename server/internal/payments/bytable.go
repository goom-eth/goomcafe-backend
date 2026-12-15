package payments

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/goomverify"
	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/idem"
)

// The waiter app pays a table: its open visit, or the group the visit pays
// with. It pays the same three ways, by the same rules, as the visit and
// group paths; only the words are the app's own (the contract's waiter-app
// tag): amounts in santim, banks by their code, and a refusal is a flat
// code. A money call's Idempotency-Key makes its client_id, so that a
// retry is answered as the first time was and nothing is paid twice.

// The waiter app's refusals of paying.
const (
	CodeNoTable       apierr.Code = "no_table"
	CodeNoBank        apierr.Code = "no_bank"
	CodeNoAmount      apierr.Code = "no_amount"
	CodeNothingToPay  apierr.Code = "nothing_to_pay"
	CodeReceiptUsed   apierr.Code = "receipt_used"
	CodeSameTable     apierr.Code = "same_table"
	CodeNotOpen       apierr.Code = "not_open"
	CodeAlreadyPaying apierr.Code = "already_paying"
)

func noTable() error {
	return apierr.New(http.StatusNotFound, CodeNoTable, "There is no such table in your branch.")
}

func noBank() error {
	return apierr.New(http.StatusBadRequest, CodeNoBank, "Not a bank of GET /banks, or not one the branch is paid into.")
}

func nothingToPay() error {
	return apierr.Conflict(CodeNothingToPay, "The table owes nothing.")
}

// The outcomes of a check, as the waiter app names them.
const (
	outcomeVerified  = "verified"
	outcomeOtherBank = "other_bank"
	outcomeTryAgain  = "try_again"
)

// outcomes are the app's words for a check's results: Goom Verify's, and
// the cafe's own when Goom Verify could not say.
var outcomes = map[string]string{
	string(goomverify.Verified):     outcomeVerified,
	string(goomverify.NotFound):     "not_found",
	string(goomverify.WrongAccount): "wrong_account",
	string(goomverify.OldReceipt):   "old",
	string(goomverify.BankSlow):     outcomeTryAgain,
	string(goomverify.BankDown):     "bank_down",
	string(goomverify.BankOff):      "bank_down",
	string(goomverify.Invalid):      "invalid",
	resultAlreadyUsed:               "already_used",
	resultOverLimit:                 outcomeTryAgain,
	resultUnreachable:               outcomeTryAgain,
	resultChecksOff:                 "bank_down",
}

// methods are the app's words for the kinds of payment.
var methods = map[string]string{kindBankChecked: "checked", kindCash: kindCash, kindNotChecked: kindNotChecked}

// PayResult matches the WaiterPayResult schema.
type PayResult struct {
	Outcome   string      `json:"outcome"`
	Payment   *AppPayment `json:"payment"`
	Left      int64       `json:"left"`
	Closed    bool        `json:"closed"`
	OtherBank *string     `json:"other_bank"`
	UsedAt    *time.Time  `json:"used_at"`
	UsedTable *string     `json:"used_table"`
}

// AppPayment matches the WaiterPayment schema.
type AppPayment struct {
	ID        uuid.UUID `json:"id"`
	Method    string    `json:"method"`
	Amount    int64     `json:"amount"`
	Applied   int64     `json:"applied"`
	Tip       int64     `json:"tip"`
	Rounding  int64     `json:"rounding"`
	At        time.Time `json:"at"`
	By        string    `json:"by"`
	Bank      *string   `json:"bank"`
	IntoBank  *string   `json:"into_bank"`
	Reference *string   `json:"reference"`
	// Payer is the payer's name as the bank gives it: the result screen's
	// "Paid by" (0.27.2).
	Payer *string `json:"payer"`
}

func (p *Payments) registerByTable(api *access.Router) {
	api.Post(access.Staff, "/tables/{table_id}/payments/check", p.checkAtTable)
	api.Post(access.Staff, "/tables/{table_id}/payments/cash", p.payAtTable(kindCash))
	api.Post(access.Staff, "/tables/{table_id}/payments/not-checked", p.payAtTable(kindNotChecked))
	api.Put(access.Staff, "/tables/{table_id}/printed-receipt", p.printedAtTable)
	api.Delete(access.Staff, "/tables/{table_id}/printed-receipt", p.clearAtTable)
	api.Post(access.Staff, "/tables/{table_id}/pay-together", p.payTogether)
	api.Delete(access.Staff, "/tables/{table_id}/pay-together", p.undoTogether)
}

// pathTable is the table of the path; one that cannot be is no_table.
func pathTable(r *http.Request) (uuid.UUID, error) {
	id, err := access.PathID(r, "table_id")
	if err != nil {
		return uuid.Nil, noTable()
	}
	return id, nil
}

// findTable reads a table of the caller's branch, with its open visit.
func findTable(ctx context.Context, q *paymentsdb.Queries, id uuid.UUID) (paymentsdb.TableToPayRow, error) {
	t, err := q.TableToPay(ctx, id)
	if db.IsNoRows(err) {
		return t, noTable()
	}
	if err != nil {
		return t, err
	}
	if access.RequireBranch(ctx, t.BranchID) != nil {
		return t, noTable()
	}
	return t, nil
}

// payeeAt is who pays at the table now: its open visit's group, or the
// visit alone. A table with no open visit has nothing to pay.
func payeeAt(ctx context.Context, q *paymentsdb.Queries, t paymentsdb.TableToPayRow) (payee, error) {
	if t.VisitID == nil {
		return payee{}, nothingToPay()
	}
	v, err := q.GetVisit(ctx, *t.VisitID)
	if err != nil {
		return payee{}, err
	}
	return payeeOf(ctx, q, v)
}

// clientOf is the client_id of a money call: its Idempotency-Key's, or a
// new one when it has none.
func clientOf(by uuid.UUID, key string) uuid.UUID {
	if key == "" {
		return uuid.New()
	}
	return idem.ID(by, key)
}

// refusedAs reports whether err is a refusal with this code.
func refusedAs(err error, code apierr.Code) bool {
	var e *apierr.Error
	return errors.As(err, &e) && e.Code == code
}

// inAppWords words a refusal of paying as the waiter app does: a visit
// settled meanwhile has nothing to pay, and a field that is not valid is a
// request outside the app's schema.
func inAppWords(err error) error {
	var e *apierr.Error
	switch {
	case !errors.As(err, &e):
		return err
	case e.Code == CodeVisitAlreadySettled:
		return nothingToPay()
	case e.Code == apierr.CodeValidationFailed:
		return apierr.BadRequest(e.Message)
	}
	return err
}

// banksKnown refuses a bank that Goom Verify does not check, and a bank
// paid into that is not the branch's, as no_bank.
func banksKnown(ctx context.Context, q *paymentsdb.Queries, c aCheck, branch uuid.UUID) error {
	err := c.checkBanks(ctx, q, branch)
	if refusedAs(err, apierr.CodeValidationFailed) {
		return noBank()
	}
	return err
}

// appPayment is a payment as the waiter app shows it, by the name of who
// took it.
func (p *Payments) appPayment(ctx context.Context, pay Payment) (*AppPayment, error) {
	name, err := paymentsdb.New(p.db).StaffName(ctx, pay.TakenBy)
	if err != nil {
		return nil, err
	}
	return &AppPayment{
		ID: pay.ID, Method: methods[pay.Kind], Amount: pay.AmountCents, Applied: pay.SalesCents, Tip: pay.TipCents,
		Rounding: pay.RoundingCents, At: pay.TakenAt, By: name, Bank: pay.Bank, IntoBank: pay.IntoBank, Reference: pay.Reference,
		Payer: pay.PayerName,
	}, nil
}

// payResult is a check's answer as the waiter app has it. A receipt that
// paid elsewhere says when and at which table only in the table's own
// branch.
func (p *Payments) payResult(ctx context.Context, a CheckAnswer, branch uuid.UUID) (PayResult, error) {
	out := PayResult{Outcome: cmp.Or(outcomes[a.Result], outcomeTryAgain), Left: a.DueCents, Closed: a.Settled}
	if a.Result == string(goomverify.WrongAccount) && a.LandedBank != nil {
		out.Outcome, out.OtherBank = outcomeOtherBank, a.LandedBank
	}
	if u := a.AlreadyUsed; u != nil && u.branchID == branch {
		out.UsedAt, out.UsedTable = &u.At, &u.tableName
	}
	if a.Payment != nil {
		pay, err := p.appPayment(ctx, *a.Payment)
		if err != nil {
			return PayResult{}, err
		}
		out.Payment = pay
	}
	return out, nil
}

// paidResult answers a payment taken: recorded (verified), and what its
// payee owes now.
func (p *Payments) paidResult(ctx context.Context, row paymentsdb.Payment) (PayResult, error) {
	due, settled, err := p.left(ctx, row.VisitID, row.PayGroupID)
	if err != nil {
		return PayResult{}, err
	}
	pay, err := p.appPayment(ctx, payment(row))
	if err != nil {
		return PayResult{}, err
	}
	return PayResult{Outcome: outcomeVerified, Payment: pay, Left: due, Closed: settled}, nil
}

// checkRequest matches the WaiterCheckRequest schema.
type checkRequest struct {
	Bank      string     `json:"bank"`
	IntoBank  *string    `json:"into_bank"`
	Reference string     `json:"reference"`
	ReadFrom  string     `json:"read_from"`
	FirstTry  *time.Time `json:"first_try"`
}

// minAppRef is the shortest receipt the waiter app sends.
const minAppRef = 6

// checkAtTable is POST /tables/{table_id}/payments/check: a receipt
// checked as on the visit's or the group's path. "Bank to bank" into the
// bank paid from is no bank to bank. The app's first_try counts as the
// first try when this server has none.
func (p *Payments) checkAtTable(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	by := actor.Must(ctx).StaffID
	key, err := idem.Key(r)
	if err != nil {
		return err
	}
	id, err := pathTable(r)
	if err != nil {
		return err
	}
	var body checkRequest
	if err := httpx.DecodeApp(w, r, &body); err != nil {
		return err
	}
	c := aCheck{
		clientID: clientOf(by, key), bank: body.Bank, channel: body.ReadFrom, queryRef: body.Reference,
		sentFirst: body.FirstTry, owing: true,
	}
	if body.IntoBank != nil && *body.IntoBank != body.Bank {
		c.intoBank = *body.IntoBank
	}
	if n := utf8.RuneCountInString(c.queryRef); c.bank == "" || n < minAppRef || n > maxRef ||
		!slices.Contains(channels, c.channel) || c.sentFirst == nil {
		return apierr.BadRequest("A check names its bank, the receipt (6 to 512 characters), how it was read and when it was first sent.")
	}

	q := paymentsdb.New(p.db)
	t, err := findTable(ctx, q, id)
	if err != nil {
		return err
	}
	var answer CheckAnswer
	// The same check again, once it paid: its payment, though the table may
	// have closed since.
	switch pay, err := q.PaymentByClient(ctx, paymentsdb.PaymentByClientParams{TakenBy: by, ClientID: c.clientID}); {
	case err == nil:
		answer, err = p.answerPaid(ctx, pay)
		if err != nil {
			return err
		}
	case !db.IsNoRows(err):
		return err
	default:
		if err := banksKnown(ctx, q, c, t.BranchID); err != nil {
			return err
		}
		pe, err := payeeAt(ctx, q, t)
		if err != nil {
			return err
		}
		if answer, err = p.checkFor(ctx, pe, c); err != nil {
			return inAppWords(err)
		}
	}
	out, err := p.payResult(ctx, answer, t.BranchID)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// byHandRequest matches the WaiterCashRequest and WaiterNotCheckedRequest
// schemas.
type byHandRequest struct {
	Amount *int64  `json:"amount"`
	Bank   *string `json:"bank"`
}

// payAtTable is POST /tables/{table_id}/payments/cash, and not-checked: a
// payment by hand, taken as on the visit's or the group's path.
func (p *Payments) payAtTable(kind string) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		ctx := r.Context()
		by := actor.Must(ctx).StaffID
		key, err := idem.Key(r)
		if err != nil {
			return err
		}
		id, err := pathTable(r)
		if err != nil {
			return err
		}
		var body byHandRequest
		if err := httpx.DecodeApp(w, r, &body); err != nil {
			return err
		}
		bank := ""
		switch {
		case body.Amount == nil:
			return apierr.BadRequest("The amount received is required.")
		case kind == kindNotChecked && body.Bank == nil:
			return apierr.BadRequest(`"Paid, not checked" names the bank the guest paid from.`)
		case kind == kindNotChecked:
			bank = *body.Bank
		}
		if *body.Amount < 1 {
			return apierr.New(http.StatusBadRequest, CodeNoAmount, "What was received, in santim: at least 1.")
		}

		q := paymentsdb.New(p.db)
		t, err := findTable(ctx, q, id)
		if err != nil {
			return err
		}
		client := clientOf(by, key)
		row, err := q.PaymentByClient(ctx, paymentsdb.PaymentByClientParams{TakenBy: by, ClientID: client})
		switch {
		case db.IsNoRows(err):
			if kind == kindNotChecked {
				if err := banksKnown(ctx, q, aCheck{bank: bank}, t.BranchID); err != nil {
					return err
				}
			}
			pe, err := payeeAt(ctx, q, t)
			if err != nil {
				return err
			}
			if row, _, err = p.byHand(ctx, pe, kind, *body.Amount, bank, client, true); err != nil {
				return inAppWords(err)
			}
		case err != nil:
			return err
		}
		out, err := p.paidResult(ctx, row)
		if err != nil {
			return err
		}
		return httpx.JSON(w, http.StatusOK, out)
	}
}

// printedRequest matches the WaiterPrintedReceiptRequest schema.
type printedRequest struct {
	Number *string `json:"number"`
	Total  *int64  `json:"total"`
	Edited bool    `json:"edited"`
}

// printedAtTable is PUT /tables/{table_id}/printed-receipt: the visit's
// printed receipt, saved as on the visit's path. Its number is trimmed and
// upper-cased; it may be empty when it could not be read.
func (p *Payments) printedAtTable(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathTable(r)
	if err != nil {
		return err
	}
	var body printedRequest
	if err := httpx.DecodeApp(w, r, &body); err != nil {
		return err
	}
	if body.Number == nil || body.Total == nil || *body.Total < 0 {
		return apierr.BadRequest("A printed bill has its number, empty when it could not be read, and its total: 0 or more.")
	}
	number := strings.ToUpper(strings.TrimSpace(*body.Number))
	if utf8.RuneCountInString(number) > maxReceiptNumber {
		return apierr.BadRequest(fmt.Sprintf("A printed bill's number is at most %d characters.", maxReceiptNumber))
	}
	q := paymentsdb.New(p.db)
	t, err := findTable(ctx, q, id)
	if err != nil {
		return err
	}
	if t.VisitID == nil {
		return nothingToPay()
	}
	v, err := q.GetVisit(ctx, *t.VisitID)
	if err != nil {
		return err
	}
	err = p.saveReceipt(ctx, v, receiptSave{number: number, total: *body.Total, edited: body.Edited})
	if errors.Is(err, errNumberUsed) {
		return apierr.Conflict(CodeReceiptUsed, "Another table of the branch has a printed bill with this number.")
	}
	if err != nil {
		return inAppWords(err)
	}
	return httpx.NoContent(w)
}

// clearAtTable is DELETE /tables/{table_id}/printed-receipt: what the
// visit owes follows its items again. A table with none has nothing to
// clear.
func (p *Payments) clearAtTable(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	id, err := pathTable(r)
	if err != nil {
		return err
	}
	q := paymentsdb.New(p.db)
	t, err := findTable(ctx, q, id)
	if err != nil {
		return err
	}
	if t.VisitID != nil {
		v, err := q.GetVisit(ctx, *t.VisitID)
		if err != nil {
			return err
		}
		if err := p.clearReceipt(ctx, v); err != nil && !refusedAs(err, CodeVisitAlreadySettled) {
			return err
		}
	}
	return httpx.NoContent(w)
}

// payTogetherRequest matches the WaiterPayTogetherRequest schema.
type payTogetherRequest struct {
	OtherTableID string `json:"other_table_id"`
}

// openPayee is who pays at a table the caller locked, which must have an
// open visit (not_open).
func openPayee(ctx context.Context, q *paymentsdb.Queries, id uuid.UUID) (payee, error) {
	t, err := q.TableToPay(ctx, id)
	if err != nil {
		return payee{}, err
	}
	if t.VisitID == nil {
		return payee{}, apierr.Conflict(CodeNotOpen, "The table has no bill open.")
	}
	return payeeAt(ctx, q, t)
}

// payTogether is POST /tables/{table_id}/pay-together: the table pays with
// the other, and with every table either already pays with, as one group.
// Neither may have taken a payment (already_paying), and the other must
// owe something (not_open). Groups they had are undone, and the new group
// is made: both audited.
func (p *Payments) payTogether(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	by := actor.Must(ctx).StaffID
	id, err := pathTable(r)
	if err != nil {
		return err
	}
	var body payTogetherRequest
	if err := httpx.DecodeApp(w, r, &body); err != nil {
		return err
	}
	otherID, err := uuid.Parse(body.OtherTableID)
	if err != nil {
		return noTable()
	}
	q := paymentsdb.New(p.db)
	t, err := findTable(ctx, q, id)
	if err != nil {
		return err
	}
	other, err := findTable(ctx, q, otherID)
	if err != nil {
		return err
	}
	if t.ID == other.ID {
		return apierr.Conflict(CodeSameTable, "A table pays with itself already.")
	}
	err = p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		// With both tables locked, neither's group can change.
		if _, err := q.LockTables(ctx, []uuid.UUID{t.ID, other.ID}); err != nil {
			return err
		}
		mine, err := openPayee(ctx, q, t.ID)
		if err != nil {
			return err
		}
		theirs, err := openPayee(ctx, q, other.ID)
		if err != nil {
			return err
		}
		if mine.group != nil && theirs.group != nil && mine.group.ID == theirs.group.ID {
			return apierr.Conflict(CodeSameTable, "The tables already pay together.")
		}
		all := payee{branchID: t.BranchID, visits: slices.Concat(mine.visits, theirs.visits)}
		if err := all.lock(ctx, q); err != nil {
			return err
		}
		due, paidTheirs, err := theirs.owes(ctx, q)
		if err != nil {
			return err
		}
		_, paidMine, err := mine.owes(ctx, q)
		if err != nil {
			return err
		}
		switch {
		case due <= 0:
			return apierr.Conflict(CodeNotOpen, "The other table owes nothing.")
		case paidMine || paidTheirs:
			return apierr.Conflict(CodeAlreadyPaying, "A payment was taken: the tables pay as they are.")
		case len(all.visits) > maxGroup:
			return apierr.Conflict(apierr.CodeConflict, fmt.Sprintf("At most %d tables pay together.", maxGroup))
		}
		for _, pe := range []payee{mine, theirs} {
			if pe.group != nil {
				if err := p.undoGroup(ctx, tx, *pe.group, by); err != nil {
					return err
				}
			}
		}
		_, err = p.makeGroup(ctx, tx, all, by)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}

// undoTogether is DELETE /tables/{table_id}/pay-together: every table of
// the table's group pays alone again, only before the group's first
// payment (already_paying). It is audited. A table that pays alone has
// nothing to undo.
func (p *Payments) undoTogether(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	by := actor.Must(ctx).StaffID
	id, err := pathTable(r)
	if err != nil {
		return err
	}
	if _, err := findTable(ctx, paymentsdb.New(p.db), id); err != nil {
		return err
	}
	err = p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		if _, err := q.LockTables(ctx, []uuid.UUID{id}); err != nil {
			return err
		}
		pe, err := openPayee(ctx, q, id)
		if refusedAs(err, CodeNotOpen) || err == nil && pe.group == nil {
			return nil
		}
		if err != nil {
			return err
		}
		if err := pe.lock(ctx, q); err != nil {
			return err
		}
		paid, err := q.GroupPayments(ctx, pe.group.ID)
		if err != nil {
			return err
		}
		if len(paid) > 0 {
			return apierr.Conflict(CodeAlreadyPaying, "The group has a payment, so it can no longer be undone.")
		}
		if err := p.undoGroup(ctx, tx, *pe.group, by); err != nil {
			return err
		}
		made, err := p.told(ctx, tx, pe, eventBillChanged)
		if err != nil {
			return err
		}
		return p.record(ctx, tx, made)
	})
	if err != nil {
		return err
	}
	return httpx.NoContent(w)
}
