package money

import "testing"

func TestVATPart(t *testing.T) {
	for _, tc := range []struct {
		price  int64
		rateBP int32
		want   int64
	}{
		{86000, 1500, 11217}, // 11217.39
		{115, 1500, 15},      // exactly 15
		{1, 1500, 0},         // 0.13
		{4, 1500, 1},         // 0.52
		{23, 1500, 3},        // 3.0
		{8050, 1500, 1050},   // 1050 exactly
		{8051, 1500, 1050},   // 1050.13
		{8054, 1500, 1051},   // 1050.52
		{86000, 0, 0},
		{0, 1500, 0},
		{10000, 10000, 5000}, // 100%: half of the price
	} {
		if got := VATPart(tc.price, tc.rateBP); got != tc.want {
			t.Errorf("VATPart(%d, %d) = %d, want %d", tc.price, tc.rateBP, got, tc.want)
		}
	}
}

func TestPercentOf(t *testing.T) {
	for _, tc := range []struct {
		amount, percent, want int64
	}{
		{48000, 50, 24000},
		{86000, 10, 8600},
		{1999, 50, 1000}, // 999.5
		{1997, 50, 999},  // 998.5 → 999
		{33, 10, 3},      // 3.3
		{35, 10, 4},      // 3.5
		{1, 1, 0},        // 0.01
		{86000, 100, 86000},
		{0, 50, 0},
	} {
		if got := PercentOf(tc.amount, tc.percent); got != tc.want {
			t.Errorf("PercentOf(%d, %d) = %d, want %d", tc.amount, tc.percent, got, tc.want)
		}
	}
}

func TestSplitPayment(t *testing.T) {
	for _, tc := range []struct {
		name      string
		paid, due int64
		want      Split
	}{
		{"860 on 860 is all sales", 86000, 86000, Split{Sales: 86000}},
		{"300 on 860 is all sales", 30000, 86000, Split{Sales: 30000}},
		{"870 on 860, exactly 10 ETB over, is rounding", 87000, 86000, Split{Sales: 86000, Rounding: 1000}},
		{"10.01 ETB over is a tip", 87001, 86000, Split{Sales: 86000, Tip: 1001}},
		{"900 on 860 is a tip of 40", 90000, 86000, Split{Sales: 86000, Tip: 4000}},
		{"860.50 on 860 is 50 cents of rounding", 86050, 86000, Split{Sales: 86000, Rounding: 50}},
		{"on nothing due, a small extra is rounding", 500, 0, Split{Rounding: 500}},
		{"on nothing due, a large one is a tip", 5000, 0, Split{Tip: 5000}},
	} {
		got := SplitPayment(tc.paid, tc.due)
		if got != tc.want {
			t.Errorf("%s: %+v, want %+v", tc.name, got, tc.want)
		}
		if got.Sales+got.Rounding+got.Tip != tc.paid {
			t.Errorf("%s: the parts do not add up to %d", tc.name, tc.paid)
		}
	}
}

// For any sequence of payments, a visit that reaches 0 owes 0, and every
// payment's amount is its three parts.
func TestPaymentsFollowOneAnother(t *testing.T) {
	due := int64(86000)
	var sales int64
	for _, paid := range []int64{30000, 30000, 30000} { // 860 → 560 → 260 → 0, a tip of 40
		s := SplitPayment(paid, due)
		due -= s.Sales
		sales += s.Sales
		if s.Sales+s.Rounding+s.Tip != paid {
			t.Fatalf("%d: %+v", paid, s)
		}
	}
	if due != 0 || sales != 86000 {
		t.Errorf("due %d, sales %d", due, sales)
	}
}
