package payments_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/goomverify"
	"goomcafe.et/server/internal/goomverify/partnertest"
	"goomcafe.et/server/internal/payments"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
)

// tableOf is the table of the visit.
func (c *cafe) tableOf(visit uuid.UUID) string {
	c.t.Helper()
	var id uuid.UUID
	if err := c.db.QueryRow(context.Background(), `SELECT table_id FROM table_visits WHERE id = $1`, visit).Scan(&id); err != nil {
		c.t.Fatal(err)
	}
	return id.String()
}

// refused checks the waiter app's refusal: its status and its code.
func (a answer) refused(status int, code apierr.Code) {
	a.t.Helper()
	if a.status != status || a.code() != code {
		a.t.Errorf("want %d %s: %d %s", status, code, a.status, a.body)
	}
}

// result reads the waiter app's answer to a payment.
func (a answer) result() payments.PayResult {
	a.t.Helper()
	if a.status != 200 {
		a.t.Fatalf("want 200: %d %s", a.status, a.body)
	}
	var out payments.PayResult
	a.decode(&out)
	return out
}

// appCheck is a check from the waiter app, first sent five minutes ago.
func (c *cafe) appCheck(bank, ref string) map[string]any {
	return map[string]any{"bank": bank, "reference": ref, "read_from": "qr", "first_try": c.clock.Now().Add(-5 * time.Minute)}
}

// checkAt sends the waiter app's check as who, 15 seconds after the last
// one, as the waiter's allowance asks.
func (c *cafe) checkAt(who *actor.Actor, table, key string, body map[string]any) answer {
	c.t.Helper()
	c.clock.Advance(15 * time.Second)
	return c.doKey(who, "POST", "/tables/"+table+"/payments/check", key, body)
}

func TestTheAppChecksAReceiptAtATable(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	seven, free := c.tableOf(v), c.table(c.bole, 3).String()

	// What is refused before Goom Verify is asked.
	c.checkAt(c.hana, seven, "", c.appCheck("telebirr", "CK11ROUND1")).refused(404, payments.CodeNoTable)
	c.checkAt(c.dawit, "x", "", c.appCheck("telebirr", "CK11ROUND1")).refused(404, payments.CodeNoTable)
	c.checkAt(c.dawit, seven, "", c.appCheck("telebirr", "CK11")).refused(400, apierr.CodeBadRequest)
	noFirst := c.appCheck("telebirr", "CK11ROUND1")
	delete(noFirst, "first_try")
	c.checkAt(c.dawit, seven, "", noFirst).refused(400, apierr.CodeBadRequest)
	c.checkAt(c.dawit, seven, "", c.appCheck("zemen", "CK11ROUND1")).refused(400, payments.CodeNoBank)
	notOurs := c.appCheck("telebirr", "CK11ROUND1")
	notOurs["into_bank"] = "dashen"
	c.checkAt(c.dawit, seven, "", notOurs).refused(400, payments.CodeNoBank)
	c.checkAt(c.dawit, free, "", c.appCheck("telebirr", "CK11ROUND1")).refused(409, payments.CodeNothingToPay)
	if n := len(c.partner.Checks()); n != 0 {
		t.Fatalf("Goom Verify was asked %d times", n)
	}

	// Verified: 870 on 860, 10 of it rounding, and the table is paid. The
	// app's first try is Goom Verify's scanned_at.
	body := c.appCheck("telebirr", "CK11ROUND1")
	body["into_bank"] = "telebirr" // the bank paid from: no bank to bank
	c.partner.Answer(partnertest.Verified(87000, "telebirr", "CK11ROUND1"))
	key := "check-" + seven + "-CK11ROUND1-" + body["first_try"].(time.Time).Format(time.RFC3339Nano)
	got := c.checkAt(c.dawit, seven, key, body).result()
	p := got.Payment
	if got.Outcome != "verified" || !got.Closed || got.Left != 0 || p == nil {
		t.Fatalf("answer = %+v", got)
	}
	if p.Method != "checked" || p.Amount != 87000 || p.Applied != 86000 || p.Rounding != 1000 || p.Tip != 0 ||
		p.By != "Dawit Bekele" || *p.Bank != "telebirr" || p.IntoBank != nil || *p.Reference != "CK11ROUND1" {
		t.Errorf("payment = %+v", p)
	}
	// Who paid, as the bank gave it: the result's "Paid by" (0.27.2).
	if p.Payer == nil || *p.Payer != "Abebe Kebede" {
		t.Errorf("payer = %v", p.Payer)
	}
	sent := c.partner.Checks()[0]
	if sent.ToBank != "" || sent.ScannedAt == nil || !sent.ScannedAt.Equal(body["first_try"].(time.Time)) {
		t.Errorf("Goom Verify was asked %+v", sent)
	}

	// The same key again, after the table closed: the first answer, and
	// Goom Verify is not asked again.
	again := c.checkAt(c.dawit, seven, key, body).result()
	if again.Payment == nil || again.Payment.ID != p.ID || !again.Closed {
		t.Errorf("again = %+v", again)
	}
	if n := len(c.partner.Checks()); n != 1 {
		t.Errorf("Goom Verify was asked %d times", n)
	}
	// Another receipt: the table owes nothing, and no receipt is used up.
	c.checkAt(c.dawit, seven, "another", c.appCheck("telebirr", "CK11OTHER1")).refused(409, payments.CodeNothingToPay)
	if n := len(c.partner.Checks()); n != 1 {
		t.Errorf("Goom Verify was asked %d times", n)
	}
}

