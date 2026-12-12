package audit

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit/auditdb"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// Reading the log:
//
//	GET /api/v1/audit-log                        owner    the whole cafe
//	GET /api/v1/branches/{branch_id}/audit-log   manager  one branch
//
// Both answer newest first, in pages. A page's "next" is sent back as
// "before" for the entries before it. Pages follow the order the entries
// were written in, so an entry written while somebody reads never makes a
// page repeat or skip one.
//
// Both are filtered (GOO-134) by person, day and action, and the whole
// log by branch too. The days are midnight to midnight in Addis: the log
// is a record, not a report, and does not follow a branch's closing time.

// The page sizes of the contract.
const (
	DefaultPage = 50
	MaxPage     = 200
)

// Register adds the routes that read the log.
func Register(api *access.Router, database *db.DB) {
	r := &reader{q: auditdb.New(database)}
	api.Get(access.Owner, "/audit-log", r.listAll)
	api.Get(access.Manager, "/branches/{branch_id}/audit-log", r.listBranch)
}

type reader struct {
	q *auditdb.Queries
}

// AuditEntry matches the AuditEntry schema in contract/openapi.yaml.
type AuditEntry struct {
	ID        uuid.UUID       `json:"id"`
	At        time.Time       `json:"at"`
	StaffID   uuid.UUID       `json:"staff_id"`
	StaffName string          `json:"staff_name"`
	StaffRole actor.Role      `json:"staff_role"`
	BranchID  *uuid.UUID      `json:"branch_id"`
	Action    string          `json:"action"`
	ThingType string          `json:"thing_type"`
	ThingID   *uuid.UUID      `json:"thing_id"`
	Details   json.RawMessage `json:"details"`
}

// Page matches the AuditLog schema in the contract.
type Page struct {
	Entries []AuditEntry `json:"entries"`
	Next    *string      `json:"next"`
}

func (r *reader) listAll(w http.ResponseWriter, req *http.Request) error {
	p, limit, err := filtersOf(req, true)
	if err != nil {
		return err
	}
	return r.answer(w, req, p, limit)
}

// listBranch answers with one branch's log. A manager reads his own branch;
// another one answers not_found. Changes that belong to the whole cafe are
// not in it.
func (r *reader) listBranch(w http.ResponseWriter, req *http.Request) error {
	branch, err := access.PathID(req, "branch_id")
	if err != nil {
		return err
	}
	ctx := req.Context()
	if err := access.RequireBranch(ctx, branch); err != nil {
		return err
	}
	// A manager's own branch exists; the owner may have typed any ID.
	if exists, err := r.q.BranchExists(ctx, branch); err != nil {
		return err
	} else if !exists {
		return apierr.NotFound("There is no such branch.")
	}

	p, limit, err := filtersOf(req, false)
	if err != nil {
		return err
	}
	p.BranchID = &branch
	return r.answer(w, req, p, limit)
}

func (r *reader) answer(w http.ResponseWriter, req *http.Request, p auditdb.ListEntriesParams, limit int32) error {
	p.MaxRows = limit + 1
	rows, err := r.q.ListEntries(req.Context(), p)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, pageFrom(rows, limit))
}

// actionFilter is the contract's form of the action filter: an action
// ("menu_item.updated"), or a kind of them ("menu_item").
var actionFilter = regexp.MustCompile(`^[a-z_]+(\.[a-z_]+)?$`)

// filtersOf reads the page and the filters from the query: "before",
// "limit", "staff_id", "from", "to", "action", and "branch_id" when
// withBranch.
func filtersOf(req *http.Request, withBranch bool) (auditdb.ListEntriesParams, int32, error) {
	var v valid.Fields
	before, limit := pageOf(req, &v)
	query := req.URL.Query()
	p := auditdb.ListEntriesParams{Before: before}

	ids := map[string]**uuid.UUID{"staff_id": &p.StaffID}
	if withBranch {
		ids["branch_id"] = &p.BranchID
	}
	for name, dst := range ids {
		if raw := query.Get(name); raw != "" {
			id, err := uuid.Parse(raw)
			if err != nil || len(raw) != 36 {
				v.Add(name, "invalid", "Must be an ID.")
				continue
			}
			*dst = &id
		}
	}

	var from, to *time.Time
	for name, dst := range map[string]**time.Time{"from": &from, "to": &to} {
		if raw := query.Get(name); raw != "" {
			d, err := time.ParseInLocation(time.DateOnly, raw, clock.CafeZone)
			if err != nil {
				v.Add(name, "invalid", "Must be a date, YYYY-MM-DD.")
				continue
			}
			*dst = &d
		}
	}
	if from != nil {
		p.Since = from
	}
	if to != nil {
		end := to.AddDate(0, 0, 1)
		p.Until = &end
		if from != nil && to.Before(*from) {
			v.Add("to", "out_of_range", "Must be the day of from or after it.")
		}
	}

	if raw := query.Get("action"); raw != "" {
		switch {
		case len(raw) > 80 || !actionFilter.MatchString(raw):
			v.Add("action", "invalid", `Must be an action, "menu_item.updated", or a kind of them, "menu_item".`)
		case strings.Contains(raw, "."):
			p.Action = &raw
		default:
			p.Kind = &raw
		}
	}
	return p, limit, v.Err()
}

// pageOf reads "before" and "limit" from the query, into v's problems.
// Left out, they mean the newest entries and DefaultPage of them.
func pageOf(req *http.Request, v *valid.Fields) (before int64, limit int32) {
	query := req.URL.Query()

	limit = DefaultPage
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 32)
		if err != nil || n < 1 || n > MaxPage {
			v.Add("limit", "out_of_range", "Must be a whole number from 1 to 200.")
		}
		limit = int32(n)
	}

	before = math.MaxInt64
	if raw := query.Get("before"); raw != "" {
		seq, ok := parseCursor(raw)
		if !ok {
			v.Add("before", "invalid", `Send back the "next" of the page before, as it came.`)
		}
		before = seq
	}
	return before, limit
}

// pageFrom turns up to limit+1 rows into a page: the extra row, when there
// is one, says only that a next page exists.
func pageFrom(rows []auditdb.AuditLog, limit int32) Page {
	page := Page{Entries: make([]AuditEntry, 0, min(len(rows), int(limit)))}
	for i, row := range rows {
		if i == int(limit) {
			next := cursor(*rows[i-1].Seq)
			page.Next = &next
			break
		}
		page.Entries = append(page.Entries, AuditEntry{
			ID:        row.ID,
			At:        row.At,
			StaffID:   row.StaffID,
			StaffName: row.StaffName,
			StaffRole: actor.Role(row.StaffRole),
			BranchID:  row.BranchID,
			Action:    row.Action,
			ThingType: row.ThingType,
			ThingID:   row.ThingID,
			Details:   json.RawMessage(row.Details),
		})
	}
	return page
}

// A cursor is the number of the last entry of a page. It is wrapped so that
// screens treat it as the opaque text the contract says it is, and do not
// build their own.
const cursorPrefix = "a1."

func cursor(seq int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(cursorPrefix + strconv.FormatInt(seq, 10)))
}

func parseCursor(s string) (int64, bool) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || len(raw) <= len(cursorPrefix) || string(raw[:len(cursorPrefix)]) != cursorPrefix {
		return 0, false
	}
	seq, err := strconv.ParseInt(string(raw[len(cursorPrefix):]), 10, 64)
	if err != nil || seq < 1 {
		return 0, false
	}
	return seq, true
}
