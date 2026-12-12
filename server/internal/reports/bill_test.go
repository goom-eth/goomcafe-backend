package reports

import (
	"testing"

	"github.com/google/uuid"
)

// A group's payments are shared among its visits in paying's order: the
// tables, added up, owe what the group owes.
func TestAGroupsPaymentsAreShared(t *testing.T) {
	nine, ten, eleven, alone := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	group := &Group{Paid: 5000, Parts: []Part{{nine, 3200}, {ten, 3200}, {eleven, 1000}}}
	var owedTogether int64
	for _, c := range []struct {
		visit      uuid.UUID
		own        Bill
		paid, owed int64
	}{
		{nine, Bill{Owed: 3200, Group: group}, 3200, 0},
		{ten, Bill{Paid: 500, Owed: 3200, Group: group}, 2300, 1400}, // 500 paid before the group was made
		{eleven, Bill{Owed: 1000, Group: group}, 0, 1000},
		{alone, Bill{Paid: 700, Owed: 900}, 700, 900},
	} {
		paid, owed := c.own.owes(c.visit)
		if paid != c.paid || owed != c.owed {
			t.Errorf("%+v: paid %d owes %d, want %d and %d", c.own, paid, owed, c.paid, c.owed)
		}
		if c.own.Group != nil {
			owedTogether += owed
		}
	}
	if owedTogether != 3200+3200+1000-5000 {
		t.Errorf("the group's tables owe %d together", owedTogether)
	}
}
