package stickers

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/image/font/sfnt"
)

func sampleSheet(n int) Sheet {
	s := Sheet{Cafe: "ቶሞካ Entoto Cafe", Branch: "Bole", Languages: []string{"am", "en"}}
	for i := 1; i <= n; i++ {
		s.Tables = append(s.Tables, Table{Number: int32(i), URL: fmt.Sprintf("https://entoto.goomcafe.et/t/TABLE%02dCODEABCDEFGHIJKLMNOP", i)})
	}
	return s
}

var (
	rectOp = regexp.MustCompile(`^(\S+) (\S+) (\S+) (\S+) re f$`)
	textOp = regexp.MustCompile(`^/F(\d+) \S+ Tf <([0-9A-F]*)> Tj$`)
)

// pageTexts reads back the lines of text a page draws, through the glyphs
// each font drew: what a PDF reader copies.
func pageTexts(t *testing.T, d *doc, page int) []string {
	t.Helper()
	var out []string
	var line strings.Builder
	for _, op := range strings.Split(d.pages[page].String(), "\n") {
		switch {
		case strings.HasPrefix(op, "BT"):
			line.Reset()
		case strings.HasPrefix(op, "ET"):
			out = append(out, line.String())
		default:
			m := textOp.FindStringSubmatch(op)
			if m == nil {
				continue
			}
			f, _ := strconv.Atoi(m[1])
			for i := 0; i < len(m[2]); i += 4 {
				g, _ := strconv.ParseUint(m[2][i:i+4], 16, 16)
				r, ok := d.faces[f-1].used[sfnt.GlyphIndex(g)]
				if !ok {
					t.Fatalf("glyph %d of F%d is drawn but not kept", g, f)
				}
				line.WriteRune(r)
			}
		}
	}
	return out
}

// TestEveryStickerPrintsItsTable: each sticker draws its own table's QR
// code, module by module, and names its table in the cafe's languages, in
// order; the pages carry the cafe's name and their place.
func TestEveryStickerPrintsItsTable(t *testing.T) {
	s := sampleSheet(7)
	d, err := draw(s)
	if err != nil {
		t.Fatal(err)
	}
	if len(d.pages) != 2 {
		t.Fatalf("%d pages for 7 stickers, want 2", len(d.pages))
	}
	for i, table := range s.Tables {
		page, slot := i/perPage, i%perPage
		x := margin + float64(slot%across)*cellW + cellW/2 - qrSide/2
		y := margin + float64(slot/across)*cellH + qrTop
		want, err := qrModules(table.URL)
		if err != nil {
			t.Fatal(err)
		}
		m := qrSide / float64(len(want))
		got := make([][]bool, len(want))
		for r := range got {
			got[r] = make([]bool, len(want))
		}
		for _, op := range strings.Split(d.pages[page].String(), "\n") {
			p := rectOp.FindStringSubmatch(op)
			if p == nil {
				continue
			}
			v := make([]float64, 4)
			for k := range v {
				v[k], _ = strconv.ParseFloat(p[k+1], 64)
			}
			left, top := v[0], pageH-v[1]-v[3]
			if left < x-1 || left > x+qrSide || top < y-1 || top > y+qrSide {
				continue // another sticker's
			}
			row := int(math.Round((top - y) / m))
			for col := int(math.Round((left - x) / m)); col < int(math.Round((left+v[2]-x)/m)); col++ {
				got[row][col] = true
			}
		}
		for r := range want {
			if !slices.Equal(got[r], want[r]) {
				t.Errorf("table %d: row %d of its QR code is\n%v\nwant\n%v", table.Number, r, got[r], want[r])
				break
			}
		}
	}

	first := pageTexts(t, d, 0)
	for _, want := range []string{"ቶሞካ Entoto Cafe · Bole · 1/2", "ቶሞካ Entoto Cafe", "ጠረጴዛ 1", "Table 1", "ጠረጴዛ 6", "Table 6"} {
		if !slices.Contains(first, want) {
			t.Errorf("page 1 does not say %q: %q", want, first)
		}
	}
	if i, j := slices.Index(first, "ጠረጴዛ 1"), slices.Index(first, "Table 1"); i > j {
		t.Errorf("Amharic is the cafe's first language, but comes second: %q", first)
	}
	second := pageTexts(t, d, 1)
	if !slices.Contains(second, "Table 7") || slices.Contains(second, "Table 6") || !slices.Contains(second, "ቶሞካ Entoto Cafe · Bole · 2/2") {
		t.Errorf("page 2 says %q", second)
	}
}

