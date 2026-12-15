package app

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/liveboard"
	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/reports"
	"goomcafe.et/server/internal/stock"
	"goomcafe.et/server/internal/system"
)

// The staff pages' Live board (package liveboard) and what it is given.

// liveMoney gives the board what paying says of a visit's bill.
type liveMoney struct{ p *payments.Payments }

func (m liveMoney) Bill(ctx context.Context, tx db.Tx, visit uuid.UUID) (liveboard.Bill, error) {
	b, g, err := m.p.Owed(ctx, tx, visit)
	if err != nil {
		return liveboard.Bill{}, err
	}
	return liveBill(visit, b, g), nil
}

func (m liveMoney) Bills(ctx context.Context, tx db.Tx, visits []uuid.UUID) (map[uuid.UUID]liveboard.Bill, error) {
	bills, groups, err := m.p.OwedMany(ctx, tx, visits)
	if err != nil {
		return nil, err
	}
	out := make(map[uuid.UUID]liveboard.Bill, len(bills))
	for id, b := range bills {
		out[id] = liveBill(id, b, groups[id])
	}
	return out, nil
}

// liveBill is a visit's bill as the board reads it: with its group's
// payments when it pays together.
func liveBill(visit uuid.UUID, b payments.Bill, g *payments.PayGroup) liveboard.Bill {
	out := liveboard.Bill{Items: b.ItemsCents, Discount: b.DiscountCents, Due: b.DueCents, Payments: livePaid(b.Payments)}
	if g != nil {
		// The group's payments pay its visits' own bills in turn.
		left := g.PaidCents
		for _, v := range g.Visits {
			share := min(left, v.DueCents)
			left -= share
			if v.VisitID == visit {
				out.Due = v.DueCents - share
			}
		}
		out.Payments = livePaid(g.Payments)
	}
	return out
}

// liveDays gives the board a branch's days, as reports keeps them.
type liveDays struct{ r *reports.Reports }

func (d liveDays) Days(ctx context.Context, branch uuid.UUID, first, last time.Time) ([]liveboard.Day, error) {
	list, err := d.r.Days(ctx, branch, first, last)
	out := make([]liveboard.Day, len(list))
	for i, x := range list {
		out[i] = liveboard.Day{Date: x.Date, Start: x.Start, End: x.End}
	}
	return out, err
}

func livePaid(list []payments.Payment) []liveboard.Paid {
	out := make([]liveboard.Paid, len(list))
	for i, p := range list {
		out[i] = liveboard.Paid{ID: p.ID, Kind: p.Kind, Amount: p.AmountCents, Sales: p.SalesCents, Bank: p.Bank, At: p.TakenAt}
		if p.Move != nil {
			id := p.Move.PaymentID
			out[i].Moved = &id
		}
	}
	return out
}

// forward runs one of the API's own endpoints for the caller of r, through
// the whole router: the same login, the same checks, the same rules.
func (a *App) forward(r *http.Request, method, path string, body any) error {
	var in io.Reader = http.NoBody
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		in = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(r.Context(), method, "/api/"+system.APIVersion+path, in)
	if err != nil {
		return err
	}
	req.Header = r.Header.Clone()
	req.Header.Del("Content-Length")
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr, req.Host = r.RemoteAddr, r.Host
	rec := &recorder{header: http.Header{}, status: http.StatusOK}
	a.handler.ServeHTTP(rec, req)
	if rec.status < 300 {
		return nil
	}
	var answer struct {
		Code    apierr.Code    `json:"code"`
		Message string         `json:"message"`
		Fields  []apierr.Field `json:"fields"`
		Details map[string]any `json:"details"`
	}
	if err := json.Unmarshal(rec.body.Bytes(), &answer); err != nil || answer.Code == "" {
		return apierr.New(rec.status, apierr.CodeConflict, "The change was refused.")
	}
	e := apierr.New(rec.status, answer.Code, answer.Message)
	if len(answer.Fields) > 0 {
		e = e.WithFields(answer.Fields...)
	}
	if len(answer.Details) > 0 {
		e = e.WithDetails(answer.Details)
	}
	return e
}

// recorder keeps what a forwarded request answered.
type recorder struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (r *recorder) Header() http.Header { return r.header }

func (r *recorder) WriteHeader(status int) {
	if !r.wrote {
		r.status, r.wrote = status, true
	}
}

func (r *recorder) Write(p []byte) (int, error) {
	r.WriteHeader(http.StatusOK)
	return r.body.Write(p)
}

// presence records a waiter coming onto the line or leaving it, as one of
// the pages' own events.
func (a *App) presence(ctx context.Context, staff, branch uuid.UUID, online bool) {
	kind := events.KindOffline
	if online {
		kind = events.KindOnline
	}
	err := a.db.InTx(ctx, func(tx db.Tx) error {
		return a.events.Record(ctx, tx, events.Event{
			Kind: kind, BranchID: branch, To: events.Audience{Waiters: []uuid.UUID{staff}},
		})
	})
	if err != nil && ctx.Err() == nil {
		a.log.Warn("live board: a waiter's presence was not recorded", "err", err)
	}
}

// liveStock gives the night reports the day's stock problems, as package
// stock works them out.
type liveStock struct{ s *stock.Stock }

func (l liveStock) NightStock(ctx context.Context, tx db.Tx, branch uuid.UUID, from, until time.Time) (any, error) {
	return l.s.NightStockOf(ctx, tx, branch, from, until)
}
