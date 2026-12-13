package tables

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stickers"
	"goomcafe.et/server/internal/tables/tablesdb"
)

// ErrNoCafe is a database where "goomcafe setup" has not run.
var ErrNoCafe = errors.New(`the cafe is not set up yet: run "goomcafe setup" first`)

// StickerSheet reads what the sticker sheet of a branch prints, for
// "goomcafe stickers": the stickers of its tables that are switched on, by
// number, as GET /branches/{branch_id}/stickers lists them. branch is the
// branch's name, in any case; it may be "" when the cafe has one branch
// switched on.
func StickerSheet(ctx context.Context, database *db.DB, publicURL, branch string) (stickers.Sheet, error) {
	var sheet stickers.Sheet
	err := database.InSnapshot(ctx, func(tx db.Tx) error {
		q := tablesdb.New(tx)
		cafe, err := q.SheetCafe(ctx)
		if db.IsNoRows(err) {
			return ErrNoCafe
		}
		if err != nil {
			return err
		}
		branches, err := q.SheetBranches(ctx)
		if err != nil {
			return err
		}
		names := make([]string, len(branches))
		for i, b := range branches {
			names[i] = b.Name
		}
		var found *tablesdb.SheetBranchesRow
		for i, b := range branches {
			if branch == "" && len(branches) == 1 || branch != "" && strings.EqualFold(b.Name, strings.TrimSpace(branch)) {
				found = &branches[i]
			}
		}
		switch {
		case found == nil && len(branches) == 0:
			return errors.New("the cafe has no branch that is switched on")
		case found == nil && branch == "":
			return fmt.Errorf("say which branch: %s", strings.Join(names, ", "))
		case found == nil:
			return fmt.Errorf("no branch switched on is called %q; the branches are: %s", branch, strings.Join(names, ", "))
		}
		rows, err := q.ListStickers(ctx, found.ID)
		if err != nil {
			return err
		}
		sheet = stickers.Sheet{Cafe: cafe.Name, Branch: found.Name, Languages: cafe.Languages}
		for _, t := range rows {
			sheet.Tables = append(sheet.Tables, stickers.Table{Number: t.Number, URL: StickerURL(publicURL, t.StickerCode)})
		}
		return nil
	})
	return sheet, err
}
