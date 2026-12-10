package valid_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/valid"
)

func problems(t *testing.T, err error) map[string]string {
	t.Helper()
	if err == nil {
		return nil
	}
	var e *apierr.Error
	if !errors.As(err, &e) || e.Code != apierr.CodeValidationFailed || e.Status != 422 {
		t.Fatalf("err = %v, want validation_failed", err)
	}
	out := map[string]string{}
	for _, f := range e.Fields {
		out[f.Field] = f.Code
	}
	return out
}

func TestNothingWrongIsNoError(t *testing.T) {
	var v valid.Fields
	if got := v.Name("name", "  Bole  "); got != "Bole" {
		t.Errorf("Name = %q, want the spaces at the ends cut", got)
	}
	if got := v.Text("address", " ", valid.AddressMax); got != "" {
		t.Errorf("Text = %q", got)
	}
	v.Match("pin", "0482", valid.PIN, "4 digits")
	v.Match("code", "W12", valid.LoginCode, "2 to 12 letters or digits")
	v.Range("vat_rate_bp", 1500, 0, 10000)
	if err := v.Err(); err != nil {
		t.Errorf("Err = %v", err)
	}
}

func TestEveryProblemIsReportedAtOnce(t *testing.T) {
	var v valid.Fields
	v.Name("name", "   ")
	v.Name("other_name", strings.Repeat("ቡ", valid.NameMax+1))
	v.Text("address", strings.Repeat("a", valid.AddressMax+1), valid.AddressMax)
	v.Match("pin", "48211", valid.PIN, "4 digits")
	v.Match("code", "W-12", valid.LoginCode, "2 to 12 letters or digits")
	v.Range("vat_rate_bp", 10001, 0, 10000)

	want := map[string]string{
		"name":        "required",
		"other_name":  "too_long",
		"address":     "too_long",
		"pin":         "invalid",
		"code":        "invalid",
		"vat_rate_bp": "out_of_range",
	}
	if got := problems(t, v.Err()); !reflect.DeepEqual(got, want) {
		t.Errorf("problems = %v, want %v", got, want)
	}
}

// The limits count characters, not bytes: an Amharic name of 80 letters is
// 240 bytes, and allowed.
func TestLimitsCountCharacters(t *testing.T) {
	var v valid.Fields
	v.Name("name", strings.Repeat("ቡ", valid.NameMax))
	if err := v.Err(); err != nil {
		t.Errorf("80 Amharic letters: %v", err)
	}
}

func TestPatterns(t *testing.T) {
	for pin, ok := range map[string]bool{"0000": true, "4821": true, "482": false, "48211": false, "48a1": false, "": false, "٤٨٢١": false} {
		if valid.PIN.MatchString(pin) != ok {
			t.Errorf("PIN %q: %v, want %v", pin, !ok, ok)
		}
	}
	for code, ok := range map[string]bool{"W1": true, "1042": true, "abcDEF123456": true, "W": false, "abcDEF1234567": false, "W 1": false, "ዳዊት": false} {
		if valid.LoginCode.MatchString(code) != ok {
			t.Errorf("code %q: %v, want %v", code, !ok, ok)
		}
	}
}
