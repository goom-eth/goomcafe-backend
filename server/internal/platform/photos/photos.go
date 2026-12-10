// Package photos keeps the menu's photos on the server's disk, and serves
// them.
//
//	GET /photos/{name}   anyone   a photo, by the name the server gave it
//
// A photo is judged by its content, never by its file name or by the type
// the client claims: it must decode completely as a JPEG, PNG or WebP
// picture of at most MaxPixels (the contract, PUT /menu-items/{id}/photo).
// Anything else, a damaged picture included, is ErrNotAllowed.
//
// It is kept as it was sent, under a new random name, in the folder
// "photos" of the data folder (GOOMCAFE_DATA_DIR); the database holds only
// the name (package menus). A name is never used twice, so the file behind
// a name never changes, and it is served with a long cache life.
//
// A photo that is replaced or removed stays on the disk: a branch's copy of
// a menu names the same file as the shared menu it came from, so a file
// cannot be deleted just because one item stopped naming it. Removing the
// files no item names is a later clean-up.
package photos

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"image"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	// The decoders a photo may need. image.Decode finds them by the
	// picture's first bytes.
	_ "image/jpeg"
	_ "image/png"

	_ "golang.org/x/image/webp"

	"goomcafe.et/server/internal/platform/apierr"
	"goomcafe.et/server/internal/platform/httpx"
)

// MaxBytes is the largest photo the contract takes: 5 MB.
const MaxBytes = 5 << 20

// MaxPixels is the largest picture, in pixels, that is decoded: a phone's
// 12-megapixel photo fits twice. Decoding takes memory in proportion, so a
// small file that claims a huge picture is refused before it is decoded.
const MaxPixels = 24_000_000

// ErrNotAllowed is a body that is not a JPEG, PNG or WebP picture, or not a
// whole one.
var ErrNotAllowed = errors.New("photos: not a JPEG, PNG or WebP picture")

// The picture types, by what the content says it is.
var extensions = map[string]string{
	"image/jpeg": ".jpg",
	"image/png":  ".png",
	"image/webp": ".webp",
}

// The decoder that must read each type (image.Decode's names).
var formats = map[string]string{".jpg": "jpeg", ".png": "png", ".webp": "webp"}

// contentTypes is what a stored photo is served as.
var contentTypes = map[string]string{".jpg": "image/jpeg", ".png": "image/png", ".webp": "image/webp"}

// name is the shape of every name the store gives: 26 random letters and
// digits, then the type. Nothing else is ever opened.
var name = regexp.MustCompile(`^[a-z2-7]{26}\.(jpg|png|webp)$`)

// Store is the folder of the photos.
type Store struct {
	dir string
}

// Open returns the store in dataDir, making its folder if it is missing. It
// fails when the folder cannot be written, so that the server does not
// start without a place for the photos.
func Open(dataDir string) (*Store, error) {
	dir := filepath.Join(dataDir, "photos")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("photos: make the folder %s: %w", dir, err)
	}
	probe, err := os.CreateTemp(dir, ".probe-*")
	if err != nil {
		return nil, fmt.Errorf("photos: the folder %s cannot be written: %w", dir, err)
	}
	probe.Close()
	if err := os.Remove(probe.Name()); err != nil {
		return nil, fmt.Errorf("photos: the folder %s: %w", dir, err)
	}
	return &Store{dir: dir}, nil
}

// Check returns the extension of a picture the store takes: ".jpg", ".png"
// or ".webp". The whole picture is decoded, so a damaged one is refused.
func Check(b []byte) (string, error) {
	ext, ok := extensions[http.DetectContentType(b)]
	if !ok {
		return "", ErrNotAllowed
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(b))
	if err != nil || format != formats[ext] {
		return "", ErrNotAllowed
	}
	if cfg.Width < 1 || cfg.Height < 1 || cfg.Width*cfg.Height > MaxPixels {
		return "", ErrNotAllowed
	}
	if _, _, err := image.Decode(bytes.NewReader(b)); err != nil {
		return "", ErrNotAllowed
	}
	return ext, nil
}

// Save checks a picture and keeps it under a new name, which it returns.
// The file appears whole or not at all: it is written aside, then renamed.
func (s *Store) Save(b []byte) (string, error) {
	ext, err := Check(b)
	if err != nil {
		return "", err
	}
	stored := strings.ToLower(rand.Text()) + ext
	tmp, err := os.CreateTemp(s.dir, ".upload-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name()) // fails, harmlessly, once renamed
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmp.Name(), filepath.Join(s.dir, stored)); err != nil {
		return "", err
	}
	return stored, nil
}

// Discard deletes a photo that was saved but is named by nothing, because
// the change that saved it failed.
func (s *Store) Discard(stored string) {
	if name.MatchString(stored) {
		_ = os.Remove(filepath.Join(s.dir, stored))
	}
}

// Register adds GET /photos/{name}. It needs no login: the guest page shows
// the photos, and their names are random.
func (s *Store) Register(root *httpx.Router) {
	root.Get("/photos/{name}", s.serve)
}

// cacheFor is how long a browser may keep a photo: its file never changes.
const cacheFor = 365 * 24 * time.Hour

func (s *Store) serve(w http.ResponseWriter, r *http.Request) error {
	stored := r.PathValue("name")
	if !name.MatchString(stored) {
		return apierr.NotFound("There is no such photo.")
	}
	f, err := os.Open(filepath.Join(s.dir, stored))
	if errors.Is(err, os.ErrNotExist) {
		return apierr.NotFound("There is no such photo.")
	}
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	w.Header().Set("Content-Type", contentTypes[filepath.Ext(stored)])
	w.Header().Set("Cache-Control", fmt.Sprintf("public, max-age=%d, immutable", int(cacheFor.Seconds())))
	http.ServeContent(w, r, "", info.ModTime(), f)
	return nil
}
