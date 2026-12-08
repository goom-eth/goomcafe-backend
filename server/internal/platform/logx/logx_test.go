package logx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// payment stands for any domain struct that holds things the log must not.
type payment struct {
	ID        string
	PayerName string
	Reference string
}

// safePayment says exactly what may be logged about itself.
type safePayment payment

func (p safePayment) LogValue() slog.Value {
	return slog.GroupValue(slog.String("id", p.ID))
}

const (
	payerName = "Abebe Kebede"
	reference = "FT24123ABCDE"
)

func logJSON(t *testing.T, args ...any) (line string, fields map[string]any) {
	t.Helper()
	var buf bytes.Buffer
	New(&buf, Options{Format: FormatJSON}).Info("payment checked", args...)
	line = buf.String()
	if err := json.Unmarshal(buf.Bytes(), &fields); err != nil {
		t.Fatalf("log line is not JSON: %v\n%s", err, line)
	}
	return line, fields
}

func TestSensitiveKeysAreRedacted(t *testing.T) {
	line, fields := logJSON(t,
		"payment_id", "pay_1",
		"payer_name", payerName,
		"reference", reference,
		"query_ref", reference,
		"pin", "4821",
		"hidden_key", "gv_live_abc",
		slog.Group("payment", slog.String("payerName", payerName), slog.String("id", "pay_1")),
	)

	for _, secret := range []string{payerName, reference, "4821", "gv_live_abc"} {
		if strings.Contains(line, secret) {
			t.Errorf("log line contains %q:\n%s", secret, line)
		}
	}
	if fields["payment_id"] != "pay_1" {
		t.Errorf("payment_id = %v, want it logged as it is", fields["payment_id"])
	}
	for _, key := range []string{"payer_name", "reference", "query_ref", "pin", "hidden_key"} {
		if fields[key] != Redacted {
			t.Errorf("%s = %v, want %q", key, fields[key], Redacted)
		}
	}
	group, _ := fields["payment"].(map[string]any)
	if group["payerName"] != Redacted || group["id"] != "pay_1" {
		t.Errorf("group = %v, want payerName redacted and id kept", group)
	}
}

func TestTextFormatIsRedactedToo(t *testing.T) {
	var buf bytes.Buffer
	New(&buf, Options{Format: FormatText}).Info("payment checked", "payer_name", payerName, "ocr_ref", reference)
	if line := buf.String(); strings.Contains(line, payerName) || strings.Contains(line, reference) {
		t.Errorf("log line leaks:\n%s", line)
	}
}

func TestKeyRules(t *testing.T) {
	sensitive := []string{
		"name", "Name", "payer_name", "payerName", "staff-name", "waiter.name",
		"ref", "reference", "query_ref", "ocr_ref", "receipt",
		"phone", "staff_phone", "email",
		"pin", "password", "token", "access_token", "secret", "key", "buzz_key", "hiddenKey",
		"authorization", "Authorization", "cookie",
		"sticker_code", "join_code", "device_code", "login_code",
		"body", "query",
	}
	for _, k := range sensitive {
		if !IsSensitiveKey(k) {
			t.Errorf("IsSensitiveKey(%q) = false, want true", k)
		}
	}
	safe := []string{
		"request_id", "staff_id", "branch_id", "table_id", "visit_id", "payment_id",
		"code", "error_code", "status", "route", "method", "role", "bank", "check",
		"amount_cents", "duration_ms", "count", "job", "err", "addr", "version", "variable",
	}
	for _, k := range safe {
		if IsSensitiveKey(k) {
			t.Errorf("IsSensitiveKey(%q) = true, want false", k)
		}
	}
}

func TestStructsAndMapsAreNotDumped(t *testing.T) {
	p := payment{ID: "pay_1", PayerName: payerName, Reference: reference}

	line, fields := logJSON(t,
		"payment", p,
		"pointer", &p,
		"extra", map[string]string{"who": payerName},
	)
	if strings.Contains(line, payerName) || strings.Contains(line, reference) {
		t.Fatalf("a struct or map was dumped into the log:\n%s", line)
	}
	if got, _ := fields["payment"].(string); !strings.Contains(got, "not logged") {
		t.Errorf("payment = %v, want a [not logged: …] marker", fields["payment"])
	}
}

