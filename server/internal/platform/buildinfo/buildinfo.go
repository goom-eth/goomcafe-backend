// Package buildinfo carries the version details stamped into the binary when
// it is built.
package buildinfo

import "runtime/debug"

// Service is the name this program reports in logs and in /api/v1/meta.
const Service = "goomcafe-server"

// Set at build time, for example:
//
//	go build -ldflags "-X goomcafe.et/server/internal/platform/buildinfo.Version=1.4.0"
//
// Commit and Date fall back to what the Go toolchain records from git.
var (
	Version = "dev"
	Commit  = ""
	Date    = ""
)

// Info describes the running build.
type Info struct {
	Service string
	Version string
	Commit  string
	Date    string
	Go      string
}

// Get returns the build details of the running program.
func Get() Info {
	info := Info{Service: Service, Version: Version, Commit: Commit, Date: Date}
	if bi, ok := debug.ReadBuildInfo(); ok {
		info.Go = bi.GoVersion
		for _, s := range bi.Settings {
			switch s.Key {
			case "vcs.revision":
				if info.Commit == "" {
					info.Commit = s.Value
				}
			case "vcs.time":
				if info.Date == "" {
					info.Date = s.Value
				}
			}
		}
	}
	if len(info.Commit) > 12 {
		info.Commit = info.Commit[:12]
	}
	if info.Commit == "" {
		info.Commit = "unknown"
	}
	if info.Date == "" {
		info.Date = "unknown"
	}
	return info
}
