// Package valid checks the fields of a request, and gathers every problem
// into one validation_failed answer, so that a screen can mark all the
// wrong fields at once:
//
//	var v valid.Fields
//	name := v.Name("name", req.Name)
//	address := v.Text("address", req.Address, valid.AddressMax)
//	v.Match("pin", req.PIN, valid.PIN, "4 digits")
//	if err := v.Err(); err != nil {
//	    return err
//	}
//
// The limits are the contract's conventions (contract/openapi.yaml): a name
// is 1 to 80 characters, and the spaces at its ends are cut.
package valid

import (
	"fmt"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/apierr"
)

// The limits of the contract, in characters (not bytes: an Amharic letter
// is one character).
const (
	NameMax    = 80
	AddressMax = 200
)

// Patterns the contract uses for more than one field.
var (
	// PIN is a manager's or a waiter's PIN: 4 digits.
	PIN = regexp.MustCompile(`^[0-9]{4}$`)
	// LoginCode is what a manager or a waiter types with the PIN.
	LoginCode = regexp.MustCompile(`^[A-Za-z0-9]{2,12}$`)
)

// Fields gathers the problems of one request. The zero value is ready.
type Fields struct {
	list []apierr.Field
}

// Add records one problem. code is stable, like an error code: screens act
// on it. message is plain English for developers.
func (f *Fields) Add(field, code, message string) {
	f.list = append(f.list, apierr.Field{Field: field, Code: code, Message: message})
}

// Err is nil when nothing was recorded, and validation_failed with every
// problem otherwise.
func (f *Fields) Err() error {
	if len(f.list) == 0 {
		return nil
	}
	return apierr.Validation(f.list...)
}

// Name cuts the spaces at the ends of v and returns it. It records
// "required" when nothing is left, and "too_long" past NameMax characters.
func (f *Fields) Name(field, v string) string {
	v = strings.TrimSpace(v)
	switch n := utf8.RuneCountInString(v); {
	case n == 0:
		f.Add(field, "required", "This field is required.")
	case n > NameMax:
		f.Add(field, "too_long", fmt.Sprintf("At most %d characters.", NameMax))
	}
	return v
}

// Text cuts the spaces at the ends of v and returns it. It may be empty; it
// records "too_long" past max characters.
func (f *Fields) Text(field, v string, max int) string {
	v = strings.TrimSpace(v)
	if utf8.RuneCountInString(v) > max {
		f.Add(field, "too_long", fmt.Sprintf("At most %d characters.", max))
	}
	return v
}

// OptionalName is Name for a name that may be left out, such as the Amharic
// one: nil, and a name of spaces only, are none (nil).
func (f *Fields) OptionalName(field string, v *string) *string {
	if v == nil {
		return nil
	}
	name := f.Text(field, *v, NameMax)
	if name == "" {
		return nil
	}
	return &name
}

// ID reads the ID of a thing from a request's body. It records "required"
// when v is empty, and "invalid" when it is not an ID. what names the thing:
// "an area".
func (f *Fields) ID(field, v, what string) uuid.UUID {
	if v == "" {
		f.Add(field, "required", "This field is required.")
		return uuid.Nil
	}
	// uuid.Parse also takes the forms with braces or a "urn:uuid:" prefix;
	// the contract has only the 36-character one.
	id, err := uuid.Parse(v)
	if err != nil || len(v) != 36 {
		f.Add(field, "invalid", "Must be the ID of "+what+".")
		return uuid.Nil
	}
	return id
}

// Match records "invalid" when v does not match re. what describes the
// form that is expected: "4 digits".
func (f *Fields) Match(field, v string, re *regexp.Regexp, what string) {
	if !re.MatchString(v) {
		f.Add(field, "invalid", "Must be "+what+".")
	}
}

// Range records "out_of_range" when v is not between low and high, both
// included.
func (f *Fields) Range(field string, v, low, high int64) {
	if v < low || v > high {
		f.Add(field, "out_of_range", fmt.Sprintf("Must be from %d to %d.", low, high))
	}
}
