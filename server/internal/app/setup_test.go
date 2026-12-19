package app

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/config"
	"goomcafe.et/server/internal/goomverify/partnertest"
	"goomcafe.et/server/internal/keys"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/secretbox"
	"goomcafe.et/server/internal/setup"
)

// TestSettingUpACafe is phase B2's setup test (docs/BACKEND-PLAN.md,
// section 5): through the API only, with the real server and real logins,
// a cafe is set up the way its owner and a manager would set it up.
//
// It is kept, and it grows: each task of the phase adds its part (tables,
// menus, shifts, phones), and its result becomes the starting data of the
// tests of B3, B4 and B5.
//
// At the end it walks the route table, for guarantee 4: every route that
// changes something at level manager or owner was called, and every call
// that succeeded left an audit entry, by its caller. A new route of that
// kind fails this test until the scenario calls it.
func TestSettingUpACafe(t *testing.T) {
	// Goom Verify is a stand-in, and the cafe's partner key there is stored
	// before the server starts, as an installation stores it.
	partner := partnertest.New(t)
	base, _, _, database := startServerWith(t, func(c *config.Config, database *db.DB) {
		c.GoomVerifyURL = partner.URL
		err := keys.New(database, secretbox.New(c.SecretKey.Reveal())).Set(context.Background(), keys.GoomVerify, partnertest.Key)
		if err != nil {
			t.Fatal(err)
		}
	})
	api := newClient(t, base, database)

	res, err := setup.Run(context.Background(), database, setup.Input{
		CafeName: "Entoto Cafe", Calendar: "ethiopian", VATRateBP: 1500,
		OwnerName: "Almaz Tesfaye", OwnerPhone: "0911234567",
	})
	if err != nil {
		t.Fatal(err)
	}
	owner := api.loginOwner("0911234567", res.Password)

	// --- The owner: the cafe, its branches, his own settings (GOO-86) -------
	api.ok(owner, "PATCH", "/cafe", map[string]any{"languages": []string{"am", "en"}, "address": "Bole road, Addis Ababa"}, 200)
	bole := api.ok(owner, "POST", "/branches", map[string]any{"name": "Bole", "address": "Next to the stadium"}, 201).id()
	piassa := api.ok(owner, "POST", "/branches", map[string]any{"name": "Piassa"}, 201).id()
	api.ok(owner, "PATCH", "/branches/"+piassa, map[string]any{"address": "Opposite the cinema"}, 200)
	api.ok(owner, "PATCH", "/me/settings", map[string]any{"show_setup_tools": true}, 200)
	// A new password ends the owner's other logins and answers a new one.
	owner = api.withToken(owner, api.ok(owner, "PUT", "/me/password",
		map[string]any{"current_password": res.Password, "new_password": "ቡና is served at nine"}, 200))
	// A new mobile number to log in with (0.32.0): the next login uses it; then
	// back to the first, which the rest of the scenario logs in with.
	api.ok(owner, "PUT", "/me/phone", map[string]any{"current_password": "ቡና is served at nine", "phone": "0922 000 111"}, 200)
	api.loginOwner("0922000111", "ቡና is served at nine")
	api.ok(owner, "PUT", "/me/phone", map[string]any{"current_password": "ቡና is served at nine", "phone": "0911234567"}, 200)

	// Only the owner adds a manager.
	saraID := api.ok(owner, "POST", "/branches/"+bole+"/staff", map[string]any{"name": "Sara Haile", "role": "manager", "code": "M01", "pin": "2468"}, 201).id()
	api.ok(owner, "POST", "/branches/"+piassa+"/staff", map[string]any{"name": "Meron Ayele", "role": "manager", "code": "M02", "pin": "1357"}, 201)
	sara := api.loginManager("M01", "2468")

	// --- Bole's manager: her waiters (GOO-86) --------------------------------
	dawit := api.ok(sara, "POST", "/branches/"+bole+"/staff", map[string]any{"name": "Dawit Bekele", "role": "waiter", "code": "1042", "pin": "1111"}, 201).id()
	api.ok(sara, "POST", "/branches/"+bole+"/staff", map[string]any{"name": "Abel Tadesse", "role": "waiter", "code": "1043", "pin": "2222"}, 201)
	// The third waiter gets a code from the server.
	tigistAdded := api.ok(sara, "POST", "/branches/"+bole+"/staff", map[string]any{"name": "Tigist Worku", "role": "waiter", "pin": "3333"}, 201)
	tigistCode := tigistAdded.field("code")

	// --- They sign in on their phones with their code and PIN (GOO-163) ------
	dawitsPhone, abelsPhone, tigistsPhone := phone{"dawits-phone"}, phone{"abels-phone"}, phone{"tigists-phone"}
	tigist := api.loginWaiter(tigistsPhone, tigistCode, "3333")
	// Not without the phone's id, and not at the staff pages' door.
	api.fails(phone{}, tigistCode, "3333")
	api.ok(person{}, "POST", "/auth/login/staff", map[string]string{"code": tigistCode, "pin": "3333"}, 400)

	api.ok(sara, "PATCH", "/staff/"+dawit, map[string]any{"name": "Dawit B. Bekele"}, 200)
	api.ok(sara, "PUT", "/staff/"+dawit+"/pin", map[string]any{"pin": "4444"}, 204)
	dawitIn := api.loginWaiter(dawitsPhone, "1042", "4444")
	api.ok(sara, "GET", "/branches/"+bole+"/staff", nil, 200)

	// Dawit signs in on an old phone too, and Sara signs it out: it is
	// signed out at once, and his own phone is not touched.
	fromOldPhone := api.loginWaiter(phone{"dawits-old-phone"}, "1042", "4444")
	var phones struct {
		Devices []struct {
			ID      string `json:"id"`
			StaffID string `json:"staff_id"`
		} `json:"devices"`
	}
	api.ok(sara, "GET", "/branches/"+bole+"/devices", nil, 200).decode(&phones)
	if len(phones.Devices) != 3 || phones.Devices[0].StaffID != dawit {
		t.Fatalf("Bole's phones, newest first: %+v", phones.Devices)
	}
	api.ok(sara, "DELETE", "/devices/"+phones.Devices[0].ID, nil, 204)
	if a := api.ok(fromOldPhone, "GET", "/me", nil, 401); a.field("code") != "signed_out" {
		t.Errorf("the removed phone's next request: %s", a.body)
	}
	api.ok(dawitIn, "GET", "/me", nil, 200)
	api.ok(sara, "GET", "/branches/"+bole+"/devices", nil, 200).decode(&phones)
	if len(phones.Devices) != 2 {
		t.Errorf("Bole has %d phones, want 2: %+v", len(phones.Devices), phones.Devices)
	}

	// A manager may not touch a manager, nor another branch.
	api.ok(sara, "POST", "/branches/"+bole+"/staff", map[string]any{"name": "Yonas", "role": "manager", "pin": "5555"}, 403)
	api.ok(sara, "GET", "/branches/"+piassa+"/staff", nil, 404)

	// --- A moved waiter sees only the new branch (GOO-86, "done when") ----
	names := api.ok(sara, "GET", "/branch-names", nil, 200)
	if !strings.Contains(string(names.body), piassa) {
		t.Fatalf("Piassa is not among the branch names: %s", names.body)
	}
	api.ok(sara, "POST", "/staff/"+tigist.id+"/move", map[string]any{"branch_id": piassa}, 200)
	// Her login of Bole stops at once.
	api.ok(tigist, "GET", "/me", nil, 401)
	// She logs in again from her phone, which moved with her, and Piassa is
	// all she sees.
	tigist = api.loginWaiter(tigistsPhone, tigistCode, "3333")
	if me := api.ok(tigist, "GET", "/me", nil, 200); me.field("branch_id") != piassa {
		t.Errorf("after the move /me says branch %s, want Piassa", me.field("branch_id"))
	}
	var branches struct {
		Branches []struct{ ID string } `json:"branches"`
	}
	api.ok(tigist, "GET", "/branches", nil, 200).decode(&branches)
	if len(branches.Branches) != 1 || branches.Branches[0].ID != piassa {
		t.Errorf("after the move she sees the branches %+v, want Piassa only", branches.Branches)
	}
	// Bole's manager no longer reaches her.
	api.ok(sara, "PATCH", "/staff/"+tigist.id, map[string]any{"name": "x"}, 404)

	// --- Switching a waiter off ends his login at once -----------------------
	abel := api.loginWaiter(abelsPhone, "1043", "2222")
	api.ok(sara, "PATCH", "/staff/"+abel.id, map[string]any{"active": false}, 200)
	api.ok(abel, "GET", "/me", nil, 401)
	api.fails(abelsPhone, "1043", "2222")

	// --- Bole's manager: its areas and 12 tables (GOO-123) ------------------
	hall := api.ok(sara, "POST", "/branches/"+bole+"/areas", map[string]any{"name": "Hall"}, 201).id()
	terrace := api.ok(sara, "POST", "/branches/"+bole+"/areas", map[string]any{"name": "Terrace", "name_am": "በረንዳ"}, 201).id()
	api.ok(sara, "PATCH", "/areas/"+hall, map[string]any{"name_am": "አዳራሽ"}, 200)
	table := map[int]string{}
	for n := 1; n <= 12; n++ {
		area := hall
		if n > 6 {
			area = terrace
		}
		table[n] = api.ok(sara, "POST", "/branches/"+bole+"/tables", map[string]any{"area_id": area, "number": n}, 201).id()
	}
	// Table 12 is moved inside.
	api.ok(sara, "PATCH", "/tables/"+table[12], map[string]any{"area_id": hall}, 200)
	api.ok(dawitIn, "GET", "/branches/"+bole+"/areas", nil, 200)
	api.ok(dawitIn, "GET", "/branches/"+bole+"/tables", nil, 200)

	// Table 7's sticker is replaced twice: the code it had in between opens
	// nothing (GOO-123, "done when"), and the last one opens table 7.
	before := stickerCode(api.ok(sara, "POST", "/tables/"+table[7]+"/sticker", nil, 200))
	now := stickerCode(api.ok(sara, "POST", "/tables/"+table[7]+"/sticker", nil, 200))
	api.ok(person{}, "GET", "/guest/tables/"+before, nil, 404)
	var opened struct {
		Table struct{ Number int } `json:"table"`
	}
	api.ok(person{}, "GET", "/guest/tables/"+now, nil, 200).decode(&opened)
	if opened.Table.Number != 7 {
		t.Errorf("table 7's sticker opens table %d", opened.Table.Number)
	}

	// The sticker sheet: 12 stickers, each opening its own table (GOO-125,
	// the server's part; the manager's page prints it).
	var sheet struct {
		Stickers []struct {
			Number int    `json:"number"`
			URL    string `json:"url"`
		} `json:"stickers"`
	}
	api.ok(sara, "GET", "/branches/"+bole+"/stickers", nil, 200).decode(&sheet)
	if len(sheet.Stickers) != 12 {
		t.Errorf("the sticker sheet has %d stickers, want 12", len(sheet.Stickers))
	}
	for _, s := range sheet.Stickers {
		_, code, _ := strings.Cut(s.URL, "/t/")
		api.ok(person{}, "GET", "/guest/tables/"+code, nil, 200).decode(&opened)
		if opened.Table.Number != s.Number {
			t.Errorf("table %d's sticker opens table %d", s.Number, opened.Table.Number)
		}
	}

	// --- The menu: the owner's shared menu, given to both branches ---------
	// (GOO-127; sizes, options and photos, GOO-152)
	shared := api.ok(owner, "POST", "/menus", map[string]any{"name": "Entoto menu", "branch_id": nil}, 201).id()
	drinks := api.ok(owner, "POST", "/menus/"+shared+"/categories", map[string]any{"name": "Hot drinks", "name_am": "ትኩስ መጠጦች"}, 201).id()
	food := api.ok(owner, "POST", "/menus/"+shared+"/categories", map[string]any{"name": "Food"}, 201).id()
	api.ok(owner, "PATCH", "/menu-categories/"+food, map[string]any{"name_am": "ምግብ"}, 200)
	// 30 items: 10 drinks in two sizes, then 20 dishes with two options.
	var sharedItems []string
	for n := 1; n <= 30; n++ {
		if n <= 10 {
			id := api.ok(owner, "POST", "/menus/"+shared+"/items", map[string]any{"category_id": drinks, "name": fmt.Sprintf("Drink %d", n), "price_cents": 2000 + 100*n}, 201).id()
			api.ok(owner, "POST", "/menu-items/"+id+"/sizes", map[string]any{"name": "Small", "price_cents": 2000 + 100*n}, 201)
			api.ok(owner, "POST", "/menu-items/"+id+"/sizes", map[string]any{"name": "Large", "name_am": "ትልቅ", "price_cents": 2800 + 100*n}, 201)
			sharedItems = append(sharedItems, id)
			continue
		}
		id := api.ok(owner, "POST", "/menus/"+shared+"/items", map[string]any{"category_id": food, "name": fmt.Sprintf("Dish %d", n-10), "price_cents": 15000 + 500*n}, 201).id()
		api.ok(owner, "POST", "/menu-items/"+id+"/options", map[string]any{"name": "Extra injera", "extra_price_cents": 1000}, 201)
		api.ok(owner, "POST", "/menu-items/"+id+"/options", map[string]any{"name": "No onion"}, 201)
		sharedItems = append(sharedItems, id)
	}
	// A large drink costs more; extra injera gets its Amharic name; the
	// first dish gets a photo.
	type menuItem struct {
		ID         string  `json:"id"`
		PriceCents int     `json:"price_cents"`
		PhotoURL   *string `json:"photo_url"`
		SoldOut    bool    `json:"sold_out"`
		Sizes      []struct {
			ID         string `json:"id"`
			PriceCents int    `json:"price_cents"`
		} `json:"sizes"`
		Options []struct {
			ID string `json:"id"`
		} `json:"options"`
	}
	var sharedMenu struct {
		Items []menuItem `json:"items"`
	}
	api.ok(owner, "GET", "/menus/"+shared, nil, 200).decode(&sharedMenu)
	api.ok(owner, "PATCH", "/item-sizes/"+sharedMenu.Items[0].Sizes[1].ID, map[string]any{"price_cents": 3200}, 200)
	api.ok(owner, "PATCH", "/item-options/"+sharedMenu.Items[10].Options[0].ID, map[string]any{"name_am": "ተጨማሪ እንጀራ"}, 200)
	api.ok(owner, "PUT", "/menu-items/"+sharedItems[10]+"/photo", pngPhoto(t), 200)
	api.ok(owner, "PATCH", "/menus/"+shared, map[string]any{"name": "Entoto winter menu"}, 200)
	var given struct {
		Results []struct {
			Outcome    string `json:"outcome"`
			ItemsAdded int    `json:"items_added"`
		} `json:"results"`
	}
	api.ok(owner, "POST", "/menus/"+shared+"/give", map[string]any{"branch_ids": []string{bole, piassa}}, 200).decode(&given)
	for _, r := range given.Results {
		if r.Outcome != "created" || r.ItemsAdded != 30 {
			t.Errorf("giving the menu: %+v", given.Results)
		}
	}

	// Sara changes Bole's copy: a drink costs more, a dish is sold out and
	// loses its photo, the next dish gets one of its own.
	var boleMenu struct {
		Items []menuItem `json:"items"`
	}
	api.ok(dawitIn, "GET", "/branches/"+bole+"/menu", nil, 200).decode(&boleMenu)
	api.ok(sara, "PATCH", "/menu-items/"+boleMenu.Items[0].ID, map[string]any{"price_cents": 2600}, 200)
	api.ok(sara, "PATCH", "/menu-items/"+boleMenu.Items[10].ID, map[string]any{"sold_out": true}, 200)
	api.ok(sara, "DELETE", "/menu-items/"+boleMenu.Items[10].ID+"/photo", nil, 204)
	api.ok(sara, "PUT", "/menu-items/"+boleMenu.Items[11].ID+"/photo", pngPhoto(t), 200)
	// The guest at table 7 sees it, and the photo opens; Piassa's copy is
	// not changed (GOO-127, "done when").
	var atTable struct {
		Menu struct {
			Items []menuItem `json:"items"`
		} `json:"menu"`
	}
	api.ok(person{}, "GET", "/guest/tables/"+now, nil, 200).decode(&atTable)
	items := atTable.Menu.Items
	if len(items) != 30 || items[0].PriceCents != 2600 || len(items[0].Sizes) != 2 || items[0].Sizes[1].PriceCents != 3200 ||
		!items[10].SoldOut || len(items[10].Options) != 2 || items[10].PhotoURL != nil || items[11].PhotoURL == nil {
		t.Errorf("the guest at table 7 sees %+v", items)
	} else if resp, err := http.Get(base + *items[11].PhotoURL); err != nil {
		t.Error(err)
	} else {
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("Content-Type") != "image/png" {
			t.Errorf("the photo at %s: %d %s", *items[11].PhotoURL, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
	}
	var piassaMenu struct {
		Items []menuItem `json:"items"`
	}
	api.ok(owner, "GET", "/branches/"+piassa+"/menu", nil, 200).decode(&piassaMenu)
	if items := piassaMenu.Items; len(items) != 30 || items[0].PriceCents != 2100 || items[10].SoldOut || items[10].PhotoURL == nil {
		t.Errorf("Piassa's copy changed with Bole's: %+v", items)
	}

	// --- Ingredients and recipes (GOO-47) --------------------------------------
	// Sara enters Bole's ingredients and what a dish uses: 250 g beef, 1
	// onion, 2 injera; "No onion" gives the onion back; a large drink has
	// lines of its own.
	ingredients := "/branches/" + bole + "/ingredients"
	beef := api.ok(sara, "POST", ingredients, map[string]any{"name": "Beef", "name_am": "ሥጋ", "unit": "g", "warn_at": 2000}, 201).id()
	onion := api.ok(sara, "POST", ingredients, map[string]any{"name": "Onion", "unit": "piece"}, 201).id()
	injera := api.ok(sara, "POST", ingredients, map[string]any{"name": "Injera", "unit": "piece", "warn_at": 20}, 201).id()
	coffee := api.ok(sara, "POST", ingredients, map[string]any{"name": "Coffee", "unit": "g"}, 201).id()
	api.ok(sara, "PATCH", "/ingredients/"+beef, map[string]any{"warn_at": 3000}, 200)
	dish := boleMenu.Items[10]
	api.ok(sara, "PUT", "/menu-items/"+dish.ID+"/recipe", map[string]any{"lines": []map[string]any{
		{"ingredient_id": beef, "amount": 250}, {"ingredient_id": onion, "amount": 1}, {"ingredient_id": injera, "amount": 2},
	}}, 200)
	api.ok(sara, "PUT", "/item-options/"+dish.Options[1].ID+"/recipe", map[string]any{"lines": []map[string]any{
		{"ingredient_id": onion, "amount": -1},
	}}, 200)
	api.ok(sara, "PUT", "/item-sizes/"+boleMenu.Items[0].Sizes[1].ID+"/recipe", map[string]any{"lines": []map[string]any{
		{"ingredient_id": coffee, "amount": 18},
	}}, 200)
	var recipe struct {
		Lines   []struct{ Amount int } `json:"lines"`
		Options []struct {
			Lines []struct{ Amount int } `json:"lines"`
		} `json:"options"`
	}
	api.ok(sara, "GET", "/menu-items/"+dish.ID+"/recipe", nil, 200).decode(&recipe)
	if len(recipe.Lines) != 3 || len(recipe.Options) != 2 || len(recipe.Options[1].Lines) != 1 || recipe.Options[1].Lines[0].Amount != -1 {
		t.Errorf("the dish's recipe: %+v", recipe)
	}
	api.ok(sara, "GET", ingredients, nil, 200)

	// --- Shifts: who serves which tables (GOO-153) -----------------------------
	// Bole's second waiter. The evening gives tables 1 to 6 to Dawit (the
	// task's "done when") and 7 to 12 to Yared.
	yared := api.ok(sara, "POST", "/branches/"+bole+"/staff", map[string]any{"name": "Yared Mekonnen", "role": "waiter", "code": "1045", "pin": "5555"}, 201).id()
	assignments := func(last int) map[string]any {
		var list []map[string]string
		for n := 1; n <= last; n++ {
			waiter := dawit
			if n > 6 {
				waiter = yared
			}
			list = append(list, map[string]string{"table_id": table[n], "staff_id": waiter})
		}
		return map[string]any{"assignments": list}
	}
	type currentShift struct {
		Shift *struct {
			ID          string `json:"id"`
			State       string `json:"state"`
			Assignments []struct {
				TableID string `json:"table_id"`
				StaffID string `json:"staff_id"`
			} `json:"assignments"`
		} `json:"shift"`
	}
	tablesOf := func(c currentShift, waiter string) int {
		n := 0
		for _, a := range c.Shift.Assignments {
			if a.StaffID == waiter {
				n++
			}
		}
		return n
	}
	evening := api.ok(sara, "POST", "/branches/"+bole+"/shifts", map[string]any{"name": "Evening"}, 201).id()
	api.ok(sara, "PATCH", "/shifts/"+evening, map[string]any{"name": "Friday evening"}, 200)
	api.ok(sara, "PUT", "/shifts/"+evening+"/assignments", assignments(12), 200)
	api.ok(sara, "POST", "/shifts/"+evening+"/open", nil, 200)
	var cur currentShift
	api.ok(dawitIn, "GET", "/branches/"+bole+"/shifts/current", nil, 200).decode(&cur)
	if cur.Shift == nil || cur.Shift.ID != evening || tablesOf(cur, dawit) != 6 || tablesOf(cur, yared) != 6 {
		t.Errorf("Dawit's app reads the evening as %+v", cur.Shift)
	}
	// Table 12 is switched off during service: it leaves the open shift.
	api.ok(sara, "PATCH", "/tables/"+table[12], map[string]any{"active": false}, 200)
	api.ok(dawitIn, "GET", "/branches/"+bole+"/shifts/current", nil, 200).decode(&cur)
	if tablesOf(cur, yared) != 5 {
		t.Errorf("after table 12 is switched off, Yared has %d tables, want 5", tablesOf(cur, yared))
	}
	api.ok(sara, "POST", "/shifts/"+evening+"/close", nil, 200)

	// Saturday stays open: the tests of B3 start from it.
	saturday := api.ok(sara, "POST", "/branches/"+bole+"/shifts", map[string]any{"name": "Saturday"}, 201).id()
	api.ok(sara, "PUT", "/shifts/"+saturday+"/assignments", assignments(11), 200)
	api.ok(sara, "POST", "/shifts/"+saturday+"/open", nil, 200)
	api.ok(dawitIn, "GET", "/branches/"+bole+"/shifts/current", nil, 200).decode(&cur)
	if cur.Shift == nil || cur.Shift.ID != saturday || cur.Shift.State != "open" || len(cur.Shift.Assignments) != 11 {
		t.Errorf("the current shift: %+v", cur.Shift)
	}

	// --- Service: a guest orders, Dawit confirms, Sara cancels (GOO-8) ------
	// A guest's phone opens table 3's sticker: Dawit's table on Saturday.
	var code3 string
	for _, s := range sheet.Stickers {
		if s.Number == 3 {
			_, code3, _ = strings.Cut(s.URL, "/t/")
		}
	}
	guest := api.guestJoin(code3)
	drink, dish, soldOut := boleMenu.Items[0], boleMenu.Items[11], boleMenu.Items[10]
	// Dish 1 is sold out on Bole's menu: the page asks for another.
	api.ok(guest, "POST", "/guest/orders", map[string]any{"client_id": uuid.NewString(), "items": []map[string]any{
		{"item_id": soldOut.ID, "quantity": 1},
	}}, 409)
	// Two large drinks, and Dish 2 with extra injera, at the prices shown.
	order := map[string]any{"client_id": uuid.NewString(), "items": []map[string]any{
		{"item_id": drink.ID, "size_id": drink.Sizes[1].ID, "quantity": 2},
		{"item_id": dish.ID, "option_ids": []string{dish.Options[0].ID}, "quantity": 1, "note": " Well done "},
	}}
	type sentOrder struct {
		ID    string `json:"id"`
		State string `json:"state"`
		Items []struct {
			ID             string  `json:"id"`
			UnitPriceCents int     `json:"unit_price_cents"`
			Note           *string `json:"note"`
		} `json:"items"`
	}
	var sent sentOrder
	api.ok(guest, "POST", "/guest/orders", order, 201).decode(&sent)
	if sent.State != "waiting" || len(sent.Items) != 2 || sent.Items[0].UnitPriceCents != 3200 ||
		sent.Items[1].UnitPriceCents != 22000 || sent.Items[1].Note == nil || *sent.Items[1].Note != "Well done" {
		t.Errorf("the order sent: %+v", sent)
	}
	// Dawit confirms it, refusing the dish as sold out: Bole's menu marks
	// it sold out, in Dawit's name (point 13).
	api.ok(dawitIn, "POST", "/orders/"+sent.ID+"/confirm", map[string]any{"refused": []map[string]any{
		{"item_id": sent.Items[1].ID, "reason": "sold_out"},
	}}, 200)
	// Sara takes the drinks off the bill.
	api.ok(sara, "POST", "/order-items/"+sent.Items[0].ID+"/cancel", map[string]any{"reason": "Spilled at the table"}, 200)
	var visit struct {
		Orders []struct {
			State string `json:"state"`
			Items []struct {
				State string `json:"state"`
			} `json:"items"`
		} `json:"orders"`
		TotalCents int `json:"total_cents"`
	}
	api.ok(guest, "GET", "/guest/visit", nil, 200).decode(&visit)
	if len(visit.Orders) != 1 || visit.Orders[0].State != "confirmed" || visit.TotalCents != 0 ||
		visit.Orders[0].Items[0].State != "cancelled" || visit.Orders[0].Items[1].State != "refused" {
		t.Errorf("the guest's phone shows %+v", visit)
	}
	// The guest calls the waiter; Sara clears the call from Bole's page
	// (GOO-32).
	call := api.ok(guest, "POST", "/guest/calls", map[string]any{"kind": "call"}, 200).id()
	api.ok(sara, "GET", "/branches/"+bole+"/service", nil, 200)
	api.ok(sara, "POST", "/requests/"+call+"/clear", nil, 200)

	// --- The owner's bank accounts (GOO-7) -----------------------------------
	// The server asks Goom Verify for its banks when it starts.
	type tiles struct {
		Banks []struct {
			Code string `json:"code"`
			Ours bool   `json:"ours"`
		} `json:"banks"`
		CheckedAt *time.Time `json:"checked_at"`
	}
	var piassaTiles tiles
	for heard := time.Now().Add(10 * time.Second); piassaTiles.CheckedAt == nil; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(heard) {
			t.Fatal("the server never heard Goom Verify's banks")
		}
		api.ok(tigist, "GET", "/branches/"+piassa+"/banks", nil, 200).decode(&piassaTiles)
	}
	// One account for the whole cafe, and Bole's own telebirr.
	api.ok(owner, "PUT", "/bank-accounts", map[string]any{"accounts": []map[string]any{
		{"branch_id": nil, "bank": "cbe", "number": "1000123456789"},
		{"branch_id": bole, "bank": "telebirr", "number": "0911234567"},
	}}, 200)
	if sent := partner.Accounts(); len(sent) != 1 || len(sent[0]) != 2 {
		t.Errorf("Goom Verify got %+v", sent)
	}
	// Piassa takes the cafe's account, not Bole's.
	api.ok(tigist, "GET", "/branches/"+piassa+"/banks", nil, 200).decode(&piassaTiles)
	ours := map[string]bool{}
	for _, b := range piassaTiles.Banks {
		ours[b.Code] = b.Ours
	}
	if !ours["cbe"] || ours["telebirr"] || len(ours) != len(partnertest.Banks) {
		t.Errorf("Piassa's tiles: %+v", piassaTiles.Banks)
	}

	// --- Paying table 3 with a bank receipt (GOO-114) --------------------------
	// The guest orders the two drinks again, and asks for the bill.
	again := map[string]any{"client_id": uuid.NewString(), "items": []map[string]any{
		{"item_id": drink.ID, "size_id": drink.Sizes[1].ID, "quantity": 2},
	}}
	api.ok(guest, "POST", "/guest/orders", again, 201).decode(&sent)
	api.ok(dawitIn, "POST", "/orders/"+sent.ID+"/confirm", map[string]any{}, 200)
	api.ok(guest, "POST", "/guest/calls", map[string]any{"kind": "bill"}, 200)
	var mine struct {
		Tables []struct {
			Number  int     `json:"number"`
			VisitID *string `json:"visit_id"`
		} `json:"tables"`
	}
	api.ok(dawitIn, "GET", "/me/tables", nil, 200).decode(&mine)
	var visitID string
	for _, tb := range mine.Tables {
		if tb.Number == 3 && tb.VisitID != nil {
			visitID = *tb.VisitID
		}
	}
	// Sara approves a discount of 4 ETB on Dawit's phone, with her code and
	// PIN (GOO-146): 60 ETB owed.
	discount := map[string]any{"amount_cents": 400, "reason": "A regular", "approval": map[string]any{"code": "M01", "pin": "0000"}}
	api.ok(dawitIn, "POST", "/visits/"+visitID+"/discounts", discount, 403)
	discount["approval"] = map[string]any{"code": "M01", "pin": "2468"}
	var discounted struct {
		DueCents int `json:"due_cents"`
	}
	api.ok(dawitIn, "POST", "/visits/"+visitID+"/discounts", discount, 201).decode(&discounted)
	if discounted.DueCents != 6000 {
		t.Errorf("after the discount, %d owed", discounted.DueCents)
	}
	// The guest's page shows the bill, and where to pay.
	var guestBill struct {
		DueCents int `json:"due_cents"`
		Accounts []struct {
			Bank string `json:"bank"`
		} `json:"accounts"`
	}
	api.ok(guest, "GET", "/guest/bill", nil, 200).decode(&guestBill)
	if guestBill.DueCents != 6000 || len(guestBill.Accounts) == 0 {
		t.Errorf("the guest's bill: %+v", guestBill)
	}
	// 100 paid with telebirr: a tip of 40, Dawit's. The visit closes, and
	// the guest's page says so.
	partner.Answer(partnertest.Verified(10000, "telebirr", "CK11SETUP1"))
	var paidWith struct {
		Result  string `json:"result"`
		Settled bool   `json:"settled"`
		Payment struct {
			SalesCents int    `json:"sales_cents"`
			TipCents   int    `json:"tip_cents"`
			TakenBy    string `json:"taken_by"`
		} `json:"payment"`
	}
	api.ok(dawitIn, "POST", "/visits/"+visitID+"/checks", map[string]any{
		"client_id": uuid.NewString(), "bank": "telebirr", "channel": "qr", "query_ref": "https://telebirr.et/r/CK11SETUP1",
	}, 200).decode(&paidWith)
	if paidWith.Result != "verified" || !paidWith.Settled || paidWith.Payment.SalesCents != 6000 ||
		paidWith.Payment.TipCents != 4000 || paidWith.Payment.TakenBy != dawitIn.id {
		t.Errorf("paying table 3: %+v", paidWith)
	}
	var paidVisit struct {
		Visit *struct {
			State string `json:"state"`
		} `json:"visit"`
		Requests []any `json:"requests"`
	}
	api.ok(guest, "GET", "/guest/visit", nil, 200).decode(&paidVisit)
	if paidVisit.Visit == nil || paidVisit.Visit.State != "settled" || len(paidVisit.Requests) != 0 {
		t.Errorf("the guest's phone after paying: %+v", paidVisit)
	}
	api.ok(sara, "GET", "/visits/"+visitID+"/bill", nil, 200)

	// --- The guest rates (GOO-55) ---------------------------------------------
	// Settled, the visit may be rated: 5 stars, Dawit's, who settled it, and
	// a thumb up for the drinks of the guest's own order. Sara sees both.
	api.ok(guest, "POST", "/guest/rating/stars", map[string]any{"stars": 5}, 201)
	api.ok(guest, "POST", "/guest/rating/stars", map[string]any{"stars": 1}, 409)
	api.ok(guest, "POST", "/guest/rating/dishes", map[string]any{"order_item_id": sent.Items[0].ID, "thumb": "up"}, 201)
	var rated struct {
		Waiters []struct {
			StaffID      string  `json:"staff_id"`
			Ratings      int     `json:"ratings"`
			StarsAverage float64 `json:"stars_average"`
		} `json:"waiters"`
		Dishes []struct {
			ItemID string `json:"item_id"`
			Up     int    `json:"up"`
			Down   int    `json:"down"`
		} `json:"dishes"`
	}
	api.ok(sara, "GET", "/branches/"+bole+"/ratings", nil, 200).decode(&rated)
	if len(rated.Waiters) != 1 || rated.Waiters[0].StaffID != dawitIn.id || rated.Waiters[0].Ratings != 1 || rated.Waiters[0].StarsAverage != 5 {
		t.Errorf("the waiters' stars: %+v", rated.Waiters)
	}
	if len(rated.Dishes) != 1 || rated.Dishes[0].ItemID != drink.ID || rated.Dishes[0].Up != 1 || rated.Dishes[0].Down != 0 {
		t.Errorf("the dishes' thumbs: %+v", rated.Dishes)
	}

	// Dawit's day in the waiter app (GOO-168): the receipt, its tip, and
	// the table it settled.
	var day struct {
		Sales         int `json:"sales"`
		Tips          int `json:"tips"`
		TablesSettled int `json:"tables_settled"`
		VerifiedCount int `json:"verified_count"`
		CashCount     int `json:"cash_count"`
		Recent        []struct {
			TableName string `json:"table_name"`
			Method    string `json:"method"`
		} `json:"recent"`
	}
	api.ok(dawitIn, "GET", "/me/day", nil, 200).decode(&day)
	if day.Sales < 6000 || day.Tips != 4000 || day.TablesSettled != 1 || day.VerifiedCount != 1 || day.CashCount != 0 ||
		len(day.Recent) != 1 || day.Recent[0].TableName != "T3" || day.Recent[0].Method != "checked" {
		t.Errorf("Dawit's day: %+v", day)
	}
	api.ok(dawitIn, "GET", "/me/payments?day=yesterday", nil, 200)

	// --- Cash on the wrong table, and guests who left (GOO-146) -----------------
	// Dawit adds a large drink by mouth at tables 5 and 6, and takes 32 ETB
	// in cash on table 5 for table 6. Sara moves it: table 6 is settled, and
	// table 5 owes again. Its guests have left: Sara closes it unpaid.
	byMouth := func(table string) string {
		var o struct {
			VisitID string `json:"visit_id"`
		}
		api.ok(dawitIn, "POST", "/tables/"+table+"/orders", map[string]any{"client_id": uuid.NewString(), "items": []map[string]any{
			{"item_id": drink.ID, "size_id": drink.Sizes[1].ID, "quantity": 1},
		}}, 201).decode(&o)
		return o.VisitID
	}
	five, six := byMouth(table[5]), byMouth(table[6])
	var cash struct {
		Payment struct {
			ID string `json:"id"`
		} `json:"payment"`
		Settled bool `json:"settled"`
	}
	api.ok(dawitIn, "POST", "/visits/"+five+"/payments", map[string]any{"client_id": uuid.NewString(), "kind": "cash", "amount_cents": 3200}, 201).
		decode(&cash)
	type state struct {
		State    string `json:"state"`
		DueCents int    `json:"due_cents"`
	}
	var moved struct{ From, To state }
	api.ok(sara, "POST", "/payments/"+cash.Payment.ID+"/move", map[string]any{"to_visit_id": six, "reason": "Taken on table 5 for table 6"}, 200).
		decode(&moved)
	if !cash.Settled || moved.From != (state{"bill", 3200}) || moved.To != (state{"settled", 0}) {
		t.Errorf("moving the cash: %+v, then %+v", cash, moved)
	}
	var unpaid state
	api.ok(sara, "POST", "/visits/"+five+"/close-unpaid", map[string]any{"reason": "The guests left"}, 200).decode(&unpaid)
	if unpaid != (state{"closed_unpaid", 3200}) {
		t.Errorf("closing table 5 unpaid: %+v", unpaid)
	}

	// --- Tables 9 and 10 pay together (GOO-5) ---------------------------------
	var together struct {
		ID          string `json:"id"`
		BilledCents int    `json:"billed_cents"`
	}
	api.ok(dawitIn, "POST", "/pay-groups", map[string]any{"visit_ids": []string{byMouth(table[9]), byMouth(table[10])}}, 201).
		decode(&together)
	// The waiter app's table screen (GOO-165) shows the whole bill, and each
	// table's part.
	type part struct {
		TableName string `json:"table_name"`
		Due       int    `json:"due"`
	}
	var nine struct {
		Summary struct {
			Open             bool
			Total, Due, Paid int
			Together         []string
		}
		Orders []struct {
			Lines []struct {
				ByMouth bool `json:"by_mouth"`
				State   string
			}
		}
		Parts []part
	}
	api.ok(dawitIn, "GET", "/tables/"+table[9], nil, 200).decode(&nine)
	if s := nine.Summary; !s.Open || s.Total != 3200 || s.Due != 6400 || s.Paid != 0 || !reflect.DeepEqual(s.Together, []string{"T10"}) ||
		len(nine.Orders) != 1 || !nine.Orders[0].Lines[0].ByMouth || nine.Orders[0].Lines[0].State != "confirmed" ||
		!reflect.DeepEqual(nine.Parts, []part{{"T9", 3200}, {"T10", 3200}}) {
		t.Errorf("table 9 in the waiter app: %+v", nine)
	}
	var paidTogether struct {
		Settled bool `json:"settled"`
	}
	api.ok(dawitIn, "POST", "/pay-groups/"+together.ID+"/payments", map[string]any{
		"client_id": uuid.NewString(), "kind": "cash", "amount_cents": 6400,
	}, 201).decode(&paidTogether)
	if together.BilledCents != 6400 || !paidTogether.Settled {
		t.Errorf("paying together: %+v, then %+v", together, paidTogether)
	}

	// --- The waiter app's line changes, with paying's own bill (GOO-166) ------
	// Dawit adds three large drinks by mouth at table 8 from the app, and
	// takes 32 ETB in cash. One drink is not available. Taking off both
	// others would leave less than was paid; taking off one more leaves the
	// bill paid, and the table is settled.
	api.ok(dawitIn, "POST", "/tables/"+table[8]+"/by-mouth", map[string]any{"lines": []map[string]any{
		{"item_id": drink.ID, "size_id": drink.Sizes[1].ID, "qty": 3},
	}}, 204)
	var eight struct {
		Visit struct {
			ID string `json:"id"`
		} `json:"visit"`
		Orders []struct {
			ID    string `json:"id"`
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		} `json:"orders"`
	}
	api.ok(dawitIn, "GET", "/tables/"+table[8]+"/service", nil, 200).decode(&eight)
	api.ok(dawitIn, "POST", "/visits/"+eight.Visit.ID+"/payments", map[string]any{"client_id": uuid.NewString(), "kind": "cash", "amount_cents": 3200}, 201)
	drinksLine := "/tables/" + table[8] + "/orders/" + eight.Orders[0].ID + "/lines/" + eight.Orders[0].Items[0].ID
	api.ok(dawitIn, "PUT", drinksLine, map[string]any{"qty": 2}, 204)
	if a := api.ok(dawitIn, "PUT", drinksLine, map[string]any{"qty": 0}, 409); a.field("code") != "already_paid" {
		t.Errorf("the paid drinks, taken off: %s", a.body)
	}
	api.ok(dawitIn, "PUT", drinksLine, map[string]any{"qty": 1}, 204)
	var settled struct {
		Visit *struct{} `json:"visit"`
	}
	if api.ok(dawitIn, "GET", "/tables/"+table[8]+"/service", nil, 200).decode(&settled); settled.Visit != nil {
		t.Error("table 8 is not settled at 0")
	}

	// --- A manager's cancel asks paying, as the app's change does (GOO-172) --
	// Two large drinks by mouth at table 3, and 32 ETB paid in cash. Sara
	// cancelling both would leave less than was paid; cancelling one leaves
	// the bill paid: the payee is told, and the table is settled. Its bill
	// then changes no more.
	api.ok(dawitIn, "POST", "/tables/"+table[3]+"/by-mouth", map[string]any{"lines": []map[string]any{
		{"item_id": drink.ID, "size_id": drink.Sizes[1].ID, "qty": 2},
	}}, 204)
	var three struct {
		Visit struct {
			ID string `json:"id"`
		} `json:"visit"`
		Orders []struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		} `json:"orders"`
	}
	api.ok(dawitIn, "GET", "/tables/"+table[3]+"/service", nil, 200).decode(&three)
	api.ok(dawitIn, "POST", "/visits/"+three.Visit.ID+"/payments", map[string]any{"client_id": uuid.NewString(), "kind": "cash", "amount_cents": 3200}, 201)
	drinksItem := "/order-items/" + three.Orders[0].Items[0].ID + "/cancel"
	if a := api.ok(sara, "POST", drinksItem, map[string]any{"reason": "Spilt"}, 409); a.field("code") != "already_paid" {
		t.Errorf("both paid drinks, cancelled: %s", a.body)
	}
	api.ok(sara, "POST", drinksItem, map[string]any{"reason": "One was spilt", "quantity": 1}, 200)
	var threeNow struct {
		Visit *struct{} `json:"visit"`
	}
	if api.ok(dawitIn, "GET", "/tables/"+table[3]+"/service", nil, 200).decode(&threeNow); threeNow.Visit != nil {
		t.Error("table 3 is not settled at 0 after the cancel")
	}
	var told int
	if err := api.db.QueryRow(context.Background(), `SELECT count(*) FROM events WHERE kind = 'bill.changed' AND visit_id = $1`, three.Visit.ID).Scan(&told); err != nil || told == 0 {
		t.Errorf("%d bill.changed after the cancel (%v)", told, err)
	}
	if a := api.ok(sara, "POST", drinksItem, map[string]any{"reason": "The other one"}, 409); a.field("code") != "visit_already_settled" {
		t.Errorf("a cancel on a settled visit: %s", a.body)
	}

	// --- The waiter app pays tables 1 and 2 together (GOO-167) --------------
	// Two large drinks at table 1 and one at table 2, from the app. Table 2
	// is on table 1's list to pay with; they pay together. The till's bill
	// for table 2 is scanned, then taken off. 50 ETB in cash at table 1,
	// then the rest by telebirr, checked at table 2: both close.
	var appBanks []struct{ ID string }
	api.ok(dawitIn, "GET", "/banks", nil, 200).decode(&appBanks)
	if len(appBanks) == 0 {
		t.Error("the waiter app has no bank to check with")
	}
	for n, qty := range map[int]int{1: 2, 2: 1} {
		api.ok(dawitIn, "POST", "/tables/"+table[n]+"/by-mouth", map[string]any{"lines": []map[string]any{
			{"item_id": drink.ID, "size_id": drink.Sizes[1].ID, "qty": qty},
		}}, 204)
	}
	var payWith []struct{ Name string }
	api.ok(dawitIn, "GET", "/tables/"+table[1]+"/pay-with", nil, 200).decode(&payWith)
	if !slices.ContainsFunc(payWith, func(t struct{ Name string }) bool { return t.Name == "T2" }) {
		t.Errorf("table 1 pays with %+v", payWith)
	}
	api.ok(dawitIn, "POST", "/tables/"+table[1]+"/pay-together", map[string]any{"other_table_id": table[2]}, 204)
	api.ok(dawitIn, "PUT", "/tables/"+table[2]+"/printed-receipt", map[string]any{"number": " fs-77 ", "total": 3000, "edited": true}, 204)
	api.ok(dawitIn, "DELETE", "/tables/"+table[2]+"/printed-receipt", nil, 204)
	type payResult struct {
		Outcome string
		Left    int
		Closed  bool
	}
	var inCash, checked payResult
	api.okKey(dawitIn, "POST", "/tables/"+table[1]+"/payments/cash", "cash-at-1", map[string]any{"amount": 5000}, 200).decode(&inCash)
	partner.Answer(partnertest.Verified(4600, "telebirr", "CK11APP001"))
	api.okKey(dawitIn, "POST", "/tables/"+table[2]+"/payments/check", "check-at-2", map[string]any{
		"bank": "telebirr", "reference": "CK11APP001", "read_from": "typed", "first_try": time.Now().UTC(),
	}, 200).decode(&checked)
	if inCash != (payResult{"verified", 4600, false}) || checked != (payResult{"verified", 0, true}) {
		t.Errorf("paying tables 1 and 2: %+v, then %+v", inCash, checked)
	}

	// --- Guests move from table 4 to table 11 (GOO-169) -----------------------
	// A drink by mouth at table 4; the guests move to table 11, which is on
	// the list of free tables. Their visit goes with them, and table 4 is
	// free again.
	api.ok(dawitIn, "POST", "/tables/"+table[4]+"/by-mouth", map[string]any{"lines": []map[string]any{
		{"item_id": drink.ID, "size_id": drink.Sizes[1].ID, "qty": 1},
	}}, 204)
	var free []struct{ Name string }
	api.ok(dawitIn, "GET", "/tables/"+table[4]+"/move-to", nil, 200).decode(&free)
	if !slices.ContainsFunc(free, func(t struct{ Name string }) bool { return t.Name == "T11" }) {
		t.Errorf("table 4's guests may move to %+v", free)
	}
	api.ok(dawitIn, "POST", "/tables/"+table[4]+"/move", map[string]any{"to_table_id": table[11]}, 204)
	type openNow struct {
		Summary struct{ Open bool }
	}
	var four, eleven openNow
	api.ok(dawitIn, "GET", "/tables/"+table[4], nil, 200).decode(&four)
	api.ok(dawitIn, "GET", "/tables/"+table[11], nil, 200).decode(&eleven)
	if four.Summary.Open || !eleven.Summary.Open {
		t.Errorf("after the move, table 4 %+v, table 11 %+v", four, eleven)
	}

	// --- The stock followed the orders (GOO-48) --------------------------------
	// A large drink uses 18 g of coffee. Of the 18 confirmed, in 11 lines,
	// Sara cancelled 2, and 1 at table 3, and the app took 2 off at table 8,
	// one at a time: 12 are sold, 216 g. Nothing else sold has a recipe, and stock never
	// refused a sale.
	var stockList struct {
		Ingredients []struct {
			ID    string `json:"id"`
			Name  string `json:"name"`
			Stock int    `json:"stock"`
		} `json:"ingredients"`
	}
	api.ok(sara, "GET", ingredients, nil, 200).decode(&stockList)
	stocks := map[string]int{}
	for _, g := range stockList.Ingredients {
		stocks[g.Name] = g.Stock
	}
	if want := map[string]int{"Beef": 0, "Coffee": -216, "Injera": 0, "Onion": 0}; !reflect.DeepEqual(stocks, want) {
		t.Errorf("Bole's stock is %v, want %v", stocks, want)
	}
	var coffeeMoves struct {
		Movements []struct {
			Kind   string `json:"kind"`
			Amount int    `json:"amount"`
		} `json:"movements"`
	}
	api.ok(sara, "GET", "/ingredients/"+coffee+"/movements?limit=200", nil, 200).decode(&coffeeMoves)
	sum, kinds := 0, map[string]int{}
	for _, m := range coffeeMoves.Movements {
		sum += m.Amount
		kinds[m.Kind]++
	}
	if sum != -216 || kinds["sold"] != 11 || kinds["cancelled"] != 4 {
		t.Errorf("coffee's movements: %+v", coffeeMoves.Movements)
	}
	// A kilo of coffee arrives; the evening count finds 772 g, against the
	// 784 g expected: "12 missing" (GOO-53). Beef, injera and onion, never
	// delivered, are low, and Dawit reads the dish they are in.
	entries := "/branches/" + bole + "/stock-entries"
	api.ok(sara, "POST", entries, map[string]any{"kind": "delivered", "lines": []map[string]any{{"ingredient_id": coffee, "amount": 1000}}}, 201)
	var count struct {
		Movements []struct {
			Amount int `json:"amount"`
		} `json:"movements"`
	}
	api.ok(sara, "POST", entries, map[string]any{"kind": "counted", "lines": []map[string]any{{"ingredient_id": coffee, "amount": 772}}}, 201).decode(&count)
	if len(count.Movements) != 1 || count.Movements[0].Amount != -12 {
		t.Errorf("the count of coffee: %+v", count)
	}
	var warnings struct {
		Warnings []struct {
			Ingredient struct{ Name string } `json:"ingredient"`
			Items      []struct {
				ItemID string `json:"item_id"`
			} `json:"items"`
		} `json:"warnings"`
	}
	api.ok(dawitIn, "GET", "/branches/"+bole+"/stock-warnings", nil, 200).decode(&warnings)
	if w := warnings.Warnings; len(w) != 3 || w[0].Ingredient.Name != "Beef" || w[1].Ingredient.Name != "Injera" || w[2].Ingredient.Name != "Onion" {
		t.Errorf("Bole's stock warnings: %+v", w)
	} else {
		for _, one := range w {
			if len(one.Items) != 1 || one.Items[0].ItemID != boleMenu.Items[10].ID {
				t.Errorf("%s is in %+v", one.Ingredient.Name, one.Items)
			}
		}
	}

	// --- The night report (GOO-62, GOO-95) ----------------------------------
	// Sara closes Bole twelve hours from now, so that the whole scenario is
	// in its day so far, whenever it runs.
	closesAt := time.Now().In(clock.CafeZone).Add(12 * time.Hour).Format("15:04")
	var closing struct {
		ClosingTime string `json:"closing_time"`
	}
	api.ok(sara, "PUT", "/branches/"+bole+"/closing-time", map[string]any{"closing_time": closesAt}, 200).decode(&closing)
	if closing.ClosingTime != closesAt {
		t.Errorf("Bole closes at %q, want %s", closing.ClosingTime, closesAt)
	}

	// The cafe's logo and Bole's cover (the website's handoff, B2 and C4):
	// a manager sets both; the owner takes the logo off and Sara the cover.
	var logo struct {
		LogoURL *string `json:"logo_url"`
	}
	api.ok(sara, "PUT", "/cafe/logo", pngPhoto(t), 200).decode(&logo)
	if logo.LogoURL == nil {
		t.Error("the cafe has no logo after Sara set it")
	}
	api.ok(owner, "DELETE", "/cafe/logo", nil, 200)
	var cover struct {
		CoverURL *string `json:"cover_url"`
	}
	api.ok(sara, "PUT", "/branches/"+bole+"/cover", pngPhoto(t), 200).decode(&cover)
	if cover.CoverURL == nil {
		t.Error("Bole has no cover after Sara set it")
	}
	api.ok(sara, "DELETE", "/branches/"+bole+"/cover", nil, 200)
	// Table 7: a large drink, 32 ETB, and the till's receipt says 30. The
	// guest pays 20 by telebirr, not checked, and 10.50 in cash: 50 santim
	// of rounding. The receipt differs from the order by 2 ETB.
	api.ok(dawitIn, "POST", "/tables/"+table[7]+"/by-mouth", map[string]any{"lines": []map[string]any{
		{"item_id": drink.ID, "size_id": drink.Sizes[1].ID, "qty": 1},
	}}, 204)
	api.ok(dawitIn, "PUT", "/tables/"+table[7]+"/printed-receipt", map[string]any{"number": "FS-90", "total": 3000}, 204)
	var notChecked, rounded payResult
	api.okKey(dawitIn, "POST", "/tables/"+table[7]+"/payments/not-checked", "not-checked-at-7", map[string]any{"bank": "telebirr", "amount": 2000}, 200).
		decode(&notChecked)
	api.okKey(dawitIn, "POST", "/tables/"+table[7]+"/payments/cash", "cash-at-7", map[string]any{"amount": 1050}, 200).decode(&rounded)
	if notChecked.Left != 1000 || rounded.Left != 0 || !rounded.Closed {
		t.Errorf("paying table 7: %+v, then %+v", notChecked, rounded)
	}

	type money struct {
		Payments        int   `json:"payments"`
		TakenCents      int64 `json:"taken_cents"`
		BankCents       int64 `json:"bank_cents"`
		CashCents       int64 `json:"cash_cents"`
		NotCheckedCents int64 `json:"not_checked_cents"`
		TipCents        int64 `json:"tip_cents"`
		SalesCents      int64 `json:"sales_cents"`
		RoundingCents   int64 `json:"rounding_cents"`
		Balanced        bool  `json:"balanced"`
	}
	var today struct {
		Day struct {
			Date string `json:"date"`
		} `json:"day"`
		Final  bool  `json:"final"`
		Totals money `json:"totals"`
		Money  []struct {
			Kind        string  `json:"kind"`
			Bank        *string `json:"bank"`
			AmountCents int64   `json:"amount_cents"`
		} `json:"money"`
		Discounts []struct {
			AmountCents int64 `json:"amount_cents"`
		} `json:"discounts"`
		ReceiptDifferences []struct {
			Number          string `json:"number"`
			DifferenceCents int64  `json:"difference_cents"`
		} `json:"receipt_differences"`
		OpenTables []struct {
			VisitID   string `json:"visit_id"`
			OwedCents int64  `json:"owed_cents"`
		} `json:"open_tables"`
		ClosedUnpaid []struct {
			VisitID   string `json:"visit_id"`
			OwedCents int64  `json:"owed_cents"`
		} `json:"closed_unpaid"`
	}
	api.ok(sara, "GET", "/branches/"+bole+"/today", nil, 200).decode(&today)
	// The day's money, by way: the checks at tables 3 (100, a tip of 40)
	// and 2 (46); cash at tables 5 for 6 (32), 9 and 10 together (64), 8
	// (32), 3 (32), 1 (50) and 7 (10.50); 20 not checked at table 7.
	if want := (money{Payments: 9, TakenCents: 38650, BankCents: 14600, CashCents: 22050, NotCheckedCents: 2000,
		TipCents: 4000, SalesCents: 34650, RoundingCents: 50, Balanced: true}); today.Final || today.Totals != want {
		t.Errorf("Bole's day so far: %+v\nwant %+v", today.Totals, want)
	}
	var byWay int64
	for _, l := range today.Money {
		byWay += l.AmountCents
	}
	if byWay != today.Totals.TakenCents {
		t.Errorf("the lines by way and bank add up to %d, not %d", byWay, today.Totals.TakenCents)
	}
	// Bank + cash + not checked, less the tips, is the sales: what paying
	// says the day's tables owed. Each settled table, all its bill; each
	// table open or closed unpaid, what was paid toward it; the open and
	// closed groups, their own payments. The rounding is the cafe's, on
	// top. What is open and unpaid is paying's to say too.
	type bill struct {
		State       string  `json:"state"`
		BilledCents int64   `json:"billed_cents"`
		PaidCents   int64   `json:"paid_cents"`
		DueCents    int64   `json:"due_cents"`
		PayGroupID  *string `json:"pay_group_id"`
	}
	rows, err := database.Query(context.Background(), `SELECT id::text FROM table_visits WHERE branch_id = $1`, bole)
	if err != nil {
		t.Fatal(err)
	}
	var visits []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		visits = append(visits, id)
	}
	rows.Close()
	var owed, openOwed, unpaidOwed int64
	groups := map[string]bool{}
	for _, id := range visits {
		var b bill
		api.ok(sara, "GET", "/visits/"+id+"/bill", nil, 200).decode(&b)
		switch b.State {
		case "settled":
			owed += b.BilledCents
		default:
			owed += b.PaidCents
			if b.PayGroupID != nil && !groups[*b.PayGroupID] {
				groups[*b.PayGroupID] = true
				var g struct {
					PaidCents int64 `json:"paid_cents"`
				}
				api.ok(sara, "GET", "/pay-groups/"+*b.PayGroupID, nil, 200).decode(&g)
				owed += g.PaidCents
			}
			if b.State == "closed_unpaid" {
				unpaidOwed += b.DueCents
			} else {
				openOwed += b.DueCents
			}
		}
	}
	if today.Totals.SalesCents != owed+today.Totals.RoundingCents {
		t.Errorf("sales %d, but the tables owed %d and the rounding is %d", today.Totals.SalesCents, owed, today.Totals.RoundingCents)
	}
	var reportOpen, reportUnpaid int64
	for _, v := range today.OpenTables {
		reportOpen += v.OwedCents
	}
	for _, v := range today.ClosedUnpaid {
		reportUnpaid += v.OwedCents
	}
	if reportOpen != openOwed || reportUnpaid != unpaidOwed || unpaidOwed != 3200 || len(today.ClosedUnpaid) != 1 {
		t.Errorf("open tables owe %d, paying says %d; closed unpaid %d, paying says %d", reportOpen, openOwed, reportUnpaid, unpaidOwed)
	}
	if len(today.Discounts) != 1 || today.Discounts[0].AmountCents != 400 {
		t.Errorf("discounts: %+v", today.Discounts)
	}
	if r := today.ReceiptDifferences; len(r) != 1 || r[0].Number != "FS-90" || r[0].DifferenceCents != -200 {
		t.Errorf("receipt differences: %+v", r)
	}
	if a := api.send(sara, "GET", "/branches/"+bole+"/night-reports/"+today.Day.Date, nil); a.status != 409 || a.field("code") != "day_not_ended" {
		t.Errorf("the night report of the day in progress: %d %s", a.status, a.body)
	}
	api.ok(sara, "GET", "/branches/"+bole+"/night-reports", nil, 200)

	// --- The shift cash check (GOO-135) -------------------------------------
	// Saturday is still open, and every cash payment of the day was taken
	// in it: the check's cash is the day's cash, person by person.
	type cashLine struct {
		StaffID         string `json:"staff_id"`
		Payments        int    `json:"payments"`
		ExpectedCents   int64  `json:"expected_cents"`
		HandedInCents   *int64 `json:"handed_in_cents"`
		DifferenceCents *int64 `json:"difference_cents"`
	}
	var saturdaysCash struct {
		State  string     `json:"state"`
		People []cashLine `json:"people"`
	}
	api.ok(sara, "GET", "/shifts/"+saturday+"/cash", nil, 200).decode(&saturdaysCash)
	var cashPayments int
	var cashTaken, dawitsCash int64
	for _, p := range saturdaysCash.People {
		cashPayments += p.Payments
		cashTaken += p.ExpectedCents
		if p.StaffID == dawit {
			dawitsCash = p.ExpectedCents
		}
	}
	if saturdaysCash.State != "open" || cashPayments != 6 || cashTaken != today.Totals.CashCents || dawitsCash == 0 {
		t.Errorf("Saturday's cash: %d payments, %d, Dawit %d; the day's cash is %d: %+v",
			cashPayments, cashTaken, dawitsCash, today.Totals.CashCents, saturdaysCash)
	}
	// Dawit hands in 5 birr less than he took.
	var dawitsLine cashLine
	api.ok(sara, "PUT", "/shifts/"+saturday+"/cash/"+dawit, map[string]any{"handed_in_cents": dawitsCash - 500, "note": "5 birr short"}, 200).
		decode(&dawitsLine)
	if d := dawitsLine.DifferenceCents; d == nil || *d != -500 || dawitsLine.ExpectedCents != dawitsCash {
		t.Errorf("Dawit's cash: %+v", dawitsLine)
	}
	api.ok(sara, "PUT", "/shifts/"+saturday+"/cash/"+uuid.NewString(), map[string]any{"handed_in_cents": 0}, 404)

	// --- The owner's numbers (GOO-94) ----------------------------------------
	// Both branches, live, each on its own day, and the total. Bole's
	// payments are those of its day so far.
	var cafeToday struct {
		Branches []struct {
			BranchID string `json:"branch_id"`
			Totals   struct {
				Payments   int   `json:"payments"`
				TakenCents int64 `json:"taken_cents"`
			} `json:"totals"`
		} `json:"branches"`
		Total struct {
			Payments   int   `json:"payments"`
			TakenCents int64 `json:"taken_cents"`
			Balanced   bool  `json:"balanced"`
		} `json:"total"`
		PriceChanges int `json:"price_changes"`
	}
	api.ok(owner, "GET", "/reports/today", nil, 200).decode(&cafeToday)
	if b := cafeToday.Branches; len(b) != 2 || b[0].BranchID != bole || b[1].BranchID != piassa ||
		b[0].Totals.Payments+b[1].Totals.Payments != cafeToday.Total.Payments ||
		b[0].Totals.TakenCents+b[1].Totals.TakenCents != cafeToday.Total.TakenCents || !cafeToday.Total.Balanced {
		t.Errorf("the owner's today: %+v", cafeToday)
	}
	var staffNumbers struct {
		People []struct {
			Name string `json:"name"`
		} `json:"people"`
	}
	// From the day before, so that a run across Bole's closing time still
	// holds the scenario's work.
	bolesDay, err := time.Parse(time.DateOnly, today.Day.Date)
	if err != nil {
		t.Fatal(err)
	}
	api.ok(owner, "GET", "/reports/staff?branch_id="+bole+"&from="+bolesDay.AddDate(0, 0, -1).Format(time.DateOnly), nil, 200).decode(&staffNumbers)
	if len(staffNumbers.People) == 0 {
		t.Errorf("nobody did anything at Bole: %+v", staffNumbers)
	}
	api.ok(owner, "GET", "/reports/receipt-differences", nil, 200)
	api.ok(sara, "GET", "/reports/today", nil, 403)

	// The prices changed today (GOO-134): the size's and the option's, on
	// the shared menu, and Sara's two of the coffee, as many as Today
	// counts. Each is named, and says what it was and what it became.
	var priceChanges struct {
		Changes []struct {
			BranchID  *string `json:"branch_id"`
			ThingType string  `json:"thing_type"`
			ItemName  string  `json:"item_name"`
			FromCents int64   `json:"from_cents"`
			ToCents   int64   `json:"to_cents"`
		} `json:"changes"`
	}
	api.ok(owner, "GET", "/reports/price-changes", nil, 200).decode(&priceChanges)
	if len(priceChanges.Changes) != cafeToday.PriceChanges || cafeToday.PriceChanges == 0 {
		t.Errorf("%d price changes listed, Today counts %d", len(priceChanges.Changes), cafeToday.PriceChanges)
	}
	for _, c := range priceChanges.Changes {
		if c.ItemName == "" || c.FromCents == c.ToCents {
			t.Errorf("a price change: %+v", c)
		}
	}
	api.ok(owner, "GET", "/reports/price-changes?branch_id="+bole, nil, 200)
	api.ok(sara, "GET", "/reports/price-changes", nil, 403)

	// The log, filtered (GOO-134): Bole's shifts, and the cash Sara entered.
	var filtered struct {
		Entries []struct {
			Action string `json:"action"`
		} `json:"entries"`
	}
	api.ok(sara, "GET", "/branches/"+bole+"/audit-log?action=shift&from="+bolesDay.AddDate(0, 0, -1).Format(time.DateOnly), nil, 200).decode(&filtered)
	if len(filtered.Entries) != 9 {
		t.Errorf("Bole's shift entries: %+v", filtered.Entries)
	}
	api.ok(owner, "GET", "/audit-log?branch_id="+bole+"&action=cash.handed_in&staff_id="+saraID, nil, 200).decode(&filtered)
	if len(filtered.Entries) != 1 {
		t.Errorf("the cash Sara entered: %+v", filtered.Entries)
	}

	// --- Every reader -----------------------------------------------------------
	api.ok(tigist, "GET", "/cafe", nil, 200)
	api.ok(owner, "GET", "/me/settings", nil, 200)

	// --- What the log says --------------------------------------------------
	want := []string{
		"cafe.updated",
		"branch.created", "branch.created", "branch.updated",
		"owner.settings_updated", "owner.password_changed", "owner.phone_changed", "owner.phone_changed",
		"staff.created", "staff.created",
		"staff.created", "staff.created", "staff.created",
		"device.joined",
		"staff.updated", "staff.pin_reset",
		"device.joined", "device.joined", "device.removed",
		"staff.moved",
		"device.joined", "staff.updated",
		"area.created", "area.created", "area.updated",
		"table.created", "table.created", "table.created", "table.created", "table.created", "table.created",
		"table.created", "table.created", "table.created", "table.created", "table.created", "table.created",
		"table.updated",
		"table.sticker_replaced", "table.sticker_replaced",
		"menu.created", "menu_category.created", "menu_category.created", "menu_category.updated",
	}
	for range 10 {
		want = append(want, "menu_item.created", "item_size.created", "item_size.created")
	}
	for range 20 {
		want = append(want, "menu_item.created", "item_option.created", "item_option.created")
	}
	want = append(want,
		"item_size.updated", "item_option.updated", "menu_item.photo_set",
		"menu.updated",
		"menu.given", "menu.given",
		"menu_item.updated", "menu_item.updated", "menu_item.photo_removed", "menu_item.photo_set",
		"ingredient.created", "ingredient.created", "ingredient.created", "ingredient.created", "ingredient.updated",
		"recipe.set", "recipe.set", "recipe.set",
		"staff.created",
		"shift.created", "shift.updated", "shift.assignments_set", "shift.opened",
		"table.updated", "shift.assignments_set",
		"shift.closed",
		"shift.created", "shift.assignments_set", "shift.opened",
		"menu_item.sold_out", "order_item.cancelled", "request.cleared",
		"bank_accounts.replaced",
		"discount.given", "payment.moved", "visit.closed_unpaid", "pay_group.made",
		"order_item.changed", "order_item.changed",
		"order_item.cancelled",
		"pay_group.made", "printed_receipt.saved", "printed_receipt.cleared",
		"table.guests_moved",
		"stock.entered", "stock.entered",
		"branch.closing_time_set", "cafe.logo_set", "cafe.logo_removed", "branch.cover_set", "branch.cover_removed", "printed_receipt.saved",
		"cash.handed_in",
	)
	if got := api.actions(); !reflect.DeepEqual(got, want) {
		t.Errorf("the audit log says\n  %v\nwant\n  %v", got, want)
	}

	// --- Reading the log (GOO-87) --------------------------------------------
	// The owner reads all of it, newest first, as it was written.
	var whole struct {
		Entries []struct{ Action string } `json:"entries"`
		Next    *string                   `json:"next"`
	}
	api.ok(owner, "GET", "/audit-log?limit=200", nil, 200).decode(&whole)
	var newestFirst []string
	for i := len(want) - 1; i >= 0; i-- {
		newestFirst = append(newestFirst, want[i])
	}
	var read []string
	for _, e := range whole.Entries {
		read = append(read, e.Action)
	}
	if !reflect.DeepEqual(read, newestFirst) || whole.Next != nil {
		t.Errorf("GET /audit-log says %v (next %v)", read, whole.Next)
	}
	// Sara reads Bole's part: the people Sara and the owner changed there
	// (9), the phones (5), its areas and tables (19), its menu (5), its
	// ingredients, recipes and stock entries (10), its shifts (9), its
	// service (4), its payments (5), its closing time (1), its cover set and removed (2) and the cash handed
	// in (1). The shared menu belongs to no branch.
	var boleLog struct {
		Entries []struct{ Action string } `json:"entries"`
	}
	api.ok(sara, "GET", "/branches/"+bole+"/audit-log?limit=200", nil, 200).decode(&boleLog)
	if len(boleLog.Entries) != 76 {
		t.Errorf("Bole's log has %d entries, want 76: %+v", len(boleLog.Entries), boleLog.Entries)
	}
	api.ok(sara, "GET", "/audit-log", nil, 403)

	// --- The staff pages' menu (/manage/, docs/WEB-MENU-STOCK.md) ------------
	// After the log is checked, so that the counts above stay as they were.
	// Bole and Piassa keep the menu they were given. Summit, opened now, has
	// none: the cafe menu's first change gives it a copy, which follows the
	// cafe menu except where Summit changes it.
	type manageMenu struct {
		Categories []struct {
			ID string `json:"id"`
		} `json:"categories"`
		Items []struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"items"`
		AddedID string `json:"added_id"`
	}
	manageDish := func(category, name string, cents int) map[string]any {
		return map[string]any{
			"category_id": category, "name": name, "price_cents": cents, "fasting": false, "tags": []string{},
			"popular": false, "sizes": []any{}, "options": []any{}, "option_choice": "many",
		}
	}
	summit := api.ok(owner, "POST", "/branches", map[string]any{"name": "Summit"}, 201).id()
	// The cafe menu starts with the four categories setup gave it.
	var cafeMenu manageMenu
	api.ok(owner, "GET", "/manage/menu", nil, 200).decode(&cafeMenu)
	if len(cafeMenu.Categories) != 4 || len(cafeMenu.Items) != 0 {
		t.Fatalf("a new cafe menu: %+v", cafeMenu)
	}
	breakfast, lunch, cafeDrinks, cold := cafeMenu.Categories[0].ID, cafeMenu.Categories[1].ID,
		cafeMenu.Categories[2].ID, cafeMenu.Categories[3].ID
	api.ok(owner, "DELETE", "/manage/menu/categories/"+lunch, nil, 200)
	api.ok(owner, "DELETE", "/manage/menu/categories/"+cold, nil, 200)
	api.ok(owner, "POST", "/manage/menu/categories", map[string]any{"name": "Juice", "name_am": "ጭማቂ"}, 201).decode(&cafeMenu)
	juice := cafeMenu.Categories[len(cafeMenu.Categories)-1].ID
	api.ok(owner, "DELETE", "/manage/menu/categories/"+juice, nil, 200)
	api.ok(owner, "PATCH", "/manage/menu/categories/"+cafeDrinks, map[string]any{"name": "Drinks"}, 200)
	api.ok(owner, "PUT", "/manage/menu/category-order", map[string]any{"ids": []string{cafeDrinks, breakfast}}, 200)
	api.ok(owner, "POST", "/manage/menu/items", manageDish(breakfast, "Firfir", 9000), 201).decode(&cafeMenu)
	firfir := cafeMenu.AddedID
	api.ok(owner, "POST", "/manage/menu/items", manageDish(cafeDrinks, "Macchiato", 2500), 201).decode(&cafeMenu)
	macchiato := cafeMenu.AddedID
	api.ok(owner, "PUT", "/manage/menu/items/"+firfir, manageDish(breakfast, "Firfir", 9500), 200)
	api.ok(owner, "PUT", "/manage/menu/items/"+firfir+"/photo", pngPhoto(t), 200)
	api.ok(owner, "DELETE", "/manage/menu/items/"+firfir+"/photo", nil, 200)
	api.ok(owner, "DELETE", "/manage/menu/categories/"+breakfast+"?move_to="+cafeDrinks, nil, 200)

	var summitMenu manageMenu
	api.ok(owner, "GET", "/manage/branches/"+summit+"/menu", nil, 200).decode(&summitMenu)
	var summitFirfir string
	for _, i := range summitMenu.Items {
		if i.Name == "Firfir" {
			summitFirfir = i.ID
		}
	}
	if summitFirfir == "" || summitFirfir == firfir {
		t.Fatalf("Summit's copy of Firfir: %+v", summitMenu.Items)
	}
	summitItem := "/manage/branches/" + summit + "/menu/items/" + summitFirfir
	api.ok(owner, "PUT", summitItem, manageDish(cafeDrinks, "Firfir", 9000), 200)
	api.ok(owner, "PUT", summitItem+"/photo", pngPhoto(t), 200)
	api.ok(owner, "DELETE", summitItem+"/photo", nil, 200)
	api.ok(owner, "POST", summitItem+"/restore", map[string]any{"what": "shared"}, 200)
	api.ok(owner, "PUT", summitItem+"/sold-out", map[string]any{"sold_out": true}, 200)
	api.ok(owner, "DELETE", summitItem, nil, 200)
	api.ok(owner, "POST", "/manage/branches/"+summit+"/menu/items", manageDish(cafeDrinks, "Summit tea", 1500), 201)
	api.ok(owner, "DELETE", "/manage/menu/items/"+macchiato, nil, 200)
	api.ok(sara, "GET", "/manage/branches/"+bole+"/menu", nil, 200)

	// --- The staff pages' stock (/manage/, docs/WEB-MENU-STOCK.md, stages 2 to 4)
	// One list of ingredients for the cafe; the cafe's Shai takes tea and
	// sugar, and Summit's copy follows it until Summit sets its own.
	type manageIngredient struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Unit string `json:"unit"`
	}
	var cafeIngredients []manageIngredient
	api.ok(owner, "POST", "/manage/ingredients", map[string]any{"name": "Tea leaves", "name_am": "ሻይ ቅጠል", "unit": "kg", "kind": "drink"}, 201)
	api.ok(sara, "POST", "/manage/ingredients", map[string]any{"name": "Sugar", "unit": "g", "kind": "food"}, 201).decode(&cafeIngredients)
	named := map[string]string{}
	for _, g := range cafeIngredients {
		named[g.Name] = g.ID
	}
	tea, sugar := named["Tea leaves"], named["Sugar"]
	if tea == "" || sugar == "" {
		t.Fatalf("the cafe's ingredients: %+v", cafeIngredients)
	}
	api.ok(owner, "PATCH", "/manage/ingredients/"+tea, map[string]any{"name": "Tea leaves", "name_am": "ሻይ ቅጠል", "unit": "g"}, 200)
	api.ok(sara, "GET", "/manage/ingredients", nil, 200)
	api.ok(owner, "POST", "/manage/menu/items", manageDish(cafeDrinks, "Shai", 1000), 201).decode(&cafeMenu)
	shai := cafeMenu.AddedID
	type manageRecipe struct {
		Lines []struct {
			IngredientID string `json:"ingredient_id"`
			Quantity     int    `json:"quantity"`
		} `json:"lines"`
		Own bool `json:"own"`
	}
	line := func(id string, q int) map[string]any { return map[string]any{"ingredient_id": id, "quantity": q} }
	recipeOf := func(lines ...map[string]any) map[string]any {
		return map[string]any{"lines": lines, "sizes": map[string]any{}, "options": map[string]any{}}
	}
	api.ok(owner, "PUT", "/manage/menu/items/"+shai+"/recipe", recipeOf(line(tea, 5), line(sugar, 10)), 200)
	var shaiRecipe manageRecipe
	api.ok(sara, "GET", "/manage/menu/items/"+shai+"/recipe", nil, 200).decode(&shaiRecipe)
	if len(shaiRecipe.Lines) != 2 || shaiRecipe.Own {
		t.Errorf("the cafe's Shai: %+v", shaiRecipe)
	}
	api.ok(sara, "GET", "/manage/menu/ingredient-uses", nil, 200)
	api.ok(owner, "GET", "/manage/branches/"+summit+"/menu", nil, 200).decode(&summitMenu)
	var summitShai string
	for _, i := range summitMenu.Items {
		if i.Name == "Shai" {
			summitShai = i.ID
		}
	}
	summitRecipe := "/manage/branches/" + summit + "/menu/items/" + summitShai + "/recipe"
	api.ok(owner, "GET", summitRecipe, nil, 200).decode(&shaiRecipe)
	if len(shaiRecipe.Lines) != 2 || shaiRecipe.Own {
		t.Errorf("Summit's Shai follows the cafe's: %+v", shaiRecipe)
	}
	api.ok(owner, "PUT", summitRecipe, recipeOf(line(tea, 7)), 200).decode(&shaiRecipe)
	if len(shaiRecipe.Lines) != 1 || !shaiRecipe.Own {
		t.Errorf("Summit's own Shai: %+v", shaiRecipe)
	}
	api.ok(owner, "DELETE", summitRecipe, nil, 200).decode(&shaiRecipe)
	if len(shaiRecipe.Lines) != 2 || shaiRecipe.Own {
		t.Errorf("Summit's Shai follows the cafe's again: %+v", shaiRecipe)
	}
	api.ok(owner, "GET", "/manage/branches/"+summit+"/menu/ingredient-uses", nil, 200)

	// A branch added now has the cafe menu at once, with its recipes, before
	// anyone opens its menu: its waiters and guests read it from the start.
	kazanchis := api.ok(owner, "POST", "/branches", map[string]any{"name": "Kazanchis"}, 201).id()
	var dishes, recipeLines int
	if err := api.db.QueryRow(context.Background(), `
		SELECT count(DISTINCT i.id), count(l.*)
		FROM menus m JOIN menu_items i ON i.menu_id = m.id AND i.active
		LEFT JOIN recipe_lines l ON l.item_id = i.id
		WHERE m.branch_id = $1 AND m.active`, kazanchis).Scan(&dishes, &recipeLines); err != nil || dishes == 0 || recipeLines != 2 {
		t.Errorf("a new branch's menu: %d dishes, %d recipe lines (%v)", dishes, recipeLines, err)
	}

	// Sara writes down Bole's day: a delivery, a use, waste, a count that
	// finds 50 g missing, tea sentStock to Summit (received there) and sugar sentStock
	// and taken back.
	boleStock := "/manage/branches/" + bole + "/stock"
	stockDay := time.Now().In(time.FixedZone("EAT", 3*60*60)).Format(time.DateOnly)
	stockLine := func(id string, amount int) map[string]any {
		return map[string]any{"ingredient_id": id, "amount": amount}
	}
	api.ok(sara, "POST", boleStock+"/deliveries", map[string]any{
		"day": stockDay, "supplier": "Merkato", "lines": []any{stockLine(tea, 1000), stockLine(sugar, 5000)},
	}, 201)
	api.ok(sara, "POST", boleStock+"/moves", map[string]any{"ingredient_id": tea, "kind": "used", "amount": 100}, 201)
	api.ok(sara, "POST", boleStock+"/moves", map[string]any{"ingredient_id": sugar, "kind": "waste", "amount": 200, "reason": "spoiled"}, 201)
	api.ok(sara, "POST", boleStock+"/counts", map[string]any{"lines": []any{stockLine(tea, 850)}}, 201)
	type branchStock struct {
		Items []struct {
			IngredientID string  `json:"ingredient_id"`
			Quantity     *int    `json:"quantity"`
			Level        *string `json:"level"`
		} `json:"items"`
		Moves    []struct{ Kind string } `json:"moves"`
		Incoming []struct{ ID string }   `json:"incoming"`
		Outgoing []struct{ ID string }   `json:"outgoing"`
	}
	var sentStock branchStock
	api.ok(sara, "POST", boleStock+"/transfers", map[string]any{"ingredient_id": tea, "amount": 200, "to": summit}, 201).decode(&sentStock)
	if len(sentStock.Outgoing) != 1 {
		t.Fatalf("Bole's tea sentStock: %+v", sentStock.Outgoing)
	}
	api.ok(owner, "POST", "/manage/branches/"+summit+"/stock/transfers/"+sentStock.Outgoing[0].ID+"/receive", nil, 200)
	api.ok(sara, "POST", boleStock+"/transfers", map[string]any{"ingredient_id": sugar, "amount": 100, "to": summit}, 201).decode(&sentStock)
	api.ok(sara, "DELETE", boleStock+"/transfers/"+sentStock.Outgoing[0].ID, nil, 200)
	var boleNow branchStock
	api.ok(sara, "GET", boleStock, nil, 200).decode(&boleNow)
	left := map[string]int{}
	for _, g := range boleNow.Items {
		if g.Quantity != nil {
			left[g.IngredientID] = *g.Quantity
		}
	}
	if left[tea] != 650 || left[sugar] != 4800 || len(boleNow.Outgoing) != 0 {
		t.Errorf("Bole's stock: tea %d, sugar %d, %d sentStock", left[tea], left[sugar], len(boleNow.Outgoing))
	}
	var everyBranch []struct {
		BranchID string `json:"branch_id"`
	}
	api.ok(owner, "GET", "/manage/stock", nil, 200).decode(&everyBranch)
	if len(everyBranch) < 2 {
		t.Errorf("every branch's stock: %+v", everyBranch)
	}
	// Bole's night report says what went wrong with the stock today.
	var boleNights []struct {
		Stock struct {
			Counted bool `json:"counted"`
			Missing []struct {
				IngredientID string `json:"ingredient_id"`
				Amount       int    `json:"amount"`
			} `json:"missing"`
			Waste []struct {
				Reason string `json:"reason"`
				Amount int    `json:"amount"`
			} `json:"waste"`
		} `json:"stock"`
	}
	api.ok(sara, "GET", "/manage/night-reports?branch_id="+bole, nil, 200).decode(&boleNights)
	// (The waiter app's count earlier found some missing too.)
	teaMissing, spoiled := 0, 0
	if len(boleNights) == 1 {
		for _, m := range boleNights[0].Stock.Missing {
			if m.IngredientID == tea {
				teaMissing = m.Amount
			}
		}
		for _, w := range boleNights[0].Stock.Waste {
			if w.Reason == "spoiled" {
				spoiled += w.Amount
			}
		}
	}
	if len(boleNights) != 1 || !boleNights[0].Stock.Counted || teaMissing != 50 || spoiled != 200 {
		t.Errorf("Bole's night report's stock: %+v", boleNights)
	}

	// --- The staff pages' shifts (/manage/, docs/WEB-LIVE-REPORTS.md, stage S)
	// Summit's standing morning: saving it is logged; reading it writes
	// nothing. The clock that follows it is a job, which tests call directly
	// (package shifts).
	summitMorning := "/manage/branches/" + summit + "/shifts/2026-12-15/morning"
	api.ok(owner, "PUT", summitMorning, map[string]any{
		"start": "06:30", "end": "14:30", "assignments": map[string]any{}, "all_day": []any{}, "only_day": false,
	}, 200)
	api.ok(owner, "GET", summitMorning, nil, 200)

	// --- The staff pages' Live board (/manage/, WEB-LIVE-REPORTS.md, stage A)
	// Sara works Bole's floor from the board: three free tables, A, B and C.
	live := "/manage/branches/" + bole + "/live"
	type liveTable struct {
		ID       string  `json:"id"`
		Name     string  `json:"name"`
		Open     bool    `json:"open"`
		Total    int     `json:"total"`
		Calls    int     `json:"calls"`
		WaiterID *string `json:"waiter_id"`
		Group    *string `json:"group"`
	}
	var board []liveTable
	api.ok(sara, "GET", live, nil, 200).decode(&board)
	var freeTables []liveTable
	for _, x := range board {
		if !x.Open {
			freeTables = append(freeTables, x)
		}
	}
	if len(freeTables) < 3 {
		t.Fatalf("Bole's board has %d free tables: %+v", len(freeTables), board)
	}
	ta, tb, tc := freeTables[0].ID, freeTables[1].ID, freeTables[2].ID
	find := func(list []liveTable, id string) liveTable {
		for _, x := range list {
			if x.ID == id {
				return x
			}
		}
		t.Fatalf("table %s is not on the board", id)
		return liveTable{}
	}
	// Table A goes to Yared for this shift.
	api.ok(sara, "PUT", live+"/"+ta+"/waiter", map[string]any{"staff_id": yared}, 200).decode(&board)
	if w := find(board, ta).WaiterID; w == nil || *w != yared {
		t.Errorf("table A's waiter: %v", w)
	}
	api.ok(sara, "PUT", live+"/"+ta+"/waiter", map[string]any{"staff_id": uuid.NewString()}, 422)
	// Two large drinks at A and one at B, put in from the board.
	addLive := func(table string, qty int) {
		api.ok(sara, "POST", live+"/"+table+"/orders", map[string]any{"lines": []map[string]any{
			{"item_id": drink.ID, "size_id": drink.Sizes[1].ID, "option_ids": []string{}, "qty": qty},
		}}, 200).decode(&board)
	}
	addLive(ta, 2)
	addLive(tb, 1)
	if a, b := find(board, ta), find(board, tb); !a.Open || a.Total != 6400 || b.Total != 3200 {
		t.Errorf("after the orders, A %+v and B %+v", a, b)
	}
	type liveOrder struct {
		ID      string `json:"id"`
		Code    string `json:"code"`
		Number  int    `json:"number"`
		TableID string `json:"table_id"`
		Payment string `json:"payment"`
		Paid    int    `json:"paid"`
		Total   int    `json:"total"`
		AddedBy string `json:"added_by"`
		Lines   []struct {
			Qty int `json:"qty"`
		} `json:"lines"`
	}
	var orders []liveOrder
	api.ok(sara, "GET", live+"/orders", nil, 200).decode(&orders)
	var fromA liveOrder
	for _, o := range orders {
		if o.TableID == ta {
			fromA = o
		}
	}
	if len(fromA.Code) != 4 || fromA.Total != 6400 || fromA.AddedBy != "Sara Haile" || fromA.Payment != "unpaid" {
		t.Errorf("table A's order: %+v", fromA)
	}
	numberAt := func(table string) (n int) {
		for _, o := range orders {
			if o.Number < 1 {
				t.Errorf("order %s has number %d", o.Code, o.Number)
			}
			if o.TableID == table {
				n = o.Number
			}
		}
		return n
	}
	// Two tables' guests have two numbers.
	numberB := numberAt(tb)
	if numberB == 0 || numberB == fromA.Number {
		t.Errorf("table A's number is %d, B's %d", fromA.Number, numberB)
	}
	numbersAt := func(table string) map[int]bool {
		all := map[int]bool{}
		for _, o := range orders {
			if o.TableID == table {
				all[o.Number] = true
			}
		}
		return all
	}
	// B's, with those of earlier guests of the day.
	wantB := numbersAt(tb)
	wantB[fromA.Number] = true
	// One of A's drinks goes to B, with its code and its number: B then shows
	// both numbers, its own and A's.
	api.ok(sara, "POST", live+"/"+ta+"/move-items", map[string]any{"to": tb, "lines": []map[string]any{
		{"order_id": fromA.ID, "line": 0, "qty": 1},
	}}, 200).decode(&board)
	if a, b := find(board, ta), find(board, tb); a.Total != 3200 || b.Total != 6400 {
		t.Errorf("after moving a drink, A %+v and B %+v", a, b)
	}
	api.ok(sara, "GET", live+"/orders", nil, 200).decode(&orders)
	codes := 0
	for _, o := range orders {
		if o.Code == fromA.Code {
			codes++
			if o.Number != fromA.Number {
				t.Errorf("A's order at %s has number %d, want A's %d", o.TableID, o.Number, fromA.Number)
			}
		}
	}
	if codes != 2 {
		t.Errorf("%d orders have A's code %s, want 2", codes, fromA.Code)
	}
	if got := numbersAt(tb); !maps.Equal(got, wantB) {
		t.Errorf("B has the numbers %v, want %v: its own and A's", got, wantB)
	}
	// A and B pay together, then separately again.
	api.ok(sara, "POST", live+"/"+ta+"/join", map[string]any{"table_id": tb}, 200).decode(&board)
	if a, b := find(board, ta), find(board, tb); a.Group == nil || b.Group == nil || *a.Group != *b.Group {
		t.Errorf("paying together, A %+v and B %+v", a, b)
	}
	api.ok(sara, "DELETE", live+"/"+ta+"/join", nil, 200).decode(&board)
	if find(board, ta).Group != nil {
		t.Error("A still pays with B")
	}
	// Dawit takes A's 32 ETB in cash at B; Sara moves it to A from the
	// board, then B's guests leave without paying the rest.
	api.okKey(dawitIn, "POST", "/tables/"+tb+"/payments/cash", "live-cash-b", map[string]any{"amount": 3200}, 200)
	var boardMoney struct {
		Payments []struct {
			ID      string `json:"id"`
			TableID string `json:"table_id"`
			Method  string `json:"method"`
		} `json:"payments"`
		Tries []struct {
			Result string `json:"result"`
		} `json:"tries"`
	}
	api.ok(sara, "GET", live+"/money", nil, 200).decode(&boardMoney)
	if len(boardMoney.Payments) == 0 || boardMoney.Payments[0].TableID != tb || boardMoney.Payments[0].Method != "cash" || len(boardMoney.Tries) == 0 {
		t.Fatalf("today's money: %+v", boardMoney)
	}
	var record struct {
		Kind      string `json:"kind"`
		Amount    int    `json:"amount"`
		Reason    string `json:"reason"`
		By        string `json:"by"`
		FromTable struct {
			ID string `json:"id"`
		} `json:"from_table"`
	}
	api.ok(sara, "POST", live+"/payments/"+boardMoney.Payments[0].ID+"/move", map[string]any{"to": ta, "reason": "Taken at B for A"}, 200).
		decode(&record)
	if record.Kind != "payment_moved" || record.Amount != 3200 || record.FromTable.ID != tb || record.By != "Sara Haile" {
		t.Errorf("the move's record: %+v", record)
	}
	api.ok(sara, "POST", live+"/"+tb+"/close-unpaid", map[string]any{"reason": "The guests left"}, 200).decode(&record)
	if record.Kind != "closed_unpaid" || record.Amount != 6400 {
		t.Errorf("closing B unpaid: %+v", record)
	}
	api.ok(sara, "POST", live+"/"+tb+"/close-unpaid", map[string]any{"reason": "Again"}, 409)
	api.ok(sara, "GET", live+"/orders", nil, 200).decode(&orders)
	for _, o := range orders {
		if o.AddedBy != "Sara Haile" {
			continue // an order of earlier today
		}
		if o.TableID == ta && o.Payment != "cash" || o.TableID == tb && o.Payment != "left_unpaid" {
			t.Errorf("after the money actions, an order: %+v", o)
		}
	}
	// C's guest calls a third time; Sara clears it from the board.
	var codeC string
	for n, id := range table {
		for _, s := range sheet.Stickers {
			if id == tc && s.Number == n {
				_, codeC, _ = strings.Cut(s.URL, "/t/")
			}
		}
	}
	guestC := api.guestJoin(codeC)
	api.ok(guestC, "POST", "/guest/calls", map[string]any{"kind": "call"}, 200)
	if _, err := database.Pool().Exec(context.Background(),
		`UPDATE requests SET state = 'alert', taps = 3, alert_at = now() WHERE table_id = $1 AND state <> 'ended'`, tc); err != nil {
		t.Fatal(err)
	}
	api.ok(sara, "POST", live+"/"+tc+"/clear", nil, 200).decode(&board)
	if c := find(board, tc); c.Calls != 0 {
		t.Errorf("after clearing, C: %+v", c)
	}
	api.ok(sara, "POST", live+"/"+tc+"/clear", nil, 409)
	var waiters []struct {
		ID     string `json:"id"`
		Online bool   `json:"online"`
	}
	api.ok(sara, "GET", live+"/waiters", nil, 200).decode(&waiters)
	if len(waiters) < 2 {
		t.Errorf("Bole's waiters: %+v", waiters)
	}
	var last struct {
		ID int64 `json:"id"`
	}
	api.ok(sara, "GET", live+"/events/last", nil, 200).decode(&last)
	if last.ID%1000 != 999 {
		t.Errorf("the line's last number: %d", last.ID)
	}
	var missed struct {
		Events []struct {
			Kind string `json:"kind"`
		} `json:"events"`
	}
	api.ok(sara, "GET", live+"/events/missed?after="+strconv.FormatInt(last.ID-50*1000, 10), nil, 200).decode(&missed)
	if len(missed.Events) == 0 {
		t.Error("the line missed nothing in the last 50 events")
	}

	// --- The staff pages' Orders, a page at a time (stage B) ----------------
	type ordersPage struct {
		Items []struct {
			ID       string `json:"id"`
			Code     string `json:"code"`
			BranchID string `json:"branch_id"`
			Payment  string `json:"payment"`
			Total    int    `json:"total"`
		} `json:"items"`
		Next    *string `json:"next"`
		Count   int     `json:"count"`
		All     int     `json:"all"`
		Total   int     `json:"total"`
		Paid    int     `json:"paid"`
		Owed    int     `json:"owed"`
		Choices struct {
			Waiters  []string `json:"waiters"`
			PaidWith []string `json:"paid_with"`
			Tables   []struct {
				ID   string `json:"id"`
				Name string `json:"name"`
			} `json:"tables"`
		} `json:"choices"`
	}
	var page, rest ordersPage
	api.ok(sara, "GET", "/manage/orders?branch_id="+bole+"&limit=2", nil, 200).decode(&page)
	if len(page.Items) != 2 || page.Next == nil || page.Count < 3 || page.All < page.Count {
		t.Fatalf("Bole's first page of today's orders: %+v", page)
	}
	api.ok(sara, "GET", "/manage/orders?branch_id="+bole+"&limit=200&before="+url.QueryEscape(*page.Next), nil, 200).decode(&rest)
	seen, sum := map[string]bool{}, 0
	for _, o := range append(page.Items, rest.Items...) {
		if seen[o.ID] || o.BranchID != bole {
			t.Errorf("order %s twice, or of another branch", o.ID)
		}
		seen[o.ID] = true
		sum += o.Total
	}
	if rest.Next != nil || len(seen) != page.Count || sum != page.Total || rest.Total != page.Total {
		t.Errorf("the next page: %+v, %d orders seen for %d, %d santim for %d", rest, len(seen), page.Count, sum, page.Total)
	}
	api.ok(sara, "GET", "/manage/orders?q="+strings.ToLower(fromA.Code), nil, 200).decode(&page)
	if page.Count != 2 {
		t.Errorf("orders with A's code %s: %+v", fromA.Code, page)
	}
	// Its number finds them too, the drink at B as well, with or without "#".
	for _, q := range []string{strconv.Itoa(fromA.Number), url.QueryEscape("#" + strconv.Itoa(fromA.Number))} {
		api.ok(sara, "GET", "/manage/orders?branch_id="+bole+"&q="+q, nil, 200).decode(&page)
		if page.Count != 2 || page.Items[0].Code != fromA.Code || page.Items[1].Code != fromA.Code {
			t.Errorf("orders numbered %s: %+v", q, page)
		}
	}
	// The filters' choices come from every order of the days, whatever the
	// filters (the website's handoff, B3).
	unfiltered := page
	api.ok(sara, "GET", "/manage/orders?branch_id="+bole+"&limit=1", nil, 200).decode(&unfiltered)
	if len(unfiltered.Choices.Waiters) == 0 || len(unfiltered.Choices.Tables) < 2 {
		t.Errorf("the choices of Bole's orders: %+v", unfiltered.Choices)
	}
	api.ok(sara, "GET", "/manage/orders?branch_id="+bole+"&paid=left_unpaid", nil, 200).decode(&page)
	if !reflect.DeepEqual(page.Choices, unfiltered.Choices) {
		t.Errorf("the choices narrowed with the list: %+v, want %+v", page.Choices, unfiltered.Choices)
	}
	if page.Count == 0 || page.Paid != 0 || page.Owed == 0 {
		t.Errorf("orders left unpaid: %+v", page)
	}
	for _, o := range page.Items {
		if o.Payment != "left_unpaid" {
			t.Errorf("among those left unpaid, %+v", o)
		}
	}
	api.ok(sara, "GET", "/manage/orders?paid=a%20bank", nil, 422)
	api.ok(sara, "GET", "/manage/orders?from=2026-01-01&to=2026-12-31", nil, 422)
	api.ok(tigist, "GET", "/manage/orders", nil, 403)

	// --- The staff pages' night reports and changes (stage C) --------------
	var nights []struct {
		BranchID string  `json:"branch_id"`
		ClosedAt *string `json:"closed_at"`
		Due      int     `json:"due"`
		Payments []struct {
			Amount int    `json:"amount"`
			Method string `json:"method"`
		} `json:"payments"`
		LeftUnpaid []struct {
			Amount     int      `json:"amount"`
			ByName     string   `json:"by_name"`
			Why        *string  `json:"why"`
			OrderCodes []string `json:"order_codes"`
		} `json:"left_unpaid"`
		ThirdCalls int `json:"third_calls"`
		Orders     []struct {
			Code  string `json:"code"`
			Items int    `json:"items"`
			Lines []struct {
				ItemID string  `json:"item_id"`
				Name   string  `json:"name"`
				NameAm *string `json:"name_am"`
				Qty    int     `json:"qty"`
			} `json:"lines"`
		} `json:"orders"`
	}
	api.ok(sara, "GET", "/manage/night-reports?branch_id="+bole, nil, 200).decode(&nights)
	if len(nights) != 1 || nights[0].ClosedAt != nil || len(nights[0].Orders) == 0 || nights[0].ThirdCalls == 0 {
		t.Fatalf("Bole's report of today: %+v", nights)
	}
	// Each order's dishes, for "Most ordered" (the website's handoff, B1):
	// a dish once, its quantities adding up to the order's items.
	withLines := 0
	for _, o := range nights[0].Orders {
		qty, dishes := 0, map[string]bool{}
		for _, l := range o.Lines {
			if l.ItemID == "" || l.Name == "" || l.Qty < 1 || dishes[l.ItemID] {
				t.Errorf("order %s's line %+v", o.Code, l)
			}
			dishes[l.ItemID] = true
			qty += l.Qty
		}
		if qty != o.Items {
			t.Errorf("order %s: lines of %d, items %d", o.Code, qty, o.Items)
		}
		if len(o.Lines) > 0 {
			withLines++
		}
	}
	if withLines == 0 {
		t.Error("no order of the night report has its dishes")
	}
	leftB := false
	for _, u := range nights[0].LeftUnpaid {
		if u.Amount == 6400 && u.ByName == "Sara Haile" && u.Why != nil && *u.Why == "The guests left" && len(u.OrderCodes) > 0 {
			leftB = true
		}
	}
	cashB := false
	for _, p := range nights[0].Payments {
		if p.Amount == 3200 && p.Method == "cash" {
			cashB = true
		}
	}
	if !leftB || !cashB {
		t.Errorf("the report of today: B left unpaid %v, the cash %v: %+v", leftB, cashB, nights[0])
	}
	api.ok(sara, "GET", "/manage/night-reports", nil, 200).decode(&nights)
	for _, n := range nights {
		if n.BranchID != bole {
			t.Errorf("Sara sees the report of branch %s", n.BranchID)
		}
	}
	type changes struct {
		Items []struct {
			Action    string  `json:"action"`
			TableName *string `json:"table_name"`
			Person    *string `json:"person"`
			Amount    *int    `json:"amount"`
			Why       *string `json:"why"`
		} `json:"items"`
		Next  *string `json:"next"`
		Count int     `json:"count"`
		All   int     `json:"all"`
	}
	var log, more changes
	api.ok(owner, "GET", "/manage/audit-log?branch_id="+bole, nil, 200).decode(&log)
	seenAction := map[string]bool{}
	for _, c := range log.Items {
		switch {
		case c.Action == "table_moved" && c.Person != nil && *c.Person == "Yared Mekonnen",
			c.Action == "closed_unpaid" && c.Amount != nil && *c.Amount == 6400 && c.Why != nil && *c.Why == "The guests left",
			c.Action == "payment_moved" && c.Amount != nil && *c.Amount == 3200 && c.TableName != nil,
			c.Action == "alert_cleared" && c.TableName != nil:
			seenAction[c.Action] = true
		}
	}
	for _, a := range []string{"table_moved", "payment_moved", "closed_unpaid", "alert_cleared"} {
		if !seenAction[a] {
			t.Errorf("Bole's changes of today have no %s: %+v", a, log)
		}
	}
	api.ok(owner, "GET", "/manage/audit-log?branch_id="+bole+"&limit=1", nil, 200).decode(&log)
	if len(log.Items) != 1 || log.Next == nil || log.Count < 4 {
		t.Fatalf("the first change: %+v", log)
	}
	api.ok(owner, "GET", "/manage/audit-log?branch_id="+bole+"&limit=200&before="+*log.Next, nil, 200).decode(&more)
	if len(more.Items) != log.Count-1 || more.Next != nil {
		t.Errorf("the changes after the first: %d for %d", len(more.Items), log.Count-1)
	}
	api.ok(owner, "GET", "/manage/audit-log?action=closed_unpaid", nil, 200).decode(&log)
	for _, c := range log.Items {
		if c.Action != "closed_unpaid" {
			t.Errorf("among the tables left unpaid: %+v", c)
		}
	}
	api.ok(sara, "GET", "/manage/audit-log", nil, 403)

	// --- Nobody reaches another branch (guarantee 3, GOO-9) -----------------
	// Every route, with Bole's things in its path, called by Piassa's
	// manager, by Tigist, a waiter of Piassa on her phone, and by a guest's
	// phone, is refused, and changes nothing.
	meron := api.loginManager("M02", "1357")
	api.ok(meron, "GET", "/manage/orders?branch_id="+bole, nil, 404)
	seqBefore := api.lastSeq()
	api.nobodyReaches(bole, map[string]person{"Piassa's manager": meron, "a waiter of Piassa": tigist, "a guest's phone": guest})
	if after := api.lastSeq(); after != seqBefore {
		t.Errorf("calls from outside Bole left %d audit entries", after-seqBefore)
	}

	// --- Deleted for good, the history stays (0.36.0) -----------------------
	// Dawit has served guests: switched off first. Then nobody lists him, and
	// what he did is still told under his name.
	if a := api.ok(sara, "DELETE", "/staff/"+dawit, nil, 409); !strings.Contains(string(a.body), "switch_off_first") {
		t.Errorf("deleting a waiter at work: %s", a.body)
	}
	api.ok(sara, "PATCH", "/staff/"+dawit, map[string]any{"active": false}, 200)
	api.ok(sara, "DELETE", "/staff/"+dawit, nil, 204)
	if a := api.ok(sara, "GET", "/branches/"+bole+"/staff", nil, 200); strings.Contains(string(a.body), dawit) {
		t.Errorf("Dawit is still listed: %s", a.body)
	}
	var his int
	if err := api.db.QueryRow(context.Background(), `SELECT count(*) FROM orders o JOIN staff s ON s.id = o.handled_by WHERE s.id = $1 AND s.name <> ''`, dawit).Scan(&his); err != nil || his == 0 {
		t.Errorf("%d orders still name Dawit (%v)", his, err)
	}
	// Bole, once its guests have gone: its orders stay in the owner's lists.
	countOf := func(path string) int {
		var page struct {
			Count int `json:"count"`
		}
		api.ok(owner, "GET", path, nil, 200).decode(&page)
		return page.Count
	}
	kept := countOf("/manage/orders")
	if _, err := api.db.Exec(context.Background(), `UPDATE table_visits SET state = 'closed_unpaid', closed_at = now() WHERE state IN ('open', 'bill')`); err != nil {
		t.Fatal(err)
	}
	if _, err := api.db.Exec(context.Background(), `UPDATE orders SET state = 'refused', handled_at = now(), handled_by = $1 WHERE state = 'waiting'`, saraID); err != nil {
		t.Fatal(err)
	}
	api.ok(owner, "POST", "/branches/"+bole+"/delete", map[string]any{"password": "not the password"}, 400)
	api.ok(owner, "PATCH", "/branches/"+bole, map[string]any{"active": false}, 200)
	api.ok(owner, "POST", "/branches/"+bole+"/delete", map[string]any{"password": "ቡና is served at nine"}, 204)
	api.ok(sara, "GET", "/me", nil, 401)
	if a := api.ok(owner, "GET", "/branches", nil, 200); strings.Contains(string(a.body), bole) {
		t.Errorf("Bole is still listed: %s", a.body)
	}
	if a := api.ok(owner, "GET", "/branches?deleted=true", nil, 200); !strings.Contains(string(a.body), bole) {
		t.Errorf("the history has no Bole: %s", a.body)
	}
	if now := countOf("/manage/orders"); kept == 0 || now == 0 || now < countOf("/manage/orders?branch_id="+bole) {
		t.Errorf("the owner's orders: %d before, %d after", kept, now)
	}
	if a := api.ok(owner, "GET", "/manage/night-reports", nil, 200); !strings.Contains(string(a.body), bole) {
		t.Error("the day's reports leave Bole out")
	}

	// Whatever was done above, the orders of a visit have one number, and no
	// two visits of a branch's day have the same, but for items moved between.
	for what, sql := range map[string]string{
		"visits with two numbers": `SELECT count(*) FROM (SELECT visit_id FROM orders WHERE visit_id IS NOT NULL AND NOT moved
			GROUP BY visit_id HAVING count(DISTINCT day_number) > 1) x`,
		"numbers of two visits": `SELECT count(*) FROM (SELECT o.branch_id, o.day_number FROM orders o JOIN table_visits v ON v.id = o.visit_id
			WHERE NOT o.moved GROUP BY o.branch_id, o.day_number, ((v.opened_at AT TIME ZONE 'UTC') + interval '3 hours')::date
			HAVING count(DISTINCT o.visit_id) > 1) x`,
	} {
		var n int
		if err := api.db.QueryRow(context.Background(), sql).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d, %v", what, n, err)
		}
	}

	api.everyChangeLeftATrace()
}

// nobodyReaches is guarantee 3 (docs/BACKEND-PLAN.md, section 3.1): every
// route with a thing of the branch in its path, called by each of the
// intruders, none of whom belongs to the branch, answers 401, 403 or 404.
// Each path parameter is one of the branch's own things, read from the
// database. A route with no such parameter takes the branch from the login
// (rule 2), or is the guest's own visit, and is not walked here.
func (c *client) nobodyReaches(branch string, intruders map[string]person) {
	c.t.Helper()
	ctx := context.Background()
	own := map[string]string{
		"branch_id":     `SELECT $1::text`,
		"table_id":      `SELECT id::text FROM tables WHERE branch_id = $1 ORDER BY number LIMIT 1`,
		"area_id":       `SELECT id::text FROM areas WHERE branch_id = $1 LIMIT 1`,
		"menu_id":       `SELECT id::text FROM menus WHERE branch_id = $1 LIMIT 1`,
		"category_id":   `SELECT c.id::text FROM menu_categories c JOIN menus m ON m.id = c.menu_id WHERE m.branch_id = $1 LIMIT 1`,
		"item_id":       `SELECT i.id::text FROM menu_items i JOIN menus m ON m.id = i.menu_id WHERE m.branch_id = $1 LIMIT 1`,
		"size_id":       `SELECT s.id::text FROM item_sizes s JOIN menus m ON m.id = s.menu_id WHERE m.branch_id = $1 LIMIT 1`,
		"option_id":     `SELECT o.id::text FROM item_options o JOIN menus m ON m.id = o.menu_id WHERE m.branch_id = $1 LIMIT 1`,
		"staff_id":      `SELECT id::text FROM staff WHERE branch_id = $1 AND role = 'waiter' LIMIT 1`,
		"device_id":     `SELECT d.id::text FROM staff_devices d JOIN staff s ON s.id = d.staff_id WHERE s.branch_id = $1 LIMIT 1`,
		"shift_id":      `SELECT id::text FROM shifts WHERE branch_id = $1 LIMIT 1`,
		"order_id":      `SELECT id::text FROM orders WHERE branch_id = $1 LIMIT 1`,
		"order_item_id": `SELECT i.id::text FROM order_items i JOIN orders o ON o.id = i.order_id WHERE o.branch_id = $1 LIMIT 1`,
		"visit_id":      `SELECT id::text FROM table_visits WHERE branch_id = $1 LIMIT 1`,
		"request_id":    `SELECT id::text FROM requests WHERE branch_id = $1 LIMIT 1`,
		"ingredient_id": `SELECT id::text FROM ingredients WHERE branch_id = $1 LIMIT 1`,
		"payment_id":    `SELECT id::text FROM payments WHERE branch_id = $1 LIMIT 1`,
		"pay_group_id":  `SELECT id::text FROM pay_groups WHERE branch_id = $1 LIMIT 1`,
		"transfer_id":   `SELECT id::text FROM stock_transfers WHERE from_branch = $1 LIMIT 1`,
	}
	ids := map[string]string{"date": time.Now().Format(time.DateOnly)}
	for name, query := range own {
		var id string
		if err := c.db.QueryRow(ctx, query, branch).Scan(&id); err != nil {
			c.t.Fatalf("no %s of the branch: %v", name, err)
		}
		ids[name] = id
	}
	ids["line_id"] = ids["order_item_id"]
	ids["shift"] = "morning"
	var otherTable string
	if err := c.db.QueryRow(ctx, `SELECT id::text FROM tables WHERE branch_id = $1 ORDER BY number OFFSET 1 LIMIT 1`, branch).Scan(&otherTable); err != nil {
		c.t.Fatal(err)
	}
	// A body each change takes, so that the walk reaches the branch check
	// past the checks of the body. Everything else is sent {}.
	name := map[string]any{"name": "Not yours"}
	check := map[string]any{"client_id": uuid.NewString(), "bank": "telebirr", "channel": "qr", "query_ref": "https://telebirr.et/r/CK11NOTYOURS"}
	cash := map[string]any{"client_id": uuid.NewString(), "kind": "cash", "amount_cents": 100}
	noLines := map[string]any{"lines": []any{}}
	bodies := map[string]any{
		"PATCH /areas/{area_id}":                                   name,
		"PATCH /ingredients/{ingredient_id}":                       map[string]any{"warn_at": 1},
		"PATCH /item-options/{option_id}":                          name,
		"PUT /item-options/{option_id}/recipe":                     noLines,
		"PATCH /item-sizes/{size_id}":                              name,
		"PUT /item-sizes/{size_id}/recipe":                         noLines,
		"PATCH /menu-categories/{category_id}":                     name,
		"PATCH /menu-items/{item_id}":                              name,
		"POST /menu-items/{item_id}/options":                       name,
		"PUT /menu-items/{item_id}/photo":                          pngPhoto(c.t),
		"PUT /menu-items/{item_id}/recipe":                         noLines,
		"POST /menu-items/{item_id}/sizes":                         map[string]any{"name": "Not yours", "price_cents": 100},
		"PUT /menu/items/{item_id}/sold-out":                       map[string]any{"sold_out": true},
		"PATCH /menus/{menu_id}":                                   name,
		"POST /menus/{menu_id}/give":                               map[string]any{"branch_ids": []string{branch}},
		"POST /order-items/{order_item_id}/cancel":                 map[string]any{"reason": "Not yours"},
		"POST /pay-groups/{pay_group_id}/checks":                   check,
		"POST /pay-groups/{pay_group_id}/payments":                 cash,
		"POST /payments/{payment_id}/move":                         map[string]any{"to_visit_id": ids["visit_id"], "reason": "Not yours"},
		"PATCH /shifts/{shift_id}":                                 name,
		"PUT /shifts/{shift_id}/assignments":                       map[string]any{"assignments": []any{}},
		"PUT /shifts/{shift_id}/cash/{staff_id}":                   map[string]any{"handed_in_cents": 0},
		"PATCH /staff/{staff_id}":                                  name,
		"POST /staff/{staff_id}/move":                              map[string]any{"branch_id": branch},
		"PUT /staff/{staff_id}/pin":                                map[string]any{"pin": "9876"},
		"PATCH /tables/{table_id}":                                 map[string]any{"active": true},
		"POST /tables/{table_id}/by-mouth":                         map[string]any{"lines": []map[string]any{{"item_id": ids["item_id"], "qty": 1}}},
		"POST /tables/{table_id}/move":                             map[string]any{"to_table_id": otherTable},
		"POST /tables/{table_id}/orders":                           map[string]any{"client_id": uuid.NewString(), "items": []map[string]any{{"item_id": ids["item_id"], "quantity": 1}}},
		"PUT /tables/{table_id}/orders/{order_id}/lines/{line_id}": map[string]any{"qty": 1},
		"POST /tables/{table_id}/payments/cash":                    map[string]any{"amount": 100},
		"POST /tables/{table_id}/payments/check":                   map[string]any{"bank": "telebirr", "reference": "CK11NOTYOURS", "read_from": "typed", "first_try": time.Now().UTC()},
		"POST /tables/{table_id}/payments/not-checked":             map[string]any{"bank": "telebirr", "amount": 100},
		"PUT /tables/{table_id}/printed-receipt":                   map[string]any{"number": "FS-1", "total": 100},
		"POST /visits/{visit_id}/checks":                           check,
		"POST /visits/{visit_id}/close-unpaid":                     map[string]any{"reason": "Not yours"},
		"POST /visits/{visit_id}/discounts":                        map[string]any{"amount_cents": 100, "reason": "Not yours"},
		"POST /visits/{visit_id}/payments":                         cash,
		"PUT /visits/{visit_id}/printed-receipt":                   map[string]any{"number": "FS-1", "total_cents": 100},
	}
	param := regexp.MustCompile(`\{([a-z_]+)\}`)
	walked := 0
	for _, r := range c.routes {
		if r.Level == access.Public || r.Level == access.Guest || !strings.Contains(r.Path, "{") {
			continue
		}
		path := param.ReplaceAllStringFunc(strings.TrimPrefix(r.Path, "/api/v1"), func(m string) string {
			name := m[1 : len(m)-1]
			if name == "id" { // /tables/{id}, /branches/{id}
				name = strings.TrimSuffix(strings.Split(strings.TrimPrefix(r.Path, "/api/v1/"), "/")[0], "s") + "_id"
			}
			id, ok := ids[name]
			if !ok {
				c.t.Fatalf("%s %s: no thing of the branch for %s", r.Method, r.Path, m)
			}
			return id
		})
		var body any
		if r.Method != http.MethodGet && r.Method != http.MethodDelete {
			body = map[string]any{}
		}
		if b, ok := bodies[r.Method+" "+strings.TrimPrefix(r.Path, "/api/v1")]; ok {
			body = b
		}
		walked++
		for who, p := range intruders {
			a := c.send(p, r.Method, path, body)
			switch a.status {
			case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			default:
				c.t.Errorf("%s %s (%s), by %s: %d %s", r.Method, r.Path, r.Level, who, a.status, a.body)
			}
		}
	}
	// The two routes that name the branch's things in their body.
	var visits []string
	rows, err := c.db.Query(ctx, `SELECT id::text FROM table_visits WHERE branch_id = $1 ORDER BY state = 'open' DESC LIMIT 2`, branch)
	if err != nil {
		c.t.Fatal(err)
	}
	for rows.Next() {
		var v string
		if err := rows.Scan(&v); err != nil {
			c.t.Fatal(err)
		}
		visits = append(visits, v)
	}
	rows.Close()
	if len(visits) != 2 {
		c.t.Fatalf("the branch has %d visits, want 2", len(visits))
	}
	for _, r := range []struct {
		method, path string
		body         any
	}{
		{"POST", "/menus", map[string]any{"name": "Not yours", "branch_id": branch}},
		{"POST", "/pay-groups", map[string]any{"visit_ids": visits}},
	} {
		walked++
		for who, p := range intruders {
			a := c.send(p, r.method, r.path, r.body)
			switch a.status {
			case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
			default:
				c.t.Errorf("%s %s with the branch's things in its body, by %s: %d %s", r.method, r.path, who, a.status, a.body)
			}
		}
	}
	if walked < 90 {
		c.t.Errorf("only %d routes walked", walked)
	}

	// The reads with nothing in their path take the branch from the login
	// (rule 2): what they answer the intruders holds no ID of the branch's
	// things. /events is an open line, with tests of its own; /branch-names
	// names every branch on purpose, for moving a waiter.
	var theirs []string
	rows, err = c.db.Query(ctx, `
		SELECT $1::uuid::text
		UNION ALL SELECT id::text FROM tables WHERE branch_id = $1::uuid
		UNION ALL SELECT id::text FROM areas WHERE branch_id = $1::uuid
		UNION ALL SELECT id::text FROM staff WHERE branch_id = $1::uuid
		UNION ALL SELECT id::text FROM shifts WHERE branch_id = $1::uuid
		UNION ALL SELECT id::text FROM table_visits WHERE branch_id = $1::uuid
		UNION ALL SELECT id::text FROM orders WHERE branch_id = $1::uuid
		UNION ALL SELECT id::text FROM requests WHERE branch_id = $1::uuid
		UNION ALL SELECT id::text FROM payments WHERE branch_id = $1::uuid
		UNION ALL SELECT id::text FROM ingredients WHERE branch_id = $1::uuid
		UNION ALL SELECT id::text FROM menus WHERE branch_id = $1::uuid
		UNION ALL SELECT i.id::text FROM menu_items i JOIN menus m ON m.id = i.menu_id WHERE m.branch_id = $1::uuid`, branch)
	if err != nil {
		c.t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			c.t.Fatal(err)
		}
		theirs = append(theirs, id)
	}
	rows.Close()
	read := 0
	for _, r := range c.routes {
		if r.Method != http.MethodGet || strings.Contains(r.Path, "{") || (r.Level != access.Staff && r.Level != access.Manager) ||
			r.Path == "/api/v1/events" || r.Path == "/api/v1/branch-names" {
			continue
		}
		read++
		for who, p := range intruders {
			if p.token == "" {
				continue
			}
			a := c.send(p, r.Method, strings.TrimPrefix(r.Path, "/api/v1"), nil)
			for _, id := range theirs {
				if bytes.Contains(a.body, []byte(id)) {
					c.t.Errorf("GET %s, by %s, names %s of the branch: %s", r.Path, who, id, a.body)
					break
				}
			}
		}
	}
	if read < 12 {
		c.t.Errorf("only %d reads with no path parameter", read)
	}
}

// --- The client -----------------------------------------------------------------

// client calls the running server and remembers every call, with the audit
// entries it added.
type client struct {
	t      *testing.T
	base   string
	db     *db.DB
	routes []access.Route
	match  []*regexp.Regexp
	calls  []call
}

type call struct {
	route   access.Route
	status  int
	by      uuid.UUID
	entries []uuid.UUID // who made each entry the call added
}

// person is somebody who is logged in, or a guest's phone with its cookie.
type person struct {
	id     string
	token  string
	cookie *http.Cookie
}

type answer struct {
	t      *testing.T
	status int
	body   []byte
}

func (a answer) decode(v any) {
	a.t.Helper()
	if err := json.Unmarshal(a.body, v); err != nil {
		a.t.Fatalf("%v: %s", err, a.body)
	}
}

func (a answer) field(name string) string {
	a.t.Helper()
	var m map[string]any
	a.decode(&m)
	s, _ := m[name].(string)
	return s
}

func (a answer) id() string { return a.field("id") }

// pngPhoto is a small photo of a dish.
func pngPhoto(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 8, 6))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// stickerCode is the code at the end of a sticker's address.
func stickerCode(a answer) string {
	a.t.Helper()
	_, code, found := strings.Cut(a.field("url"), "/t/")
	if !found || code == "" {
		a.t.Fatalf("no sticker code in %s", a.body)
	}
	return code
}

func newClient(t *testing.T, base string, database *db.DB) *client {
	t.Helper()
	cfg, err := config.Load(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	// The same route table as the running server, read without serving.
	routes := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Deps{DB: database, Photos: emptyPhotos(t)}).Routes()
	c := &client{t: t, base: base, db: database, routes: routes}
	// "/api/v1/staff/{staff_id}/pin" matches "/api/v1/staff/<anything>/pin".
	for _, r := range routes {
		parts := strings.Split(r.Path, "/")
		for i, p := range parts {
			if strings.HasPrefix(p, "{") {
				parts[i] = `[^/]+`
			} else {
				parts[i] = regexp.QuoteMeta(p)
			}
		}
		c.match = append(c.match, regexp.MustCompile("^"+strings.Join(parts, "/")+"$"))
	}
	return c
}

func (c *client) route(method, path string) access.Route {
	for i, r := range c.routes {
		if r.Method == method && c.match[i].MatchString(path) {
			return r
		}
	}
	c.t.Fatalf("no route for %s %s", method, path)
	return access.Route{}
}

func (c *client) lastSeq() int64 {
	var seq int64
	if err := c.db.QueryRow(context.Background(), `SELECT coalesce(max(seq), 0) FROM audit_log`).Scan(&seq); err != nil {
		c.t.Fatal(err)
	}
	return seq
}

// send makes one request and records it.
func (c *client) send(who person, method, path string, body any) answer {
	c.t.Helper()
	return c.sendKey(who, method, path, "", body)
}

// sendKey sends a request with this Idempotency-Key ("" for none).
func (c *client) sendKey(who person, method, path, key string, body any) answer {
	c.t.Helper()
	var buf bytes.Buffer
	contentType := "application/json"
	switch b := body.(type) {
	case nil:
	case []byte: // a photo, sent as it is
		buf.Write(b)
		contentType = "image/png"
	default:
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			c.t.Fatal(err)
		}
	}
	req, err := http.NewRequest(method, c.base+"/api/v1"+path, &buf)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if who.token != "" {
		req.Header.Set("Authorization", "Bearer "+who.token)
	}
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	if who.cookie != nil {
		req.AddCookie(who.cookie)
	}

	before := c.lastSeq()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	// Rule 8: no answer holds a stored secret, the partner key or a
	// password's hash, whoever asks (GOO-9).
	for _, secret := range []string{partnertest.Key, "$2a$", "$2b$", "secret_hash", "pin_hash"} {
		if bytes.Contains(raw, []byte(secret)) {
			c.t.Errorf("%s %s: the answer holds %q: %s", method, path, secret, raw)
		}
	}

	route, _, _ := strings.Cut(path, "?")
	k := call{route: c.route(method, "/api/v1"+route), status: resp.StatusCode}
	if who.id != "" {
		k.by = uuid.MustParse(who.id)
	}
	rows, err := c.db.Query(context.Background(), `SELECT staff_id FROM audit_log WHERE seq > $1 ORDER BY seq`, before)
	if err != nil {
		c.t.Fatal(err)
	}
	for rows.Next() {
		var id uuid.UUID
		if err := rows.Scan(&id); err != nil {
			c.t.Fatal(err)
		}
		k.entries = append(k.entries, id)
	}
	rows.Close()
	c.calls = append(c.calls, k)
	return answer{t: c.t, status: resp.StatusCode, body: raw}
}

// ok makes a request that must answer status.
func (c *client) ok(who person, method, path string, body any, status int) answer {
	c.t.Helper()
	a := c.send(who, method, path, body)
	if a.status != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, a.status, status, a.body)
	}
	return a
}

// okKey is ok, with an Idempotency-Key.
func (c *client) okKey(who person, method, path, key string, body any, status int) answer {
	c.t.Helper()
	a := c.sendKey(who, method, path, key, body)
	if a.status != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, a.status, status, a.body)
	}
	return a
}

func (c *client) login(path string, body any) person {
	c.t.Helper()
	a := c.ok(person{}, "POST", path, body, 200)
	var res struct {
		Token string `json:"token"`
		Me    struct {
			ID string `json:"id"`
		} `json:"me"`
	}
	a.decode(&res)
	return person{id: res.Me.ID, token: res.Token}
}

func (c *client) loginOwner(number, password string) person {
	c.t.Helper()
	return c.login("/auth/login/owner", map[string]string{"phone": number, "password": password})
}

// loginManager logs in from the staff pages, which send no phone.
func (c *client) loginManager(code, pin string) person {
	c.t.Helper()
	return c.login("/auth/login/staff", map[string]string{"code": code, "pin": pin})
}

// loginWaiter signs in on the waiter app, on a waiter's phone.
func (c *client) loginWaiter(from phone, code, pin string) person {
	c.t.Helper()
	a := c.ok(person{}, "POST", "/sessions", map[string]string{"staff_code": code, "pin": pin, "device_id": from.id}, 200)
	var res struct {
		Token  string `json:"token"`
		Waiter struct {
			ID string `json:"id"`
		} `json:"waiter"`
	}
	a.decode(&res)
	return person{id: res.Waiter.ID, token: res.Token}
}

// fails checks that a sign-in is refused.
func (c *client) fails(from phone, code, pin string) {
	c.t.Helper()
	c.ok(person{}, "POST", "/sessions", map[string]string{"staff_code": code, "pin": pin, "device_id": from.id}, 400)
}

// phone is a waiter's phone: the id the app made for it.
type phone struct{ id string }

// withToken is who, with the token of a login answer.
// guestJoin opens a sticker as a new guest's phone, and returns the phone
// with its cookie. The cookie is Secure, which a cookie jar keeps off
// http://, so the phone carries it itself.
func (c *client) guestJoin(sticker string) person {
	c.t.Helper()
	req, err := http.NewRequest("POST", c.base+"/api/v1/guest/tables/"+sticker+"/join", nil)
	if err != nil {
		c.t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		c.t.Fatal(err)
	}
	resp.Body.Close()
	for _, ck := range resp.Cookies() {
		if ck.Name == "goomcafe_guest" && resp.StatusCode == http.StatusOK {
			return person{cookie: &http.Cookie{Name: ck.Name, Value: ck.Value}}
		}
	}
	c.t.Fatalf("opening the sticker %s: status %d, cookies %v", sticker, resp.StatusCode, resp.Cookies())
	return person{}
}

func (c *client) withToken(who person, a answer) person {
	c.t.Helper()
	var res struct {
		Token string `json:"token"`
	}
	a.decode(&res)
	who.token = res.Token
	return who
}

func (c *client) actions() []string {
	c.t.Helper()
	rows, err := c.db.Query(context.Background(), `SELECT action FROM audit_log ORDER BY seq`)
	if err != nil {
		c.t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var a string
		if err := rows.Scan(&a); err != nil {
			c.t.Fatal(err)
		}
		out = append(out, a)
	}
	return out
}

// everyChangeLeftATrace is guarantee 4 (docs/BACKEND-PLAN.md, section 3.1).
func (c *client) everyChangeLeftATrace() {
	c.t.Helper()
	succeeded := map[access.Route]bool{}
	for _, k := range c.calls {
		ok := k.status >= 200 && k.status < 300
		changes := k.route.Method != http.MethodGet
		guarded := k.route.Level == access.Manager || k.route.Level == access.Owner
		switch {
		case !ok || !changes:
			// A refusal or a read leaves nothing.
			if len(k.entries) != 0 {
				c.t.Errorf("%s %s answered %d and wrote %d audit entries", k.route.Method, k.route.Path, k.status, len(k.entries))
			}
		case guarded:
			succeeded[k.route] = true
			if len(k.entries) == 0 {
				c.t.Errorf("%s %s changed something and left no audit entry", k.route.Method, k.route.Path)
			}
			for _, by := range k.entries {
				if by != k.by {
					c.t.Errorf("%s %s: an entry names %s, not the caller %s", k.route.Method, k.route.Path, by, k.by)
				}
			}
		}
	}
	for _, r := range c.routes {
		if r.Method != http.MethodGet && (r.Level == access.Manager || r.Level == access.Owner) && !succeeded[r] {
			c.t.Errorf("%s %s (%s) is never called with success by TestSettingUpACafe: add it to the scenario", r.Method, r.Path, r.Level)
		}
	}
}
