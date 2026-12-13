package app_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The end-to-end visit (GOO-50), run against a test server over HTTPS by
// deploy/test/e2e.sh, through the API alone, as each person of a visit
// would: the owner sets up a branch of its own, "E2E <time>"; its manager
// gives the waiter the tables; a guest orders from a sticker; the waiter's
// phone is buzzed, confirms, takes a printed receipt and the payment (the
// fake Goom Verify checks it); the guest rates; the day's report adds it up.
// Each run leaves its branch there to look at.
//
// Besides examples_test.go's settings it reads:
//
//	GOOMCAFE_E2E_PUSH_TOKEN  the waiter's phone's token: e2e.sh finds the buzz
//	                         in the relay's log by it
//	GOOMCAFE_E2E_OUT         optional: a folder where it writes e2e.json,
//	                         what the waiter app's part needs (table 2 is
//	                         left for it)
func TestAWholeVisitOnATestServer(t *testing.T) {
	base := os.Getenv("GOOMCAFE_TEST_SERVER_URL")
	if base == "" {
		t.Skip("GOOMCAFE_TEST_SERVER_URL is not set: deploy/test/e2e.sh runs this against a test server")
	}
	ts := newTestServer(t, base)
	ts.login(os.Getenv("GOOMCAFE_TEST_SERVER_PHONE"), os.Getenv("GOOMCAFE_TEST_SERVER_PASSWORD"))
	owner := &visitor{ts: ts, token: ts.token}
	now := time.Now().UTC()
	run := strconv.FormatInt(now.Unix(), 36) // in this run's receipt numbers

	// --- The owner: a branch, its menu, and its account at Telebirr ---------
	name := "E2E " + now.Format("2006-01-02 15:04:05")
	branch := owner.id("POST", "/branches", map[string]any{"name": name}, 201)
	t.Logf("the branch %q", name)
	menu := owner.id("POST", "/menus", map[string]any{"name": "E2E menu", "branch_id": branch}, 201)
	drinks := owner.id("POST", "/menus/"+menu+"/categories", map[string]any{"name": "Hot drinks", "name_am": "ትኩስ መጠጦች"}, 201)
	food := owner.id("POST", "/menus/"+menu+"/categories", map[string]any{"name": "Food", "name_am": "ምግብ"}, 201)
	macchiato := owner.id("POST", "/menus/"+menu+"/items", map[string]any{"category_id": drinks, "name": "Macchiato", "name_am": "ማኪያቶ", "price_cents": 2500}, 201)
	owner.id("POST", "/menu-items/"+macchiato+"/sizes", map[string]any{"name": "Small", "price_cents": 2500}, 201)
	large := owner.id("POST", "/menu-items/"+macchiato+"/sizes", map[string]any{"name": "Large", "name_am": "ትልቅ", "price_cents": 3500}, 201)
	tibs := owner.id("POST", "/menus/"+menu+"/items", map[string]any{"category_id": food, "name": "Tibs", "name_am": "ጥብስ", "price_cents": 30000}, 201)
	shiro := owner.id("POST", "/menus/"+menu+"/items", map[string]any{"category_id": food, "name": "Shiro", "name_am": "ሽሮ", "price_cents": 18000}, 201)

	// Goom Verify's banks: on a server just set up, they come with the
	// first refresh after its key is stored, within a minute.
	for wait := 0; ; wait++ {
		var banks struct {
			CheckedAt *time.Time `json:"checked_at"`
		}
		owner.do("GET", "/branches/"+branch+"/banks", nil, 200, &banks)
		if banks.CheckedAt != nil {
			break
		}
		if wait == 0 {
			t.Log("waiting for Goom Verify's banks (the first refresh after its key is stored)")
		}
		if wait == 90 {
			t.Fatal("Goom Verify's banks never came: is its key stored? deploy/test/README.md, \"The two keys\"")
		}
		time.Sleep(time.Second)
	}

	// The cafe's other accounts stay: the list is replaced whole.
	var accounts struct {
		Accounts []map[string]any `json:"accounts"`
	}
	owner.do("GET", "/bank-accounts", nil, 200, &accounts)
	accounts.Accounts = append(accounts.Accounts, map[string]any{"branch_id": branch, "bank": "telebirr", "number": "09" + strconv.FormatInt(now.Unix()%100000000, 10)})
	if a := owner.send("PUT", "/bank-accounts", map[string]any{"accounts": accounts.Accounts}); a.status != 200 {
		t.Fatalf("the Telebirr account: %d %s (is the Goom Verify key stored? deploy/test/README.md, \"The two keys\")", a.status, a.body)
	}

	// --- Its manager: the waiter, two tables, the evening's shift -----------
	var made struct {
		Code string `json:"code"`
	}
	owner.do("POST", "/branches/"+branch+"/staff", map[string]any{"name": "Sara E2E", "role": "manager", "pin": "2468"}, 201, &made)
	manager := &visitor{ts: ts}
	manager.signIn("/auth/login/staff", map[string]any{"code": made.Code, "pin": "2468"})
	var waiterMade struct {
		ID   string `json:"id"`
		Code string `json:"code"`
	}
	manager.do("POST", "/branches/"+branch+"/staff", map[string]any{"name": "Dawit E2E", "role": "waiter", "pin": "4826"}, 201, &waiterMade)
	area := manager.id("POST", "/branches/"+branch+"/areas", map[string]any{"name": "Hall", "name_am": "አዳራሽ"}, 201)
	tables := map[int]string{}
	for n := 1; n <= 2; n++ {
		tables[n] = manager.id("POST", "/branches/"+branch+"/tables", map[string]any{"area_id": area, "number": n}, 201)
	}
	shift := manager.id("POST", "/branches/"+branch+"/shifts", map[string]any{"name": "Evening"}, 201)
	manager.do("PUT", "/shifts/"+shift+"/assignments", map[string]any{"assignments": []map[string]string{
		{"table_id": tables[1], "staff_id": waiterMade.ID}, {"table_id": tables[2], "staff_id": waiterMade.ID},
	}}, 200, nil)
	manager.do("POST", "/shifts/"+shift+"/open", nil, 200, nil)
	var sheet struct {
		Stickers []struct {
			Number int    `json:"number"`
			URL    string `json:"url"`
		} `json:"stickers"`
	}
	manager.do("GET", "/branches/"+branch+"/stickers", nil, 200, &sheet)
	stickers := map[int]string{}
	for _, s := range sheet.Stickers {
		_, stickers[s.Number], _ = strings.Cut(s.URL, "/t/")
	}

	// --- The waiter signs in on the app, ready for the shift ---------------
	waiter := &visitor{ts: ts}
	waiter.signIn("/sessions", map[string]any{"staff_code": waiterMade.Code, "pin": "4826", "device_id": "e2e-phone-" + run})
	waiter.do("PUT", "/me/push-token", map[string]any{"token": os.Getenv("GOOMCAFE_E2E_PUSH_TOKEN")}, 204, nil)
	waiter.do("PUT", "/me/shift", map[string]any{"on_shift": true}, 204, nil)

	// --- A guest at table 1 orders: 2 large macchiatos and a tibs ----------
	guest := &visitor{ts: ts}
	guest.join(stickers[1])
	var order struct {
		ID    string `json:"id"`
		State string `json:"state"`
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	guest.do("POST", "/guest/orders", map[string]any{"client_id": uuid.NewString(), "items": []map[string]any{
		{"item_id": macchiato, "size_id": large, "quantity": 2},
		{"item_id": tibs, "quantity": 1},
	}}, 201, &order)
	if order.State != "waiting" || len(order.Items) != 2 {
		t.Fatalf("the guest's order: %+v", order)
	}
	// A phone gets one buzz a minute at most, and what waits is grouped
	// ("2 new things"): the order's buzz goes alone (the buzz job runs every
	// 2 seconds) before the bill is asked for.
	time.Sleep(4 * time.Second)
	t.Log("table 1: the guest's order is waiting; the waiter's phone is buzzed (e2e.sh finds it in the relay's log)")

	// --- The waiter confirms it; the guest asks for the bill ----------------
	waiter.key = "confirm-" + run
	waiter.do("POST", "/tables/"+tables[1]+"/orders/"+order.ID+"/confirm", nil, 204, nil)
	waiter.key = ""
	guest.do("POST", "/guest/calls", map[string]any{"kind": "bill"}, 200, nil)
	var visit struct {
		TotalCents int64 `json:"total_cents"`
	}
	guest.do("GET", "/guest/visit", nil, 200, &visit)
	if visit.TotalCents != 2*3500+30000 {
		t.Fatalf("the guest's bill: %d", visit.TotalCents)
	}
	t.Log("table 1: confirmed, 370 birr; the guest asked for the bill")

	// --- A printed receipt for it, then paying: Telebirr, then cash --------
	waiter.do("PUT", "/tables/"+tables[1]+"/printed-receipt", map[string]any{"number": "E2E-" + run, "total": 37000}, 204, nil)
	type paid struct {
		Outcome string `json:"outcome"`
		Left    int64  `json:"left"`
		Closed  bool   `json:"closed"`
	}
	var checked, cash paid
	waiter.key = "check-" + run
	waiter.do("POST", "/tables/"+tables[1]+"/payments/check", map[string]any{
		"bank": "telebirr", "reference": "FT" + strings.ToUpper(run) + "E2E-200", "read_from": "typed", "first_try": time.Now().UTC(),
	}, 200, &checked)
	if checked != (paid{"verified", 17000, false}) {
		t.Fatalf("Telebirr, 200 birr: %+v", checked)
	}
	waiter.key = "cash-" + run
	waiter.do("POST", "/tables/"+tables[1]+"/payments/cash", map[string]any{"amount": 20000}, 200, &cash)
	waiter.key = ""
	if cash != (paid{"verified", 0, true}) {
		t.Fatalf("cash, 200 birr: %+v", cash)
	}
	t.Log("table 1: a printed receipt; 200 birr by Telebirr, checked by the fake Goom Verify; 200 birr cash closes it, 30 birr tip")

	// --- The guest rates: 5 stars, and a thumb for the tibs ----------------
	var can struct {
		CanRate bool `json:"can_rate"`
	}
	guest.do("GET", "/guest/rating", nil, 200, &can)
	if !can.CanRate {
		t.Fatal("the guest may not rate a paid visit")
	}
	guest.do("POST", "/guest/rating/stars", map[string]any{"stars": 5}, 201, nil)
	guest.do("POST", "/guest/rating/dishes", map[string]any{"order_item_id": order.Items[1].ID, "thumb": "up"}, 201, nil)
	t.Log("table 1: the guest gave 5 stars, and a thumb up for the tibs")

	// --- The day's report: the visit, the money, the waiter's stars ---------
	var today struct {
		Totals struct {
			Payments   int   `json:"payments"`
			TakenCents int64 `json:"taken_cents"`
			BankCents  int64 `json:"bank_cents"`
			CashCents  int64 `json:"cash_cents"`
			TipCents   int64 `json:"tip_cents"`
			SalesCents int64 `json:"sales_cents"`
			Balanced   bool  `json:"balanced"`
		} `json:"totals"`
		ReceiptDifferences []any `json:"receipt_differences"`
		OpenTables         []any `json:"open_tables"`
		People             []struct {
			Name          string   `json:"name"`
			TablesSettled int      `json:"tables_settled"`
			Ratings       int      `json:"ratings"`
			StarsAverage  *float64 `json:"stars_average"`
		} `json:"people"`
	}
	manager.do("GET", "/branches/"+branch+"/today", nil, 200, &today)
	tt := today.Totals
	if tt.Payments != 2 || tt.TakenCents != 40000 || tt.BankCents != 20000 || tt.CashCents != 20000 || tt.TipCents != 3000 ||
		tt.SalesCents != 37000 || !tt.Balanced || len(today.ReceiptDifferences) != 0 || len(today.OpenTables) != 0 {
		t.Fatalf("the day so far: %+v, receipts that differ %v, open tables %v", tt, today.ReceiptDifferences, today.OpenTables)
	}
	stars := false
	for _, p := range today.People {
		if p.Name == "Dawit E2E" {
			stars = p.TablesSettled == 1 && p.Ratings == 1 && p.StarsAverage != nil && *p.StarsAverage == 5
		}
	}
	if !stars {
		t.Fatalf("the waiter's numbers in the day's report: %+v", today.People)
	}
	t.Log("the day's report: 2 payments, 400 birr taken (370 sales, 30 tip), balanced; Dawit E2E: 1 table, 5 stars")

	// --- What the waiter app's part needs: table 2 is its own --------------
	if out := os.Getenv("GOOMCAFE_E2E_OUT"); out != "" {
		data, err := json.MarshalIndent(map[string]any{
			"branch": name, "waiter_code": waiterMade.Code, "waiter_pin": "4826",
			"table": tables[2], "sticker": stickers[2], "run": run,
			"items": map[string]any{"macchiato": macchiato, "large": large, "tibs": tibs, "shiro": shiro},
		}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, "e2e.json"), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// visitor is one person of the visit: a login's token, a guest phone's
// cookie, or neither; and the Idempotency-Key of its next request, if any.
type visitor struct {
	ts     *testServer
	token  string
	cookie string
	key    string
}

type sent struct {
	status int
	body   []byte
}

func (v *visitor) send(method, path string, body any) sent {
	v.ts.t.Helper()
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			v.ts.t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, v.ts.base+path, r)
	if err != nil {
		v.ts.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if v.token != "" {
		req.Header.Set("Authorization", "Bearer "+v.token)
	}
	if v.cookie != "" {
		req.Header.Set("Cookie", v.cookie)
	}
	if v.key != "" {
		req.Header.Set("Idempotency-Key", v.key)
	}
	resp, err := v.ts.client.Do(req)
	if err != nil {
		v.ts.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		v.ts.t.Fatal(err)
	}
	if method == "POST" && strings.HasSuffix(path, "/join") {
		for _, c := range resp.Cookies() {
			if c.Name == "goomcafe_guest" {
				v.cookie = c.Name + "=" + c.Value
			}
		}
	}
	return sent{resp.StatusCode, answer}
}

// do wants status, and reads the answer into out (nil: not read).
func (v *visitor) do(method, path string, body any, status int, out any) {
	v.ts.t.Helper()
	a := v.send(method, path, body)
	if a.status != status {
		v.ts.t.Fatalf("%s %s: %d %s, want %d", method, path, a.status, a.body, status)
	}
	if out != nil {
		if err := json.Unmarshal(a.body, out); err != nil {
			v.ts.t.Fatalf("%s %s: %v: %s", method, path, err, a.body)
		}
	}
}

func (v *visitor) id(method, path string, body any, status int) string {
	v.ts.t.Helper()
	var res struct {
		ID string `json:"id"`
	}
	v.do(method, path, body, status, &res)
	if res.ID == "" {
		v.ts.t.Fatalf("%s %s: no id", method, path)
	}
	return res.ID
}

// signIn logs in at path, and keeps the token.
func (v *visitor) signIn(path string, body any) {
	v.ts.t.Helper()
	var res struct {
		Token string `json:"token"`
	}
	v.do("POST", path, body, 200, &res)
	v.token = res.Token
}

// join opens a sticker as a new guest's phone, and keeps its cookie.
func (v *visitor) join(sticker string) {
	v.ts.t.Helper()
	v.do("POST", "/guest/tables/"+sticker+"/join", nil, 200, nil)
	if v.cookie == "" {
		v.ts.t.Fatal("opening the sticker gave no guest cookie")
	}
}
