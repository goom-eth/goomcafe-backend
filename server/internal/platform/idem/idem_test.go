package idem_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/idem"
)

func TestKey(t *testing.T) {
	for key, ok := range map[string]bool{"": true, "a1b2": true, strings.Repeat("k", 81): true, strings.Repeat("ቀ", 1024): true, strings.Repeat("k", 1025): false} {
		r := httptest.NewRequest("POST", "/", nil)
		if key != "" {
			r.Header.Set(idem.Header, key)
		}
		got, err := idem.Key(r)
		var e *apierr.Error
		switch {
		case ok && (err != nil || got != key):
			t.Errorf("%d characters: %q, %v", len([]rune(key)), got, err)
		case !ok && (!errors.As(err, &e) || e.Status != http.StatusBadRequest || e.Code != apierr.CodeBadRequest):
			t.Errorf("%d characters: %v", len([]rune(key)), err)
		}
	}
}

func TestID(t *testing.T) {
	dawit, abel := uuid.New(), uuid.New()
	if idem.ID(dawit, "k1") != idem.ID(dawit, "k1") {
		t.Error("the same key of the same person gives another ID")
	}
	if idem.ID(dawit, "k1") == idem.ID(dawit, "k2") || idem.ID(dawit, "k1") == idem.ID(abel, "k1") {
		t.Error("two actions share an ID")
	}
}
