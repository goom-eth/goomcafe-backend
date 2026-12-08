package apierr

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The error format is promised to the app and the pages in the API contract.
// This test fails when a general code is added here and not written there.
func TestGeneralCodesAreInTheContract(t *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "contract", "openapi.yaml")
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		t.Skip("contract/openapi.yaml is not next to server/ (the server was checked out alone)")
	}
	if err != nil {
		t.Fatal(err)
	}
	contract := string(raw)

	codes := []Code{
		CodeBadRequest, CodeInvalidJSON, CodeValidationFailed, CodeUnauthorized, CodeForbidden,
		CodeNotFound, CodeMethodNotAllowed, CodeConflict, CodeBodyTooLarge, CodeUnsupportedMediaType,
		CodeRateLimited, CodeInternal, CodeUnavailable, CodeTimeout,
	}
	for _, code := range codes {
		if !strings.Contains(contract, "`"+string(code)+"`") {
			t.Errorf("contract/openapi.yaml does not list the code %q", code)
		}
	}

	for _, name := range []string{"ErrorResponse:", "ApiError:", "FieldError:", "request_id:", "fields:", "details:"} {
		if !strings.Contains(contract, name) {
			t.Errorf("contract/openapi.yaml does not describe %s", strings.TrimSuffix(name, ":"))
		}
	}
}
