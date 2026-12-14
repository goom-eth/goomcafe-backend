package liveboard

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/liveboard/liveboarddb"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// The owner's audit log as the staff pages tell it (docs/WEB-LIVE-REPORTS.md,
// stage C): the changes the pages show, in their words, each with what it
// is told with. Read from audit_log; nothing new is written.

// AuditLine is one change.
type AuditLine struct {
	ID       uuid.UUID  `json:"id"`
	At       time.Time  `json:"at"`
	ByID     uuid.UUID  `json:"by_id"`
	ByName   string     `json:"by_name"`
	ByRole   string     `json:"by_role"`
	BranchID *uuid.UUID `json:"branch_id"`
	Action   string     `json:"action"`
	// The table, the dish and the other person it is told with, when it
	// has them.
	TableName *string    `json:"table_name"`
	Item      *AuditItem `json:"item"`
	Person    *string    `json:"person"`
	// Amount is the payment moved, or what a table left unpaid. OldAmount
	// is always null: the pages' cash check is gone.
	Amount    *int64  `json:"amount"`
	OldAmount *int64  `json:"old_amount"`
	Why       *string `json:"why"`
	OrderCode *string `json:"order_code"`
	seq       int64
}

// AuditItem names a dish.
type AuditItem struct {
	Name   string `json:"name"`
	NameAm string `json:"name_am"`
}

// AuditPage is one page of changes.
type AuditPage struct {
	Items []AuditLine `json:"items"`
	Next  *string     `json:"next"`
	Count int         `json:"count"`
	All   int         `json:"all"`
}

// auditWords are the pages' words for the actions they show.
var auditWords = map[string]string{
	"payment.moved": "payment_moved", "visit.closed_unpaid": "closed_unpaid",
	"table.waiter_changed": "table_moved", "request.cleared": "alert_cleared",
	"printed_receipt.cleared": "receipt_cleared", "order_item.cancelled": "item_cancelled",
	"bank_accounts.replaced": "account_changed", "staff.created": "person_added",
	"staff.pin_reset": "pin_reset",
}

// auditDetails is what the entries the pages show keep.
type auditDetails struct {
	Amount  *int64          `json:"amount_cents"`
	Due     *int64          `json:"due_cents"`
	Reason  json.RawMessage `json:"reason"`
	SoldOut *struct {
		To bool `json:"to"`
	} `json:"sold_out"`
}

func (b *Board) auditLog(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	query := r.URL.Query()
	var v valid.Fields
	today, _ := b.today()
	first, last := today, today
	for name, into := range map[string]*time.Time{"from": &first, "to": &last} {
		if raw := query.Get(name); raw != "" {
			d, err := time.ParseInLocation(time.DateOnly, raw, clock.CafeZone)
			if err != nil {
				v.Add(name, "invalid", "Must be a date, YYYY-MM-DD.")
				continue
			}
			*into = d.UTC()
		}
	}
	limit := 50
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > pageMost {
			v.Add("limit", "out_of_range", "Must be from 1 to 200.")
		}
		limit = n
	}
	before := int64(-1)
	if raw := query.Get("before"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			v.Add("before", "invalid", "Must be the next of the page before.")
		}
		before = n
	}
	var branch *uuid.UUID
	if raw := query.Get("branch_id"); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil {
			v.Add("branch_id", "invalid", "Must be a branch's ID.")
		}
		branch = &id
	}
	action := query.Get("action")
	if action != "" && action != "sold_out" && action != "back_on" && !knownWord(action) {
		v.Add("action", "invalid", "Must be a change the pages show.")
	}
	person := query.Get("person")
	if err := v.Err(); err != nil {
		return err
	}
	if last.Before(first) || !last.Before(first.AddDate(0, 0, orderDays)) {
		v.Add("to", "out_of_range", "Must be from the day of from to 91 days after it.")
		return v.Err()
	}
	if branch != nil {
		exists, err := liveboarddb.New(b.db).BranchExists(ctx, *branch)
		if err != nil {
			return err
		}
		if !exists {
			return apierr.NotFound("There is no such branch.")
		}
	}

	from, _ := clock.Day(first, 0)
	_, to := clock.Day(last, 0)
	rows, err := liveboarddb.New(b.db).AuditLines(ctx, liveboarddb.AuditLinesParams{FromAt: from, ToAt: to, BranchID: branch})
	if err != nil {
		return err
	}
	out := AuditPage{Items: []AuditLine{}}
	var fits []AuditLine
	for _, row := range rows {
		line, ok := auditLine(row)
		if !ok {
			continue
		}
		out.All++
		if action != "" && line.Action != action || person != "" && line.ByID.String() != person {
			continue
		}
		out.Count++
		if before >= 0 && line.seq >= before {
			continue
		}
		fits = append(fits, line)
	}
	if len(fits) > limit {
		fits = fits[:limit]
		next := strconv.FormatInt(fits[limit-1].seq, 10)
		out.Next = &next
	}
	out.Items = append(out.Items, fits...)
	return httpx.JSON(w, http.StatusOK, out)
}

func knownWord(word string) bool {
	for _, w := range auditWords {
		if w == word {
			return true
		}
	}
	return false
}

// auditLine tells an entry in the pages' words; false for one they do not
// show (a dish changed in another way than sold out).
func auditLine(row liveboarddb.AuditLinesRow) (AuditLine, bool) {
	var d auditDetails
	_ = json.Unmarshal(row.Details, &d)
	line := AuditLine{
		ID: row.ID, At: row.At, ByID: row.StaffID, ByName: row.StaffName, ByRole: row.StaffRole, BranchID: row.BranchID,
		Action: auditWords[row.Action], TableName: some(row.TableName), Person: some(row.Person),
		OrderCode: some(row.OrderCode), seq: row.Seq,
	}
	switch row.Action {
	case "menu_item.sold_out", "menu_item.updated":
		if d.SoldOut == nil {
			return line, false
		}
		line.Action = "back_on"
		if d.SoldOut.To {
			line.Action = "sold_out"
		}
	case "payment.moved":
		line.Amount = d.Amount
	case "visit.closed_unpaid":
		line.Amount = d.Due
	}
	if row.ItemName != "" {
		line.Item = &AuditItem{Name: row.ItemName, NameAm: row.ItemNameAm}
	}
	// A reason is kept as it was typed, or as a change from nothing.
	var why string
	if json.Unmarshal(d.Reason, &why) != nil {
		var change struct {
			To string `json:"to"`
		}
		_ = json.Unmarshal(d.Reason, &change)
		why = change.To
	}
	line.Why = some(why)
	return line, true
}

func some(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
