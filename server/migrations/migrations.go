// Package migrations holds the database's migrations: SQL files that goose
// applies in the order of their numbers. They are built into the program, so
// a release carries the exact schema it needs.
//
// Rules (docs/BACKEND-PLAN.md, section 3.2):
//
//   - A file is numbered 00001, 00002, … with no gaps. Two people who add a
//     migration in the same week will pick the same number; the second one to
//     merge renumbers. A test fails until they do.
//   - Every file has an Up part and a Down part that undoes it exactly.
//   - A migration that has reached an installation is never edited. A
//     correction is a new migration. Until the first installation, a file may
//     still change.
//
// sqlc reads the same files to learn the schema (sqlc.yaml). After changing a
// migration or a feature's queries.sql, run "go generate ./..." in server/:
// it rewrites every feature's generated queries.
package migrations

import "embed"

//go:generate go tool -modfile=../tools/go.mod sqlc generate -f ../sqlc.yaml

// FS holds every migration file.
//
//go:embed *.sql
var FS embed.FS
