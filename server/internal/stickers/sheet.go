// Package stickers draws a branch's sticker sheet as a PDF (GOO-125): for
// each table that is switched on, a sticker with the cafe's name, the QR
// code of the table's address, and the table's number in the cafe's
// languages. Six stickers to an A4 page, with dashed lines to cut along.
//
// "goomcafe stickers" writes it, on the cafe's server; package tables reads
// what it prints. The manager's page may print its own later, from the
// list of stickers (GET /branches/{branch_id}/stickers): both draw the same
// addresses.
//
// The fonts are embedded: the Go fonts (golang.org/x/image) for Latin
// letters and digits, and Noto Sans Ethiopic (fonts/, SIL Open Font
// License, fonts/OFL.txt) for Amharic.
package stickers

import (
	_ "embed"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"

	"github.com/skip2/go-qrcode"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
)

//go:embed fonts/NotoSansEthiopic-Regular.ttf
var notoRegular []byte

//go:embed fonts/NotoSansEthiopic-Bold.ttf
var notoBold []byte

// Sheet is what a branch's sticker sheet prints.
type Sheet struct {
	Cafe   string
	Branch string
	// Languages are the cafe's, "en" and "am", in its order: a sticker
	// names its table in each, the first one on top.
	Languages []string
	Tables    []Table
}

// Table is one sticker: the table's number, and the address its QR code
// opens.
type Table struct {
	Number int32
	URL    string
}

// ErrNoTables is a sheet with no table on it.
var ErrNoTables = errors.New("the branch has no table that is switched on: there is no sticker to print")

// The page, A4 in points, and the stickers on it: 2 across, 3 down.
const (
	pageW, pageH = 595.28, 841.89
	margin       = 28.0 // about 10 mm
	across, down = 2, 3
	cellW        = (pageW - 2*margin) / across
	cellH        = (pageH - 2*margin) / down
	perPage      = across * down

	nameSize, nameTop = 16.0, 32.0 // the cafe's name: its largest size, and its baseline
	minNameSize       = 8.0
	qrSide, qrTop     = 150.0, 42.0 // the QR code with its quiet zone, about 53 mm
	tableSize         = 20.0
	sidePadding       = 14.0
)

// tableName is how a sticker names table n in a language.
func tableName(lang string, n int32) string {
	switch lang {
	case "am":
		return "ጠረጴዛ " + strconv.Itoa(int(n))
	default:
		return "Table " + strconv.Itoa(int(n))
	}
}

// Write writes the sheet as a PDF.
func Write(w io.Writer, s Sheet) error {
	d, err := draw(s)
	if err != nil {
		return err
	}
	return d.write(w, "Stickers: "+s.Cafe+", "+s.Branch)
}

// draw draws the sheet's pages.
func draw(s Sheet) (*doc, error) {
	if len(s.Tables) == 0 {
		return nil, ErrNoTables
	}
	regular, bold, err := faces()
	if err != nil {
		return nil, err
	}
	d := newDoc(pageW, pageH)
	pages := (len(s.Tables) + perPage - 1) / perPage
	for i, t := range s.Tables {
		if i%perPage == 0 {
			d.newPage()
			footer := fmt.Sprintf("%s · %s · %d/%d", s.Cafe, s.Branch, i/perPage+1, pages)
			d.centered(regular, 8, pageW/2, pageH-12, 0.45, footer)
		}
		col, row := i%perPage%across, i%perPage/across
		if err := sticker(d, regular, bold, margin+float64(col)*cellW, margin+float64(row)*cellH, s, t); err != nil {
			return nil, err
		}
	}
	return d, nil
}

// faces loads the fonts: the regular and the bold style.
func faces() (regular, bold fonts, err error) {
	load := func(base string, data []byte) *face {
		if err != nil {
			return nil
		}
		var t *face
		t, err = newFace(base, data)
		return t
	}
	regular = fonts{latin: load("GoRegular", goregular.TTF), ethiopic: load("NotoSansEthiopic-Regular", notoRegular)}
	bold = fonts{latin: load("GoBold", gobold.TTF), ethiopic: load("NotoSansEthiopic-Bold", notoBold)}
	return regular, bold, err
}

// sticker draws one sticker in the cell whose top left corner is at x, y.
func sticker(d *doc, regular, bold fonts, x, y float64, s Sheet, t Table) error {
	d.cutBox(x, y, cellW, cellH)
	mid := x + cellW/2

	size, name := fit(bold, s.Cafe, cellW-2*sidePadding)
	d.centered(bold, size, mid, y+nameTop, 0, name)

	if err := drawQR(d, mid-qrSide/2, y+qrTop, t.URL); err != nil {
		return err
	}

	// The table, in each language.
	lines := make([]string, 0, len(s.Languages))
	for _, lang := range s.Languages {
		lines = append(lines, tableName(lang, t.Number))
	}
	if len(lines) == 0 {
		lines = append(lines, tableName("en", t.Number))
	}
	base := y + qrTop + qrSide + 28
	if len(lines) == 1 {
		base += 10
	}
	for i, line := range lines {
		d.centered(bold, tableSize, mid, base+float64(i)*26, 0, line)
	}
	return nil
}

// fit is the size at which the cafe's name fits in width, from nameSize down
// to minNameSize; a name too long even then is cut, and ends in "…".
func fit(fs fonts, name string, width float64) (float64, string) {
	size := nameSize
	for size > minNameSize && fs.width(name, size) > width {
		size -= 0.5
	}
	if fs.width(name, size) <= width {
		return size, name
	}
	r := []rune(name)
	for len(r) > 0 && fs.width(string(r)+"…", size) > width {
		r = r[:len(r)-1]
	}
	return size, strings.TrimSpace(string(r)) + "…"
}

// qrModules is the QR code of url, with its quiet zone: modules[y][x] is
// black. High error correction: a sticker on a table gets stained.
func qrModules(url string) ([][]bool, error) {
	q, err := qrcode.New(url, qrcode.High)
	if err != nil {
		return nil, fmt.Errorf("stickers: the QR code of %s: %w", url, err)
	}
	return q.Bitmap(), nil
}

// drawQR draws url's QR code in a square of qrSide whose top left corner is
// at x, y. Each row's black modules side by side are one rectangle.
func drawQR(d *doc, x, y float64, url string) error {
	modules, err := qrModules(url)
	if err != nil {
		return err
	}
	m := qrSide / float64(len(modules))
	for row, line := range modules {
		for col := 0; col < len(line); {
			if !line[col] {
				col++
				continue
			}
			end := col
			for end < len(line) && line[end] {
				end++
			}
			// A little taller than a module, so that no seam shows
			// between two rows.
			d.fill(x+float64(col)*m, y+float64(row)*m, float64(end-col)*m, m+0.02)
			col = end
		}
	}
	return nil
}
