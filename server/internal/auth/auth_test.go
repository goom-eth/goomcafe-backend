package auth_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"

	"goomcafe.et/server/internal/auth"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/logx"
)

// world is a small cafe with the login service in front of it:
//
//	the owner    Almaz, phone 0911234567
//	Bole         Sara (manager, code M01), Dawit (waiter, code 1042)
//	Piassa       Hana (waiter, code 2077)
//	switched off Kebede (waiter in Bole, code 1050)
//
// Dawit and Hana have each signed in on a phone before (phones).
type world struct {
	t     *testing.T
	db    *db.DB
	h     http.Handler
	clock *clock.Fake
	logs  *bytes.Buffer
	// addr is the address requests come from: "192.0.2.1:1234" when empty.
	// realIP, when set, is sent as X-Real-IP, as Caddy sends it.
	addr, realIP string

	bole, piassa                       uuid.UUID
	owner, manager, waiter, piassaHana uuid.UUID
	dawitsPhone, hanasPhone            uuid.UUID
	// svc is the login feature the handler was built with.
	svc *auth.Service
}

const (
	ownerPassword = "a long password for Almaz"
	pin           = "4821"
	testTTL       = 12 * time.Hour
)

var testKey = []byte("a test key that is long enough..")

// phones are the ids the app made for the waiters' phones, by the waiter's
// code. A waiter's code signs in through the app's door.
var phones = map[string]string{
	"1042": "dawits-phone",
	"2077": "hanas-phone",
	"1050": "kebedes-phone",
}

