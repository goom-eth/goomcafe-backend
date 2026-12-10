package app

import (
	"bufio"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/config"
	"goomcafe.et/server/internal/events"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/setup"
)

// The open line through the real server (GOO-6): the app opens it with its
// token, a staff page with its cookie; it outlives the API's time limit;
// and stopping the server does not wait for it.
func TestTheOpenLineThroughTheServer(t *testing.T) {
	base, _, stop, database := startServerWith(t, func(c *config.Config, _ *db.DB) { c.RequestTimeout = time.Second })
	ctx := context.Background()
	res, err := setup.Run(ctx, database, setup.Input{
		CafeName: "Entoto Cafe", Calendar: "ethiopian", VATRateBP: 1500,
		OwnerName: "Almaz Tesfaye", OwnerPhone: "0911234567",
	})
	if err != nil {
		t.Fatal(err)
	}
	branch := uuid.New()
	if _, err := database.Exec(ctx, `INSERT INTO branches (id, name) VALUES ($1, 'Bole')`, branch); err != nil {
		t.Fatal(err)
	}

	// The app's login: a token.
	resp, body := postJSON(t, base+"/api/v1/auth/login/owner", `{"phone":"0911234567","password":"`+res.Password+`"}`)
	var login struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &login); err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("login: %d %s", resp.StatusCode, body)
	}
	// A page's login: a cookie, and no token.
	resp, body = postJSON(t, base+"/api/v1/auth/login/owner", `{"phone":"0911234567","password":"`+res.Password+`","cookie":true}`)
	if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), `"token":null`) {
		t.Fatalf("login with a cookie: %d %s", resp.StatusCode, body)
	}
	cookies := resp.Cookies()
	if len(cookies) != 1 || cookies[0].Name != "goomcafe_login" {
		t.Fatalf("the login set %v", cookies)
	}

	open := func(prepare func(*http.Request)) (*http.Response, *bufio.Reader) {
		t.Helper()
		req, _ := http.NewRequest("GET", base+"/api/v1/events", nil)
		prepare(req)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resp.Body.Close() })
		return resp, bufio.NewReader(resp.Body)
	}
	// readUntil reads the stream up to the line that starts with prefix.
	readUntil := func(r *bufio.Reader, prefix string) string {
		t.Helper()
		for {
			text, err := r.ReadString('\n')
			if err != nil {
				t.Fatalf("the line ended before %q: %v", prefix, err)
			}
			if strings.HasPrefix(text, prefix) {
				return strings.TrimSpace(text)
			}
		}
	}

	app, appLine := open(func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+login.Token) })
	page, pageLine := open(func(r *http.Request) {
		r.AddCookie(cookies[0])
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	})
	for _, l := range []struct {
		resp *http.Response
		r    *bufio.Reader
	}{{app, appLine}, {page, pageLine}} {
		if l.resp.StatusCode != http.StatusOK || l.resp.Header.Get("Content-Type") != "text/event-stream" {
			t.Fatalf("open: %d %s", l.resp.StatusCode, l.resp.Header.Get("Content-Type"))
		}
		readUntil(l.r, "event: ready")
	}
	if nobody, _ := open(func(*http.Request) {}); nobody.StatusCode != http.StatusUnauthorized {
		t.Errorf("a line with no login: %d", nobody.StatusCode)
	}

	// Past the API's time limit, an event still arrives on both lines.
	time.Sleep(1500 * time.Millisecond)
	err = database.InTx(ctx, func(tx db.Tx) error {
		return events.New(nil).Record(ctx, tx, events.Event{Kind: "order.sent", BranchID: branch})
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []*bufio.Reader{appLine, pageLine} {
		if got := readUntil(r, "event: "); got != "event: order.sent" {
			t.Errorf("after the time limit: %q", got)
		}
	}

	// Stopping closes the lines at once.
	start := time.Now()
	if err := stop(); err != nil {
		t.Fatalf("stop: %v", err)
	}
	if took := time.Since(start); took > 3*time.Second {
		t.Errorf("stopping with open lines took %v", took)
	}
	for _, r := range []*bufio.Reader{appLine, pageLine} {
		for {
			if _, err := r.ReadString('\n'); err != nil {
				break
			}
		}
	}
}
