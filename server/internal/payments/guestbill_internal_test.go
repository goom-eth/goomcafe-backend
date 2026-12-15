package payments

import (
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestTheGuestsPaymentsLeaveOutMoves(t *testing.T) {
	at := time.Date(2026, 12, 8, 15, 0, 0, 0, time.UTC)
	cbe := "cbe"
	kept, movedAway, movedIn := uuid.New(), uuid.New(), uuid.New()
	got := guestPayments([]Payment{
		{ID: kept, Kind: "bank_checked", Bank: &cbe, SalesCents: 30000, AmountCents: 30500, RoundingCents: 500, TakenAt: at},
		{ID: movedAway, Kind: "cash", SalesCents: 10000, AmountCents: 10000, TakenAt: at.Add(time.Minute)},
		// The move's row on the bill it left.
		{ID: uuid.New(), Kind: "cash", SalesCents: -10000, AmountCents: -10000, TakenAt: at.Add(time.Minute), Move: &MoveInfo{PaymentID: movedAway}},
		// A payment moved here from another table.
		{ID: uuid.New(), Kind: "cash", SalesCents: 2000, AmountCents: 2000, TakenAt: at.Add(2 * time.Minute), Move: &MoveInfo{PaymentID: movedIn}},
	})
	want := []GuestPayment{
		{At: at, AmountCents: 30000, Kind: "bank_checked", Bank: &cbe},
		{At: at.Add(2 * time.Minute), AmountCents: 2000, Kind: "cash"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if got := guestPayments(nil); got == nil || len(got) != 0 {
		t.Errorf("no payments: %#v, want an empty list", got)
	}
}