// Every answer of Goom Verify, and the cafe's own, in the app's words: only
// verified pays; the others leave what is left.
func TestTheAppsCheckOutcomes(t *testing.T) {
	c := newCafe(t)
	seven := c.tableOf(c.visit(c.bole, 7, 86000))
	cbe := "cbe"
	for i, tc := range []struct {
		answer goomverify.CheckResult
		want   string
	}{
		{goomverify.CheckResult{Result: goomverify.NotFound}, "not_found"},
		{goomverify.CheckResult{Result: goomverify.WrongAccount}, "wrong_account"},
		{goomverify.CheckResult{Result: goomverify.WrongAccount, LandedBank: &cbe}, "other_bank"},
		{goomverify.CheckResult{Result: goomverify.OldReceipt}, "old"},
		{goomverify.CheckResult{Result: goomverify.BankSlow}, "try_again"},
		{goomverify.CheckResult{Result: goomverify.BankDown}, "bank_down"},
		{goomverify.CheckResult{Result: goomverify.BankOff}, "bank_down"},
		{goomverify.CheckResult{Result: goomverify.Invalid}, "invalid"},
	} {
		c.partner.Answer(tc.answer)
		got := c.checkAt(c.dawit, seven, "", c.appCheck("telebirr", "CK11OUTCOME"+string(rune('A'+i)))).result()
		if got.Outcome != tc.want || got.Payment != nil || got.Left != 86000 || got.Closed ||
			(got.OtherBank != nil) != (tc.want == "other_bank") {
			t.Errorf("%s: %+v", tc.answer.Result, got)
		}
		if tc.want == "other_bank" && *got.OtherBank != "cbe" {
			t.Errorf("other_bank = %s", *got.OtherBank)
		}
	}
	// The cafe's own: Goom Verify refuses the cafe's key, or does not answer.
	c.partner.Refuse(goomverify.KeyInvalid)
	if got := c.checkAt(c.dawit, seven, "", c.appCheck("telebirr", "CK11REFUSED")).result(); got.Outcome != "bank_down" {
		t.Errorf("checks off: %+v", got)
	}
	c.partner.Refuse("")
	c.partner.Unreachable(true)
	if got := c.checkAt(c.dawit, seven, "", c.appCheck("telebirr", "CK11NOANSWER")).result(); got.Outcome != "try_again" {
		t.Errorf("no answer: %+v", got)
	}
}

// A receipt used before says where, only when it was at a table of the
// branch.
func TestTheAppSaysWhereAReceiptWasUsed(t *testing.T) {
	c := newCafe(t)
	seven, eight := c.tableOf(c.visit(c.bole, 7, 86000)), c.tableOf(c.visit(c.bole, 8, 54000))
	nine := c.tableOf(c.visit(c.piassa, 9, 54000))
	c.partner.Answer(partnertest.Verified(86000, "telebirr", "CK11ONCE01"), partnertest.Verified(86000, "telebirr", "CK11ONCE01"),
		partnertest.Verified(86000, "telebirr", "CK11ONCE01"))
	first := c.checkAt(c.dawit, seven, "", c.appCheck("telebirr", "CK11ONCE01")).result()
	here := c.checkAt(c.dawit, eight, "", c.appCheck("telebirr", "CK11ONCE01")).result()
	if here.Outcome != "already_used" || here.Payment != nil || here.Left != 54000 || here.UsedTable == nil ||
		*here.UsedTable != "T7" || !here.UsedAt.Equal(first.Payment.At) {
		t.Errorf("at Bole: %+v", here)
	}
	there := c.checkAt(c.hana, nine, "", c.appCheck("telebirr", "CK11ONCE01")).result()
	if there.Outcome != "already_used" || there.UsedTable != nil || there.UsedAt != nil {
		t.Errorf("at Piassa: %+v", there)
	}
}

