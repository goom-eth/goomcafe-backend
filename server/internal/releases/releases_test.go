package releases_test

import (
	"bytes"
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
	return newCafeWith(t, releases.Channel{})
}

// newCafeWith is a cafe whose settings name a post in its Telegram channel.
func newCafeWith(t *testing.T, ch releases.Channel) *cafe {
	c := &cafe{t: t, data: t.TempDir(), root: httpx.NewRouter()}
	f := releases.New(c.data, server, slog.New(slog.DiscardHandler)).WithChannel(ch)
	f.Register(access.NewRouter(c.root.Group("/api/v1"), accesstest.As(nil)), c.root)
	return c
}

// latestIs wants GET /app/latest to answer want.
func (c *cafe) latestIs(what string, want releases.Release) {
	c.t.Helper()
	rr := c.get("/api/v1/app/latest")
	var got releases.Release
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || rr.Code != http.StatusOK {
		c.t.Fatalf("%s: %d %s", what, rr.Code, rr.Body)
	}
	if got != want {
		c.t.Errorf("%s:\n got %+v\nwant %+v", what, got, want)
	}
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
	// No channel post: the answer has no channel_url at all.
	if rr := c.get("/api/v1/app/latest"); bytes.Contains(rr.Body.Bytes(), []byte("channel_url")) {
		t.Errorf("with no post, the answer names a channel: %s", rr.Body)
	}
}

// A build posted in the cafe's Telegram channel: offered alone, or beside the
// server's own APK of the same build; the newer build always wins.
func TestTheAppInTheChannel(t *testing.T) {
	post := "https://t.me/goomcafe_entoto/12"
	download := server + "/app/" + apk

	// The channel alone, on a server with no folder (Railway): only the post.
	c := newCafeWith(t, releases.Channel{Version: "1.1.0", Build: 4, Notes: "Pay from the table", URL: post})
	c.latestIs("the channel alone", releases.Release{Version: "1.1.0", Build: 4, ChannelURL: post, Notes: "Pay from the table"})
	if rr := c.get("/api/v1/app/latest"); bytes.Contains(rr.Body.Bytes(), []byte("download_url")) {
		t.Errorf("with no APK, the answer names a download: %s", rr.Body)
	}

	// The same build in the folder too: both ways to get it, the channel's
	// notes first.
	c.put(apk, "the app")
	c.put(releases.Latest, latest(nil))
	c.latestIs("the same build in both", releases.Release{Version: "1.1.0", Build: 4, DownloadURL: download, ChannelURL: post, Notes: "Pay from the table"})

	// The same build, a post with no notes: the folder's notes.
	c = newCafeWith(t, releases.Channel{Version: "1.1.0", Build: 4, URL: post})
	c.put(apk, "the app")
	c.put(releases.Latest, latest(nil))
	c.latestIs("the same build, no notes in the post", releases.Release{Version: "1.1.0", Build: 4, DownloadURL: download, ChannelURL: post, Notes: "Pay together"})

	// A newer post than the folder's APK: the post alone, never the older APK.
	c = newCafeWith(t, releases.Channel{Version: "1.2.0", Build: 5, URL: post})
	c.put(apk, "the app")
	c.put(releases.Latest, latest(nil))
	c.latestIs("a newer post", releases.Release{Version: "1.2.0", Build: 5, ChannelURL: post})

	// A newer APK than the post: the APK alone.
	c = newCafeWith(t, releases.Channel{Version: "1.0.0", Build: 3, URL: post})
	c.put(apk, "the app")
	c.put(releases.Latest, latest(nil))
	c.latestIs("a newer APK", releases.Release{Version: "1.1.0", Build: 4, DownloadURL: download, Notes: "Pay together"})
}
