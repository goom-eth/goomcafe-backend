package devices_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/devices"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/clock"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/passhash"
)

const publicURL = "https://entoto.goomcafe.et"

// cafe is a small cafe:
//
//	the owner
//	Bole     Sara (manager), Dawit (waiter, 1042), Kebede (waiter, switched off)
//	Piassa   Meron (manager), Hana (waiter, 2077)
type cafe struct {
	t     *testing.T
	db    *db.DB
	clock *clock.Fake
	// routes are built once for each caller, as the server builds them
	// once: the limit on wrong codes lives as long as they do.
	routes map[*actor.Actor]http.Handler
	// addr is the address requests come from.
	addr string

	bole, piassa                            uuid.UUID
	owner, sara, dawit, kebede, meron, hana uuid.UUID
	asOwner, asSara, asDawit, asMeron       *actor.Actor
}

func newCafe(t *testing.T) *cafe {
	t.Helper()
	c := &cafe{
		t: t, db: dbtest.New(t), clock: clock.NewFake(time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)),
		routes: map[*actor.Actor]http.Handler{}, addr: "196.188.1.5:40000",
		bole: uuid.New(), piassa: uuid.New(),
		owner: uuid.New(), sara: uuid.New(), dawit: uuid.New(), kebede: uuid.New(), meron: uuid.New(), hana: uuid.New(),
	}
	c.exec(`INSERT INTO branches (id, name) VALUES ($1, 'Bole'), ($2, 'Piassa')`, c.bole, c.piassa)
	c.exec(`INSERT INTO staff (id, branch_id, role, name, login, secret_hash, active) VALUES
		($1, NULL, 'owner',   'Almaz Tesfaye', '+251911234567', 'x', true),
		($2, $7,   'manager', 'Sara Haile',    'M01',           'x', true),
		($3, $7,   'waiter',  'Dawit Bekele',  '1042',          'x', true),
		($4, $7,   'waiter',  'Kebede Alemu',  '1050',          'x', false),
		($5, $8,   'manager', 'Meron Ayele',   'M02',           'x', true),
		($6, $8,   'waiter',  'Hana Girma',    '2077',          'x', true)`,
		c.owner, c.sara, c.dawit, c.kebede, c.meron, c.hana, c.bole, c.piassa)
	c.asOwner = &actor.Actor{StaffID: c.owner, Role: actor.RoleOwner}
	c.asSara = &actor.Actor{StaffID: c.sara, Role: actor.RoleManager, BranchID: c.bole}
	c.asDawit = &actor.Actor{StaffID: c.dawit, Role: actor.RoleWaiter, BranchID: c.bole}
	c.asMeron = &actor.Actor{StaffID: c.meron, Role: actor.RoleManager, BranchID: c.piassa}
	return c
}

func (c *cafe) exec(sql string, args ...any) {
	c.t.Helper()
	if _, err := c.db.Exec(context.Background(), sql, args...); err != nil {
		c.t.Fatal(err)
	}
}

type answer struct {
	t      *testing.T
	status int
	header map[string][]string
	body   []byte
}

func (a answer) code() apierr.Code {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Error.Code
}

func (a answer) message() string {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Error.Message
}

// decode reads the body into v, which must take exactly its fields.
func (a answer) decode(v any) {
	a.t.Helper()
	dec := json.NewDecoder(bytes.NewReader(a.body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		a.t.Fatalf("%v: %s", err, a.body)
	}
}

// handler is the package's routes, as who calls them.
func (c *cafe) handler(who *actor.Actor) http.Handler {
	if h, ok := c.routes[who]; ok {
		return h
	}
	root := httpx.NewRouter()
	devices.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)), c.db, audit.New(c.clock),
		devices.Options{PublicURL: publicURL, Clock: c.clock})
	c.routes[who] = root
	return root
}

// do calls a route as who (nil: nobody).
func (c *cafe) do(who *actor.Actor, method, path string, body any) answer {
	c.t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			c.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, "/api/v1"+path, &buf)
	req.RemoteAddr = c.addr
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	rr := httptest.NewRecorder()
	c.handler(who).ServeHTTP(rr, req)
	return answer{c.t, rr.Code, rr.Header(), rr.Body.Bytes()}
}