func TestTheAppPaysByHand(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	seven := c.tableOf(v)
	cash := "/tables/" + seven + "/payments/cash"
	notChecked := "/tables/" + seven + "/payments/not-checked"

	c.doKey(c.dawit, "POST", cash, "", map[string]any{}).refused(400, apierr.CodeBadRequest)
	c.doKey(c.dawit, "POST", cash, "", map[string]any{"amount": 0}).refused(400, payments.CodeNoAmount)
	c.doKey(c.hana, "POST", cash, "", map[string]any{"amount": 100}).refused(404, payments.CodeNoTable)
	c.doKey(c.dawit, "POST", notChecked, "", map[string]any{"amount": 100}).refused(400, apierr.CodeBadRequest)
	c.doKey(c.dawit, "POST", notChecked, "", map[string]any{"bank": "zemen", "amount": 100}).refused(400, payments.CodeNoBank)

	// 300 in cash, sent twice: one payment.
	first := c.doKey(c.dawit, "POST", cash, "cash-1", map[string]any{"amount": 30000}).result()
	again := c.doKey(c.dawit, "POST", cash, "cash-1", map[string]any{"amount": 30000}).result()
	p := first.Payment
	if first.Outcome != "verified" || first.Left != 56000 || first.Closed || p == nil || p.Method != "cash" ||
		p.Amount != 30000 || p.Applied != 30000 || p.Bank != nil || p.By != "Dawit Bekele" {
		t.Errorf("cash = %+v %+v", first, p)
	}
	if again.Payment == nil || again.Payment.ID != p.ID || c.count(`SELECT count(*) FROM payments`) != 1 {
		t.Errorf("cash again = %+v", again)
	}
	// 600 paid, not checked, on 560: 40 over is all tip, and the table is
	// paid.
	last := c.doKey(c.dawit, "POST", notChecked, "", map[string]any{"bank": "cbe", "amount": 60000}).result()
	if q := last.Payment; !last.Closed || last.Left != 0 || q.Method != "not_checked" || *q.Bank != "cbe" ||
		q.Applied != 56000 || q.Tip != 4000 || q.Rounding != 0 {
		t.Errorf("not checked = %+v %+v", last, q)
	}
	if c.service.by(v) != c.dawit.StaffID {
		t.Error("the visit was not settled")
	}
	c.doKey(c.dawit, "POST", cash, "cash-2", map[string]any{"amount": 100}).refused(409, payments.CodeNothingToPay)
}

func TestTheAppsPrintedReceipt(t *testing.T) {
	c := newCafe(t)
	v := c.visit(c.bole, 7, 86000)
	seven, eight, nine := c.tableOf(v), c.tableOf(c.visit(c.bole, 8, 54000)), c.tableOf(c.visit(c.bole, 9, 20000))
	free := c.table(c.bole, 3).String()
	printed := func(table string) string { return "/tables/" + table + "/printed-receipt" }

	c.do(c.dawit, "PUT", printed(seven), map[string]any{"number": "FS-1"}).refused(400, apierr.CodeBadRequest)
	c.do(c.dawit, "PUT", printed(seven), map[string]any{"number": strings.Repeat("9", 41), "total": 1}).refused(400, apierr.CodeBadRequest)
	c.do(c.hana, "PUT", printed(seven), map[string]any{"number": "FS-1", "total": 1}).refused(404, payments.CodeNoTable)
	c.do(c.dawit, "PUT", printed(free), map[string]any{"number": "FS-1", "total": 1}).refused(409, payments.CodeNothingToPay)

	// Trimmed and upper-cased; the waiter changed what the phone read.
	if a := c.do(c.dawit, "PUT", printed(seven), map[string]any{"number": " fs-0042 ", "total": 90000, "edited": true}); a.status != 204 {
		t.Fatalf("save: %d %s", a.status, a.body)
	}
	b := c.bill(v)
	if r := b.PrintedReceipt; r == nil || r.Number != "FS-0042" || r.TotalCents != 90000 || !r.Edited || r.ReadTotalCents != nil || b.DueCents != 90000 {
		t.Errorf("bill = %+v %+v", b, r)
	}
	c.do(c.dawit, "PUT", printed(eight), map[string]any{"number": "FS-0042", "total": 1}).refused(409, payments.CodeReceiptUsed)
	// A number that could not be read is still used, at any table.
	for _, table := range []string{eight, nine} {
		if a := c.do(c.dawit, "PUT", printed(table), map[string]any{"number": "", "total": 50000}); a.status != 204 {
			t.Errorf("no number: %d %s", a.status, a.body)
		}
	}

	// Cleared: what is due follows the items again. Clearing none, or at a
	// free table, does nothing.
	for range 2 {
		if a := c.do(c.dawit, "DELETE", printed(seven), nil); a.status != 204 {
			t.Errorf("clear: %d %s", a.status, a.body)
		}
	}
	if a := c.do(c.dawit, "DELETE", printed(free), nil); a.status != 204 {
		t.Errorf("clear a free table: %d %s", a.status, a.body)
	}
	if b := c.bill(v); b.PrintedReceipt != nil || b.DueCents != 86000 {
		t.Errorf("bill = %+v", b)
	}
	if n := c.count(`SELECT count(*) FROM audit_log WHERE action = 'printed_receipt.cleared' AND thing_id = $1`, v); n != 1 {
		t.Errorf("%d printed_receipt.cleared entries", n)
	}
	// The visit's own path still asks for a number.
	if a := c.do(c.dawit, "PUT", "/visits/"+v.String()+"/printed-receipt", map[string]any{"number": "", "total_cents": 1}); a.status != 422 {
		t.Errorf("no number on the visit's path: %d %s", a.status, a.body)
	}
}

