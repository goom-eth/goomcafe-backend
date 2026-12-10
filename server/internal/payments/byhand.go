package payments

import (
	"net/http"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/payments/paymentsdb"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// Paying by hand: cash, with the amount the waiter received, or "paid, not
// checked", naming the bank the guest says they paid into. Either is split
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
		return p.byHandFor(w, r, pe, body, client)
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

// byHandFor takes a payment by hand, for the payee.
func (p *Payments) byHandFor(w http.ResponseWriter, r *http.Request, pe payee, body paymentCreate, client uuid.UUID) error {
	ctx := r.Context()
	by := actor.Must(ctx).StaffID
	var row paymentsdb.Payment
	again := false
	err := p.db.InTx(ctx, func(tx db.Tx) error {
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
		pay, made, err := p.take(ctx, tx, pe, paymentsdb.AddPaymentParams{
			ID: uuid.New(), BranchID: pe.branchID, Kind: body.Kind, ClientID: &client,
			AmountCents: body.AmountCents, Bank: orNil(body.Bank), TakenBy: by, TakenAt: p.now(),
		}, eventPaymentMade)
		if err != nil {
			return err
		}
		row = pay
		return p.record(ctx, tx, made)
	})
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
