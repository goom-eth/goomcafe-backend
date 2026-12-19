// Package banks is the payment screen's bank tiles and the cafe's bank
// accounts (GOO-7).
//
//	GET /api/v1/branches/{branch_id}/banks   staff   the tiles
//	GET /api/v1/bank-accounts                owner   the cafe's and the branches' accounts
//	PUT /api/v1/bank-accounts                owner   replace them
//
// The tiles are Goom Verify's list of the banks it checks, which Refresh
// asks for every minute, so that a bank that goes down shows as down
// within a minute. A bank whose receipts Goom Verify no longer checks
// (off) shows as down too. When Goom Verify cannot be reached, the tiles
// are the list last heard, with when.
//
// As Goom Verify holds them, the owner keeps at most one account per bank
// for each branch, and one per bank for the whole cafe.
//
// The accounts are the owner's. Each change is one more version of the
// list, written to the audit log and sent to Goom Verify at once; while
// Goom Verify does not have it, SendAccounts sends it again every minute,
// and the list says it is not sent. Only one send runs at a time, so an
// older list never arrives after a newer one.
//
// Without Goom Verify's address (GOOMCAFE_GOOMVERIFY_URL), there are no
// tiles, and the accounts are kept but not sent.
package banks

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/banks/banksdb"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/goomverify"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/valid"
)

// RefreshEvery is how often the tiles are asked for, and SendEvery how
// often a list Goom Verify does not have is sent again.
const (
	RefreshEvery = time.Minute
	SendEvery    = time.Minute
)

// maxAccounts is the most accounts the owner keeps, as the contract says.
const maxAccounts = 100

// The audit action of this package, as the contract lists it.
const actionAccountsReplaced = "bank_accounts.replaced"

// eventAccountsChanged tells every guest phone that the accounts on its
// pay screen changed (the website's handoff of 16 December 2026, D1).
const eventAccountsChanged = "bank_accounts.changed"

// CodeAccountsChanged answers a save made from a list that has changed
// since it was read. It is in the API contract.
const CodeAccountsChanged apierr.Code = "accounts_changed"

// number is an account number, or a wallet's phone number: digits only.
var number = regexp.MustCompile(`^[0-9]{1,64}$`)

// Banks holds the tiles and the accounts.
type Banks struct {
	db    *db.DB
	audit *audit.Log
	gv    *goomverify.Client
	log   *slog.Logger
	clock clock.Clock
	// sending lets one send of the accounts run at a time.
	sending sync.Mutex
	// events tells the guests' phones of a change (UseEvents).
	events *events.Log
}

// UseEvents lets the banks tell the guests' phones when the accounts
// change. Until it is given, nobody is told (the banks' own tests).
func (b *Banks) UseEvents(ev *events.Log) { b.events = ev }

// New returns the banks. gv is Goom Verify, or nil when the server has no
// address for it. c may be nil for the system clock.
func New(database *db.DB, log *audit.Log, gv *goomverify.Client, logger *slog.Logger, c clock.Clock) *Banks {
	if c == nil {
		c = clock.System()
	}
	return &Banks{db: database, audit: log, gv: gv, log: logger, clock: c}
}

// Register adds the routes.
func (b *Banks) Register(api *access.Router) {
	api.Get(access.Staff, "/branches/{branch_id}/banks", b.tiles)
	api.Get(access.Staff, "/banks", b.appBanks)
	api.Get(access.Owner, "/bank-accounts", b.accounts)
	api.Put(access.Owner, "/bank-accounts", b.replaceAccounts)
}

// BankTile matches the BankTile schema in contract/openapi.yaml.
type BankTile struct {
	Code string `json:"code"`
	Name string `json:"name"`
	Kind string `json:"kind"`
	Down bool   `json:"down"`
	Ours bool   `json:"ours"`
}

// AppBank matches the WaiterBank schema: a bank as the waiter app names
// it, by its code.
type AppBank struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Down bool   `json:"down"`
	// Ours is a bank where the branch or the cafe has an account: only those
	// are offered as the bank a payment went into ("Bank to bank").
	Ours bool `json:"ours"`
}

// BankList matches the BankList schema.
type BankList struct {
	Banks     []BankTile `json:"banks"`
	CheckedAt *time.Time `json:"checked_at"`
}

// BankAccount matches the BankAccount schema.
type BankAccount struct {
	BranchID *uuid.UUID `json:"branch_id"`
	Bank     string     `json:"bank"`
	Number   string     `json:"number"`
}

// BankAccounts matches the BankAccounts schema.
type BankAccounts struct {
	Accounts  []BankAccount `json:"accounts"`
	ChangedAt *time.Time    `json:"changed_at"`
	Sent      bool          `json:"sent"`
	SentAt    *time.Time    `json:"sent_at"`
}

// --- The tiles -------------------------------------------------------------------------

