package fakegv_test

import (
	"errors"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"goomcafe.et/fake-goomverify/fakegv"
)

// The fake follows the partner API's contract, answer for answer: the same
// endpoints, the same results and the same refusals. The contract is YAML
// in one fixed layout, so the lines this test needs are found by their
// shape, as the server's own contract test does.
func TestTheFakeFollowsTheContract(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "contract", "partner-v1.yaml"))
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("contract/partner-v1.yaml is not next to fake-goomverify/")
	}
	if err != nil {
		t.Fatal(err)
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")

	// The endpoints: every one in the contract is served, with its key.
	path := regexp.MustCompile(`^  (/[^:]*):$`)
	method := regexp.MustCompile(`^    (get|put|post|patch|delete):$`)
	srv := httptest.NewServer(fakegv.New(fakegv.Options{}))
	defer srv.Close()
	var current string
	var endpoints int
	for _, line := range strings.Split(text, "\n") {
		if m := path.FindStringSubmatch(line); m != nil {
			current = m[1]
		} else if m := method.FindStringSubmatch(line); m != nil && current != "" {
			endpoints++
			req, _ := http.NewRequest(strings.ToUpper(m[1]), srv.URL+"/partner/v1"+current, nil)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			resp.Body.Close()
			// Without a key, an endpoint the fake serves says key_invalid.
			if resp.StatusCode != http.StatusUnauthorized {
				t.Errorf("%s %s: %d, want 401 (is it served?)", strings.ToUpper(m[1]), current, resp.StatusCode)
			}
		}
	}
	if endpoints != 3 {
		t.Errorf("read %d endpoints from the contract, want 3", endpoints)
	}

	// The results and the refusals: the same lists.
	enum := func(after string) []string {
		i := strings.Index(text, after)
		if i < 0 {
			t.Fatalf("no %q in the contract", after)
		}
		m := regexp.MustCompile(`enum: \[([^\]]*)\]`).FindStringSubmatch(text[i:])
		if m == nil {
			t.Fatalf("no enum after %q", after)
		}
		var out []string
		for _, v := range strings.Split(m[1], ",") {
			out = append(out, strings.TrimSpace(v))
		}
		return out
	}
	if got := enum("\n    Result:\n"); !slices.Equal(got, fakegv.Results) {
		t.Errorf("the contract's results %v, the fake's %v", got, fakegv.Results)
	}
	codes := enum("\n            code:\n")
	for _, code := range append(slices.Clone(fakegv.Refusals), fakegv.ValidationFailed) {
		if !slices.Contains(codes, code) {
			t.Errorf("the fake refuses with %q, which the contract does not list (%v)", code, codes)
		}
	}
	if len(codes) != len(fakegv.Refusals)+1 {
		t.Errorf("the contract's codes %v, the fake's %v and validation_failed", codes, fakegv.Refusals)
	}
}
