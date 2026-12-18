package auth_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"goomcafe.et/server/internal/auth"
)

// request is one request of a staff page: its cookies, and the header a
// browser adds to say which site sent it.
type request struct {
	method, path string
	body         any
	cookies      []*http.Cookie
	site         string // Sec-Fetch-Site; "" sends none
	bearer       string
}

func (w *world) send(q request) answer {
	w.t.Helper()
	var buf bytes.Buffer
	if q.body != nil {
		if err := json.NewEncoder(&buf).Encode(q.body); err != nil {
			w.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(q.method, "/api/v1"+q.path, &buf)
	if q.body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for _, c := range q.cookies {
		req.AddCookie(c)
	}
	if q.site != "" {
		req.Header.Set("Sec-Fetch-Site", q.site)
	}
	if q.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+q.bearer)
	}
	rr := httptest.NewRecorder()
	w.h.ServeHTTP(rr, req)
	return answer{rr.Code, rr.Header(), rr.Body.Bytes()}
}

// loginCookie returns the login cookie an answer sets, checking that it is
// one scripts cannot read and other sites cannot send.
func loginCookie(t *testing.T, a answer) *http.Cookie {
	t.Helper()
	cookies := (&http.Response{Header: a.header}).Cookies()
	if len(cookies) != 1 || cookies[0].Name != "goomcafe_login" {
		t.Fatalf("the answer sets the cookies %v, want goomcafe_login", cookies)
	}
	c := cookies[0]
	if !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteStrictMode || c.Path != "/api/" {
		t.Errorf("the cookie: HttpOnly %v, Secure %v, SameSite %v, Path %q", c.HttpOnly, c.Secure, c.SameSite, c.Path)
	}
	return &http.Cookie{Name: c.Name, Value: c.Value}
}

// Point 3: a staff page keeps its login in a cookie, which the open line
// needs because EventSource cannot send a header.
func TestAPageKeepsItsLoginInACookie(t *testing.T) {
	w := newWorld(t)
	login := w.send(request{method: "POST", path: "/auth/login/owner", body: map[string]any{
		"phone": "0911234567", "password": ownerPassword, "cookie": true,
	}})
	if login.status != http.StatusOK || !bytes.Contains(login.body, []byte(`"token":null`)) {
		t.Fatalf("the login: %d %s", login.status, login.body)
	}
	cookie := loginCookie(t, login)
	set := login.header.Get("Set-Cookie")
	if want := "Max-Age=" + strconv.Itoa(int(testTTL.Seconds())); !strings.Contains(set, want) {
		t.Errorf("the cookie lasts as long as a login: %s, want %s", set, want)
	}

	// The browser sends it with every request of the page.
	if a := w.send(request{method: "GET", path: "/me", cookies: []*http.Cookie{cookie}, site: "same-origin"}); a.status != http.StatusOK {
		t.Errorf("GET /me with the cookie: %d %s", a.status, a.body)
	}
	// A program, or a browser too old to say, is let through.
	if a := w.send(request{method: "GET", path: "/me", cookies: []*http.Cookie{cookie}}); a.status != http.StatusOK {
		t.Errorf("GET /me with the cookie and no Sec-Fetch-Site: %d", a.status)
	}
	// Another site may not use it, even if a browser sent it.
	for _, site := range []string{"cross-site", "same-site", "none"} {
		if a := w.send(request{method: "GET", path: "/me", cookies: []*http.Cookie{cookie}, site: site}); a.status != http.StatusForbidden {
			t.Errorf("GET /me with the cookie from %s: %d", site, a.status)
		}
	}
	// A header wins over the cookie: a wrong token is not saved by it.
	if a := w.send(request{method: "GET", path: "/me", cookies: []*http.Cookie{cookie}, bearer: "nonsense"}); a.status != http.StatusUnauthorized {
		t.Errorf("a wrong token beside the cookie: %d", a.status)
	}

	// A manager's page too.
	manager := w.send(request{method: "POST", path: "/auth/login/staff", body: map[string]any{
		"code": "M01", "pin": pin, "cookie": true,
	}})
	if manager.status != http.StatusOK {
		t.Fatalf("the manager's login: %d %s", manager.status, manager.body)
	}
	if a := w.send(request{method: "GET", path: "/me", cookies: []*http.Cookie{loginCookie(t, manager)}}); a.status != http.StatusOK {
		t.Errorf("the manager's cookie: %d", a.status)
	}

	// A new password, asked with the cookie, answers a new cookie; the old
	// one stops.
	changed := w.send(request{method: "PUT", path: "/me/password", cookies: []*http.Cookie{cookie}, site: "same-origin", body: map[string]string{
		"current_password": ownerPassword, "new_password": "a whole new password",
	}})
	if changed.status != http.StatusOK || !bytes.Contains(changed.body, []byte(`"token":null`)) {
		t.Fatalf("the new password: %d %s", changed.status, changed.body)
	}
	if a := w.send(request{method: "GET", path: "/me", cookies: []*http.Cookie{loginCookie(t, changed)}}); a.status != http.StatusOK {
		t.Errorf("the new cookie: %d", a.status)
	}
	if a := w.send(request{method: "GET", path: "/me", cookies: []*http.Cookie{cookie}}); a.status != http.StatusUnauthorized {
		t.Errorf("the old cookie after a new password: %d", a.status)
	}
}

