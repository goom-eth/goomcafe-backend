package app

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/config"
	"goomcafe.et/server/internal/keys"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/logx"
	"goomcafe.et/server/internal/platform/secretbox"
)

// A buzz through the real server (GOO-36): a guest's first order at a table
// reaches its waiter's phone, through the relay the settings name, with the
// key stored while the server runs (GOO-117).
func TestABuzzThroughTheServer(t *testing.T) {
	const key = "a-buzz-key-of-thirty-two-letters"
	got := make(chan string, 4)
	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Token, Text string }
		if r.URL.Path != "/v1/buzzes" || r.Header.Get("Authorization") != "Bearer "+key ||
			json.NewDecoder(r.Body).Decode(&b) != nil {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		got <- b.Token + ": " + b.Text
		w.WriteHeader(http.StatusAccepted)
	}))
	defer relay.Close()
	var secret logx.Secret
	base, _, _, database := startServerWith(t, func(c *config.Config, _ *db.DB) {
		c.BuzzURL, secret = relay.URL, c.SecretKey
	})
	ctx := context.Background()
	if err := keys.New(database, secretbox.New(secret.Reveal())).Set(ctx, keys.Buzz, key); err != nil {
		t.Fatal(err)
	}

	// Bole: Dawit serves table 7 in the open shift, and Dawit's phone gave its
	// token.
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := database.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	branch, area, table, dawit, shift, menu, food, tibs := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole')`, branch)
	exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash, on_shift) VALUES ($1, $2, 'waiter', 'Dawit Bekele', '1042', 'x', true)`, dawit, branch)
	exec(`INSERT INTO staff_devices (staff_id, phone_id, push_token, last_seen_at) VALUES ($1, 'dawits-phone', 'tok-dawit', now())`, dawit)
	exec(`INSERT INTO areas (id, branch_id, name) VALUES ($1, $2, 'Hall')`, area, branch)
	exec(`INSERT INTO tables (id, branch_id, area_id, number, sticker_code) VALUES ($1, $2, $3, 7, 'seven-sticker-code')`, table, branch, area)
	exec(`INSERT INTO shifts (id, branch_id, name, state, opened_at) VALUES ($1, $2, 'Saturday', 'open', now())`, shift, branch)
	exec(`INSERT INTO shift_assignments (shift_id, branch_id, table_id, staff_id) VALUES ($1, $2, $3, $4)`, shift, branch, table, dawit)
	exec(`INSERT INTO menus (id, branch_id, name) VALUES ($1, $2, 'Bole menu')`, menu, branch)
	exec(`INSERT INTO menu_categories (id, menu_id, name) VALUES ($1, $2, 'Food')`, food, menu)
	exec(`INSERT INTO menu_items (id, menu_id, category_id, name, price_cents) VALUES ($1, $2, $3, 'Tibs', 48000)`, tibs, menu, food)

	// A guest opens the sticker and orders. The phone's cookie is Secure,
	// so it is sent by hand over the test's plain HTTP.
	send := func(path, body, cookie string) (*http.Response, []byte) {
		t.Helper()
		req, _ := http.NewRequest("POST", base+path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if cookie != "" {
			req.Header.Set("Cookie", cookie)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp, raw
	}
	resp, body := send("/api/v1/guest/tables/seven-sticker-code/join", "", "")
	if resp.StatusCode != http.StatusOK || len(resp.Cookies()) != 1 {
		t.Fatalf("join: %d %s", resp.StatusCode, body)
	}
	cookie := resp.Cookies()[0]
	order := `{"client_id":"` + uuid.NewString() + `","items":[{"item_id":"` + tibs.String() + `","quantity":1}]}`
	if resp, body := send("/api/v1/guest/orders", order, cookie.Name+"="+cookie.Value); resp.StatusCode != http.StatusCreated {
		t.Fatalf("order: %d %s", resp.StatusCode, body)
	}

	select {
	case b := <-got:
		if b != "tok-dawit: Table 7: new order" {
			t.Errorf("the buzz: %q", b)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no buzz reached the relay")
	}
}
