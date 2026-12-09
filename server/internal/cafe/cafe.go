// Package cafe is the cafe's own settings and its branches.
//
// Today it holds only its queries: queries.sql, and the Go code that sqlc
// generates from it in cafedb. Its endpoints come with GOO-60 (list the
// branches) and GOO-86 (change the cafe and its branches).
//
// It is also the model of how a feature keeps its queries:
//
//	q := cafedb.New(database)            // single statements
//	branches, err := q.ListBranches(ctx)
//
//	err := database.InTx(ctx, func(tx db.Tx) error {
//	    q := cafedb.New(tx)              // the same queries, in one transaction
//	    …
//	})
package cafe
