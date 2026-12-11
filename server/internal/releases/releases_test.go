package releases_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/releases"
)

const (
	server = "https://entoto.goomcafe.et"
	apk    = "goomcafe-entoto.goomcafe.et-1.1.0+4.apk"
)

// cafe is a server's data folder, and the routes of its app folder.
type cafe struct {
	t    *testing.T
	data string
	root *httpx.Router
}

func newCafe(t *testing.T) *cafe {
	c := &cafe{t: t, data: t.TempDir(), root: httpx.NewRouter()}
	f := releases.New(c.data, server, slog.New(slog.DiscardHandler))
	f.Register(access.NewRouter(c.root.Group("/api/v1"), accesstest.As(nil)), c.root)
	return c
}

// put writes a file of the app folder.
func (c *cafe) put(name, content string) {
	c.t.Helper()
	dir := filepath.Join(c.data, "app")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		c.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o640); err != nil {
		c.t.Fatal(err)
	}
}

func (c *cafe) get(path string) *httptest.ResponseRecorder {
	rr := httptest.NewRecorder()
	c.root.ServeHTTP(rr, httptest.NewRequest("GET", path, nil))
	return rr
}

// latest is what the build writes, with the download changed by change.
func latest(change func(map[string]any)) string {
	r := map[string]any{"version": "1.1.0", "build": 4, "download_url": server + "/app/" + apk, "notes": "Pay together"}
	if change != nil {
		change(r)
	}
	b, _ := json.Marshal(r)
	return string(b)
}

func TestTheNewestApp(t *testing.T) {
	c := newCafe(t)
	// No app yet: none to give, and no APK.
	if rr := c.get("/api/v1/app/latest"); rr.Code != http.StatusNoContent {
		t.Fatalf("no app: %d %s", rr.Code, rr.Body)
	}
	if rr := c.get("/app/" + apk); rr.Code != http.StatusNotFound {
		t.Errorf("no APK: %d", rr.Code)
	}

	// latest.json as the build writes it, before its APK is there, and
	// with every mistake: none is offered.
	c.put(releases.Latest, latest(nil))
	if rr := c.get("/api/v1/app/latest"); rr.Code != http.StatusNoContent {
		t.Errorf("before the APK: %d %s", rr.Code, rr.Body)
	}
	c.put(apk, "the app")
	for name, change := range map[string]func(map[string]any){
		"another server": func(r map[string]any) { r["download_url"] = "https://example.com/app/" + apk },
		"not an APK":     func(r map[string]any) { r["download_url"] = server + "/app/latest.json" },
		"no build":       func(r map[string]any) { delete(r, "build") },
		"no version":     func(r map[string]any) { r["version"] = " " },
	} {
		c.put(releases.Latest, latest(change))
		if rr := c.get("/api/v1/app/latest"); rr.Code != http.StatusNoContent {
			t.Errorf("%s: %d %s", name, rr.Code, rr.Body)
		}
	}
	c.put(releases.Latest, "{")
	if rr := c.get("/api/v1/app/latest"); rr.Code != http.StatusNoContent {
		t.Errorf("not JSON: %d %s", rr.Code, rr.Body)
	}

	// As the build writes it, with its APK: offered, and served.
	c.put(releases.Latest, latest(nil))
	rr := c.get("/api/v1/app/latest")
	var got releases.Release
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || rr.Code != http.StatusOK {
		t.Fatalf("latest: %d %s", rr.Code, rr.Body)
	}
	if got != (releases.Release{Version: "1.1.0", Build: 4, DownloadURL: server + "/app/" + apk, Notes: "Pay together"}) {
		t.Errorf("latest = %+v", got)
	}
	rr = c.get("/app/" + apk)
	body, _ := io.ReadAll(rr.Body)
	if rr.Code != http.StatusOK || string(body) != "the app" || rr.Header().Get("Content-Type") != "application/vnd.android.package-archive" {
		t.Errorf("the APK: %d %q %v", rr.Code, body, rr.Header())
	}
	// Only APKs of the folder are served.
	for _, path := range []string{"/app/latest.json", "/app/..%2Flatest.json", "/app/nothing.apk"} {
		if rr := c.get(path); rr.Code != http.StatusNotFound {
			t.Errorf("%s: %d", path, rr.Code)
		}
	}
}