func (c *cafe) must(who *actor.Actor, method, path string, body any, status int) answer {
	c.t.Helper()
	a := c.do(who, method, path, body)
	if a.status != status {
		c.t.Fatalf("%s %s: status %d, want %d: %s", method, path, a.status, status, a.body)
	}
	return a
}

// codeFor makes a join code for a waiter, as who.
func (c *cafe) codeFor(who *actor.Actor, waiter uuid.UUID) devices.JoinCode {
	c.t.Helper()
	var jc devices.JoinCode
	c.must(who, "POST", "/staff/"+waiter.String()+"/join-codes", nil, 201).decode(&jc)
	return jc
}

func (c *cafe) join(code, label string) answer {
	c.t.Helper()
	return c.do(nil, "POST", "/devices/join", map[string]string{"code": code, "label": label})
}

func (c *cafe) joined(code, label string) devices.JoinResponse {
	c.t.Helper()
	a := c.join(code, label)
	if a.status != 201 {
		c.t.Fatalf("join: status %d: %s", a.status, a.body)
	}
	var res devices.JoinResponse
	a.decode(&res)
	return res
}

var codeShape = regexp.MustCompile(`^[A-HJKMNP-Z2-9]{4}-[A-HJKMNP-Z2-9]{4}-[A-HJKMNP-Z2-9]{4}$`)

// GOO-88's "done when", in part: a code works once and expires.
func TestAJoinCodeWorksOnceAndExpires(t *testing.T) {
	c := newCafe(t)

	jc := c.codeFor(c.asSara, c.dawit)
	if !codeShape.MatchString(jc.Code) {
		t.Errorf("the code %q is not like Q7K2-M9PD-4XTN", jc.Code)
	}
	if jc.URL != publicURL+"/join/"+jc.Code || !jc.ExpiresAt.Equal(c.clock.Now().Add(10*time.Minute)) {
		t.Errorf("the code's address %q, its end %v", jc.URL, jc.ExpiresAt)
	}

	// Typed by hand: small letters, no dashes, spaces.
	typed := " " + strings.ToLower(strings.ReplaceAll(jc.Code, "-", "")) + " "
	c.clock.Advance(9 * time.Minute)
	res := c.joined(typed, " Tecno Spark 10 ")
	if res.Staff != (devices.JoinedStaff{ID: c.dawit, Name: "Dawit Bekele", Code: "1042"}) || len(res.DeviceSecret) != 26 {
		t.Errorf("joined as %+v with a secret of %d characters", res.Staff, len(res.DeviceSecret))
	}
	var label, hash string
	var joinedAt time.Time
	if err := c.db.QueryRow(context.Background(), `SELECT label, secret_hash, created_at FROM staff_devices WHERE id = $1 AND staff_id = $2`,
		res.DeviceID, c.dawit).Scan(&label, &hash, &joinedAt); err != nil {
		t.Fatal(err)
	}
	if label != "Tecno Spark 10" || hash != passhash.SHA256(res.DeviceSecret) || !joinedAt.Equal(c.clock.Now()) {
		t.Errorf("the phone: label %q, hash %q, joined at %v", label, hash, joinedAt)
	}

	// Used, too old, wrong, or ended by a newer one: one answer for all.
	used := c.join(jc.Code, "")
	old := c.codeFor(c.asSara, c.dawit)
	c.clock.Advance(10 * time.Minute)
	tooOld := c.join(old.Code, "")
	first := c.codeFor(c.asSara, c.dawit)
	second := c.codeFor(c.asSara, c.dawit)
	ended := c.join(first.Code, "")
	wrong := c.join("AAAA-BBBB-CCCC", "")
	for name, a := range map[string]answer{"used": used, "too old": tooOld, "ended by a newer one": ended, "wrong": wrong} {
		if a.status != 401 || a.code() != devices.CodeJoinCodeInvalid || a.message() != used.message() {
			t.Errorf("a code %s: status %d body %s", name, a.status, a.body)
		}
	}
	// The newer one works.
	c.joined(second.Code, "")
}