func TestTheAppPaysTablesTogether(t *testing.T) {
	c := newCafe(t)
	v7, v8, v9 := c.visit(c.bole, 7, 86000), c.visit(c.bole, 8, 54000), c.visit(c.bole, 9, 20000)
	seven, eight, nine := c.tableOf(v7), c.tableOf(v8), c.tableOf(v9)
	free := c.table(c.bole, 3).String()
	together := func(table string) string { return "/tables/" + table + "/pay-together" }
	with := func(other string) map[string]any { return map[string]any{"other_table_id": other} }

	c.do(c.dawit, "POST", together(seven), with(seven)).refused(409, payments.CodeSameTable)
	c.do(c.dawit, "POST", together(seven), with(free)).refused(409, payments.CodeNotOpen)
	c.do(c.dawit, "POST", together(seven), with("x")).refused(404, payments.CodeNoTable)
	c.do(c.hana, "POST", together(seven), with(eight)).refused(404, payments.CodeNoTable)

	// 7 with 8, then 9 with 8: 9 joins the whole group.
	for _, pair := range [][2]string{{seven, eight}, {nine, eight}} {
		if a := c.do(c.dawit, "POST", together(pair[0]), with(pair[1])); a.status != 204 {
			t.Fatalf("together: %d %s", a.status, a.body)
		}
	}
	c.do(c.dawit, "POST", together(eight), with(seven)).refused(409, payments.CodeSameTable)
	if n := c.count(`SELECT count(*) FROM pay_group_visits gv JOIN pay_groups g ON g.id = gv.pay_group_id WHERE g.state = 'open'`); n != 3 {
		t.Errorf("the open group has %d tables", n)
	}
	if n := c.count(`SELECT count(*) FROM audit_log WHERE action IN ('pay_group.made', 'pay_group.undone')`); n != 3 {
		t.Errorf("%d audit entries", n)
	}
	// Any table of the group pays the whole bill.
	paid := c.doKey(c.dawit, "POST", "/tables/"+nine+"/payments/cash", "", map[string]any{"amount": 10000}).result()
	if paid.Left != 150000 {
		t.Errorf("paid = %+v", paid)
	}
	// Once paid in part, the group stays, and takes no other table.
	ten := c.tableOf(c.visit(c.bole, 10, 1000))
	c.do(c.dawit, "DELETE", together(seven), nil).refused(409, payments.CodeAlreadyPaying)
	c.do(c.dawit, "POST", together(ten), with(seven)).refused(409, payments.CodeAlreadyPaying)

	// Undone before a payment: each table pays alone. Undoing it again, or
	// at a table that pays alone, does nothing.
	eleven := c.tableOf(c.visit(c.bole, 11, 1000))
	if a := c.do(c.dawit, "POST", together(ten), with(eleven)); a.status != 204 {
		t.Fatalf("together: %d %s", a.status, a.body)
	}
	for range 2 {
		if a := c.do(c.dawit, "DELETE", together(eleven), nil); a.status != 204 {
			t.Errorf("undo: %d %s", a.status, a.body)
		}
	}
	if a := c.do(c.dawit, "DELETE", together(free), nil); a.status != 204 {
		t.Errorf("undo at a free table: %d %s", a.status, a.body)
	}
	if n := c.count(`SELECT count(*) FROM pay_groups WHERE state = 'open'`); n != 1 {
		t.Errorf("%d open groups", n)
	}
	// The other table paid in part is already paying too.
	c.doKey(c.dawit, "POST", "/tables/"+eleven+"/payments/cash", "", map[string]any{"amount": 500}).result()
	c.do(c.dawit, "POST", together(ten), with(eleven)).refused(409, payments.CodeAlreadyPaying)
}
