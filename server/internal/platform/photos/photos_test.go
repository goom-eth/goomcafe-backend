package photos_test

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"testing"

	"goomcafe.et/server/internal/platform/httpx"
	"goomcafe.et/server/internal/platform/photos"
)

func picture() image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 40, 30))
	for x := range 40 {
		img.Set(x, x%30, color.RGBA{R: 200, G: 120, B: 40, A: 255})
	}
	return img
}

func pngBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := png.Encode(&buf, picture()); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func jpegBytes(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, picture(), nil); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// webpBytes is a 1×1 lossless WebP picture: Go has no WebP encoder.
func webpBytes(t *testing.T) []byte {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString("UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA==")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// huge is a real PNG whose header claims width × height pixels, with a
// correct checksum, so that only its size is wrong.
func huge(t *testing.T, width, height uint32) []byte {
	t.Helper()
	b := pngBytes(t)
	// The signature (8 bytes), then the IHDR chunk: length, type, data, CRC.
	binary.BigEndian.PutUint32(b[16:20], width)
	binary.BigEndian.PutUint32(b[20:24], height)
	binary.BigEndian.PutUint32(b[29:33], crc32.ChecksumIEEE(b[12:29]))
	return b
}

func TestCheck(t *testing.T) {
	for name, tc := range map[string]struct {
		body []byte
		ext  string
	}{
		"jpeg": {jpegBytes(t), ".jpg"},
		"png":  {pngBytes(t), ".png"},
		"webp": {webpBytes(t), ".webp"},
	} {
		if ext, err := photos.Check(tc.body); err != nil || ext != tc.ext {
			t.Errorf("%s: %q, %v; want %q", name, ext, err, tc.ext)
		}
	}

	var gifBuf bytes.Buffer
	if err := gif.Encode(&gifBuf, picture(), nil); err != nil {
		t.Fatal(err)
	}
	jpg := jpegBytes(t)
	for name, body := range map[string][]byte{
		"nothing":           nil,
		"text":              []byte("a menu, not a picture"),
		"a gif":             gifBuf.Bytes(),
		"half a jpeg":       jpg[:len(jpg)/2],
		"a png named jpeg":  append([]byte{0xff, 0xd8, 0xff}, pngBytes(t)...),
		"too many pixels":   huge(t, 6000, 5000),
		"no pixels":         huge(t, 0, 30),
		"a png with no end": pngBytes(t)[:60],
	} {
		if _, err := photos.Check(body); !errors.Is(err, photos.ErrNotAllowed) {
			t.Errorf("%s: err = %v, want ErrNotAllowed", name, err)
		}
	}
}

func open(t *testing.T) (*photos.Store, string) {
	t.Helper()
	dir := t.TempDir()
	store, err := photos.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	return store, filepath.Join(dir, "photos")
}

func files(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

func TestSaveAndDiscard(t *testing.T) {
	store, dir := open(t)
	body := pngBytes(t)
	first, err := store.Save(body)
	if err != nil {
		t.Fatal(err)
	}
	second, err := store.Save(body)
	if err != nil {
		t.Fatal(err)
	}
	shape := regexp.MustCompile(`^[a-z2-7]{26}\.png$`)
	if !shape.MatchString(first) || first == second {
		t.Errorf("names %q and %q: want two random ones", first, second)
	}
	kept, err := os.ReadFile(filepath.Join(dir, first))
	if err != nil || !bytes.Equal(kept, body) {
		t.Errorf("the file is not kept as it was sent: %v", err)
	}
	if _, err := store.Save([]byte("not a picture")); !errors.Is(err, photos.ErrNotAllowed) {
		t.Errorf("err = %v, want ErrNotAllowed", err)
	}

	// Nothing but the two photos is left: no half-written file.
	if got := files(t, dir); len(got) != 2 {
		t.Errorf("the folder holds %v", got)
	}
	store.Discard(first)
	store.Discard("../" + second) // not a name the store gives
	if got := files(t, dir); len(got) != 1 || got[0] != second {
		t.Errorf("after discarding: %v", got)
	}
}

func TestOpenNeedsAFolder(t *testing.T) {
	file := filepath.Join(t.TempDir(), "a-file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := photos.Open(file); err == nil {
		t.Error("a file where the folder should be: want an error")
	}
}

func TestServe(t *testing.T) {
	store, _ := open(t)
	root := httpx.NewRouter()
	store.Register(root)
	body := jpegBytes(t)
	name, err := store.Save(body)
	if err != nil {
		t.Fatal(err)
	}

	get := func(path string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		root.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, path, nil))
		return rr
	}
	rr := get("/photos/" + name)
	if rr.Code != 200 || !bytes.Equal(rr.Body.Bytes(), body) {
		t.Fatalf("GET: %d, %d bytes", rr.Code, rr.Body.Len())
	}
	if ct, cc := rr.Header().Get("Content-Type"), rr.Header().Get("Cache-Control"); ct != "image/jpeg" || cc != "public, max-age=31536000, immutable" {
		t.Errorf("headers: %q %q", ct, cc)
	}
	for _, path := range []string{
		"/photos/abcdefghijklmnopqrstuvwxyz.jpg", // the right shape, no such file
		"/photos/" + name[:26] + ".gif",
		"/photos/..%2f..%2fgo.mod",
		"/photos/README",
	} {
		if rr := get(path); rr.Code != 404 {
			t.Errorf("%s: %d, want 404", path, rr.Code)
		}
	}
}
