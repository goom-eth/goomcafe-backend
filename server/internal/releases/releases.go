// Package releases gives the waiters' phones the waiter app's updates. The
// app is built once per cafe (the app's tool/build_cafe.ps1), and the newest
// build reaches the server in one of two ways, or both:
//
//   - goomcafe-app, on the cafe's server, puts what the build makes in the
//     data folder's "app" folder: the APK, and latest.json, which says its
//     version and build. The server serves the APK at /app/<file>.
//   - The APK is posted in the cafe's Telegram channel, and the settings
//     (APP_VERSION, APP_BUILD, APP_NOTES, APP_CHANNEL_URL) name that post
//     (WithChannel). This suits a server with no folder to put an APK in.
//
// GET /app/latest answers the newer of the two: with download_url when the
// server holds its APK, with channel_url when the channel has it, with both
// when both have the same build. These are the only two places the waiter
// app takes an update from.
package releases

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/httpx"
)

// Latest is the name of the file that describes the newest app.
const Latest = "latest.json"

// apkName is an APK's file name, as the build names it:
// goomcafe-<host>-<version>+<build>.apk.
var apkName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.+_-]{0,199}\.apk$`)

// Release matches the WaiterAppRelease schema. It has a download_url, a
// channel_url, or both.
type Release struct {
	Version     string `json:"version"`
	Build       int    `json:"build"`
	DownloadURL string `json:"download_url,omitempty"`
	ChannelURL  string `json:"channel_url,omitempty"`
	Notes       string `json:"notes,omitempty"`
}

// Channel is a build posted in the cafe's Telegram channel, as the settings
// name it. config checks it: URL is a Telegram link, Build at least 1.
type Channel struct {
	Version string
	Build   int
	Notes   string
	URL     string
}

// Folder is the data folder's "app" folder, and the channel's build.
type Folder struct {
	dir       string
	publicURL string
	log       *slog.Logger
	channel   Channel
}

// WithChannel adds the build posted in the cafe's Telegram channel. A
// channel with no URL is none.
func (f *Folder) WithChannel(c Channel) *Folder {
	f.channel = c
	return f
}

// New returns the folder dataDir/app of a server whose own address is
// publicURL. The folder need not exist: until goomcafe-update puts an app
// there, there is none to give.
func New(dataDir, publicURL string, log *slog.Logger) *Folder {
	return &Folder{dir: filepath.Join(dataDir, "app"), publicURL: publicURL, log: log}
}

// Register adds GET /app/latest to the API, and the APK's own address.
func (f *Folder) Register(api *access.Router, root *httpx.Router) {
	api.Get(access.Public, "/app/latest", f.latest)
	root.Get("/app/{name}", f.apk)
}

// read reads latest.json. It answers nil when there is no app to give:
// none yet, or one that latest.json does not describe as the build makes
// it, which is logged for whoever installed it.
func (f *Folder) read() (*Release, error) {
	b, err := os.ReadFile(filepath.Join(f.dir, Latest))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var r Release
	if err := json.Unmarshal(b, &r); err != nil {
		f.log.Error("releases: latest.json cannot be read: no app is offered", slog.String("error", err.Error()))
		return nil, nil
	}
	if problem := f.check(r); problem != "" {
		f.log.Error("releases: latest.json is not as the build makes it: no app is offered", slog.String("problem", problem))
		return nil, nil
	}
	return &r, nil
}

// check says what is wrong with a release, or "" when nothing is: it has a
// version and a build, and its download is an APK of this folder, at this
// server's own address.
func (f *Folder) check(r Release) string {
	name, ok := strings.CutPrefix(r.DownloadURL, f.publicURL+"/app/")
	switch {
	case strings.TrimSpace(r.Version) == "" || r.Build < 1:
		return "no version, or no build"
	case !ok || !apkName.MatchString(name):
		return fmt.Sprintf("download_url is not an APK at %s/app/", f.publicURL)
	}
	if _, err := os.Stat(filepath.Join(f.dir, name)); err != nil {
		return "the APK of download_url is not in the folder"
	}
	return ""
}

// latest is GET /app/latest: the newest app, or 204 when there is none to
// give.
func (f *Folder) latest(w http.ResponseWriter, _ *http.Request) error {
	file, err := f.read()
	if err != nil {
		return err
	}
	r := newest(file, f.channel)
	if r == nil {
		return httpx.NoContent(w)
	}
	return httpx.JSON(w, http.StatusOK, r)
}

// newest is the newer of the folder's app and the channel's. The same build
// in both answers both ways to get it, with the channel's notes when it has
// any; an older one is left out, so a phone is never sent back.
func newest(file *Release, c Channel) *Release {
	if c.URL == "" {
		return file
	}
	posted := &Release{Version: c.Version, Build: c.Build, ChannelURL: c.URL, Notes: c.Notes}
	switch {
	case file == nil || c.Build > file.Build:
		return posted
	case file.Build > c.Build:
		return file
	}
	both := *file
	both.ChannelURL = c.URL
	if c.Notes != "" {
		both.Notes = c.Notes
	}
	return &both
}

// cacheFor is how long a phone may keep an APK: its file is named by its
// build, and never changes.
const cacheFor = 365 * 24 * time.Hour

// apk serves an APK of the folder.
func (f *Folder) apk(w http.ResponseWriter, r *http.Request) error {
	name := r.PathValue("name")
	if !apkName.MatchString(name) {
		return apierr.NotFound("There is no such app.")
	}
	file, err := os.Open(filepath.Join(f.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return apierr.NotFound("There is no such app.")
	}
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", "application/vnd.android.package-archive")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d, immutable", int(cacheFor.Seconds())))
	http.ServeContent(w, r, "", info.ModTime(), file)
	return nil
}
