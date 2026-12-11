package payments

import (
	"cmp"
	"context"
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// Paying by hand: cash, with the amount the waiter received, or "paid, not
// checked", naming the bank the guest says they paid from. Either is split
// like a bank-checked payment (point 19, as suggested), and is kept as what
// it is: never counted or shown as bank-checked.

const (
	kindCash       = "cash"
	kindNotChecked = "not_checked"
)

// paymentCreate matches the PaymentCreate schema.
type paymentCreate struct {
	ClientID    string `json:"client_id"`
	Kind        string `json:"kind"`
	AmountCents int64  `json:"amount_cents"`
	Bank        string `json:"bank"`
}

// PaymentAnswer matches the PaymentAnswer schema.
type PaymentAnswer struct {
	Payment  Payment `json:"payment"`
	DueCents int64   `json:"due_cents"`
	Settled  bool    `json:"settled"`
}

// payByHand is POST /visits/{visit_id}/payments, and the same for a pay
// group: find reads the payee.
func (p *Payments) payByHand(find finder) httpx.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) error {
		var body paymentCreate
		if err := httpx.DecodeJSON(w, r, &body); err != nil {
			return err
		}
		client, err := body.read()
		if err != nil {
			return err
		}
		ctx := r.Context()
		q := paymentsdb.New(p.db)
		pe, err := find(ctx, q, r)
		if err != nil {
			return err
		}
		if body.Kind == kindNotChecked {
			if err := (aCheck{bank: body.Bank}).checkBanks(ctx, q, pe.branchID); err != nil {
				return err
			}
		}
		row, again, err := p.byHand(ctx, pe, body.Kind, body.AmountCents, body.Bank, client, false)
		if err != nil {
			return err
		}
		status := http.StatusCreated
		if again {
			status = http.StatusOK
		}
		due, settled, err := p.left(ctx, row.VisitID, row.PayGroupID)
		if err != nil {
			return err
		}
		return httpx.JSON(w, status, PaymentAnswer{Payment: payment(row), DueCents: due, Settled: settled})
	}
}

// read checks a payment by hand, and returns its client_id.
func (body paymentCreate) read() (uuid.UUID, error) {
	var v valid.Fields
	client := v.ID("client_id", body.ClientID, "the payment, made by the phone")
	switch body.Kind {
	case kindCash:
		if body.Bank != "" {
			v.Add("bank", "invalid", "Cash has no bank.")
		}
	case kindNotChecked:
		if body.Bank == "" {
			v.Add("bank", "required", `"Paid, not checked" names the bank the guest paid into.`)
		}
	default:
		v.Add("kind", "invalid", "Must be cash or not_checked.")
	}
	if body.AmountCents < 1 {
		v.Add("amount_cents", "out_of_range", "What was received, in cents: at least 1.")
	}
	return client, v.Err()
}

// byHand takes a payment by hand, for the payee, and returns it; again is
// true when the caller's client_id had made it already. With owing, a payee
// that owes nothing is refused (nothing_to_pay), as the waiter app's
// contract has it.
func (p *Payments) byHand(ctx context.Context, pe payee, kind string, amount int64, bank string, client uuid.UUID, owing bool) (row paymentsdb.Payment, again bool, err error) {
	by := actor.Must(ctx).StaffID
	err = p.db.InTx(ctx, func(tx db.Tx) error {
		q := paymentsdb.New(tx)
		if err := pe.lock(ctx, q); err != nil {
			return err
		}
		// The same payment again: the first one. It is looked for with the
		// tables locked, so that two sends of one payment cannot both save.
		var err error
		switch row, err = q.PaymentByClient(ctx, paymentsdb.PaymentByClientParams{TakenBy: by, ClientID: client}); {
		case err == nil:
			again = true
			return nil
		case !db.IsNoRows(err):
			return err
		}
		if err := pe.refusal(ctx, q); err != nil {
			return err
		}
		if owing {
			if due, _, err := pe.owes(ctx, q); err != nil || due <= 0 {
				return cmp.Or(err, nothingToPay())
			}
		}
		pay, made, err := p.take(ctx, tx, pe, paymentsdb.AddPaymentParams{
			ID: uuid.New(), BranchID: pe.branchID, Kind: kind, ClientID: &client,
			AmountCents: amount, Bank: orNil(bank), TakenBy: by, TakenAt: p.now(),
		}, eventPaymentMade)
		if err != nil {
			return err
		}
		row = pay
		return p.record(ctx, tx, made)
	})
	return row, again, err
}
