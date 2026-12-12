package stock

import (
	"context"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/stock/stockdb"
)

// Takes is what Levels counts one serving as taking, by ingredient, so that
// the tests can hold it up against Uses: the two say point 22, one in Go and
// one in SQL.
func (s *Stock) Takes(ctx context.Context, tx db.Tx, branch uuid.UUID, sv Serving) (map[uuid.UUID]int64, error) {
	lines, err := stockdb.New(tx).RecipeLinesOf(ctx, stockdb.RecipeLinesOfParams{BranchID: branch, ItemIds: []uuid.UUID{sv.Item}})
	return takes(lines, sv), err
}
