package app

import (
	"io"
	"log/slog"
	"os"
	"regexp"
	"testing"

	"goomcafe.et/server/internal/config"
	"goomcafe.et/server/internal/platform/dbtest"
)

// TestTheSecurityChecklistNamesEveryRoute: docs/SECURITY-PASS.md, the
// security pass of GOO-9, has one row for each route of the server, at its
// level, and none for a route that is gone. A new route fails this test
// until it has its row, which says how it keeps to its branch.
func TestTheSecurityChecklistNamesEveryRoute(t *testing.T) {
	doc, err := os.ReadFile("../../../docs/SECURITY-PASS.md")
	if err != nil {
		t.Fatal(err)
	}
	row := regexp.MustCompile("(?m)^\\| (GET|POST|PUT|PATCH|DELETE) \\| `([^`]+)` \\| ([a-z]+) \\|")
	listed := map[string]string{}
	for _, m := range row.FindAllStringSubmatch(string(doc), -1) {
		key := m[1] + " " + m[2]
		if _, twice := listed[key]; twice {
			t.Errorf("%s has two rows", key)
		}
		listed[key] = m[3]
	}

	cfg, err := config.Load(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	routes := New(cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), Deps{DB: dbtest.New(t), Photos: emptyPhotos(t)}).Routes()
	for _, r := range routes {
		key := r.Method + " " + r.Path
		level, ok := listed[key]
		switch {
		case !ok:
			t.Errorf("%s (%s) has no row in docs/SECURITY-PASS.md: say how it keeps to its branch", key, r.Level)
		case level != r.Level.String():
			t.Errorf("%s is %s, and its row says %s", key, r.Level, level)
		}
		delete(listed, key)
	}
	for key := range listed {
		t.Errorf("docs/SECURITY-PASS.md has a row for %s, which is no route", key)
	}
	if len(routes) < 100 {
		t.Errorf("only %d routes", len(routes))
	}
}
