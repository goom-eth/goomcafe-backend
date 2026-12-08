// Package logx builds the server's logger and enforces the logging rule:
//
//	Logs carry IDs. They never carry names, receipt references, phone
//	numbers, PINs, passwords, keys or tokens.
//
// The rule is enforced in three ways:
//
//   - attributes with a sensitive key are replaced by "[redacted]" (redact.go);
//   - structs and maps are not printed unless their type says exactly what is
//     safe to log, by implementing slog.LogValuer (redact.go);
//   - secrets held in memory use the Secret type, which never prints (secret.go).
//
// Free text is the one thing code cannot check: never build a log message or
// an error string out of a name or a receipt reference.
package logx

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
)

// Format is the output format of the log.
type Format string

const (
	// FormatText is easy to read in a terminal. The default in dev.
	FormatText Format = "text"
	// FormatJSON is one JSON object per line. The default on servers.
	FormatJSON Format = "json"
)

// ParseFormat reads a log format name.
func ParseFormat(s string) (Format, error) {
	switch f := Format(strings.ToLower(strings.TrimSpace(s))); f {
	case FormatText, FormatJSON:
		return f, nil
	}
	return "", fmt.Errorf("%q is not one of text, json", s)
}

// ParseLevel reads a log level name.
func ParseLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	}
	return 0, fmt.Errorf("%q is not one of debug, info, warn, error", s)
}

// Options configures New.
type Options struct {
	Level  slog.Leveler
	Format Format
}

// New returns a logger that writes to w and applies the logging rule to
// every attribute.
func New(w io.Writer, o Options) *slog.Logger {
	if o.Level == nil {
		o.Level = slog.LevelInfo
	}
	ho := &slog.HandlerOptions{Level: o.Level, ReplaceAttr: replaceAttr}
	if o.Format == FormatJSON {
		return slog.New(slog.NewJSONHandler(w, ho))
	}
	return slog.New(slog.NewTextHandler(w, ho))
}

type ctxKey struct{}

// WithContext returns a context that carries l.
func WithContext(ctx context.Context, l *slog.Logger) context.Context {
	return context.WithValue(ctx, ctxKey{}, l)
}

// From returns the logger carried by ctx. Inside a request it already has the
// request ID attached. Outside a request it is the default logger.
func From(ctx context.Context) *slog.Logger {
	if l, ok := ctx.Value(ctxKey{}).(*slog.Logger); ok {
		return l
	}
	return slog.Default()
}
