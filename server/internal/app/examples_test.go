package app_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/google/uuid"
)

// The stock examples of phase B5, run against a test server over HTTPS, as
// the owner, through the API alone (deploy/test/examples.sh). Each run
// makes a branch of its own, "Stock examples <time>", and leaves it there
// to look at. It runs only when it is given a test server:
//
//	GOOMCAFE_TEST_SERVER_URL       https://localhost:8443
//	GOOMCAFE_TEST_SERVER_CA        Caddy's root certificate, a file
//	GOOMCAFE_TEST_SERVER_PHONE     the owner's phone
//	GOOMCAFE_TEST_SERVER_PASSWORD  the owner's password
//	GOOMCAFE_TEST_SERVER_DIAL      optional: the address to connect to
//	                               instead of the URL's, as host:port
type testServer struct {
	t      *testing.T
	base   string
	client *http.Client
	token  string
}

func TestTheStockExamplesOnATestServer(t *testing.T) {
	base := os.Getenv("GOOMCAFE_TEST_SERVER_URL")
	if base == "" {
		t.Skip("GOOMCAFE_TEST_SERVER_URL is not set: deploy/test/examples.sh runs this against a test server")
	}
	ts := newTestServer(t, base)
	ts.login(os.Getenv("GOOMCAFE_TEST_SERVER_PHONE"), os.Getenv("GOOMCAFE_TEST_SERVER_PASSWORD"))

	// A branch of its own, with a table, and a menu of tibs and shiro.
	name := "Stock examples " + time.Now().UTC().Format("2006-01-02 15:04:05")
	branch := ts.id("POST", "/branches", map[string]any{"name": name}, 201)
	t.Logf("the branch %q, %s", name, branch)
	menu := ts.id("POST", "/menus", map[string]any{"name": "Stock examples", "branch_id": branch}, 201)
	food := ts.id("POST", "/menus/"+menu+"/categories", map[string]any{"name": "Food"}, 201)
	tibs := ts.id("POST", "/menus/"+menu+"/items", map[string]any{"category_id": food, "name": "Tibs", "price_cents": 45000}, 201)
	shiro := ts.id("POST", "/menus/"+menu+"/items", map[string]any{"category_id": food, "name": "Shiro", "price_cents": 30000}, 201)
	area := ts.id("POST", "/branches/"+branch+"/areas", map[string]any{"name": "Hall"}, 201)
	table := ts.id("POST", "/branches/"+branch+"/tables", map[string]any{"area_id": area, "number": 1}, 201)

	ingredients := "/branches/" + branch + "/ingredients"
	beef := ts.id("POST", ingredients, map[string]any{"name": "Beef", "unit": "g"}, 201)
	onion := ts.id("POST", ingredients, map[string]any{"name": "Onion", "unit": "piece"}, 201)
	injera := ts.id("POST", ingredients, map[string]any{"name": "Injera", "unit": "piece", "warn_at": 20}, 201)
	flour := ts.id("POST", ingredients, map[string]any{"name": "Chickpea flour", "unit": "g", "warn_at": 500}, 201)
	stocks := func(step string, want map[string]int64) {
		t.Helper()
		var list struct {
			Ingredients []struct {
				Name  string `json:"name"`
				Stock int64  `json:"stock"`
			} `json:"ingredients"`
		}
		ts.do("GET", ingredients, nil, 200, &list)
		got := map[string]int64{}
		for _, g := range list.Ingredients {
			got[g.Name] = g.Stock
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: the stock is %v, want %v", step, got, want)
		}
		t.Logf("%s: %v", step, got)
	}
	lines := func(pairs ...any) map[string]any {
		var out []map[string]any
		for i := 0; i < len(pairs); i += 2 {
			out = append(out, map[string]any{"ingredient_id": pairs[i], "amount": pairs[i+1]})
		}
		return map[string]any{"lines": out}
	}

	// 1. Tibs = 250 g beef + 1 onion + 2 injera can be entered and used.
	ts.do("PUT", "/menu-items/"+tibs+"/recipe", lines(beef, 250, onion, 1, injera, 2), 200, nil)
	ts.do("PUT", "/menu-items/"+shiro+"/recipe", lines(flour, 150), 200, nil)
	var recipe struct {
		Lines []struct {
			Name   string `json:"name"`
			Amount int64  `json:"amount"`
		} `json:"lines"`
	}
	ts.do("GET", "/menu-items/"+tibs+"/recipe", nil, 200, &recipe)
	got := map[string]int64{}
	for _, l := range recipe.Lines {
		got[l.Name] = l.Amount
	}
	if want := map[string]int64{"Beef": 250, "Onion": 1, "Injera": 2}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tibs recipe is %v, want %v", got, want)
	}
	t.Logf("1. the tibs recipe: %v", got)
	ts.do("POST", "/branches/"+branch+"/stock-entries", map[string]any{"kind": "delivered",
		"lines": lines(beef, 1000, onion, 10, injera, 140)["lines"]}, 201, nil)
	stocks("delivered", map[string]int64{"Beef": 1000, "Onion": 10, "Injera": 140, "Chickpea flour": 0})

	// 2. Confirming 2 tibs takes 500 g beef and 4 injera off the branch's
	// stock; cancelling one puts half back.
	var order struct {
		State string `json:"state"`
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	ts.do("POST", "/tables/"+table+"/orders", map[string]any{"client_id": uuid.NewString(),
		"items": []map[string]any{{"item_id": tibs, "quantity": 2}}}, 201, &order)
	if order.State != "confirmed" {
		t.Fatalf("2 tibs by mouth: %+v", order)
	}
	stocks("2. 2 tibs confirmed", map[string]int64{"Beef": 500, "Onion": 8, "Injera": 136, "Chickpea flour": 0})

	// 3. A count of 130 injera against 136 shows "6 missing".
	var count struct {
		Movements []struct {
			Amount int64 `json:"amount"`
		} `json:"movements"`
	}
	ts.do("POST", "/branches/"+branch+"/stock-entries", map[string]any{"kind": "counted",
		"lines": lines(injera, 130)["lines"]}, 201, &count)
	if len(count.Movements) != 1 || count.Movements[0].Amount != -6 {
		t.Fatalf("130 injera counted against 136: %+v", count)
	}
	t.Logf("3. 130 injera counted against 136: a movement of %d, 6 missing", count.Movements[0].Amount)

	ts.do("POST", "/order-items/"+order.Items[0].ID+"/cancel", map[string]any{"reason": "One sent back", "quantity": 1}, 200, nil)
	stocks("2. one of the 2 tibs cancelled", map[string]int64{"Beef": 750, "Onion": 9, "Injera": 132, "Chickpea flour": 0})

	// 4. An order is confirmed while its ingredient is at zero: it is
	// confirmed, and a warning shows.
	ts.do("POST", "/tables/"+table+"/orders", map[string]any{"client_id": uuid.NewString(),
		"items": []map[string]any{{"item_id": shiro, "quantity": 1}}}, 201, &order)
	if order.State != "confirmed" {
		t.Fatalf("a shiro with no chickpea flour: %+v", order)
	}
	stocks("4. a shiro confirmed with no chickpea flour", map[string]int64{"Beef": 750, "Onion": 9, "Injera": 132, "Chickpea flour": -150})
	var warnings struct {
		Warnings []struct {
			Ingredient struct {
				Name  string `json:"name"`
				Stock int64  `json:"stock"`
			} `json:"ingredient"`
			Items []struct {
				Name string `json:"name"`
			} `json:"items"`
		} `json:"warnings"`
	}
	ts.do("GET", "/branches/"+branch+"/stock-warnings", nil, 200, &warnings)
	if w := warnings.Warnings; len(w) != 1 || w[0].Ingredient.Name != "Chickpea flour" || len(w[0].Items) != 1 || w[0].Items[0].Name != "Shiro" {
		t.Fatalf("the warnings: %+v", warnings)
	}
	t.Logf("4. the warning: Chickpea flour at %d, in Shiro", warnings.Warnings[0].Ingredient.Stock)
}

