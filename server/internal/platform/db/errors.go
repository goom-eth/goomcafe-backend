package db

import (
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PostgreSQL's codes for the constraint errors (SQLSTATE class 23).
const (
	codeNotNull    = "23502"
	codeForeignKey = "23503"
	codeUnique     = "23505"
	codeCheck      = "23514"
)

// IsNoRows reports whether err means "the query found no row".
func IsNoRows(err error) bool { return errors.Is(err, pgx.ErrNoRows) }

// IsUnique reports whether err is the database refusing a second row with
// the same key, for the named constraint or unique index.
//
// "The database decides who is first": two phones send the same receipt at
// the same moment, both INSERT, and exactly one gets this error. Name the
// constraint, so that a different duplicate is not mistaken for this one:
//
//	if db.IsUnique(err, "used_receipts_bank_reference_key") {
//	    return apierr.Conflict("receipt_already_used", "This receipt was already used.")
//	}
func IsUnique(err error, constraint string) bool {
	return isConstraint(err, codeUnique, constraint)
}

// IsForeignKey reports whether err is a row pointing at something that does
// not exist (or a delete of something still pointed at), for the named
// constraint.
func IsForeignKey(err error, constraint string) bool {
	return isConstraint(err, codeForeignKey, constraint)
}

// IsCheck reports whether err is a row refused by the named CHECK constraint.
func IsCheck(err error, constraint string) bool {
	return isConstraint(err, codeCheck, constraint)
}

// Constraint returns the name of the constraint that refused a row, when err
// is such a refusal.
//
// Never log or return a PostgreSQL error's Detail: it repeats the row's
// values, which can be a name or a receipt reference. The error's own text
// (Error) is safe: it holds the message and the code only.
func Constraint(err error) (name string, ok bool) {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return "", false
	}
	switch pgErr.Code {
	case codeNotNull, codeForeignKey, codeUnique, codeCheck:
		return pgErr.ConstraintName, true
	}
	return "", false
}

func isConstraint(err error, code, constraint string) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == code && pgErr.ConstraintName == constraint
}