// Another site may not log in: a login a browser says another site sent is
// refused before its password or PIN is read, sets no cookie, and counts as
// no wrong try. The waiter app and programs send no Sec-Fetch-Site.
func TestAnotherSiteMayNotLogIn(t *testing.T) {
	w := newWorld(t)
	doors := map[string]request{
		"the owner's":      {method: "POST", path: "/auth/login/owner", body: map[string]any{"phone": "0911234567", "password": ownerPassword, "cookie": true}},
		"a manager's":      {method: "POST", path: "/auth/login/staff", body: map[string]any{"code": "M01", "pin": pin, "cookie": true}},
		"the waiter app's": {method: "POST", path: "/sessions", body: map[string]string{"staff_code": "1042", "pin": pin, "device_id": "phone-1"}},
	}
	for door, q := range doors {
		for _, site := range []string{"cross-site", "same-site", "none"} {
			q.site = site
			a := w.send(q)
			if a.status != http.StatusForbidden || !bytes.Contains(a.body, []byte(`"forbidden"`)) {
				t.Errorf("%s login from %s: %d %s", door, site, a.status, a.body)
			}
			if c := a.header.Values("Set-Cookie"); len(c) != 0 {
				t.Errorf("%s login from %s sets %v", door, site, c)
			}
		}
		// The site's own pages, and the app or a program, still log in.
		for _, site := range []string{"same-origin", ""} {
			q.site = site
			if a := w.send(q); a.status != http.StatusOK {
				t.Errorf("%s login, Sec-Fetch-Site %q: %d %s", door, site, a.status, a.body)
			}
		}
	}

	// Ten refused tries with a wrong password are no wrong tries: the right
	// password logs in at once after them, with no wait.
	for range 10 {
		a := w.send(request{method: "POST", path: "/auth/login/owner", site: "cross-site",
			body: map[string]any{"phone": "0911234567", "password": "a guess", "cookie": true}})
		if a.status != http.StatusForbidden {
			t.Fatalf("a guess from another site: %d %s", a.status, a.body)
		}
	}
	if a := w.send(request{method: "POST", path: "/auth/login/owner", site: "same-origin",
		body: map[string]any{"phone": "0911234567", "password": ownerPassword, "cookie": true}}); a.status != http.StatusOK {
		t.Errorf("the owner after ten refused guesses from another site: %d %s", a.status, a.body)
	}
}

func TestTheAppKeepsItsToken(t *testing.T) {
	w := newWorld(t)
	a := w.loginOwner("0911234567", ownerPassword)
	var res auth.LoginResponse
	if err := json.Unmarshal(a.body, &res); err != nil || res.Token == nil {
		t.Fatalf("a login with no cookie: %s", a.body)
	}
	if c := a.header.Values("Set-Cookie"); len(c) != 0 {
		t.Errorf("a login with no cookie sets %v", c)
	}
}

// Logging out clears the cookie, with or without a login.
func TestLoggingOut(t *testing.T) {
	w := newWorld(t)
	for _, cookies := range [][]*http.Cookie{nil, {{Name: "goomcafe_login", Value: "anything"}}} {
		a := w.send(request{method: "POST", path: "/auth/logout", cookies: cookies})
		if a.status != http.StatusNoContent {
			t.Fatalf("logout: %d %s", a.status, a.body)
		}
		set := a.header.Get("Set-Cookie")
		for _, want := range []string{"goomcafe_login=;", "Path=/api/", "Max-Age=0", "HttpOnly", "Secure", "SameSite=Strict"} {
			if !strings.Contains(set, want) {
				t.Errorf("logout sets %q, which lacks %q", set, want)
			}
		}
	}
}

// An open line asks again whether its login holds.
func TestRecheck(t *testing.T) {
	w := newWorld(t)
	token := w.token(w.loginStaff("1042", pin))
	req := httptest.NewRequest("GET", "/api/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if err := w.svc.Recheck(req); err != nil {
		t.Fatalf("a good login: %v", err)
	}
	w.exec(`UPDATE staff SET active = false WHERE id = $1`, w.waiter)
	if err := w.svc.Recheck(req); err == nil {
		t.Error("a login of a person switched off still holds")
	}
}