func newTestServer(t *testing.T, base string) *testServer {
	t.Helper()
	pem, err := os.ReadFile(os.Getenv("GOOMCAFE_TEST_SERVER_CA"))
	if err != nil {
		t.Fatalf("GOOMCAFE_TEST_SERVER_CA, Caddy's root certificate: %v", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(pem) {
		t.Fatal("GOOMCAFE_TEST_SERVER_CA holds no certificate")
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}
	if dial := os.Getenv("GOOMCAFE_TEST_SERVER_DIAL"); dial != "" {
		var d net.Dialer
		transport.DialContext = func(ctx context.Context, network, _ string) (net.Conn, error) {
			return d.DialContext(ctx, network, dial)
		}
	}
	return &testServer{t: t, base: base + "/api/v1", client: &http.Client{Transport: transport, Timeout: 30 * time.Second}}
}

func (ts *testServer) login(phone, password string) {
	ts.t.Helper()
	var res struct {
		Token string `json:"token"`
	}
	ts.do("POST", "/auth/login/owner", map[string]any{"phone": phone, "password": password}, 200, &res)
	ts.token = res.Token
}

// do sends body as JSON, wants status, and reads the answer into out
// (nil: not read).
func (ts *testServer) do(method, path string, body any, status int, out any) {
	ts.t.Helper()
	var r io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			ts.t.Fatal(err)
		}
		r = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, ts.base+path, r)
	if err != nil {
		ts.t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	if ts.token != "" {
		req.Header.Set("Authorization", "Bearer "+ts.token)
	}
	resp, err := ts.client.Do(req)
	if err != nil {
		ts.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		ts.t.Fatal(err)
	}
	if resp.StatusCode != status {
		ts.t.Fatalf("%s %s: %d %s, want %d", method, path, resp.StatusCode, answer, status)
	}
	if out != nil {
		if err := json.Unmarshal(answer, out); err != nil {
			ts.t.Fatalf("%s %s: %v: %s", method, path, err, answer)
		}
	}
}

// id is the "id" of the answer.
func (ts *testServer) id(method, path string, body any, status int) string {
	ts.t.Helper()
	var res struct {
		ID string `json:"id"`
	}
	ts.do(method, path, body, status, &res)
	if res.ID == "" {
		ts.t.Fatalf("%s %s: no id", method, path)
	}
	return fmt.Sprint(res.ID)
}
