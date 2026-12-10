package devices_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
)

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
	return e.Code
}

func (a answer) message() string {
	var e apierr.Body
	_ = json.Unmarshal(a.body, &e)
	return e.Message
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
	devices.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)), c.db, audit.New(c.clock), c.clock)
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

// phone is a phone the waiter signed in on (package auth), with the label
// it gave, at the clock's time.
func (c *cafe) phone(waiter uuid.UUID, label string) uuid.UUID {
	c.t.Helper()
	var id uuid.UUID
	err := c.db.QueryRow(context.Background(),
		`INSERT INTO staff_devices (staff_id, phone_id, label, created_at) VALUES ($1, $2, $3, $4) RETURNING id`,
		waiter, uuid.NewString(), label, c.clock.Now()).Scan(&id)
	if err != nil {
		c.t.Fatal(err)
	}
	return id
}

func TestABranchsPhones(t *testing.T) {
	c := newCafe(t)
	first := c.phone(c.dawit, "Tecno Spark 10")
	c.clock.Advance(time.Minute)
	second := c.phone(c.dawit, "")
	c.phone(c.hana, "Hana's")
	c.exec(`UPDATE staff_devices SET last_seen_at = $2 WHERE id = $1`, first, c.clock.Now())

	var list devices.DeviceList
	c.must(c.asSara, "GET", "/branches/"+c.bole.String()+"/devices", nil, 200).decode(&list)
	if len(list.Devices) != 2 || list.Devices[0].ID != second || list.Devices[1].ID != first {
		t.Fatalf("Bole's phones, newest first: %+v", list.Devices)
	}
	now := c.clock.Now()
	want := devices.Device{ID: first, StaffID: c.dawit, Label: "Tecno Spark 10", JoinedAt: now.Add(-time.Minute), LastSeenAt: &now}
	got := list.Devices[1]
	if got.ID != want.ID || got.StaffID != want.StaffID || got.Label != want.Label || !got.JoinedAt.Equal(want.JoinedAt) ||
		got.LastSeenAt == nil || !got.LastSeenAt.Equal(now) {
		t.Errorf("the first phone: %+v, want %+v", got, want)
	}
	if list.Devices[0].LastSeenAt != nil {
		t.Errorf("a phone never seen: last_seen_at %v, want null", list.Devices[0].LastSeenAt)
	}

	// A phone signed out is not listed.
	c.must(c.asSara, "DELETE", "/devices/"+second.String(), nil, 204)
	c.must(c.asSara, "GET", "/branches/"+c.bole.String()+"/devices", nil, 200).decode(&list)
	if len(list.Devices) != 1 {
		t.Errorf("after the removal: %+v", list.Devices)
	}

	c.must(c.asDawit, "GET", "/branches/"+c.bole.String()+"/devices", nil, 403)
	c.must(c.asMeron, "GET", "/branches/"+c.bole.String()+"/devices", nil, 404)
	c.must(c.asOwner, "GET", "/branches/"+uuid.NewString()+"/devices", nil, 404)
}

// A manager signs a lost phone out. Here, that it is marked; package auth
// signs it out.
func TestRemovingAPhone(t *testing.T) {
	c := newCafe(t)
	phone := c.phone(c.dawit, "")
	path := "/devices/" + phone.String()

	c.must(c.asDawit, "DELETE", path, nil, 403)
	c.must(c.asMeron, "DELETE", path, nil, 404)
	c.must(c.asSara, "DELETE", path, nil, 204)
	var by uuid.UUID
	var at time.Time
	if err := c.db.QueryRow(context.Background(), `SELECT removed_by, removed_at FROM staff_devices WHERE id = $1`, phone).Scan(&by, &at); err != nil {
		t.Fatal(err)
	}
	if by != c.sara || !at.Equal(c.clock.Now()) {
		t.Errorf("removed by %s at %v", by, at)
	}
	// Once removed, it is no longer there.
	c.must(c.asSara, "DELETE", path, nil, 404)
	c.must(c.asSara, "DELETE", "/devices/"+uuid.NewString(), nil, 404)
}

// A phone signed out by the manager is logged.
func TestTheLog(t *testing.T) {
	c := newCafe(t)
	phone := c.phone(c.dawit, "Tecno Spark 10")
	c.must(c.asSara, "DELETE", "/devices/"+phone.String(), nil, 204)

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
	}{{"device.removed", c.sara}}
	if len(got) != len(want) {
		t.Fatalf("the log: %+v", got)
	}
	for i, w := range want {
		if got[i].action != w.action || got[i].by != w.by || got[i].branch != c.bole {
			t.Errorf("entry %d: %+v, want %s by %s in Bole", i+1, got[i], w.action, w.by)
		}
	}
}
