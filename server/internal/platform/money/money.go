// Package money holds the rules of amounts: the VAT part of a price, and how
// a payment splits into its sales part, rounding and tip
// (docs/BACKEND-PLAN.md, section 7). Every amount is in cents, as an int64.
package money

// RoundingLimit is the most a payment may be over what is due and still be
// rounding, the cafe's: 10 ETB. More than that is all a tip, the waiter's.
const RoundingLimit int64 = 10_00

// VATPart is the VAT part of a price that includes VAT, at a rate in basis
// points (1500 is 15%): price × rate ÷ (1 + rate), to the nearest cent,
// halves up. It is shown, and never added to what is due.
func VATPart(price int64, rateBP int32) int64 {
	if price <= 0 || rateBP <= 0 {
		return 0
	}
	num, den := price*int64(rateBP), 10_000+int64(rateBP)
	return (2*num + den) / (2 * den)
}

// PercentOf is a percent of an amount, to the nearest cent, halves up: what
// a discount given as a percent takes off.
func PercentOf(amount, percent int64) int64 {
	if amount <= 0 || percent <= 0 {
		return 0
	}
	return (amount*percent + 50) / 100
}

// Split is a payment's three parts. Its amount is always the three
// together.
type Split struct {
	Sales    int64 // lowers what is due
	Rounding int64 // the cafe's
	Tip      int64 // the waiter's who took the payment
}

// SplitPayment splits a payment of paid against what is due:
//
//	paid ≤ due                     all sales
//	paid over due by ≤ 10 ETB      due is sales, the extra rounding
//	paid over due by more          due is sales, the whole extra a tip
//
// So 870 on 860 is 10 of rounding, and 900 on 860 is a tip of 40. paid is
// above 0, and due is not below 0.
func SplitPayment(paid, due int64) Split {
	if paid <= due {
		return Split{Sales: paid}
	}
	extra := paid - due
	if extra <= RoundingLimit {
		return Split{Sales: due, Rounding: extra}
	}
	return Split{Sales: due, Tip: extra}
}
