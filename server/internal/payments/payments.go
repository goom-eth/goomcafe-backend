// Package payments is paying for a visit: its bill, worked out and never
// stored, and the payments that settle it (phase B4).
//
//	GET  /api/v1/visits/{visit_id}/bill              staff     what the table owes, and how
//	POST /api/v1/visits/{visit_id}/checks            staff     pay with a bank receipt, checked through Goom Verify
//	POST /api/v1/visits/{visit_id}/payments          staff     pay in cash, or as "paid, not checked"
//	PUT  /api/v1/visits/{visit_id}/printed-receipt   staff     the till's receipt, whose total wins
//	POST /api/v1/visits/{visit_id}/discounts         staff     a manager's discount, approved on a waiter's screen
//	POST /api/v1/visits/{visit_id}/close-unpaid      manager   the guests left without paying
//	POST /api/v1/payments/{payment_id}/move          manager   a payment taken on the wrong table
//	POST /api/v1/pay-groups                          staff     tables that pay together
//	GET  /api/v1/pay-groups/{pay_group_id}           staff     what they owe together
//	POST /api/v1/pay-groups/{pay_group_id}/undo      staff     they pay alone again
//	POST /api/v1/pay-groups/{pay_group_id}/checks    staff     pay a group with a bank receipt
//	POST /api/v1/pay-groups/{pay_group_id}/payments  staff     pay a group in cash, or as "paid, not checked"
//	GET  /api/v1/me/day                              staff     my sales and my tips in the shift
//	GET  /api/v1/guest/bill                          guest     the bill, on the guest's phone
//
// What holds, whatever the order of the requests:
//
//   - A payment's amount is its sales part, its rounding and its tip
//     (package money, and a constraint). A payment is never changed.
//   - A receipt pays once in the whole cafe (used_receipts). Of two checks
//     of one receipt at the same moment, one pays; the other is told it is
//     already used.
//   - A payment locks its table first, as every change of live service
//     does, so that the payments and the orders of a table follow each
//     other, and what is due is worked out from what is there.
//   - At 0 the visit is settled, in the transaction of the payment that
//     brought it there, by that payment's taker (Service.Settle).
//   - The same client_id from the same person is one payment.
//   - A payment moves once, by two rows that point at it.
//   - A payment pays a visit alone or a pay group (payee.go). A visit in an
//     open group is paid only through the group. Several tables are locked
//     in the order of their IDs.
//
// A check answers 200 with what Goom Verify found, and only `verified`
// changes anything (point 20). Goom Verify is asked outside any
// transaction, so that no lock waits on a bank.
package payments

import (
	"context"
	"log/slog"
	"net/http"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/goomverify"
	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/ratelimit"
)

// The error codes of this package. They are in the API contract.
const (
	CodeVisitAlreadySettled      apierr.Code = "visit_already_settled"
	CodeReceiptNumberAlreadyUsed apierr.Code = "receipt_number_already_used"
	CodeVisitInPayGroup          apierr.Code = "visit_in_pay_group"
	CodePayGroupAlreadyPaid      apierr.Code = "pay_group_already_paid"
	// CodeVisitNotOpen answers a guest's phone that sees no visit. Package
	// service answers it too: the contract has one list of codes.
	CodeVisitNotOpen apierr.Code = "visit_not_open"
	// CodeAlreadyPaid answers a discount or a printed receipt that would take
	// the bill below what is paid already. Package service answers it too,
	// for a cancel or a line's change.
	CodeAlreadyPaid apierr.Code = "already_paid"
)

// The kinds of events of this package, as the contract lists them.
const (
	eventPaymentMade  = "payment.made"
	eventPaymentMoved = "payment.moved"
	eventBillChanged  = "bill.changed"
)

// The audit actions of this package, as the contract lists them.
const (
	actionReceiptSaved   = "printed_receipt.saved"
	actionReceiptCleared = "printed_receipt.cleared"
	actionDiscount       = "discount.given"
	actionUnpaid         = "visit.closed_unpaid"
	actionMoved          = "payment.moved"
	actionGroupMade      = "pay_group.made"
	actionGroupUndone    = "pay_group.undone"

	thingVisit    = "visit"
	thingDiscount = "discount"
	thingPayment  = "payment"
	thingPayGroup = "pay_group"
)

// maxReason is the longest reason of a discount, a move or a visit closed
// unpaid.
const maxReason = 200

// The results of a check that are the cafe's own; the others are Goom
// Verify's (goomverify.Result).
const (
	resultAlreadyUsed = "already_used"
	resultChecksOff   = "checks_off"
	resultOverLimit   = "over_limit"
	resultUnreachable = "unreachable"
)

