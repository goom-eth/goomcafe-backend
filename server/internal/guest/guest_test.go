package guest_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/guest"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/db"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/httpx"
)

// The codes of the tables below.
const (
	sevenCode = "AAAAAAAAAAAAAAAAAAAAAAAAA7" // Bole, Terrace, table 7
	threeCode = "AAAAAAAAAAAAAAAAAAAAAAAAA3" // Bole, Upstairs, table 3: no Amharic name
)

// newCafe makes a cafe with one branch, two areas and two tables, straight
// in the database.
func newCafe(t *testing.T) *db.DB {
	t.Helper()
	database := dbtest.New(t)
	bole, terrace, upstairs := uuid.New(), uuid.New(), uuid.New()
	exec(t, database, `INSERT INTO cafe (name, languages, calendar, vat_rate_bp) VALUES ('Entoto Cafe', ARRAY['am', 'en'], 'ethiopian', 1500)`)
	exec(t, database, `INSERT INTO branches (id, name) VALUES ($1, 'Bole')`, bole)
	exec(t, database, `INSERT INTO areas (id, branch_id, name, name_am) VALUES ($1, $3, 'Terrace', 'በረንዳ'), ($2, $3, 'Upstairs', NULL)`,
		terrace, upstairs, bole)
	exec(t, database, `INSERT INTO tables (branch_id, area_id, number, sticker_code) VALUES ($1, $2, 7, $4), ($1, $3, 3, $5)`,
		bole, terrace, upstairs, sevenCode, threeCode)
	return database
}

func exec(t *testing.T, database *db.DB, sql string, args ...any) {
	t.Helper()
	if _, err := database.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// open asks what a sticker code opens, with no login.
func open(t *testing.T, database *db.DB, code string) (int, []byte) {
	t.Helper()
	root := httpx.NewRouter()
	guest.Register(access.NewRouter(root.Group("/api/v1"), accesstest.As(nil)), database)
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, httptest.NewRequest("GET", "/api/v1/guest/tables/"+code, nil))
	return rr.Code, rr.Body.Bytes()
}

func TestASticker(t *testing.T) {
	database := newCafe(t)

	status, body := open(t, database, sevenCode)
	if status != 200 {
		t.Fatalf("status %d: %s", status, body)
	}
	var got guest.Table
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields() // exactly the contract's fields
	if err := dec.Decode(&got); err != nil {
		t.Fatalf("%v: %s", err, body)
	}
	am := "በረንዳ"
	want := guest.Table{
		Cafe:   guest.Cafe{Name: "Entoto Cafe", Languages: []string{"am", "en"}},
		Branch: guest.Branch{Name: "Bole"},
		Table:  guest.TableInfo{Number: 7, AreaName: "Terrace", AreaNameAm: &am},
		Menu:   guest.Menu{Categories: []guest.MenuCategory{}, Items: []guest.MenuItem{}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
	// Empty lists are [], and a missing Amharic name is null: never left out.
	if !strings.Contains(string(body), `"menu":{"categories":[],"items":[]}`) {
		t.Errorf("the menu is not two empty lists: %s", body)
	}
	_, body = open(t, database, threeCode)
	if !strings.Contains(string(body), `"area_name_am":null`) {
		t.Errorf("no Amharic name is not null: %s", body)
	}
}

// Whatever the reason, a sticker that opens nothing answers the same.
func TestAStickerThatOpensNothing(t *testing.T) {
	for _, c := range []struct {
		name, code, sql string
	}{
		{"a code that never existed", "BBBBBBBBBBBBBBBBBBBBBBBBB7", ""},
		{"a code too short to be one", "AAAA", ""},
		{"a code too long to be one", strings.Repeat("A", 65), ""},
		{"a replaced code", sevenCode, `UPDATE tables SET sticker_code = 'CCCCCCCCCCCCCCCCCCCCCCCCC7' WHERE number = 7`},
		{"a table switched off", sevenCode, `UPDATE tables SET active = false WHERE number = 7`},
		{"an area switched off", sevenCode, `UPDATE areas SET active = false WHERE name = 'Terrace'`},
		{"a branch switched off", sevenCode, `UPDATE branches SET active = false`},
	} {
		t.Run(c.name, func(t *testing.T) {
			database := newCafe(t)
			if c.sql != "" {
				exec(t, database, c.sql)
			}
			status, body := open(t, database, c.code)
			if status != 404 || !strings.Contains(string(body), "This sticker opens no table.") {
				t.Errorf("status %d: %s; want 404, with the same message every time", status, body)
			}
		})
	}
}
