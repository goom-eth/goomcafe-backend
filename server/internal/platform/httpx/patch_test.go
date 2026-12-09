package httpx

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"goomcafe.et/server/internal/platform/apierr"
)

type itemPatch struct {
	Name   Optional[string] `json:"name"`
	Price  Optional[int64]  `json:"price_cents"`
	NameAm Nullable[string] `json:"name_am"`
}

func decodePatch(t *testing.T, body string) (itemPatch, error) {
	t.Helper()
	r := httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	var p itemPatch
	err := DecodePatch(httptest.NewRecorder(), r, &p)
	return p, err
}

func TestDecodePatchTellsLeftOutFromNullFromAValue(t *testing.T) {
	p, err := decodePatch(t, `{"price_cents": 5000, "name_am": null}`)
	if err != nil {
		t.Fatal(err)
	}
	if p.Name.Set {
		t.Error("name was left out, but is Set")
	}
	if !p.Price.Set || p.Price.Value != 5000 {
		t.Errorf("price = %+v, want 5000", p.Price)
	}
	if !p.NameAm.Set || !p.NameAm.Null || p.NameAm.Ptr() != nil {
		t.Errorf("name_am = %+v, want sent as null", p.NameAm)
	}

	p, err = decodePatch(t, `{"name": "  Macchiato ", "name_am": "ማኪያቶ"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Name.Set || p.Name.Value != "  Macchiato " {
		t.Errorf("name = %+v; DecodePatch must not change values", p.Name)
	}
	if got := p.NameAm.Ptr(); got == nil || *got != "ማኪያቶ" {
		t.Errorf("name_am = %v", got)
	}
}

func TestDecodePatchRefusesWhatTheContractRefuses(t *testing.T) {
	for _, c := range []struct {
		name   string
		body   string
		code   apierr.Code
		fields []string
	}{
		{"nothing to change", `{}`, apierr.CodeValidationFailed, []string{""}},
		{"null where null is not allowed", `{"name": null, "price_cents": null}`, apierr.CodeValidationFailed, []string{"name", "price_cents"}},
		{"the wrong type", `{"price_cents": "50"}`, apierr.CodeInvalidJSON, nil},
		{"an unknown field", `{"prize_cents": 50}`, apierr.CodeInvalidJSON, nil},
	} {
		_, err := decodePatch(t, c.body)
		var e *apierr.Error
		if !errors.As(err, &e) || e.Code != c.code {
			t.Errorf("%s: err = %v, want %s", c.name, err, c.code)
			continue
		}
		var fields []string
		for _, f := range e.Fields {
			fields = append(fields, f.Field)
		}
		if !reflect.DeepEqual(fields, c.fields) {
			t.Errorf("%s: fields %v, want %v", c.name, fields, c.fields)
		}
	}
}

func TestDecodePatchNeedsPatchFields(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("a struct with a plain field: no panic")
		}
	}()
	r := httptest.NewRequest(http.MethodPatch, "/", strings.NewReader(`{"name":"x"}`))
	r.Header.Set("Content-Type", "application/json")
	var plain struct {
		Name string `json:"name"`
	}
	_ = DecodePatch(httptest.NewRecorder(), r, &plain)
}