func TestWhoGetsACode(t *testing.T) {
	c := newCafe(t)
	staff := func(id uuid.UUID) string { return "/staff/" + id.String() + "/join-codes" }

	c.must(c.asDawit, "POST", staff(c.dawit), nil, 403)
	// Only a waiter who is switched on gets one.
	if a := c.do(c.asSara, "POST", staff(c.sara), nil); a.status != 409 || a.code() != apierr.CodeConflict {
		t.Errorf("a manager: %d %s", a.status, a.body)
	}
	if a := c.do(c.asSara, "POST", staff(c.kebede), nil); a.status != 409 {
		t.Errorf("a waiter switched off: %d %s", a.status, a.body)
	}
	c.must(c.asOwner, "POST", staff(c.owner), nil, 409)
	// For a manager, another branch, the owner and nobody look the same.
	c.must(c.asSara, "POST", staff(c.hana), nil, 404)
	c.must(c.asSara, "POST", staff(c.owner), nil, 404)
	c.must(c.asSara, "POST", staff(uuid.New()), nil, 404)
	// The owner makes one in any branch.
	c.codeFor(c.asOwner, c.hana)
	c.codeFor(c.asMeron, c.hana)
}

// A code is for the waiter as he was: switched off or moved since, it does
// not work.
func TestACodeForAWaiterWhoChanged(t *testing.T) {
	c := newCafe(t)
	dawits := c.codeFor(c.asSara, c.dawit)
	hanas := c.codeFor(c.asMeron, c.hana)
	c.exec(`UPDATE staff SET active = false WHERE id = $1`, c.dawit)
	c.exec(`UPDATE staff SET branch_id = $2 WHERE id = $1`, c.hana, c.bole)
	for name, code := range map[string]string{"switched off": dawits.Code, "moved": hanas.Code} {
		if a := c.join(code, ""); a.status != 401 || a.code() != devices.CodeJoinCodeInvalid {
			t.Errorf("a waiter %s: %d %s", name, a.status, a.body)
		}
	}
}

func TestABranchsPhones(t *testing.T) {
	c := newCafe(t)
	first := c.joined(c.codeFor(c.asSara, c.dawit).Code, "Tecno Spark 10")
	c.clock.Advance(time.Minute)
	second := c.joined(c.codeFor(c.asSara, c.dawit).Code, "")
	c.joined(c.codeFor(c.asMeron, c.hana).Code, "Hana's")
	c.exec(`UPDATE staff_devices SET last_seen_at = $2 WHERE id = $1`, first.DeviceID, c.clock.Now())

	var list devices.DeviceList
	c.must(c.asSara, "GET", "/branches/"+c.bole.String()+"/devices", nil, 200).decode(&list)
	if len(list.Devices) != 2 || list.Devices[0].ID != second.DeviceID || list.Devices[1].ID != first.DeviceID {
		t.Fatalf("Bole's phones, newest first: %+v", list.Devices)
	}
	now := c.clock.Now()
	want := devices.Device{ID: first.DeviceID, StaffID: c.dawit, Label: "Tecno Spark 10", JoinedAt: now.Add(-time.Minute), LastSeenAt: &now}
	got := list.Devices[1]
	if got.ID != want.ID || got.StaffID != want.StaffID || got.Label != want.Label || !got.JoinedAt.Equal(want.JoinedAt) ||
		got.LastSeenAt == nil || !got.LastSeenAt.Equal(now) {
		t.Errorf("the first phone: %+v, want %+v", got, want)
	}
	if list.Devices[0].LastSeenAt != nil {
		t.Errorf("a phone never seen: last_seen_at %v, want null", list.Devices[0].LastSeenAt)
	}

	// A removed phone is not listed.
	c.must(c.asSara, "DELETE", "/devices/"+second.DeviceID.String(), nil, 204)
	c.must(c.asSara, "GET", "/branches/"+c.bole.String()+"/devices", nil, 200).decode(&list)
	if len(list.Devices) != 1 {
		t.Errorf("after the removal: %+v", list.Devices)
	}

	c.must(c.asDawit, "GET", "/branches/"+c.bole.String()+"/devices", nil, 403)
	c.must(c.asMeron, "GET", "/branches/"+c.bole.String()+"/devices", nil, 404)
	c.must(c.asOwner, "GET", "/branches/"+uuid.NewString()+"/devices", nil, 404)
}