func (b *Banks) tiles(w http.ResponseWriter, r *http.Request) error {
	ctx := r.Context()
	branch, err := access.PathID(r, "branch_id")
	if err != nil {
		return err
	}
	if err := access.RequireBranch(ctx, branch); err != nil {
		return err
	}
	out := BankList{Banks: []BankTile{}}
	err = b.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := banksdb.New(tx)
		exists, err := q.BranchExists(ctx, branch)
		if err != nil {
			return err
		}
		if !exists {
			return apierr.NotFound("There is no such branch.")
		}
		rows, err := q.Tiles(ctx, branch)
		if err != nil {
			return err
		}
		for _, t := range rows {
			out.Banks = append(out.Banks, BankTile{Code: t.Code, Name: t.Name, Kind: t.Kind, Down: t.Down, Ours: t.Ours})
		}
		switch at, err := q.HeardAt(ctx); {
		case err == nil:
			out.CheckedAt = &at
		case !db.IsNoRows(err):
			return err
		}
		return nil
	})
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// appBanks is GET /banks: Goom Verify's banks, in its order, as the
// waiter app reads them. One that is not working now is down.
func (b *Banks) appBanks(w http.ResponseWriter, r *http.Request) error {
	var branch *uuid.UUID
	if a := actor.Must(r.Context()); a.BranchID != uuid.Nil {
		branch = &a.BranchID
	}
	rows, err := banksdb.New(b.db).AllBanks(r.Context(), branch)
	if err != nil {
		return err
	}
	out := make([]AppBank, len(rows))
	for i, row := range rows {
		out[i] = AppBank{ID: row.Code, Name: row.Name, Down: row.Down, Ours: row.Ours}
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// Refresh asks Goom Verify for its banks and keeps them: a job, every
// RefreshEvery. When Goom Verify cannot be reached, the list last heard
// stays.
func (b *Banks) Refresh(ctx context.Context) error {
	list, err := b.gv.Banks(ctx)
	if err != nil {
		return fmt.Errorf("banks: ask Goom Verify for its banks: %w", err)
	}
	seen := map[string]bool{}
	for _, bank := range list.Banks {
		if bank.Code == "" || len(bank.Code) > 64 || bank.Name == "" || seen[bank.Code] ||
			(bank.Kind != "bank" && bank.Kind != "wallet") || (bank.Status != "working" && bank.Status != "down" && bank.Status != "off") {
			return fmt.Errorf("banks: Goom Verify's list has a bank that is not as its contract says; the list last heard stays")
		}
		seen[bank.Code] = true
	}
	return b.db.InTx(ctx, func(tx db.Tx) error {
		q := banksdb.New(tx)
		if err := q.ForgetBanks(ctx); err != nil {
			return err
		}
		for i, bank := range list.Banks {
			if err := q.AddBank(ctx, banksdb.AddBankParams{
				Code: bank.Code, Name: bank.Name, Kind: bank.Kind, Down: bank.Status != "working", Position: int32(i),
			}); err != nil {
				return err
			}
		}
		return q.Heard(ctx, b.clock.Now())
	})
}

// --- The accounts ----------------------------------------------------------------------

func (b *Banks) accounts(w http.ResponseWriter, r *http.Request) error {
	out, err := b.readAccounts(r.Context())
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

func (b *Banks) readAccounts(ctx context.Context) (BankAccounts, error) {
	var out BankAccounts
	err := b.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := banksdb.New(tx)
		list, err := q.AccountList(ctx)
		if err != nil {
			return err
		}
		rows, err := q.Accounts(ctx)
		if err != nil {
			return err
		}
		out = BankAccounts{
			Accounts: accountsOf(rows), ChangedAt: list.ChangedAt,
			Sent: list.SentVersion == list.Version, SentAt: list.SentAt,
		}
		return nil
	})
	return out, err
}

func accountsOf(rows []banksdb.AccountsRow) []BankAccount {
	out := make([]BankAccount, len(rows))
	for i, a := range rows {
		out[i] = BankAccount{BranchID: a.BranchID, Bank: a.Bank, Number: a.Number}
	}
	return out
}

type accountsUpdate struct {
	Accounts []BankAccount `json:"accounts"`
	// ChangedAt is the changed_at of the list the page read. When it is
	// sent, the save is refused if the list changed since (null: it had
	// never changed).
	ChangedAt httpx.Nullable[time.Time] `json:"changed_at"`
}

func (b *Banks) replaceAccounts(w http.ResponseWriter, r *http.Request) error {
	var req accountsUpdate
	if err := httpx.DecodeJSON(w, r, &req); err != nil {
		return err
	}
	ctx := r.Context()
	if err := b.check(ctx, req.Accounts); err != nil {
		return err
	}

	err := b.db.InTx(ctx, func(tx db.Tx) error {
		q := banksdb.New(tx)
		list, err := q.LockAccountList(ctx)
		if err != nil {
			return err
		}
		if req.ChangedAt.Set && !sameTime(req.ChangedAt.Ptr(), list.ChangedAt) {
			return apierr.Conflict(CodeAccountsChanged, "The accounts changed since this page read them. Read them again.")
		}
		before, err := q.Accounts(ctx)
		if err != nil {
			return err
		}
		if err := q.ForgetAccounts(ctx); err != nil {
			return err
		}
		for i, a := range req.Accounts {
			if err := q.AddAccount(ctx, banksdb.AddAccountParams{Position: int32(i), BranchID: a.BranchID, Bank: a.Bank, Number: a.Number}); err != nil {
				return err
			}
		}
		now, by := b.clock.Now(), actor.Must(ctx).StaffID
		if err := q.AccountsChanged(ctx, banksdb.AccountsChangedParams{At: &now, By: &by}); err != nil {
			return err
		}
		err = b.audit.Record(ctx, tx, audit.Entry{
			Action:    actionAccountsReplaced,
			ThingType: audit.ThingCafe,
			Details:   audit.Details{}.Change("accounts", accountsOf(before), req.Accounts),
		})
		if err != nil || b.events == nil {
			return err
		}
		// Every guest phone of every branch, last in the transaction: the
		// cafe's accounts are shown in each branch.
		branches, err := q.ActiveBranchIDs(ctx)
		if err != nil {
			return err
		}
		for _, branch := range branches {
			e := events.Event{Kind: eventAccountsChanged, BranchID: branch, To: events.Audience{AllGuests: true}}
			if err := b.events.Record(ctx, tx, e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	// Sent at once; when it does not arrive, the job sends it again.
	if b.gv != nil {
		if err := b.SendAccounts(ctx); err != nil {
			b.log.LogAttrs(ctx, slog.LevelWarn, "the bank accounts did not reach Goom Verify; they are sent again every minute",
				slog.String("error", err.Error()))
		}
	}
	out, err := b.readAccounts(ctx)
	if err != nil {
		return err
	}
	return httpx.JSON(w, http.StatusOK, out)
}

// check refuses a list that is not as the contract says: too long, a bank
// that is not one of Goom Verify's, a number that is not digits, a branch
// that does not exist, the same account twice, or two accounts at one bank
// for the same branch (or for the whole cafe).
func (b *Banks) check(ctx context.Context, list []BankAccount) error {
	var v valid.Fields
	if list == nil {
		v.Add("accounts", "required", "The list of accounts is required; an empty list removes them all.")
		return v.Err()
	}
	if len(list) > maxAccounts {
		v.Add("accounts", "too_many", fmt.Sprintf("At most %d accounts.", maxAccounts))
		return v.Err()
	}
	q := banksdb.New(b.db)
	codes, err := q.BankCodes(ctx)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, c := range codes {
		known[c] = true
	}
	var branches []uuid.UUID
	for _, a := range list {
		if a.BranchID != nil {
			branches = append(branches, *a.BranchID)
		}
	}
	found, err := q.BranchesFound(ctx, branches)
	if err != nil {
		return err
	}
	exists := map[uuid.UUID]bool{}
	for _, id := range found {
		exists[id] = true
	}

	seen := map[string]bool{}
	perBank := map[string]bool{}
	for i, a := range list {
		at := "accounts." + strconv.Itoa(i) + "."
		if !known[a.Bank] {
			v.Add(at+"bank", "unknown_bank", "Not one of the banks Goom Verify checks (GET /branches/{branch_id}/banks).")
		}
		if !number.MatchString(a.Number) {
			v.Add(at+"number", "invalid", "The account number, or the wallet's phone number, as 1 to 64 digits.")
		}
		if a.BranchID != nil && !exists[*a.BranchID] {
			v.Add(at+"branch_id", "unknown_branch", "There is no such branch.")
		}
		whose := "cafe " + a.Bank
		if a.BranchID != nil {
			whose = a.BranchID.String() + " " + a.Bank
		}
		if seen[a.Bank+" "+a.Number] {
			v.Add(at+"number", "duplicate", "This account is already in the list.")
		} else if perBank[whose] {
			v.Add(at+"bank", "duplicate_bank", "Goom Verify keeps one account per bank for each branch, and one for the whole cafe.")
		}
		seen[a.Bank+" "+a.Number] = true
		perBank[whose] = true
	}
	return v.Err()
}

// SendAccounts sends the list to Goom Verify when it does not have it: a
// job, every SendEvery, and once after each change.
func (b *Banks) SendAccounts(ctx context.Context) error {
	b.sending.Lock()
	defer b.sending.Unlock()

	var list banksdb.BankAccountList
	var rows []banksdb.AccountsRow
	err := b.db.InSnapshot(ctx, func(tx db.Tx) error {
		q := banksdb.New(tx)
		var err error
		if list, err = q.AccountList(ctx); err != nil {
			return err
		}
		rows, err = q.Accounts(ctx)
		return err
	})
	if err != nil || list.SentVersion == list.Version {
		return err
	}
	accounts := make([]goomverify.Account, len(rows))
	for i, a := range rows {
		accounts[i] = goomverify.Account{BranchID: a.BranchID, Bank: a.Bank, Number: a.Number}
	}
	if _, err := b.gv.ReplaceAccounts(ctx, accounts); err != nil {
		return fmt.Errorf("banks: send version %d of the accounts: %w", list.Version, err)
	}
	now := b.clock.Now()
	return banksdb.New(b.db).AccountsSent(ctx, banksdb.AccountsSentParams{Version: list.Version, At: &now})
}

// sameTime reports whether two times of the list are the same, to the
// microsecond the database keeps.
func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}
