// Package setup makes an empty installation usable: it creates the cafe's
// own row and the first owner. Nobody can log in to an empty database, so
// this is done from the command line ("goomcafe setup"), by whoever installs
// the cafe.
//
// It runs once. A database that already has its cafe is left untouched.
package setup

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/passhash"
	"goomcafe.et/server/internal/platform/phone"
	"goomcafe.et/server/internal/setup/setupdb"
)

// MinPasswordLen is the shortest password accepted for the owner.
const MinPasswordLen = 10

// ErrAlreadySetUp is returned when the database already has its cafe.
var ErrAlreadySetUp = errors.New("the cafe is already set up; nothing was changed")

// InputError says which value is wrong. Its text is safe to print: it never
// repeats a password.
type InputError struct {
	Field   string
	Problem string
}

func (e *InputError) Error() string { return e.Field + ": " + e.Problem }

// Input is what the installer decides.
type Input struct {
	CafeName    string
	CafeAddress string
	// Calendar is the calendar for dates on pages and reports: "ethiopian"
	// or "gregorian".
	Calendar string
	// VATRateBP is the VAT rate in hundredths of a percent: 1500 is 15%.
	VATRateBP int32

	OwnerName string
	// OwnerPhone is the owner's login, in any usual form.
	OwnerPhone string
	// Password is the owner's first password. Leave it empty to have one
	// made; that is what the command does.
	Password string
}

// Result is what the installer hands to the owner.
type Result struct {
	CafeID  uuid.UUID
	OwnerID uuid.UUID
	// Login is the owner's phone number as stored: +251 and nine digits.
	Login string
	// Password is the owner's first password. It exists only here: the
	// database keeps a hash, and nothing logs it.
	Password string
}

// Run creates the cafe and its owner in one transaction: both, or neither.
func Run(ctx context.Context, database *db.DB, in Input) (Result, error) {
	in.CafeName = strings.TrimSpace(in.CafeName)
	in.CafeAddress = strings.TrimSpace(in.CafeAddress)
	in.OwnerName = strings.TrimSpace(in.OwnerName)

	switch {
	case in.CafeName == "":
		return Result{}, &InputError{"the cafe's name", "is required"}
	case in.OwnerName == "":
		return Result{}, &InputError{"the owner's name", "is required"}
	case in.Calendar != "ethiopian" && in.Calendar != "gregorian":
		return Result{}, &InputError{"the calendar", `must be "ethiopian" or "gregorian"`}
	case in.VATRateBP < 0 || in.VATRateBP > 10000:
		return Result{}, &InputError{"the VAT rate", "must be between 0 and 100 percent"}
	}
	login, ok := phone.Normalize(in.OwnerPhone)
	if !ok {
		return Result{}, &InputError{"the owner's phone number", "is not an Ethiopian mobile number, such as 0911234567"}
	}

	password := in.Password
	if password == "" {
		password = newPassword()
	}
	switch {
	case len(password) < MinPasswordLen:
		return Result{}, &InputError{"the password", fmt.Sprintf("must be at least %d characters", MinPasswordLen)}
	case len(password) > passhash.MaxLen:
		return Result{}, &InputError{"the password", fmt.Sprintf("must be at most %d bytes", passhash.MaxLen)}
	}
	hash, err := passhash.Hash(password)
	if err != nil {
		return Result{}, err
	}

	res := Result{Login: login, Password: password}
	err = database.InTx(ctx, func(tx db.Tx) error {
		q := setupdb.New(tx)
		var err error
		res.CafeID, err = q.CreateCafe(ctx, setupdb.CreateCafeParams{
			Name:      in.CafeName,
			Address:   in.CafeAddress,
			Calendar:  in.Calendar,
			VatRateBp: in.VATRateBP,
		})
		if err != nil {
			return err
		}
		res.OwnerID, err = q.CreateOwner(ctx, setupdb.CreateOwnerParams{
			Name:       in.OwnerName,
			Login:      login,
			SecretHash: hash,
		})
		if err != nil {
			return err
		}
		return firstMenu(ctx, q)
	})
	switch {
	case db.IsUnique(err, "cafe_only_one_row"):
		return Result{}, ErrAlreadySetUp
	case db.IsUnique(err, "staff_login_key"):
		return Result{}, &InputError{"the owner's phone number", "is already somebody's login"}
	case err != nil:
		return Result{}, fmt.Errorf("set up the cafe: %w", err)
	}
	return res, nil
}

// FirstCategories are the categories a new cafe's menu starts with, empty:
// the owner renames or removes them on the staff pages.
var FirstCategories = []struct{ Name, NameAm, Kind string }{
	{"Breakfast", "ቁርስ", "food"},
	{"Lunch", "ምሳ", "food"},
	{"Hot drinks", "ትኩስ መጠጦች", "drink"},
	{"Cold drinks", "ቀዝቃዛ መጠጦች", "drink"},
}

// firstMenu makes the cafe menu with its first categories. Like the cafe
// and its owner, it is written before anyone signs in, so it has no audit
// entry.
func firstMenu(ctx context.Context, q *setupdb.Queries) error {
	menu, err := q.CreateCafeMenu(ctx)
	if err != nil {
		return err
	}
	for i, c := range FirstCategories {
		nameAm := c.NameAm
		if err := q.CreateFirstCategory(ctx, setupdb.CreateFirstCategoryParams{
			MenuID: menu, Name: c.Name, NameAm: &nameAm, SortOrder: int32(i), Kind: c.Kind,
		}); err != nil {
			return err
		}
	}
	return nil
}

// Letters and digits that cannot be mistaken for each other when read aloud
// or copied from a screen: no 0 and O, no 1, I and L.
const passwordAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

// newPassword returns 16 random characters in four groups: about 79 bits.
func newPassword() string {
	const groups, groupLen = 4, 4
	var b strings.Builder
	buf := make([]byte, 1)
	for i := 0; i < groups*groupLen; {
		if _, err := rand.Read(buf); err != nil {
			panic("setup: no random numbers: " + err.Error())
		}
		// Throw away the values that would make some letters more likely.
		if int(buf[0]) >= 256-(256%len(passwordAlphabet)) {
			continue
		}
		if i > 0 && i%groupLen == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(passwordAlphabet[int(buf[0])%len(passwordAlphabet)])
		i++
	}
	return b.String()
}