// GOO-88's "done when", in part: a removed phone is refused. Here, that it
// is removed; package auth refuses it.
func TestRemovingAPhone(t *testing.T) {
	c := newCafe(t)
	phone := c.joined(c.codeFor(c.asSara, c.dawit).Code, "")
	path := "/devices/" + phone.DeviceID.String()

	c.must(c.asDawit, "DELETE", path, nil, 403)
	c.must(c.asMeron, "DELETE", path, nil, 404)
	c.must(c.asSara, "DELETE", path, nil, 204)
	var by uuid.UUID
	var at time.Time
	if err := c.db.QueryRow(context.Background(), `SELECT removed_by, removed_at FROM staff_devices WHERE id = $1`, phone.DeviceID).Scan(&by, &at); err != nil {
		t.Fatal(err)
	}
	if by != c.sara || !at.Equal(c.clock.Now()) {
		t.Errorf("removed by %s at %v", by, at)
	}
	// Once removed, it is no longer there.
	c.must(c.asSara, "DELETE", path, nil, 404)
	c.must(c.asSara, "DELETE", "/devices/"+uuid.NewString(), nil, 404)
}

func TestWrongCodesAreSlowedDown(t *testing.T) {
	c := newCafe(t)
	right := c.codeFor(c.asSara, c.dawit)
	for i := range 10 {
		if a := c.join("WRONG-CODE-"+string(rune('A'+i)), ""); a.status != 401 {
			t.Fatalf("wrong code %d: %d", i+1, a.status)
		}
	}
	a := c.join(right.Code, "")
	if a.status != 429 || a.header["Retry-After"][0] != "1" {
		t.Errorf("the eleventh try: %d, Retry-After %v; want 429 and 1", a.status, a.header["Retry-After"])
	}
	// From another address the right code works.
	c.addr = "196.188.1.6:40000"
	c.joined(right.Code, "")
}

// Every change is logged, and no code or secret is in the log.
func TestTheLog(t *testing.T) {
	c := newCafe(t)
	jc := c.codeFor(c.asSara, c.dawit)
	phone := c.joined(jc.Code, "Tecno Spark 10")
	c.must(c.asSara, "DELETE", "/devices/"+phone.DeviceID.String(), nil, 204)

	rows, err := c.db.Query(context.Background(), `SELECT action, staff_id, branch_id, details::text FROM audit_log ORDER BY seq`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type entry struct {
		action  string
		by      uuid.UUID
		branch  uuid.UUID
		details string
	}
	var got []entry
	for rows.Next() {
		var e entry
		if err := rows.Scan(&e.action, &e.by, &e.branch, &e.details); err != nil {
			t.Fatal(err)
		}
		got = append(got, e)
	}
	want := []struct {
		action string
		by     uuid.UUID
	}{{"join_code.created", c.sara}, {"device.joined", c.dawit}, {"device.removed", c.sara}}
	if len(got) != len(want) {
		t.Fatalf("the log: %+v", got)
	}
	for i, w := range want {
		if got[i].action != w.action || got[i].by != w.by || got[i].branch != c.bole {
			t.Errorf("entry %d: %+v, want %s by %s in Bole", i+1, got[i], w.action, w.by)
		}
		compact := strings.ReplaceAll(jc.Code, "-", "")
		if strings.Contains(got[i].details, jc.Code) || strings.Contains(got[i].details, compact) || strings.Contains(got[i].details, phone.DeviceSecret) {
			t.Errorf("entry %d holds the code or the secret: %s", i+1, got[i].details)
		}
	}
}
