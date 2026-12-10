package app

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"goomcafe.et/server/internal/config"
	"goomcafe.et/server/internal/platform/dbtest"
	"goomcafe.et/server/internal/platform/logx"
)

// notBuiltYet lists the endpoints that are in the contract and not in the
// server yet. The contract is written first, so there is always a short
// time when it is ahead.
//
// Add an entry, "GET /api/v1/tables", in the pull request that adds the
// endpoint to the contract, and remove it in the one that builds it. The
// test below fails if a built endpoint is still listed here.
var notBuiltYet = []string{
	// Logging out of a staff page's cookie: GOO-6.
	"POST /api/v1/auth/logout",
	// The open lines: GOO-6.
	"GET /api/v1/events",
	"GET /api/v1/guest/events",
	// A guest's phone: GOO-8 and GOO-32.
	"POST /api/v1/guest/tables/{sticker_code}/join",
	"GET /api/v1/guest/visit",
	"POST /api/v1/guest/orders",
	"POST /api/v1/guest/orders/{order_id}/remind",
	"POST /api/v1/guest/calls",
	// Orders: GOO-8.
	"GET /api/v1/tables/{table_id}/service",
	"POST /api/v1/tables/{table_id}/orders",
	"POST /api/v1/tables/{table_id}/orders/confirm",
	"POST /api/v1/orders/{order_id}/confirm",
	"POST /api/v1/order-items/{order_item_id}/cancel",
	// Requests, tables during service and the safety net: GOO-32 and GOO-63.
	"GET /api/v1/me/tables",
	"POST /api/v1/tables/{table_id}/help",
	"DELETE /api/v1/tables/{table_id}/help",
	"POST /api/v1/tables/{table_id}/bill",
	"POST /api/v1/requests/{request_id}/handled",
	"POST /api/v1/requests/{request_id}/clear",
	"GET /api/v1/branches/{branch_id}/service",
	// Buzzes: GOO-36.
	"GET /api/v1/me/buzz",
	"PUT /api/v1/me/buzz",
	"PUT /api/v1/me/push-token",
}

var (
	contractServer = regexp.MustCompile(`^  - url: (/\S*)\s*$`)
	contractPath   = regexp.MustCompile(`^  (/[^\s:]*):\s*$`)
	contractMethod = regexp.MustCompile(`^    (get|post|put|patch|delete):\s*$`)
	contractLevel  = regexp.MustCompile(`^      x-access-level:\s*(\S+)\s*$`)
	contractOpen   = regexp.MustCompile(`^      security:\s*\[\s*\]\s*$`)
)

type contractOp struct {
	level  string
	public bool // it says "security: []": no login is needed
}

// readContract returns every endpoint of contract/openapi.yaml as
// "METHOD /full/path". The contract is YAML in one fixed layout, so the few
// lines this test needs are found by their indentation; a contract written
// in another layout fails the checks below instead of passing silently.
func readContract(t *testing.T) map[string]*contractOp {
	t.Helper()
	path := filepath.Join("..", "..", "..", "contract", "openapi.yaml")
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("contract/openapi.yaml is not next to server/ (the server was checked out alone)")
	}
	if err != nil {
		t.Fatal(err)
	}

	ops := map[string]*contractOp{}
	var prefix, section, current string
	var op *contractOp
	for _, line := range strings.Split(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n") {
		if line != "" && line[0] != ' ' && line[0] != '#' {
			section = strings.TrimSuffix(strings.TrimSpace(line), ":")
			continue
		}
		switch section {
		case "servers":
			if m := contractServer.FindStringSubmatch(line); m != nil {
				prefix = m[1]
			}
		case "paths":
			if m := contractPath.FindStringSubmatch(line); m != nil {
				current, op = m[1], nil
			} else if m := contractMethod.FindStringSubmatch(line); m != nil {
				op = &contractOp{}
				ops[strings.ToUpper(m[1])+" "+prefix+current] = op
			} else if m := contractLevel.FindStringSubmatch(line); m != nil && op != nil {
				op.level = m[1]
			} else if contractOpen.MatchString(line) && op != nil {
				op.public = true
			}
		}
	}
	if prefix == "" || len(ops) == 0 {
		t.Fatalf("could not read the contract: server prefix %q, %d endpoints", prefix, len(ops))
	}
	return ops
}

// The route table and the contract must say the same: the same endpoints,
// each with the same level. An endpoint that is built and not written down,
// written down and not built, or open to more people than the contract
// says, fails here.
func TestRoutesMatchTheContract(t *testing.T) {
	contract := readContract(t)

	cfg, err := config.Load(func(string) (string, bool) { return "", false })
	if err != nil {
		t.Fatal(err)
	}
	a := New(cfg, logx.New(io.Discard, logx.Options{}), Deps{DB: dbtest.New(t), Photos: emptyPhotos(t)})
	built := map[string]string{}
	for _, r := range a.Routes() {
		built[r.Method+" "+r.Path] = r.Level.String()
	}

	waiting := map[string]bool{}
	for _, key := range notBuiltYet {
		waiting[key] = true
		if _, ok := contract[key]; !ok {
			t.Errorf("notBuiltYet lists %s, which is not in the contract", key)
		}
		if _, ok := built[key]; ok {
			t.Errorf("%s is built: remove it from notBuiltYet", key)
		}
	}

	var keys []string
	for key := range contract {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	for _, key := range keys {
		op := contract[key]
		switch op.level {
		case "public", "guest", "staff", "manager", "owner":
		default:
			t.Errorf("%s: the contract gives no x-access-level (got %q)", key, op.level)
		}
		// "security: []" switches the login off. It must be there for a
		// public endpoint and for no other.
		if op.public != (op.level == "public") {
			t.Errorf("%s: level %q but \"security: []\" present = %v", key, op.level, op.public)
		}
		level, ok := built[key]
		switch {
		case !ok && !waiting[key]:
			t.Errorf("%s is in the contract and not in the server (or add it to notBuiltYet)", key)
		case ok && level != op.level:
			t.Errorf("%s: the server asks for %q, the contract says %q", key, level, op.level)
		}
	}
	for key := range built {
		if _, ok := contract[key]; !ok {
			t.Errorf("%s is in the server and not in the contract: write it in contract/openapi.yaml first", key)
		}
	}
}
