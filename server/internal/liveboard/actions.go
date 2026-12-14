package liveboard

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/liveboard/liveboarddb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/idem"
	"goomcafe.et/server/internal/platform/valid"
	"goomcafe.et/server/internal/service"
)

// The actions of the Live board. Each goes through the feature that owns
// it; most answer the branch's tables as they are after it.

// CodeNotOpen: the table has no open bill.
const CodeNotOpen apierr.Code = "not_open"

// answerTables answers the branch's tables now.
func (b *Board) answerTables(w http.ResponseWriter, r *http.Request, branch uuid.UUID) error {
	var out []LiveTable
	err := b.read(r.Context(), branch, func(rd *reader) error {
		var err error
		out, _, err = rd.tables(r.Context(), nil)
		return err
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// clear is POST /live/{table_id}/clear: ends the table's third call, as
// POST /requests/{request_id}/clear does.
func (b *Board) clear(w http.ResponseWriter, r *http.Request) error {
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	table, err := b.table(r, branch)
	if err != nil {
		return err
	}
	req, err := liveboarddb.New(b.db).TableAlert(r.Context(), table)
	if db.IsNoRows(err) {
		return apierr.Conflict(apierr.CodeConflict, "The table is not calling a third time.")
	}
	if err != nil {
		return err
	}
	if err := b.forward(r, http.MethodPost, "/requests/"+req.String()+"/clear", nil); err != nil {
		return err
	}
	return b.answerTables(w, r, branch)
}

type waiterBody struct {
	StaffID string `json:"staff_id"`
}

// giveWaiter is PUT /live/{table_id}/waiter: the table goes to another
// waiter for the open shift.
func (b *Board) giveWaiter(w http.ResponseWriter, r *http.Request) error {
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	table, err := b.table(r, branch)
	if err != nil {
		return err
	}
	var body waiterBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	staff := v.ID("staff_id", body.StaffID, "the waiter")
	if err := v.Err(); err != nil {
		return err
	}
	if err := b.rota.GiveTable(r.Context(), branch, table, staff); err != nil {
		return err
	}
	return b.answerTables(w, r, branch)
}

type orderBody struct {
	Lines []struct {
		ItemID    string   `json:"item_id"`
		SizeID    *string  `json:"size_id"`
		OptionIDs []string `json:"option_ids"`
		Qty       int64    `json:"qty"`
	} `json:"lines"`
}

// addOrder is POST /live/{table_id}/orders: an order put in for the guests,
// confirmed at once in the caller's name and priced by the server, as the
// waiter app's order by mouth. An Idempotency-Key makes a retry the same
// order.
func (b *Board) addOrder(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	a := actor.Must(ctx)
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	table, err := b.table(r, branch)
	if err != nil {
		return err
	}
	key, err := idem.Key(r)
	if err != nil {
		return err
	}
	var body orderBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	lines := make([]service.NewLine, len(body.Lines))
	for i, l := range body.Lines {
		field := fmt.Sprintf("lines.%d.", i)
		lines[i] = service.NewLine{Item: v.ID(field+"item_id", l.ItemID, "the dish"), Quantity: int32(min(max(l.Qty, 0), 1000))}
		if l.SizeID != nil {
			size := v.ID(field+"size_id", *l.SizeID, "the size")
			lines[i].Size = &size
		}
		for j, o := range l.OptionIDs {
			lines[i].Options = append(lines[i].Options, v.ID(fmt.Sprintf("%soption_ids.%d", field, j), o, "the option"))
		}
	}
	if err := v.Err(); err != nil {
		return err
	}
	client := uuid.New()
	if key != "" {
		client = idem.ID(a.StaffID, key)
	}
	if err := b.orders.AddForTable(ctx, a.StaffID, table, client, lines); err != nil {
		// Live service names a line "items.{i}"; the pages send "lines".
		var e *apierr.Error
		if errors.As(err, &e) && len(e.Fields) > 0 {
			fields := slices.Clone(e.Fields)
			for i := range fields {
				fields[i].Field = strings.Replace(fields[i].Field, "items.", "lines.", 1)
			}
			return apierr.Validation(fields...)
		}
		return err
	}
	return b.answerTables(w, r, branch)
}

type joinBody struct {
	TableID string `json:"table_id"`
}

// join is POST /live/{table_id}/join: the two tables pay one bill, as the
// waiter app's POST /tables/{table_id}/pay-together.
func (b *Board) join(w http.ResponseWriter, r *http.Request) error {
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	table, err := b.table(r, branch)
	if err != nil {
		return err
	}
	var body joinBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	other := v.ID("table_id", body.TableID, "the other table")
	if err := v.Err(); err != nil {
		return err
	}
	err = b.forward(r, http.MethodPost, "/tables/"+table.String()+"/pay-together", map[string]string{"other_table_id": other.String()})
	if err != nil {
		return err
	}
	return b.answerTables(w, r, branch)
}

// separate is DELETE /live/{table_id}/join: the table pays alone again.
func (b *Board) separate(w http.ResponseWriter, r *http.Request) error {
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	table, err := b.table(r, branch)
	if err != nil {
		return err
	}
	if err := b.forward(r, http.MethodDelete, "/tables/"+table.String()+"/pay-together", nil); err != nil {
		return err
	}
	return b.answerTables(w, r, branch)
}

type moveBody struct {
	To    string `json:"to"`
	Lines []struct {
		OrderID string `json:"order_id"`
		Line    int    `json:"line"`
		Qty     int64  `json:"qty"`
	} `json:"lines"`
}

// moveItems is POST /live/{table_id}/move-items.
func (b *Board) moveItems(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	table, err := b.table(r, branch)
	if err != nil {
		return err
	}
	var body moveBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	to := v.ID("to", body.To, "the other table")
	moves := make([]service.Moved, len(body.Lines))
	for i, l := range body.Lines {
		moves[i] = service.Moved{
			Order: v.ID(fmt.Sprintf("lines.%d.order_id", i), l.OrderID, "the order"),
			Line:  l.Line, Quantity: int32(min(max(l.Qty, 0), 1000)),
		}
	}
	if err := v.Err(); err != nil {
		return err
	}
	if err := b.orders.MoveItems(ctx, actor.Must(ctx).StaffID, table, to, moves); err != nil {
		return err
	}
	return b.answerTables(w, r, branch)
}

type paymentMoveBody struct {
	To     string `json:"to"`
	Reason string `json:"reason"`
}

// movePayment is POST /live/payments/{payment_id}/move: the payment goes
// to the open bill of the table `to`, as POST /payments/{payment_id}/move.
// It answers the record saved.
func (b *Board) movePayment(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	payment, err := access.PathID(r, "payment_id")
	if err != nil {
		return err
	}
	q := liveboarddb.New(b.db)
	pay, err := q.PaymentBranch(ctx, payment)
	if db.IsNoRows(err) || err == nil && pay.BranchID != branch {
		return apierr.NotFound("There is no such payment in this branch.")
	}
	if err != nil {
		return err
	}
	var body paymentMoveBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	var v valid.Fields
	toTable := v.ID("to", body.To, "the table it goes to")
	if err := v.Err(); err != nil {
		return err
	}
	t, err := q.TableBranch(ctx, toTable)
	if db.IsNoRows(err) || err == nil && (t.BranchID != branch || !t.Active) {
		return apierr.Validation(apierr.Field{Field: "to", Code: "not_found", Message: "There is no such table in this branch."})
	}
	if err != nil {
		return err
	}
	visit, err := q.TableVisitAt(ctx, toTable)
	if db.IsNoRows(err) {
		return apierr.Conflict(CodeNotOpen, "That table has no bill to take the payment.")
	}
	if err != nil {
		return err
	}
	err = b.forward(r, http.MethodPost, "/payments/"+payment.String()+"/move", map[string]string{
		"to_visit_id": visit.String(), "reason": body.Reason,
	})
	if err != nil {
		return err
	}
	return b.answerRecord(w, r, branch, func(rec Record) bool {
		return rec.Kind == "payment_moved" && rec.PaymentID != nil && *rec.PaymentID == payment
	})
}

type unpaidBody struct {
	Reason string `json:"reason"`
}

// closeUnpaid is POST /live/{table_id}/close-unpaid: the guests left without
// paying, as POST /visits/{visit_id}/close-unpaid for the table's open
// visit. It answers the record saved.
func (b *Board) closeUnpaid(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	branch, err := b.branch(r)
	if err != nil {
		return err
	}
	table, err := b.table(r, branch)
	if err != nil {
		return err
	}
	var body unpaidBody
	if err := httpx.DecodeJSON(w, r, &body); err != nil {
		return err
	}
	rows, _, err := b.tablesOf(r, branch, table)
	if err != nil {
		return err
	}
	if len(rows) == 0 || !rows[0].Open {
		return apierr.Conflict(CodeNotOpen, "The table has no open bill.")
	}
	visit, err := liveboarddb.New(b.db).TableVisitAt(ctx, table)
	if err != nil {
		return err
	}
	if err := b.forward(r, http.MethodPost, "/visits/"+visit.String()+"/close-unpaid", map[string]string{"reason": body.Reason}); err != nil {
		return err
	}
	return b.answerRecord(w, r, branch, func(rec Record) bool {
		return rec.Kind == "closed_unpaid" && rec.TableID == table
	})
}

func (b *Board) tablesOf(r *http.Request, branch, table uuid.UUID) ([]LiveTable, []uuid.UUID, error) {
	var out []LiveTable
	var gone []uuid.UUID
	err := b.read(r.Context(), branch, func(rd *reader) error {
		var err error
		out, gone, err = rd.tables(r.Context(), []uuid.UUID{table})
		return err
	})
	return out, gone, err
}

// answerRecord answers the newest money record of today that matches.
func (b *Board) answerRecord(w http.ResponseWriter, r *http.Request, branch uuid.UUID, match func(Record) bool) error {
	var out *Record
	err := b.read(r.Context(), branch, func(rd *reader) error {
		m, err := rd.money(r.Context(), []uuid.UUID{}, true)
		if err != nil {
			return err
		}
		for _, rec := range m.Records {
			if match(rec) {
				out = &rec
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	if out == nil {
		return apierr.NotFound("The record was not found.")
	}
	return httpx.JSON(w, http.StatusOK, out)
}
