package apierr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestBodyShape(t *testing.T) {
	e := Validation(Field{Field: "pin", Code: "too_short", Message: "PIN must be 4 digits."})
	got, err := json.Marshal(e.Body("req123"))
	if err != nil {
		t.Fatal(err)
	}
	want := `{"error":{"code":"validation_failed","message":"Some fields are not valid.","request_id":"req123",` +
		`"fields":[{"field":"pin","code":"too_short","message":"PIN must be 4 digits."}]}}`
	if string(got) != want {
		t.Errorf("body =\n%s\nwant\n%s", got, want)
	}
}

func TestBodyOmitsWhatIsEmpty(t *testing.T) {
	got, _ := json.Marshal(NotFound("No such table.").Body(""))
	want := `{"error":{"code":"not_found","message":"No such table."}}`
	if string(got) != want {
		t.Errorf("body = %s, want %s", got, want)
	}
}

func TestDetails(t *testing.T) {
	e := Conflict("receipt_already_used", "This receipt has already paid a table.").
		WithDetails(map[string]any{"table": "7"})
	got, _ := json.Marshal(e.Body(""))
	if !strings.Contains(string(got), `"details":{"table":"7"}`) {
		t.Errorf("body = %s, want the details in it", got)
	}
	if e.Status != http.StatusConflict || e.Code != "receipt_already_used" {
		t.Errorf("status %d code %s", e.Status, e.Code)
	}
	if Conflict("", "x").Code != CodeConflict {
		t.Error("an empty conflict code should become conflict")
	}
}

func TestStatuses(t *testing.T) {
	cases := []struct {
		err    *Error
		status int
		code   Code
	}{
		{BadRequest("x"), 400, CodeBadRequest},
		{InvalidJSON("x"), 400, CodeInvalidJSON},
		{Unauthorized("x"), 401, CodeUnauthorized},
		{Forbidden("x"), 403, CodeForbidden},
		{NotFound("x"), 404, CodeNotFound},
		{MethodNotAllowed("GET"), 405, CodeMethodNotAllowed},
		{Conflict("", "x"), 409, CodeConflict},
		{BodyTooLarge(10), 413, CodeBodyTooLarge},
		{UnsupportedMediaType(), 415, CodeUnsupportedMediaType},
		{Validation(), 422, CodeValidationFailed},
		{RateLimited(0), 429, CodeRateLimited},
		{Internal(nil), 500, CodeInternal},
		{Unavailable("x"), 503, CodeUnavailable},
		{Timeout(), 503, CodeTimeout},
	}
	for _, c := range cases {
		if c.err.Status != c.status || c.err.Code != c.code {
			t.Errorf("%s: status %d code %s, want %d %s", c.code, c.err.Status, c.err.Code, c.status, c.code)
		}
	}
}

func TestHeaders(t *testing.T) {
	if got := MethodNotAllowed("GET, HEAD").Header.Get("Allow"); got != "GET, HEAD" {
		t.Errorf("Allow = %q", got)
	}
	if got := RateLimited(1500 * time.Millisecond).Header.Get("Retry-After"); got != "2" {
		t.Errorf("Retry-After = %q, want 2 (rounded up)", got)
	}
	if RateLimited(0).Header != nil {
		t.Error("no Retry-After expected without a duration")
	}
}

func TestFrom(t *testing.T) {
	cause := errors.New("pq: connection refused to 10.0.0.5")

	t.Run("an Error in the chain is used", func(t *testing.T) {
		wrapped := fmt.Errorf("load table: %w", NotFound("No such table."))
		if got := From(wrapped); got.Code != CodeNotFound {
			t.Errorf("code = %s", got.Code)
		}
	})
	t.Run("anything else is internal and keeps the cause out of the body", func(t *testing.T) {
		got := From(cause)
		if got.Status != 500 || got.Code != CodeInternal || !errors.Is(got, cause) {
			t.Errorf("got %v", got)
		}
		body, _ := json.Marshal(got.Body("r"))
		if strings.Contains(string(body), "10.0.0.5") || strings.Contains(string(body), "refused") {
			t.Errorf("the body leaks the cause: %s", body)
		}
	})
	t.Run("a deadline is a timeout", func(t *testing.T) {
		got := From(fmt.Errorf("query: %w", context.DeadlineExceeded))
		if got.Status != 503 || got.Code != CodeTimeout {
			t.Errorf("got %d %s", got.Status, got.Code)
		}
	})
	t.Run("a cancelled request is client_closed", func(t *testing.T) {
		got := From(context.Canceled)
		if got.Status != StatusClientClosed || got.Code != CodeClientClosed {
			t.Errorf("got %d %s", got.Status, got.Code)
		}
	})
}

func TestWithReturnsCopies(t *testing.T) {
	base := NotFound("x")
	_ = base.WithCause(errors.New("c"))
	_ = base.WithFields(Field{Field: "f"})
	_ = base.WithHeader("K", "v")
	_ = base.WithDetails(map[string]any{"a": 1})
	if base.Cause() != nil || base.Fields != nil || base.Header != nil || base.Details != nil {
		t.Errorf("the original was changed: %+v", base)
	}

	a := base.WithHeader("A", "1")
	b := a.WithHeader("B", "2")
	if a.Header.Get("B") != "" || b.Header.Get("A") != "1" {
		t.Error("headers are shared between copies")
	}
}

func TestErrorText(t *testing.T) {
	e := Internal(errors.New("disk full"))
	if got := e.Error(); !strings.Contains(got, "internal_error") || !strings.Contains(got, "disk full") {
		t.Errorf("Error() = %q, want the code and the cause for the log", got)
	}
}