func TestLogValuerChoosesWhatIsLogged(t *testing.T) {
	p := safePayment{ID: "pay_1", PayerName: payerName, Reference: reference}

	line, fields := logJSON(t, "payment", p)
	if strings.Contains(line, payerName) || strings.Contains(line, reference) {
		t.Fatalf("log line leaks:\n%s", line)
	}
	group, _ := fields["payment"].(map[string]any)
	if group["id"] != "pay_1" {
		t.Errorf("payment = %v, want {id: pay_1}", fields["payment"])
	}
}

func TestPlainValuesAreKept(t *testing.T) {
	_, fields := logJSON(t,
		"err", errors.New("connection refused"),
		"took", 1500*time.Millisecond,
		"ids", []string{"a", "b"},
		"counts", []int{1, 2},
		"when", time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC),
	)
	if fields["err"] != "connection refused" {
		t.Errorf("err = %v", fields["err"])
	}
	if ids, _ := fields["ids"].([]any); len(ids) != 2 {
		t.Errorf("ids = %v", fields["ids"])
	}
	if counts, _ := fields["counts"].([]any); len(counts) != 2 {
		t.Errorf("counts = %v", fields["counts"])
	}
	if fields["when"] != "2030-01-02T03:04:05Z" {
		t.Errorf("when = %v", fields["when"])
	}
}

func TestLogTimeIsUTC(t *testing.T) {
	_, fields := logJSON(t)
	ts, _ := fields["time"].(string)
	if !strings.HasSuffix(ts, "Z") {
		t.Errorf("time = %q, want UTC (ending in Z)", ts)
	}
}

func TestSecretNeverPrints(t *testing.T) {
	s := Secret("postgres://goom:hunter2@db/goomcafe")
	type holder struct {
		DB Secret `json:"db"`
	}

	printed := []string{
		fmt.Sprint(s),
		fmt.Sprintf("%s|%v|%q|%x|%+v|%#v", s, s, s, s, s, s),
		fmt.Sprintf("%v|%+v", holder{DB: s}, &holder{DB: s}),
	}
	b, err := json.Marshal(holder{DB: s})
	if err != nil {
		t.Fatal(err)
	}
	printed = append(printed, string(b))

	line, _ := logJSON(t, "database", s)
	printed = append(printed, line)

	for _, out := range printed {
		if strings.Contains(out, "hunter2") {
			t.Errorf("secret printed: %s", out)
		}
	}
	if s.Reveal() != "postgres://goom:hunter2@db/goomcafe" {
		t.Error("Reveal does not return the value")
	}
	if s.IsZero() || !Secret("").IsZero() {
		t.Error("IsZero is wrong")
	}
}

func TestParse(t *testing.T) {
	if l, err := ParseLevel(" Debug "); err != nil || l != slog.LevelDebug {
		t.Errorf("ParseLevel(Debug) = %v, %v", l, err)
	}
	if _, err := ParseLevel("verbose"); err == nil {
		t.Error("ParseLevel(verbose) should fail")
	}
	if f, err := ParseFormat("JSON"); err != nil || f != FormatJSON {
		t.Errorf("ParseFormat(JSON) = %v, %v", f, err)
	}
	if _, err := ParseFormat("xml"); err == nil {
		t.Error("ParseFormat(xml) should fail")
	}
}

func TestLevelFilters(t *testing.T) {
	var buf bytes.Buffer
	log := New(&buf, Options{Level: slog.LevelWarn, Format: FormatJSON})
	log.Info("quiet")
	log.Warn("loud")
	if out := buf.String(); strings.Contains(out, "quiet") || !strings.Contains(out, "loud") {
		t.Errorf("level filter is wrong:\n%s", out)
	}
}
