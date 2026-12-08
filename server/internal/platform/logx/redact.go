package logx

import (
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"unicode"
)

// Redacted replaces every value that must not reach the log.
const Redacted = "[redacted]"

// sensitiveKeys are attribute keys whose value is always redacted.
var sensitiveKeys = map[string]bool{
	// People.
	"name": true, "payer": true, "phone": true, "email": true,
	// Receipts.
	"ref": true, "reference": true, "receipt": true,
	// Credentials and secrets.
	"pin": true, "password": true, "secret": true, "token": true, "key": true,
	"authorization": true, "cookie": true, "otp": true,
	// Codes that open something: a table, a phone join, a guest's visit, a login.
	"sticker_code": true, "join_code": true, "device_code": true, "login_code": true,
	// Whole payloads. Log the fields you need, by ID.
	"body": true, "query": true,
}

// sensitiveSuffixes redact families of keys: payer_name, query_ref, buzz_key…
var sensitiveSuffixes = []string{
	"_name", "_phone", "_email",
	"_ref", "_reference", "_receipt",
	"_pin", "_password", "_secret", "_token", "_key", "_cookie",
}

// IsSensitiveKey reports whether the value logged under key is redacted.
// Keys are compared in snake_case, so payerName, payer-name and payer_name
// are the same key.
func IsSensitiveKey(key string) bool {
	k := snake(key)
	if sensitiveKeys[k] {
		return true
	}
	for _, s := range sensitiveSuffixes {
		if strings.HasSuffix(k, s) {
			return true
		}
	}
	return false
}

// snake turns payerName, Payer-Name and payer.name into payer_name.
func snake(key string) string {
	var b strings.Builder
	b.Grow(len(key) + 4)
	var prev rune
	for i, r := range key {
		switch {
		case r == '-' || r == '.' || r == ' ':
			r = '_'
		case unicode.IsUpper(r):
			if i > 0 && (unicode.IsLower(prev) || unicode.IsDigit(prev)) {
				b.WriteByte('_')
			}
			r = unicode.ToLower(r)
		}
		b.WriteRune(r)
		prev = r
	}
	return b.String()
}

// replaceAttr is called by the handler for every attribute, including the
// ones inside groups.
func replaceAttr(groups []string, a slog.Attr) slog.Attr {
	if len(groups) == 0 && a.Key == slog.TimeKey && a.Value.Kind() == slog.KindTime {
		a.Value = slog.TimeValue(a.Value.Time().UTC())
		return a
	}
	if IsSensitiveKey(a.Key) {
		a.Value = slog.StringValue(Redacted)
		return a
	}
	if a.Value.Kind() == slog.KindAny && !safeToPrint(a.Value.Any()) {
		a.Value = slog.StringValue(fmt.Sprintf("[not logged: %T]", a.Value.Any()))
	}
	return a
}

// safeToPrint decides which values of no fixed kind may be printed as they
// are. Errors, values that format themselves and lists of plain values may.
// Structs, maps and pointers may not: they would print every field, payer
// names included. A type that should be logged implements slog.LogValuer and
// chooses its safe fields; the handler resolves it before this is called.
func safeToPrint(v any) bool {
	switch v.(type) {
	case nil, error, fmt.Stringer:
		return true
	}
	t := reflect.TypeOf(v)
	if t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Bool, reflect.String,
		reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return true
	}
	return false
}
