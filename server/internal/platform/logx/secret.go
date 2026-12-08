package logx

import "log/slog"

// Secret holds a value that must never be printed: a database password, the
// Goom Verify hidden key, the buzz key. Printing it, logging it or encoding
// it as JSON gives "[redacted]". Reveal is the only way to read it.
type Secret string

// Reveal returns the real value. Call it only where the secret is used.
func (s Secret) Reveal() string { return string(s) }

// IsZero reports whether no secret is set.
func (s Secret) IsZero() bool { return s == "" }

// LogValue implements slog.LogValuer.
func (Secret) LogValue() slog.Value { return slog.StringValue(Redacted) }

// String implements fmt.Stringer, which covers %s, %v, %q and %x.
func (Secret) String() string { return Redacted }

// GoString covers %#v.
func (Secret) GoString() string { return Redacted }

// MarshalText covers JSON and every other text encoding.
func (Secret) MarshalText() ([]byte, error) { return []byte(Redacted), nil }