// The kinds of payment, and the visit's states, as the database and the
// contract name them.
const (
	kindBankChecked = "bank_checked"

	visitOpen    = "open"
	visitBill    = "bill"
	visitSettled = "settled"

	groupOpen         = "open"
	groupSettled      = "settled"
	groupClosedUnpaid = "closed_unpaid"
	groupUndone       = "undone"
)

// A waiter's checks are limited, so that one phone cannot use up the
// cafe's hourly allowance at Goom Verify: a few in a row, after "try
// again", then four a minute.
const (
	checksPerMinute = 4
	checksBurst     = 6
)

// Service is what paying needs of live service, which owns the tables'
// visits and their requests. app gives it *service.Service.
type Service interface {
	// Audience is who is told of a change of the visit at the table.
	Audience(ctx context.Context, tx db.Tx, table, visit uuid.UUID) (events.Audience, error)
	// Answered ends the calls of a table where a waiter took a payment, and
	// returns their events.
	Answered(ctx context.Context, tx db.Tx, table uuid.UUID) ([]events.Event, error)
	// Settle closes a visit that owes nothing, paid by by, and returns its
	// events, for the caller to record last.
	Settle(ctx context.Context, tx db.Tx, visit, by uuid.UUID) ([]events.Event, error)
	// CloseUnpaid closes a visit whose guests left without paying, by a
	// manager, and returns its events.
	CloseUnpaid(ctx context.Context, tx db.Tx, visit, by uuid.UUID) ([]events.Event, error)
	// Reopen opens a settled visit again, at the bill stage, and returns
	// its events. The table has no other visit open.
	Reopen(ctx context.Context, tx db.Tx, visit uuid.UUID) ([]events.Event, error)
}

// Approver checks a manager's code and PIN, typed on a waiter's screen to
// approve there, and returns the manager: 403 approval_invalid when they do
// not approve, 429 when there were too many wrong ones. app gives it
// *auth.Service, which limits them with the logins.
type Approver interface {
	Approve(r *http.Request, branch uuid.UUID, code, pin string) (uuid.UUID, error)
}

// Payments serves paying.
type Payments struct {
	db       *db.DB
	audit    *audit.Log
	events   *events.Log
	service  Service
	approver Approver
	gv       *goomverify.Client
	log      *slog.Logger
	clock    clock.Clock
	// perWaiter limits each person's checks.
	perWaiter *ratelimit.Limiter
}

// New returns paying. gv is Goom Verify, or nil when the server has no
// address for it: every check then answers checks_off. c may be nil for
// the system clock.
func New(database *db.DB, log *audit.Log, ev *events.Log, svc Service, approver Approver, gv *goomverify.Client, logger *slog.Logger, c clock.Clock) *Payments {
	if c == nil {
		c = clock.System()
	}
	return &Payments{
		db: database, audit: log, events: ev, service: svc, approver: approver, gv: gv, log: logger, clock: c,
		perWaiter: ratelimit.NewLimiter(c, checksPerMinute, checksBurst),
	}
}

// Register adds the routes.
func (p *Payments) Register(api *access.Router) {
	api.Get(access.Staff, "/visits/{visit_id}/bill", p.getBill)
	api.Post(access.Staff, "/visits/{visit_id}/checks", p.check(visitPayee))
	api.Post(access.Staff, "/visits/{visit_id}/payments", p.payByHand(visitPayee))
	api.Put(access.Staff, "/visits/{visit_id}/printed-receipt", p.savePrintedReceipt)
	api.Post(access.Staff, "/visits/{visit_id}/discounts", p.giveDiscount)
	api.Post(access.Manager, "/visits/{visit_id}/close-unpaid", p.closeUnpaid)
	api.Post(access.Manager, "/payments/{payment_id}/move", p.movePayment)
	api.Post(access.Staff, "/pay-groups", p.makePayGroup)
	api.Get(access.Staff, "/pay-groups/{pay_group_id}", p.getPayGroup)
	api.Post(access.Staff, "/pay-groups/{pay_group_id}/undo", p.undoPayGroup)
	api.Post(access.Staff, "/pay-groups/{pay_group_id}/checks", p.check(groupPayee))
	api.Post(access.Staff, "/pay-groups/{pay_group_id}/payments", p.payByHand(groupPayee))
	api.Get(access.Guest, "/guest/bill", p.guestBill)
	api.Get(access.Staff, "/me/day", p.myDay)
	api.Get(access.Staff, "/me/payments", p.myPayments)
	p.registerByTable(api)
}

// now is the clock's time, as the database keeps it: to the microsecond, so
// that what is answered and what is read back later are the same.
func (p *Payments) now() time.Time { return p.clock.Now().Truncate(time.Microsecond) }