func newWorld(t *testing.T) *world {
	t.Helper()
	w := &world{
		t:     t,
		db:    dbtest.New(t),
		clock: clock.NewFake(time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)),
		logs:  &bytes.Buffer{},
	}
	w.bole, w.piassa = uuid.New(), uuid.New()
	w.owner, w.manager, w.waiter, w.piassaHana = uuid.New(), uuid.New(), uuid.New(), uuid.New()

	// The cheapest bcrypt: the tests check the logic, not the work factor.
	hash := func(secret string) string {
		h, err := bcrypt.GenerateFromPassword([]byte(secret), bcrypt.MinCost)
		if err != nil {
			t.Fatal(err)
		}
		return string(h)
	}
	w.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, w.bole, w.piassa)
	w.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash, active) VALUES
		($1, NULL, 'owner',   'Almaz Tesfaye', '+251911234567', $5, true),
		($2, $7,   'manager', 'Sara Haile',    'M01',           $6, true),
		($3, $7,   'waiter',  'Dawit Bekele',  '1042',          $6, true),
		($4, $8,   'waiter',  'Hana Girma',    '2077',          $6, true),
		(gen_random_uuid(), $7, 'waiter', 'Kebede Alemu', '1050', $6, false)`,
		w.owner, w.manager, w.waiter, w.piassaHana, hash(ownerPassword), hash(pin), w.bole, w.piassa)
	w.dawitsPhone, w.hanasPhone = uuid.New(), uuid.New()
	w.exec(`INSERT INTO staff_devices (id, staff_id, phone_id, label) VALUES ($1, $2, $3, 'Tecno Spark'), ($4, $5, $6, '')`,
		w.dawitsPhone, w.waiter, phones["1042"], w.hanasPhone, w.piassaHana, phones["2077"])

	w.h = w.handler(testKey)
	return w
}

// handler builds the login routes and one probe route per level, the way
// app/routes.go builds the real table.
func (w *world) handler(key []byte) http.Handler {
	svc := auth.New(w.db, auth.Options{Key: key, TokenTTL: testTTL, Clock: w.clock, Proxies: testProxies})
	w.svc = svc
	root := httpx.NewRouter()
	api := access.NewRouter(root.Group("/api/v1"), svc.Guard)
	svc.Register(api)

	who := func(rw http.ResponseWriter, r *http.Request) error {
		a := actor.Must(r.Context())
		return httpx.JSON(rw, http.StatusOK, map[string]string{
			"staff_id": a.StaffID.String(), "role": string(a.Role), "branch_id": a.BranchID.String(),
		})
	}
	api.Get(access.Staff, "/probe/staff", who)
	api.Get(access.Manager, "/probe/manager", who)
	api.Get(access.Owner, "/probe/owner", who)
	// A thing that belongs to a branch, as every table, order and payment will.
	api.Get(access.Staff, "/probe/branches/{branch_id}/thing", func(rw http.ResponseWriter, r *http.Request) error {
		branch, err := uuid.Parse(r.PathValue("branch_id"))
		if err != nil {
			return apierr.NotFound("No such branch.")
		}
		if err := access.RequireBranch(r.Context(), branch); err != nil {
			return err
		}
		return httpx.NoContent(rw)
	})

	log := logx.New(w.logs, logx.Options{Level: slog.LevelDebug, Format: logx.FormatJSON})
	return httpx.Chain(root, httpx.Observe(log), httpx.Recover())
}

func (w *world) exec(sql string, args ...any) {
	w.t.Helper()
	if _, err := w.db.Exec(context.Background(), sql, args...); err != nil {
		w.t.Fatal(err)
	}
}

type answer struct {
	status int
	header http.Header
	body   []byte
}

func (a answer) errorCode() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Code
}

func (w *world) do(method, path, token string, body any) answer {
	w.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if s, ok := body.(string); ok {
			buf.WriteString(s)
		} else if err := json.NewEncoder(&buf).Encode(body); err != nil {
			w.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "/api/v1"+path, &buf)
	if w.addr != "" {
		req.RemoteAddr = w.addr
	}
	if w.realIP != "" {
		req.Header.Set("X-Real-IP", w.realIP)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	w.h.ServeHTTP(rr, req)
	return answer{rr.Code, rr.Header(), rr.Body.Bytes()}
}

func (w *world) get(path, token string) answer { return w.do("GET", path, token, nil) }

func (w *world) loginOwner(phone, password string) answer {
	return w.do("POST", "/auth/login/owner", "", map[string]string{"phone": phone, "password": password})
}

// loginStaff logs in with a code and a PIN, from the waiter's own phone
// when the code is a waiter's who has one.
// loginStaff logs a waiter in on their phone, and a manager on the staff
// pages.
func (w *world) loginStaff(code, pin string) answer {
	if phone, ok := phones[code]; ok {
		return w.signIn(phone, code, pin)
	}
	return w.do("POST", "/auth/login/staff", "", map[string]string{"code": code, "pin": pin})
}

// signIn signs in on the waiter app, on the phone whose id is phone.
func (w *world) signIn(phone, code, pin string) answer {
	return w.do("POST", "/sessions", "", map[string]string{"staff_code": code, "pin": pin, "device_id": phone})
}

// token logs in and returns the token.
func (w *world) token(a answer) string {
	w.t.Helper()
	if a.status != http.StatusOK {
		w.t.Fatalf("login: status %d body %s", a.status, a.body)
	}
	// Both the staff pages' answer and the app's carry the token.
	var res struct {
		Token *string `json:"token"`
	}
	if err := json.Unmarshal(a.body, &res); err != nil || res.Token == nil || *res.Token == "" {
		w.t.Fatalf("login: %v, body %s", err, a.body)
	}
	return *res.Token
}

// The task's "done when", first half: each role logs in.
func TestEachRoleLogsIn(t *testing.T) {
	w := newWorld(t)
	cases := []struct {
		name   string
		login  answer
		id     uuid.UUID
		person string
		role   actor.Role
		branch *uuid.UUID
	}{
		{"the owner", w.loginOwner("0911234567", ownerPassword), w.owner, "Almaz Tesfaye", actor.RoleOwner, nil},
		{"a manager", w.loginStaff("M01", pin), w.manager, "Sara Haile", actor.RoleManager, &w.bole},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if c.login.status != http.StatusOK {
				t.Fatalf("status %d body %s", c.login.status, c.login.body)
			}
			// Exactly the contract's LoginResponse: no field more, none less.
			var res auth.LoginResponse
			dec := json.NewDecoder(bytes.NewReader(c.login.body))
			dec.DisallowUnknownFields()
			if err := dec.Decode(&res); err != nil {
				t.Fatalf("not a LoginResponse: %v\n%s", err, c.login.body)
			}
			if res.Me.ID != c.id || res.Me.Name != c.person || res.Me.Role != c.role {
				t.Errorf("me = %+v", res.Me)
			}
			if (res.Me.BranchID == nil) != (c.branch == nil) || (c.branch != nil && *res.Me.BranchID != *c.branch) {
				t.Errorf("branch_id = %v, want %v", res.Me.BranchID, c.branch)
			}
			if c.branch == nil && !bytes.Contains(c.login.body, []byte(`"branch_id":null`)) {
				t.Errorf("the owner's branch_id must be null, not left out: %s", c.login.body)
			}
			if want := w.clock.Now().Add(testTTL); !res.ExpiresAt.Equal(want) {
				t.Errorf("expires_at = %v, want %v", res.ExpiresAt, want)
			}

			// The token then says who calls.
			probe := w.get("/probe/staff", *res.Token)
			var got map[string]string
			_ = json.Unmarshal(probe.body, &got)
			wantBranch := uuid.Nil
			if c.branch != nil {
				wantBranch = *c.branch
			}
			if probe.status != http.StatusOK || got["staff_id"] != c.id.String() ||
				got["role"] != string(c.role) || got["branch_id"] != wantBranch.String() {
				t.Errorf("the caller is %v (status %d)", got, probe.status)
			}
		})
	}
}

func TestLoginsAreForgivingAboutForm(t *testing.T) {
	w := newWorld(t)
	for _, phone := range []string{"+251911234567", "251911234567", "911234567", " 0911 23 45 67 ", "0911-234-567"} {
		if a := w.loginOwner(phone, ownerPassword); a.status != http.StatusOK {
			t.Errorf("the owner's number written as %q: status %d", phone, a.status)
		}
	}
	for _, code := range []string{"m01", " M01 "} {
		if a := w.loginStaff(code, pin); a.status != http.StatusOK {
			t.Errorf("the code written as %q: status %d", code, a.status)
		}
	}
}

// A wrong login of the owner or a manager gives one answer, whatever is
// wrong, so that nobody can find out which logins exist. (The waiter app's
// contract tells an unknown code from a wrong PIN: sessions_test.go.)
func TestAWrongLoginGivesOneAnswer(t *testing.T) {
	w := newWorld(t)
	w.exec(`INSERT INTO staff (branch_id, role, name, login, secret_hash, active)
		SELECT branch_id, 'manager', 'Yonas Tadesse', 'M09', secret_hash, false FROM staff WHERE login = 'M01'`)
	cases := map[string]answer{
		"a wrong PIN":                     w.loginStaff("M01", "0000"),
		"a code that does not exist":      w.loginStaff("9999", pin),
		"a person who is switched off":    w.loginStaff("M09", pin),
		"a PIN with a space":              w.loginStaff("M01", pin+" "),
		"the owner at the staff door":     w.loginStaff("+251911234567", ownerPassword),
		"a wrong password":                w.loginOwner("0911234567", "not the password"),
		"a phone number nobody has":       w.loginOwner("0911000000", ownerPassword),
		"something that is not a number":  w.loginOwner("almaz", ownerPassword),
		"a waiter at the owner's door":    w.loginOwner("1042", pin),
		"a password too long to be right": w.loginOwner("0911234567", strings.Repeat("x", 200)),
	}
	var first string
	for name, a := range cases {
		if a.status != http.StatusBadRequest || a.errorCode() != auth.CodeInvalidCredentials {
			t.Errorf("%s: status %d body %s", name, a.status, a.body)
			continue
		}
		var e apierr.Body
		_ = json.Unmarshal(a.body, &e)
		if first == "" {
			first = e.Message
		}
		if e.Message != first {
			t.Errorf("%s: its message %q differs from %q", name, e.Message, first)
		}
		if bytes.Contains(a.body, []byte("token")) {
			t.Errorf("%s: the answer holds a token: %s", name, a.body)
		}
	}
}

func TestLoginRequestsAreChecked(t *testing.T) {
	w := newWorld(t)

	a := w.do("POST", "/auth/login/staff", "", map[string]string{"code": "  ", "pin": ""})
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	if a.status != http.StatusUnprocessableEntity || e.Code != apierr.CodeValidationFailed || len(e.Fields) != 2 ||
		e.Fields[0].Field != "code" || e.Fields[1].Field != "pin" || e.Fields[0].Code != "required" {
		t.Errorf("both fields empty: status %d body %s", a.status, a.body)
	}
	a = w.do("POST", "/auth/login/owner", "", map[string]string{"password": ownerPassword})
	if a.status != http.StatusUnprocessableEntity || !bytes.Contains(a.body, []byte(`"field":"phone"`)) {
		t.Errorf("no phone: status %d body %s", a.status, a.body)
	}

	// A field the contract does not have is a bug in the screen: say so.
	a = w.do("POST", "/auth/login/staff", "", `{"code":"1042","pin":"4821","remember":true}`)
	if a.status != http.StatusBadRequest || a.errorCode() != apierr.CodeInvalidJSON {
		t.Errorf("an unknown field: status %d body %s", a.status, a.body)
	}
	// A login is never a GET: the PIN would be in the address, and in logs.
	if a := w.get("/auth/login/staff?code=1042&pin=4821", ""); a.status != http.StatusMethodNotAllowed {
		t.Errorf("GET login: status %d", a.status)
	}
}

func TestLevels(t *testing.T) {
	w := newWorld(t)
	tokens := map[string]string{
		"waiter":  w.token(w.loginStaff("1042", pin)),
		"manager": w.token(w.loginStaff("M01", pin)),
		"owner":   w.token(w.loginOwner("0911234567", ownerPassword)),
	}
	want := map[string]map[string]int{
		//          the route's level:  staff  manager  owner
		"waiter":  {"staff": 200, "manager": 403, "owner": 403},
		"manager": {"staff": 200, "manager": 200, "owner": 403},
		"owner":   {"staff": 200, "manager": 200, "owner": 200},
	}
	for who, row := range want {
		for level, status := range row {
			a := w.get("/probe/"+level, tokens[who])
			if a.status != status {
				t.Errorf("a %s on a %s route: status %d, want %d", who, level, a.status, status)
			}
			if status == 403 && a.errorCode() != apierr.CodeForbidden {
				t.Errorf("a %s on a %s route: code %s, want forbidden", who, level, a.errorCode())
			}
		}
	}
}

func TestNoTokenNoEntry(t *testing.T) {
	w := newWorld(t)
	good := w.token(w.loginStaff("1042", pin))

	headers := map[string]string{
		"no header":            "",
		"only the word":        "Bearer",
		"only the word, space": "Bearer ",
		"another scheme":       "Basic " + good,
		"the bare token":       good,
		"not a token":          "Bearer hello",
		"a cut token":          "Bearer " + good[:len(good)-6],
	}
	for name, header := range headers {
		req := httptest.NewRequest("GET", "/api/v1/probe/staff", nil)
		if header != "" {
			req.Header.Set("Authorization", header)
		}
		rr := httptest.NewRecorder()
		w.h.ServeHTTP(rr, req)
		var e apierr.Body
		_ = json.Unmarshal(rr.Body.Bytes(), &e)
		if rr.Code != http.StatusUnauthorized || e.Code != apierr.CodeSignedOut {
			t.Errorf("%s: status %d body %s", name, rr.Code, rr.Body)
		}
		if rr.Header().Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("%s: no WWW-Authenticate header", name)
		}
	}

	// The scheme's name is not case-sensitive (RFC 9110).
	req := httptest.NewRequest("GET", "/api/v1/probe/staff", nil)
	req.Header.Set("Authorization", "bearer "+good)
	rr := httptest.NewRecorder()
	w.h.ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Errorf("\"bearer\" in small letters: status %d", rr.Code)
	}
}

// "The token names the caller; the database decides." Each change below
// must take effect on the very next request, with the token already held.
func TestTheDatabaseDecides(t *testing.T) {
	changes := map[string]string{
		"switched off":             `UPDATE staff SET active = false WHERE id = $1`,
		"moved to another branch":  `UPDATE staff SET branch_id = (SELECT id FROM branches WHERE name = 'Piassa') WHERE id = $1`,
		"made a manager":           `UPDATE staff SET role = 'manager' WHERE id = $1`,
		"given a new PIN":          `UPDATE staff SET token_version = token_version + 1 WHERE id = $1`,
		"removed from the records": `WITH phones AS (DELETE FROM staff_devices WHERE staff_id = $1) DELETE FROM staff WHERE id = $1`,
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t)
			token := w.token(w.loginStaff("1042", pin))
			if a := w.get("/probe/staff", token); a.status != http.StatusOK {
				t.Fatalf("before the change: status %d", a.status)
			}
			w.exec(change, w.waiter)
			a := w.get("/probe/staff", token)
			if a.status != http.StatusUnauthorized || a.errorCode() != apierr.CodeSignedOut {
				t.Errorf("after the change: status %d body %s", a.status, a.body)
			}
			// Nobody else is touched.
			if a := w.loginStaff("M01", pin); a.status != http.StatusOK {
				t.Errorf("the manager can no longer log in: %d", a.status)
			}
		})
	}
}

// The task's "done when", second half: a token for one branch is refused on
// another branch.
func TestATokenForOneBranchIsRefusedOnAnother(t *testing.T) {
	w := newWorld(t)
	thing := func(branch uuid.UUID) string { return fmt.Sprintf("/probe/branches/%s/thing", branch) }

	waiter := w.token(w.loginStaff("1042", pin)) // works in Bole
	manager := w.token(w.loginStaff("M01", pin)) // manages Bole
	hana := w.token(w.loginStaff("2077", pin))   // works in Piassa
	owner := w.token(w.loginOwner("0911234567", ownerPassword))

	for _, c := range []struct {
		who    string
		token  string
		branch uuid.UUID
		want   int
	}{
		{"Bole's waiter in Bole", waiter, w.bole, http.StatusNoContent},
		{"Bole's waiter in Piassa", waiter, w.piassa, http.StatusNotFound},
		{"Bole's manager in Bole", manager, w.bole, http.StatusNoContent},
		{"Bole's manager in Piassa", manager, w.piassa, http.StatusNotFound},
		{"Piassa's waiter in Piassa", hana, w.piassa, http.StatusNoContent},
		{"Piassa's waiter in Bole", hana, w.bole, http.StatusNotFound},
		{"the owner in Bole", owner, w.bole, http.StatusNoContent},
		{"the owner in Piassa", owner, w.piassa, http.StatusNoContent},
		{"Bole's waiter in a branch that does not exist", waiter, uuid.New(), http.StatusNotFound},
	} {
		a := w.get(thing(c.branch), c.token)
		if a.status != c.want {
			t.Errorf("%s: status %d, want %d", c.who, a.status, c.want)
		}
		// Another branch looks exactly like nothing at all.
		if c.want == http.StatusNotFound && a.errorCode() != apierr.CodeNotFound {
			t.Errorf("%s: code %s, want not_found", c.who, a.errorCode())
		}
	}

	// Moved to Piassa, the waiter's Bole token opens neither branch. He logs
	// in again and gets Piassa, and only Piassa.
	w.exec(`UPDATE staff SET branch_id = $2 WHERE id = $1`, w.waiter, w.piassa)
	for _, branch := range []uuid.UUID{w.bole, w.piassa} {
		if a := w.get(thing(branch), waiter); a.status != http.StatusUnauthorized {
			t.Errorf("the old token after the move: status %d, want 401", a.status)
		}
	}
	moved := w.token(w.loginStaff("1042", pin))
	if a := w.get(thing(w.piassa), moved); a.status != http.StatusNoContent {
		t.Errorf("the new token in Piassa: status %d", a.status)
	}
	if a := w.get(thing(w.bole), moved); a.status != http.StatusNotFound {
		t.Errorf("the new token in Bole: status %d, want 404", a.status)
	}
}

func TestATokenEndsByItself(t *testing.T) {
	w := newWorld(t)
	token := w.token(w.loginStaff("1042", pin))

	w.clock.Advance(testTTL - time.Second)
	if a := w.get("/probe/staff", token); a.status != http.StatusOK {
		t.Errorf("one second before the end: status %d", a.status)
	}
	w.clock.Advance(2 * time.Second)
	if a := w.get("/probe/staff", token); a.status != http.StatusUnauthorized {
		t.Errorf("after the end: status %d, want 401", a.status)
	}
	// Logging in again works.
	if a := w.get("/probe/staff", w.token(w.loginStaff("1042", pin))); a.status != http.StatusOK {
		t.Errorf("a new login: status %d", a.status)
	}
}

// A token signed by another installation, or with a key that was replaced,
// opens nothing here.
func TestATokenFromAnotherKeyIsRefused(t *testing.T) {
	w := newWorld(t)
	other := w.handler([]byte("the key of some other installation"))

	body := `{"code":"M01","pin":"` + pin + `"}`
	req := httptest.NewRequest("POST", "/api/v1/auth/login/staff", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	other.ServeHTTP(rr, req)
	foreign := w.token(answer{rr.Code, rr.Header(), rr.Body.Bytes()})

	if a := w.get("/probe/staff", foreign); a.status != http.StatusUnauthorized {
		t.Errorf("a token signed with another key: status %d, want 401", a.status)
	}
}

// The access log says who called, by ID, and never holds a name, a login or
// a secret.
func TestTheLogNamesTheCallerByIDOnly(t *testing.T) {
	w := newWorld(t)
	token := w.token(w.loginStaff("1042", pin))
	w.loginStaff("1042", "0000")
	w.get("/probe/staff", token)
	w.get("/probe/owner", token)

	out := w.logs.String()
	// What is long or made of letters cannot be in the text by chance.
	for _, secret := range []string{"Dawit", "Bekele", phones["1042"], token, strings.Split(token, ".")[2]} {
		if strings.Contains(out, secret) {
			t.Errorf("the log holds %q:\n%s", secret, out)
		}
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 {
		t.Fatalf("want 4 access log lines, got %d:\n%s", len(lines), out)
	}

	// A line holds these fields and no others: a new field that carried a
	// name or a login would fail here.
	known := map[string]bool{
		"time": true, "level": true, "msg": true, "request_id": true, "method": true, "route": true,
		"status": true, "bytes": true, "duration_ms": true, "error_code": true,
		"staff_id": true, "role": true, "branch_id": true,
	}
	// A code and a PIN are four digits, which a time or an ID can hold by
	// chance. They are looked for in the fields that are neither.
	chance := map[string]bool{"time": true, "request_id": true, "staff_id": true, "branch_id": true, "duration_ms": true, "bytes": true}

	wantStatus := []float64{200, 400, 200, 403} // login, failed login, probe, forbidden probe
	wantCaller := []bool{true, false, true, true}
	for i, line := range lines {
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("line %d is not JSON: %v\n%s", i+1, err, line)
		}
		for name, value := range fields {
			if !known[name] {
				t.Errorf("line %d has an unexpected field %q: %s", i+1, name, line)
			}
			if chance[name] {
				continue
			}
			for _, secret := range []string{"1042", pin, "0000"} {
				if strings.Contains(fmt.Sprint(value), secret) {
					t.Errorf("line %d: the field %q holds %q: %s", i+1, name, secret, line)
				}
			}
		}
		if fields["status"] != wantStatus[i] {
			t.Errorf("line %d: status %v, want %v", i+1, fields["status"], wantStatus[i])
		}
		has := fields["staff_id"] == w.waiter.String() && fields["role"] == "waiter" && fields["branch_id"] == w.bole.String()
		none := fields["staff_id"] == nil && fields["role"] == nil && fields["branch_id"] == nil
		if wantCaller[i] && !has {
			t.Errorf("line %d does not name the caller by ID: %s", i+1, line)
		}
		// A login that failed names nobody: not even who was tried.
		if !wantCaller[i] && !none {
			t.Errorf("line %d names somebody for a login that failed: %s", i+1, line)
		}
	}
}

func TestLevelsThatAreNotBuiltStopTheServerAtStart(t *testing.T) {
	w := newWorld(t)
	svc := auth.New(w.db, auth.Options{Key: testKey, TokenTTL: testTTL})
	for _, level := range []access.Level{access.Guest, access.Level(0), access.Level(42)} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Guard(%s) should panic", level)
				}
			}()
			svc.Guard(level)
		}()
	}
}

func TestNewRefusesWeakOptions(t *testing.T) {
	database := dbtest.New(t)
	for name, opts := range map[string]auth.Options{
		"a short key": {Key: []byte("short"), TokenTTL: time.Hour},
		"no lifetime": {Key: testKey},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: New should panic", name)
				}
			}()
			auth.New(database, opts)
		}()
	}
}

// "Who am I?" answers with the caller as the database has them now.
func TestMe(t *testing.T) {
	w := newWorld(t)
	cases := []struct {
		name   string
		token  string
		id     uuid.UUID
		person string
		role   actor.Role
		branch *uuid.UUID
	}{
		{"the owner", w.token(w.loginOwner("0911234567", ownerPassword)), w.owner, "Almaz Tesfaye", actor.RoleOwner, nil},
		{"a manager", w.token(w.loginStaff("M01", pin)), w.manager, "Sara Haile", actor.RoleManager, &w.bole},
		{"a waiter", w.token(w.loginStaff("1042", pin)), w.waiter, "Dawit Bekele", actor.RoleWaiter, &w.bole},
		{"a waiter of another branch", w.token(w.loginStaff("2077", pin)), w.piassaHana, "Hana Girma", actor.RoleWaiter, &w.piassa},
	}
	for _, c := range cases {
		a := w.get("/me", c.token)
		if a.status != http.StatusOK {
			t.Errorf("%s: status %d body %s", c.name, a.status, a.body)
			continue
		}
		// Exactly the contract's Me: no field more, none less.
		var me auth.Me
		dec := json.NewDecoder(bytes.NewReader(a.body))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&me); err != nil {
			t.Errorf("%s: not a Me: %v\n%s", c.name, err, a.body)
			continue
		}
		if me.ID != c.id || me.Name != c.person || me.Role != c.role {
			t.Errorf("%s: me = %+v", c.name, me)
		}
		if (me.BranchID == nil) != (c.branch == nil) || (c.branch != nil && *me.BranchID != *c.branch) {
			t.Errorf("%s: branch_id = %v, want %v", c.name, me.BranchID, c.branch)
		}
		if c.branch == nil && !bytes.Contains(a.body, []byte(`"branch_id":null`)) {
			t.Errorf("%s: branch_id must be null, not left out: %s", c.name, a.body)
		}
		for _, secret := range []string{"secret", "hash", "login", "token", "+251"} {
			if bytes.Contains(a.body, []byte(secret)) {
				t.Errorf("%s: the answer holds %q: %s", c.name, secret, a.body)
			}
		}
	}

	// As the database has them now: a corrected name shows at once, with
	// the token already held.
	waiter := cases[2].token
	w.exec(`UPDATE staff SET name = 'Dawit B. Bekele' WHERE id = $1`, w.waiter)
	if a := w.get("/me", waiter); !bytes.Contains(a.body, []byte(`"name":"Dawit B. Bekele"`)) {
		t.Errorf("after the name changed: %s", a.body)
	}

	// Nobody logged in is nobody.
	if a := w.get("/me", ""); a.status != http.StatusUnauthorized || a.errorCode() != apierr.CodeSignedOut {
		t.Errorf("without a token: status %d body %s", a.status, a.body)
	}
	// It reads; it never changes anything.
	if a := w.do("POST", "/me", waiter, map[string]string{"name": "x"}); a.status != http.StatusMethodNotAllowed {
		t.Errorf("POST /me: status %d, want 405", a.status)
	}
}
