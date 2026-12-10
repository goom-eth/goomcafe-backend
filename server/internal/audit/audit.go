// Package audit is the record of who changed what, and when.
//
// Every change a manager or the owner makes through the API writes one
// entry, inside the transaction of the change itself:
//
//	err := database.InTx(ctx, func(tx db.Tx) error {
//	    b, err := cafedb.New(tx).UpdateBranch(ctx, …)
//	    if err != nil {
//	        return err
//	    }
//	    return h.audit.Record(ctx, tx, audit.Entry{
//	        Action:    "branch.updated",
//	        ThingType: "branch",
//	        ThingID:   b.ID,
//	        BranchID:  b.ID,
//	        Details:   audit.Details{}.Change("name", old.Name, b.Name),
//	    })
//	})
//
// The change and its entry are committed together or not at all
// (docs/BACKEND-PLAN.md, section 3.3, rule 3). Record takes a transaction,
// not the database, so that an entry cannot be written beside the change by
// mistake.
//
// The log is only added to: the database refuses to change or delete an
// entry (migrations/00005_audit_log.sql). The owner reads all of it, and a
// manager his own branch's part, through the routes in read.go.
//
// Every feature imports this package, the one exception to "features do not
// import each other" (ARCHITECTURE.md, section 2.1). It must therefore never
// import a feature, nor hold any feature's rules.
package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"strings"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit/auditdb"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
)

// ThingCafe is the thing type of the cafe's own settings: the one thing
// that has no ID, because there is one of it.
const ThingCafe = "cafe"

// Entry is one change.
type Entry struct {
	// Action is what was done, as "thing.verb": "branch.created". The
	// actions are listed in the API contract, under GET /audit-log; a new
	// one is added there first, because screens choose their text from it.
	Action string
	// ThingType is the kind of thing that was changed ("branch"), and
	// ThingID is which one. ThingID is uuid.Nil only for ThingCafe.
	ThingType string
	ThingID   uuid.UUID
	// BranchID is the branch the change belongs to. uuid.Nil means the
	// whole cafe: its settings, or a new branch.
	BranchID uuid.UUID
	// Details is what changed. Nil is the same as empty.
	Details Details
	// By is who made the change. Left as uuid.Nil, it is the caller of the
	// request, which is what every route with a login wants. A route with no
	// login, such as a phone joining, names the person here.
	By uuid.UUID
}

// Details says what changed, for the owner to read:
//
//	{"price_cents": {"from": 4500, "to": 5000}}
//
// It never holds a secret. Record refuses a key that names one (a PIN, a
// password, a phone's secret, a join code, a token): say that it changed
// with the action instead, as "staff.pin_reset" does.
type Details map[string]any

// Change adds a field's old and new value, when they differ. It returns the
// Details, so that changes chain, and it may be called on a nil Details:
//
//	d := audit.Details{}.
//	    Change("name", old.Name, new.Name).
//	    Change("active", old.Active, new.Active)
func (d Details) Change(field string, from, to any) Details {
	if d == nil {
		d = Details{}
	}
	if !reflect.DeepEqual(from, to) {
		d[field] = map[string]any{"from": from, "to": to}
	}
	return d
}

// Log writes entries. One Log serves the whole server.
type Log struct {
	clock clock.Clock
}

// New returns the Log. A nil clock means the real one.
func New(c clock.Clock) *Log {
	if c == nil {
		c = clock.System()
	}
	return &Log{clock: c}
}

// Record writes one entry, inside tx. The person's name and role are copied
// from the database as they are now.
//
// Every error it returns is a mistake in the program or a database that
// fails; the change it belongs to must then be undone, which returning the
// error from InTx does.
func (l *Log) Record(ctx context.Context, tx db.Tx, e Entry) error {
	who := e.By
	if who == uuid.Nil {
		caller, ok := actor.From(ctx)
		if !ok {
			return fmt.Errorf("audit: %s: the request has no caller, and Entry.By names nobody", e.Action)
		}
		who = caller.StaffID
	}
	if err := e.check(); err != nil {
		return err
	}
	details := e.Details
	if details == nil {
		details = Details{}
	}
	raw, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("audit: %s: the details are not JSON: %w", e.Action, err)
	}

	_, err = auditdb.New(tx).Insert(ctx, auditdb.InsertParams{
		At:        l.clock.Now(),
		StaffID:   who,
		BranchID:  nilIfZero(e.BranchID),
		Action:    e.Action,
		ThingType: e.ThingType,
		ThingID:   nilIfZero(e.ThingID),
		Details:   raw,
	})
	if db.IsNoRows(err) {
		return fmt.Errorf("audit: %s: there is no person %s", e.Action, who)
	}
	if err != nil {
		return fmt.Errorf("audit: write %s: %w", e.Action, err)
	}
	return nil
}

var (
	actionPattern = regexp.MustCompile(`^[a-z][a-z_]*\.[a-z][a-z_]*$`)
	thingPattern  = regexp.MustCompile(`^[a-z][a-z_]*$`)
)

// check refuses an entry that the program got wrong. The database refuses
// most of these too; checking here first gives an error that names them.
func (e Entry) check() error {
	if !actionPattern.MatchString(e.Action) {
		return fmt.Errorf("audit: %q is not an action; it looks like \"branch.created\"", e.Action)
	}
	if !thingPattern.MatchString(e.ThingType) {
		return fmt.Errorf("audit: %s: %q is not a thing type; it looks like \"branch\"", e.Action, e.ThingType)
	}
	if (e.ThingID == uuid.Nil) != (e.ThingType == ThingCafe) {
		return fmt.Errorf("audit: %s: only the cafe's settings have no thing ID", e.Action)
	}
	if key, found := secretKey(e.Details); found {
		return fmt.Errorf("audit: %s: the details name a secret (%q); say it with the action instead", e.Action, key)
	}
	return nil
}

// The words that make a key a secret, as whole words of a snake_case key:
// "new_pin" and "device_secret" are refused, "shipping_cents" is not.
var secretWords = map[string]bool{
	"pin":      true,
	"pins":     true,
	"password": true,
	"secret":   true,
	"token":    true,
	"hash":     true,
}

// secretKey finds a key that names a secret, at any depth.
func secretKey(v any) (string, bool) {
	switch v := v.(type) {
	case Details:
		return secretKey(map[string]any(v))
	case map[string]any:
		for key, inner := range v {
			if isSecret(key) {
				return key, true
			}
			if k, found := secretKey(inner); found {
				return k, true
			}
		}
	case []any:
		for _, inner := range v {
			if k, found := secretKey(inner); found {
				return k, true
			}
		}
	}
	return "", false
}

func isSecret(key string) bool {
	key = strings.ToLower(key)
	if strings.Contains(key, "join_code") {
		return true
	}
	for word := range strings.SplitSeq(key, "_") {
		if secretWords[word] {
			return true
		}
	}
	return false
}

func nilIfZero(id uuid.UUID) *uuid.UUID {
	if id == uuid.Nil {
		return nil
	}
	return &id
}