// Payment matches the Payment schema in contract/openapi.yaml.
type Payment struct {
	ID            uuid.UUID  `json:"id"`
	VisitID       *uuid.UUID `json:"visit_id"`
	PayGroupID    *uuid.UUID `json:"pay_group_id"`
	Kind          string     `json:"kind"`
	AmountCents   int64      `json:"amount_cents"`
	SalesCents    int64      `json:"sales_cents"`
	RoundingCents int64      `json:"rounding_cents"`
	TipCents      int64      `json:"tip_cents"`
	Bank          *string    `json:"bank"`
	IntoBank      *string    `json:"into_bank"`
	Reference     *string    `json:"reference"`
	PaidAt        *time.Time `json:"paid_at"`
	PayerName     *string    `json:"payer_name"`
	TakenBy       uuid.UUID  `json:"taken_by"`
	TakenAt       time.Time  `json:"taken_at"`
	Move          *MoveInfo  `json:"move"`
}

// MoveInfo matches the PaymentMoveInfo schema: on the two rows of a move.
type MoveInfo struct {
	PaymentID uuid.UUID `json:"payment_id"`
	By        uuid.UUID `json:"by"`
	At        time.Time `json:"at"`
	Reason    string    `json:"reason"`
}

func payment(row paymentsdb.Payment) Payment {
	out := Payment{
		ID: row.ID, VisitID: row.VisitID, PayGroupID: row.PayGroupID, Kind: row.Kind,
		AmountCents: row.AmountCents, SalesCents: row.SalesCents, RoundingCents: row.RoundingCents, TipCents: row.TipCents,
		Bank: row.Bank, IntoBank: row.IntoBank, Reference: row.Reference, PaidAt: row.PaidAt, PayerName: row.PayerName,
		TakenBy: row.TakenBy, TakenAt: row.TakenAt,
	}
	if row.MovedPaymentID != nil {
		out.Move = &MoveInfo{PaymentID: *row.MovedPaymentID, By: *row.MovedBy, At: *row.MovedAt, Reason: *row.MoveReason}
	}
	return out
}

// Bill matches the Bill schema.
type Bill struct {
	VisitID           uuid.UUID       `json:"visit_id"`
	TableID           uuid.UUID       `json:"table_id"`
	TableNumber       int32           `json:"table_number"`
	State             string          `json:"state"`
	PayGroupID        *uuid.UUID      `json:"pay_group_id"`
	ItemsCents        int64           `json:"items_cents"`
	Discounts         []Discount      `json:"discounts"`
	DiscountCents     int64           `json:"discount_cents"`
	PrintedReceipt    *PrintedReceipt `json:"printed_receipt"`
	AfterReceiptCents int64           `json:"after_receipt_cents"`
	BilledCents       int64           `json:"billed_cents"`
	VATCents          int64           `json:"vat_cents"`
	Payments          []Payment       `json:"payments"`
	PaidCents         int64           `json:"paid_cents"`
	DueCents          int64           `json:"due_cents"`
}

// Discount matches the Discount schema.
type Discount struct {
	ID          uuid.UUID  `json:"id"`
	OrderItemID *uuid.UUID `json:"order_item_id"`
	AmountCents int64      `json:"amount_cents"`
	Percent     *int32     `json:"percent"`
	Reason      string     `json:"reason"`
	GivenBy     uuid.UUID  `json:"given_by"`
	GivenAt     time.Time  `json:"given_at"`
}

// PrintedReceipt matches the PrintedReceipt schema.
type PrintedReceipt struct {
	Number          string    `json:"number"`
	TotalCents      int64     `json:"total_cents"`
	ReadTotalCents  *int64    `json:"read_total_cents"`
	Edited          bool      `json:"edited"`
	OrderCents      int64     `json:"order_cents"`
	DifferenceCents int64     `json:"difference_cents"`
	SavedBy         uuid.UUID `json:"saved_by"`
	SavedAt         time.Time `json:"saved_at"`
}

// CheckAnswer matches the CheckAnswer schema.
type CheckAnswer struct {
	Result            string       `json:"result"`
	Payment           *Payment     `json:"payment"`
	DueCents          int64        `json:"due_cents"`
	Settled           bool         `json:"settled"`
	AlreadyUsed       *AlreadyUsed `json:"already_used"`
	PaidAt            *time.Time   `json:"paid_at"`
	LandedBank        *string      `json:"landed_bank"`
	Message           *string      `json:"message"`
	RetryAfterSeconds *int         `json:"retry_after_seconds"`
}

// AlreadyUsed matches the AlreadyUsed schema: where a receipt paid.
type AlreadyUsed struct {
	At          time.Time `json:"at"`
	TableNumber int32     `json:"table_number"`
	BranchName  string    `json:"branch_name"`
	// Where, for the waiter app, which names a table of its own branch.
	branchID  uuid.UUID
	tableName string
}
