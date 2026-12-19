package cafe_test

import (
	"bytes"
	"image"
	"image/png"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"goomcafe.et/server/internal/audit"
	"goomcafe.et/server/internal/cafe"
	"goomcafe.et/server/internal/platform/access"
	"goomcafe.et/server/internal/platform/access/accesstest"
	"goomcafe.et/server/internal/platform/actor"
	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/photos"
)

// picture is a small PNG.
func picture(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, image.NewGray(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// send calls the cafe's routes with the photo store, as who; body is a
// picture, or nil.
func (w *world) send(store *photos.Store, who *actor.Actor, method, path string, body []byte) answer {
	w.t.Helper()
	root := httpx.NewRouter()
	cafe.RegisterWith(access.NewRouter(root.Group("/api/v1"), accesstest.As(who)), w.db, audit.New(nil), nil, store, nil)
	req := httptest.NewRequest(method, "/api/v1"+path, bytes.NewReader(body))
	if body != nil {
		req.Header.Set("Content-Type", "image/png")
	}
	rr := httptest.NewRecorder()
	root.ServeHTTP(rr, req)
	return answer{rr.Code, rr.Body.Bytes()}
}

func (w *world) lastAction() string {
	w.t.Helper()
	var action string
	if err := w.db.QueryRow(ctx(w.t), `SELECT action FROM audit_log ORDER BY seq DESC LIMIT 1`).Scan(&action); err != nil {
		w.t.Fatal(err)
	}
	return action
}

// The website's handoff of 16 December 2026, B2: one logo for the whole
// cafe, set by the owner or any manager.
func TestTheCafesLogo(t *testing.T) {
	w := newWorld(t)
	store, err := photos.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var c cafe.Cafe
	w.do(w.waiter, "GET", "/cafe", nil).decode(t, &c)
	if c.LogoURL != nil {
		t.Fatalf("a new cafe's logo: %v", *c.LogoURL)
	}

	a := w.send(store, w.manager, "PUT", "/cafe/logo", picture(t))
	if a.status != 200 {
		t.Fatalf("a manager sets the logo: %d %s", a.status, a.body)
	}
	a.decode(t, &c)
	if c.LogoURL == nil || !strings.HasPrefix(*c.LogoURL, "/photos/") || w.lastAction() != "cafe.logo_set" {
		t.Errorf("the cafe after: %+v", c)
	}
	var read cafe.Cafe
	w.do(w.waiter, "GET", "/cafe", nil).decode(t, &read)
	if read.LogoURL == nil || *read.LogoURL != *c.LogoURL {
		t.Errorf("read back: %v", read.LogoURL)
	}

	if a := w.send(store, w.owner, "PUT", "/cafe/logo", []byte("not a picture")); a.status != 422 || a.code() != cafe.CodePhotoNotAllowed {
		t.Errorf("not a picture: %d %s", a.status, a.body)
	}
	if a := w.send(store, w.waiter, "PUT", "/cafe/logo", picture(t)); a.status != 403 {
		t.Errorf("a waiter: %d", a.status)
	}
	if a := w.send(store, w.waiter, "DELETE", "/cafe/logo", nil); a.status != 403 {
		t.Errorf("a waiter removes it: %d", a.status)
	}

	w.send(store, w.owner, "DELETE", "/cafe/logo", nil).decode(t, &c)
	if c.LogoURL != nil || w.lastAction() != "cafe.logo_removed" {
		t.Errorf("after removing it: %+v", c)
	}
}

// C4: each branch's own cover, set by its manager or the owner, and its
// name in Amharic, set by the owner.
func TestABranchsCoverAndAmharicName(t *testing.T) {
	w := newWorld(t)
	store, err := photos.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bole := "/branches/" + w.bole.String()

	var b cafe.Branch
	a := w.send(store, w.manager, "PUT", bole+"/cover", picture(t))
	if a.status != 200 {
		t.Fatalf("Bole's manager sets its cover: %d %s", a.status, a.body)
	}
	a.decode(t, &b)
	if b.CoverURL == nil || !strings.HasPrefix(*b.CoverURL, "/photos/") || w.lastAction() != "branch.cover_set" {
		t.Errorf("Bole after: %+v", b)
	}
	if a := w.send(store, w.manager, "PUT", "/branches/"+w.piassa.String()+"/cover", picture(t)); a.status != 404 {
		t.Errorf("another branch's cover: %d", a.status)
	}
	if a := w.send(store, w.owner, "PUT", "/branches/"+uuid.NewString()+"/cover", picture(t)); a.status != 404 {
		t.Errorf("no such branch: %d", a.status)
	}
	if a := w.send(store, w.waiter, "DELETE", bole+"/cover", nil); a.status != 403 {
		t.Errorf("a waiter: %d", a.status)
	}
	w.send(store, w.owner, "DELETE", bole+"/cover", nil).decode(t, &b)
	if b.CoverURL != nil || w.lastAction() != "branch.cover_removed" {
		t.Errorf("after removing it: %+v", b)
	}

	w.do(w.owner, "PATCH", bole, map[string]any{"name_am": "ቦሌ"}).decode(t, &b)
	if b.NameAm == nil || *b.NameAm != "ቦሌ" || b.Name != "Bole" {
		t.Errorf("with its Amharic name: %+v", b)
	}
	// Blank, as null, clears it (as a dish's Amharic name).
	w.do(w.owner, "PATCH", bole, map[string]any{"name_am": "  "}).decode(t, &b)
	if b.NameAm != nil {
		t.Errorf("a blank Amharic name: %+v", b)
	}
	if a := w.do(w.manager, "PATCH", bole, map[string]any{"name_am": "ቦሌ"}); a.status != 403 {
		t.Errorf("a manager names the branch: %d", a.status)
	}
}
