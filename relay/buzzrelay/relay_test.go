package buzzrelay_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"sync"
	"testing"

	"goomcafe.et/relay/buzzrelay"
)

const entotoKey = "entoto-buzz-key-of-thirty-two-ch"

// google stands in for Google: it remembers what it took, or fails as told.
type google struct {
	mu   sync.Mutex
	got  []string
	data []map[string]string
	fail error
}

func (g *google) Send(_ context.Context, token, text string, data map[string]string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.fail != nil {
		return g.fail
	}
	g.got = append(g.got, token+": "+text)
	g.data = append(g.data, data)
	return nil
}

func newRelay(t *testing.T, g *google, logs io.Writer) *buzzrelay.Relay {
	t.Helper()
	r, err := buzzrelay.New(buzzrelay.Options{
		Cafes: []buzzrelay.Cafe{{
			Name: "entoto", KeySHA256: buzzrelay.KeySHA256(entotoKey),
			From: []netip.Prefix{netip.MustParsePrefix("203.0.113.5/32")},
		}},
		Sender:         g,
		Log:            slog.New(slog.NewJSONHandler(logs, nil)),
		TrustedProxies: []netip.Prefix{netip.MustParsePrefix("172.29.68.10/32")},
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// send posts a buzz from the address, with the key, and returns the status.
func send(r http.Handler, from, key, body string, header ...string) int {
	req := httptest.NewRequest("POST", "/v1/buzzes", strings.NewReader(body))
	req.RemoteAddr = from + ":40000"
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, req)
	return rr.Code
}

const aBuzz = `{"token":"tok-dawit","text":"Table 7: new order"}`

// A known cafe's server sends a buzz: Google takes it. An unknown server is
// refused; so is a known key from elsewhere.
func TestWhoMaySend(t *testing.T) {
	g := &google{}
	var logs bytes.Buffer
	r := newRelay(t, g, &logs)

	for _, c := range []struct {
		name, from, key string
		header          []string
		want            int
	}{
		{"the cafe's server", "203.0.113.5", entotoKey, nil, 202},
		{"no key", "203.0.113.5", "", nil, 401},
		{"an unknown key", "203.0.113.5", "someone-else-s-key-of-32-letters", nil, 401},
		{"the key from elsewhere", "198.51.100.9", entotoKey, nil, 403},
		{"the key from elsewhere, naming the cafe's address", "198.51.100.9", entotoKey, []string{"X-Real-IP", "203.0.113.5"}, 403},
		{"through the trusted proxy", "172.29.68.10", entotoKey, []string{"X-Real-IP", "203.0.113.5"}, 202},
		{"through the proxy, from elsewhere", "172.29.68.10", entotoKey, []string{"X-Real-IP", "198.51.100.9"}, 403},
	} {
		if got := send(r, c.from, c.key, aBuzz, c.header...); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	if want := []string{"tok-dawit: Table 7: new order", "tok-dawit: Table 7: new order"}; !reflect.DeepEqual(g.got, want) {
		t.Errorf("Google took %q", g.got)
	}
	// The log names the cafe and the answers; never the token or the key.
	if strings.Contains(logs.String(), "tok-dawit") || strings.Contains(logs.String(), entotoKey) ||
		!strings.Contains(logs.String(), `"cafe":"entoto"`) {
		t.Errorf("the log:\n%s", logs.String())
	}
}

func TestWhatGoogleSays(t *testing.T) {
	g := &google{}
	r := newRelay(t, g, io.Discard)
	for _, c := range []struct {
		name string
		body string
		fail error
		want int
	}{
		{"not JSON", "a buzz", nil, 400},
		{"no token", `{"text":"Table 7: new order"}`, nil, 400},
		{"no text", `{"token":"tok-dawit"}`, nil, 400},
		{"a text too long", `{"token":"tok-dawit","text":"` + strings.Repeat("x", 201) + `"}`, nil, 400},
		{"something else", `{"token":"tok-dawit","text":"x","title":"y"}`, nil, 400},
		{"data", `{"token":"tok-dawit","text":"x","data":{"kind":"new_order","table_name":"T7"}}`, nil, 202},
		{"data Google keeps for itself", `{"token":"tok-dawit","text":"x","data":{"google_x":"y"}}`, nil, 400},
		{"data naming the text", `{"token":"tok-dawit","text":"x","data":{"text":"y"}}`, nil, 400},
		{"data with a capital", `{"token":"tok-dawit","text":"x","data":{"Kind":"y"}}`, nil, 400},
		{"data too long", `{"token":"tok-dawit","text":"x","data":{"kind":"` + strings.Repeat("x", 201) + `"}}`, nil, 400},
		{"too much data", `{"token":"tok-dawit","text":"x","data":{"a":"1","b":"1","c":"1","d":"1","e":"1","f":"1","g":"1","h":"1","i":"1"}}`, nil, 400},
		{"data not text", `{"token":"tok-dawit","text":"x","data":{"count":2}}`, nil, 400},
		{"a phone Google no longer knows", aBuzz, buzzrelay.ErrUnregistered, 410},
		{"Google down", aBuzz, errors.New("fcm: answered 503"), 502},
	} {
		g.fail = c.fail
		if got := send(r, "203.0.113.5", entotoKey, c.body); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
}

func TestACafeNeedsItsParts(t *testing.T) {
	log := slog.New(slog.DiscardHandler)
	for name, c := range map[string]buzzrelay.Cafe{
		"no name":      {KeySHA256: buzzrelay.KeySHA256(entotoKey), From: []netip.Prefix{netip.MustParsePrefix("203.0.113.5/32")}},
		"a bad key":    {Name: "entoto", KeySHA256: "abc", From: []netip.Prefix{netip.MustParsePrefix("203.0.113.5/32")}},
		"no addresses": {Name: "entoto", KeySHA256: buzzrelay.KeySHA256(entotoKey)},
	} {
		if _, err := buzzrelay.New(buzzrelay.Options{Cafes: []buzzrelay.Cafe{c}, Sender: &google{}, Log: log}); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestTheStandIn(t *testing.T) {
	var logs bytes.Buffer
	s := buzzrelay.LogSender{Log: slog.New(slog.NewJSONHandler(&logs, nil))}
	if err := s.Send(context.Background(), "tok-dawit", "Table 7: new order", map[string]string{"kind": "new_order"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "tok-dawit") || !strings.Contains(logs.String(), "Table 7: new order") || !strings.Contains(logs.String(), "new_order\"") {
		t.Errorf("the log:\n%s", logs.String())
	}
}

func TestHealth(t *testing.T) {
	r := newRelay(t, &google{}, io.Discard)
	rr := httptest.NewRecorder()
	r.ServeHTTP(rr, httptest.NewRequest("GET", "/healthz", nil))
	if rr.Code != 200 || rr.Body.String() != "ok\n" {
		t.Errorf("/healthz: %d %q", rr.Code, rr.Body.String())
	}
}