// One language, one line; a long name gets smaller; a character no font has
// is a question mark.
func TestWhatASheetSaysOfItsCafe(t *testing.T) {
	s := sampleSheet(1)
	s.Languages = []string{"en"}
	s.Cafe = strings.Repeat("A very long cafe name ", 4) + "☕"
	d, err := draw(s)
	if err != nil {
		t.Fatal(err)
	}
	texts := pageTexts(t, d, 0)
	if slices.ContainsFunc(texts, func(s string) bool { return strings.HasPrefix(s, "ጠረጴዛ") }) || !slices.Contains(texts, "Table 1") {
		t.Errorf("an English-only cafe's sticker says %q", texts)
	}
	if !slices.Contains(texts, "A very long cafe name A very long cafe name A very long cafe name A very long cafe name ? · Bole · 1/1") {
		t.Errorf("the footer does not name the cafe whole, with a ? for what no font has: %q", texts)
	}
	// The name on the sticker: at the smallest size, and cut to fit.
	_, bold, err := faces()
	if err != nil {
		t.Fatal(err)
	}
	size, name := fit(bold, s.Cafe, cellW-2*sidePadding)
	if size != minNameSize || !strings.HasSuffix(name, "…") || !strings.HasPrefix(name, "A very long cafe name A very") ||
		bold.width(name, size) > cellW-2*sidePadding || !slices.Contains(texts, name) {
		t.Errorf("the long name is drawn as %q at %v: %q", name, size, texts)
	}
	if size, name := fit(bold, "Entoto", cellW-2*sidePadding); size != nameSize || name != "Entoto" {
		t.Errorf("a short name: %q at %v", name, size)
	}
}

// The PDF is whole: every object where the table of objects says it is, and
// the same sheet gives the same bytes.
func TestThePDFIsWhole(t *testing.T) {
	var a, b bytes.Buffer
	if err := Write(&a, sampleSheet(13)); err != nil {
		t.Fatal(err)
	}
	if err := Write(&b, sampleSheet(13)); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a.Bytes(), b.Bytes()) {
		t.Error("the same sheet gave two different PDFs")
	}
	pdf := a.Bytes()
	if !bytes.HasPrefix(pdf, []byte("%PDF-1.7\n")) || !bytes.HasSuffix(pdf, []byte("%%EOF\n")) {
		t.Fatal("not a PDF")
	}
	start := bytes.LastIndex(pdf, []byte("startxref\n"))
	xref, err := strconv.Atoi(strings.TrimSpace(strings.TrimSuffix(string(pdf[start+10:]), "%%EOF\n")))
	if err != nil || !bytes.HasPrefix(pdf[xref:], []byte("xref\n")) {
		t.Fatalf("startxref does not point at the table: %v", err)
	}
	lines := strings.Split(string(pdf[xref:]), "\n")
	count, _ := strconv.Atoi(strings.Fields(lines[1])[1])
	for n := 1; n < count; n++ {
		off, _ := strconv.Atoi(strings.Fields(lines[2+n])[0])
		if !bytes.HasPrefix(pdf[off:], []byte(fmt.Sprintf("%d 0 obj\n", n))) {
			t.Errorf("object %d is not at %d", n, off)
		}
	}
	if !bytes.Contains(pdf, []byte("/Count 3 ")) {
		t.Error("13 stickers are not on 3 pages")
	}
}

func TestASheetWithNoTables(t *testing.T) {
	if err := Write(&bytes.Buffer{}, Sheet{Cafe: "Entoto", Branch: "Bole"}); !errors.Is(err, ErrNoTables) {
		t.Errorf("no tables: %v", err)
	}
}
