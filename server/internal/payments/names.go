package payments

import (
	"context"
	"log/slog"
	"time"

	"goomcafe.et/server/internal/payments/paymentsdb"
)

// KeepNames is how long a payer's name is kept. The bank gives it with a
// checked receipt, and the staff see it on the payment; after that, the
// amount, the time and the bank stay.
const KeepNames = 30 * 24 * time.Hour

// ForgetNamesEvery is how often the job removes the names older than
// KeepNames.
const ForgetNamesEvery = 24 * time.Hour

// ForgetNames removes the payers' names older than KeepNames. A job runs
// it.
func (p *Payments) ForgetNames(ctx context.Context) error {
	n, err := paymentsdb.New(p.db).ForgetPayerNames(ctx, p.now().Add(-KeepNames))
	if err != nil {
		return err
	}
	if n > 0 {
		p.log.LogAttrs(ctx, slog.LevelInfo, "payer names removed", slog.Int64("payments", n))
	}
	return nil
}
