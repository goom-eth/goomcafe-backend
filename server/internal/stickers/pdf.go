package stickers

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"

	"golang.org/x/image/font"
	"golang.org/x/image/font/sfnt"
	"golang.org/x/image/math/fixed"
)

// A small PDF writer, enough for the sheet and no more: pages of filled
// rectangles, dashed boxes and text. Text is in TrueType fonts embedded
// whole (Type0 fonts, Identity-H: each character is its glyph's number), so
// any letter a font has prints, Ethiopic included. The output depends only
// on what is drawn: no dates, no random IDs.

// face is one TrueType font of a document, and the glyphs it drew.
type face struct {
	base string // its BaseFont name
	data []byte
	f    *sfnt.Font
	ppem fixed.Int26_6 // its units per em, as sfnt measures at that size
	upem float64
	buf  sfnt.Buffer
	used map[sfnt.GlyphIndex]rune // the glyphs drawn, and a character of each
	res  string                   // its name in the pages' resources: F1, F2…
}

func newFace(base string, data []byte) (*face, error) {
	f, err := sfnt.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("stickers: font %s: %w", base, err)
	}
	upem := f.UnitsPerEm()
	return &face{base: base, data: data, f: f, ppem: fixed.I(int(upem)), upem: float64(upem), used: map[sfnt.GlyphIndex]rune{}}, nil
}

// glyph is the font's glyph for r; ok is false when it has none.
func (t *face) glyph(r rune) (g sfnt.GlyphIndex, ok bool) {
	g, err := t.f.GlyphIndex(&t.buf, r)
	return g, err == nil && g != 0
}

// advance is a glyph's width, in thousandths of the font's size.
func (t *face) advance(g sfnt.GlyphIndex) float64 {
	a, err := t.f.GlyphAdvance(&t.buf, g, t.ppem, font.HintingNone)
	if err != nil {
		return 0
	}
	return float64(a) / 64 * 1000 / t.upem
}

// fonts is a style of text: Ethiopic letters in the one, everything else in
// the other.
type fonts struct{ latin, ethiopic *face }

func isEthiopic(r rune) bool {
	return r >= 0x1200 && r <= 0x139F || r >= 0x2D80 && r <= 0x2DDF || r >= 0xAB00 && r <= 0xAB2F
}

// run is text in one font.
type run struct {
	face   *face
	glyphs []sfnt.GlyphIndex
	runes  []rune
}

// runs splits s by font. A character neither font has is drawn as "?".
func (fs fonts) runs(s string) []run {
	var out []run
	for _, r := range s {
		first, second := fs.latin, fs.ethiopic
		if isEthiopic(r) {
			first, second = second, first
		}
		t, g, ok := first, sfnt.GlyphIndex(0), false
		if g, ok = first.glyph(r); !ok {
			if g, ok = second.glyph(r); ok {
				t = second
			} else {
				t, r = fs.latin, '?'
				g, _ = fs.latin.glyph(r)
			}
		}
		if n := len(out); n > 0 && out[n-1].face == t {
			out[n-1].glyphs = append(out[n-1].glyphs, g)
			out[n-1].runes = append(out[n-1].runes, r)
			continue
		}
		out = append(out, run{face: t, glyphs: []sfnt.GlyphIndex{g}, runes: []rune{r}})
	}
	return out
}

// width is how wide s is at this size, in points.
func (fs fonts) width(s string, size float64) float64 {
	w := 0.0
	for _, r := range fs.runs(s) {
		for _, g := range r.glyphs {
			w += r.face.advance(g)
		}
	}
	return w * size / 1000
}

// doc is a document being drawn. Its coordinates are in points from the
// page's top left corner; it turns them for PDF, whose start is the bottom
// left.
type doc struct {
	w, h  float64
	pages []*bytes.Buffer
	page  *bytes.Buffer
	faces []*face
}

func newDoc(w, h float64) *doc { return &doc{w: w, h: h} }

func (d *doc) newPage() {
	d.page = &bytes.Buffer{}
	d.pages = append(d.pages, d.page)
}

// num writes a number with at most two decimals, as PDF reads it.
func num(v float64) string {
	s := strconv.FormatFloat(v, 'f', 2, 64)
	s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	if s == "-0" || s == "" {
		return "0"
	}
	return s
}

func (d *doc) op(parts ...string) {
	d.page.WriteString(strings.Join(parts, " "))
	d.page.WriteByte('\n')
}

// fill draws a black rectangle.
func (d *doc) fill(x, y, w, h float64) {
	d.op(num(x), num(d.h-y-h), num(w), num(h), "re f")
}

// cutBox draws a thin, light, dashed box: where to cut.
func (d *doc) cutBox(x, y, w, h float64) {
	d.op("q 0.7 G 0.5 w [3 3] 0 d", num(x), num(d.h-y-h), num(w), num(h), "re S Q")
}

// text draws s with its left end at x and its baseline at y, in gray (0
// black, 1 white).
func (d *doc) text(fs fonts, size, x, y, gray float64, s string) {
	d.op("BT", num(gray), "g 1 0 0 1", num(x), num(d.h-y), "Tm")
	for _, r := range fs.runs(s) {
		if r.face.res == "" {
			d.faces = append(d.faces, r.face)
			r.face.res = "F" + strconv.Itoa(len(d.faces))
		}
		var hex strings.Builder
		for i, g := range r.glyphs {
			r.face.used[g] = r.runes[i]
			fmt.Fprintf(&hex, "%04X", uint16(g))
		}
		d.op("/"+r.face.res, num(size), "Tf <"+hex.String()+"> Tj")
	}
	d.op("ET 0 g")
}

// centered draws s centred on x.
func (d *doc) centered(fs fonts, size, x, y, gray float64, s string) {
	d.text(fs, size, x-fs.width(s, size)/2, y, gray, s)
}

// write writes the document as a PDF, titled title.
func (d *doc) write(w io.Writer, title string) error {
	var objs [][]byte // object n is objs[n-1]
	next := func() int {
		objs = append(objs, nil)
		return len(objs)
	}
	set := func(n int, body string) { objs[n-1] = []byte(body) }
	stream := func(n int, dict string, data []byte) error {
		var z bytes.Buffer
		zw, err := zlib.NewWriterLevel(&z, zlib.BestCompression)
		if err != nil {
			return err
		}
		if _, err := zw.Write(data); err != nil {
			return err
		}
		if err := zw.Close(); err != nil {
			return err
		}
		var b bytes.Buffer
		fmt.Fprintf(&b, "<< /Length %d /Filter /FlateDecode%s >>\nstream\n", z.Len(), dict)
		b.Write(z.Bytes())
		b.WriteString("\nendstream")
		objs[n-1] = b.Bytes()
		return nil
	}

	catalog, pages, info := next(), next(), next()
	set(catalog, fmt.Sprintf("<< /Type /Catalog /Pages %d 0 R >>", pages))
	set(info, "<< /Title "+textString(title)+" /Producer (Goom Cafe) >>")

	var fontRes strings.Builder
	for _, t := range d.faces {
		n, err := d.writeFace(t, next, set, stream)
		if err != nil {
			return err
		}
		fmt.Fprintf(&fontRes, " /%s %d 0 R", t.res, n)
	}
	var kids strings.Builder
	for _, content := range d.pages {
		page, body := next(), next()
		if err := stream(body, "", content.Bytes()); err != nil {
			return err
		}
		set(page, fmt.Sprintf("<< /Type /Page /Parent %d 0 R /MediaBox [0 0 %s %s] /Resources << /Font <<%s >> >> /Contents %d 0 R >>",
			pages, num(d.w), num(d.h), fontRes.String(), body))
		fmt.Fprintf(&kids, " %d 0 R", page)
	}
	set(pages, fmt.Sprintf("<< /Type /Pages /Kids [%s ] /Count %d >>", kids.String(), len(d.pages)))

	var out bytes.Buffer
	out.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offsets := make([]int, len(objs))
	for i, body := range objs {
		offsets[i] = out.Len()
		fmt.Fprintf(&out, "%d 0 obj\n", i+1)
		out.Write(body)
		out.WriteString("\nendobj\n")
	}
	xref := out.Len()
	fmt.Fprintf(&out, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offsets {
		fmt.Fprintf(&out, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&out, "trailer\n<< /Size %d /Root %d 0 R /Info %d 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, catalog, info, xref)
	_, err := w.Write(out.Bytes())
	return err
}

// writeFace adds a font's objects, and returns the number of the one the
// pages name.
func (d *doc) writeFace(t *face, next func() int, set func(int, string), stream func(int, string, []byte) error) (int, error) {
	type0, cid, desc, file, toUnicode := next(), next(), next(), next(), next()
	if err := stream(file, fmt.Sprintf(" /Length1 %d", len(t.data)), t.data); err != nil {
		return 0, err
	}

	glyphs := make([]sfnt.GlyphIndex, 0, len(t.used))
	for g := range t.used {
		glyphs = append(glyphs, g)
	}
	slices.Sort(glyphs)
	var widths, cmap strings.Builder
	for _, g := range glyphs {
		fmt.Fprintf(&widths, " %d [%s]", g, num(t.advance(g)))
	}
	cmap.WriteString("/CIDInit /ProcSet findresource begin\n12 dict begin\nbegincmap\n" +
		"/CIDSystemInfo << /Registry (Adobe) /Ordering (UCS) /Supplement 0 >> def\n" +
		"/CMapName /Adobe-Identity-UCS def\n/CMapType 2 def\n" +
		"1 begincodespacerange\n<0000> <FFFF>\nendcodespacerange\n")
	for start := 0; start < len(glyphs); start += 100 {
		part := glyphs[start:min(start+100, len(glyphs))]
		fmt.Fprintf(&cmap, "%d beginbfchar\n", len(part))
		for _, g := range part {
			fmt.Fprintf(&cmap, "<%04X> <", uint16(g))
			for _, u := range utf16.Encode([]rune{t.used[g]}) {
				fmt.Fprintf(&cmap, "%04X", u)
			}
			cmap.WriteString(">\n")
		}
		cmap.WriteString("endbfchar\n")
	}
	cmap.WriteString("endcmap\nCMapName currentdict /CIDInit /ResourceSet defineresource pop\nend\nend\n")
	if err := stream(toUnicode, "", []byte(cmap.String())); err != nil {
		return 0, err
	}

	scale := func(v fixed.Int26_6) string { return num(float64(v) / 64 * 1000 / t.upem) }
	bounds, err := t.f.Bounds(&t.buf, t.ppem, font.HintingNone)
	if err != nil {
		return 0, err
	}
	m, err := t.f.Metrics(&t.buf, t.ppem, font.HintingNone)
	if err != nil {
		return 0, err
	}
	capHeight := m.CapHeight
	if capHeight == 0 {
		capHeight = m.Ascent
	}
	// sfnt's y grows downwards; PDF's upwards.
	set(desc, fmt.Sprintf("<< /Type /FontDescriptor /FontName /%s /Flags 32 /FontBBox [%s %s %s %s] /ItalicAngle 0 /Ascent %s /Descent %s /CapHeight %s /StemV 80 /FontFile2 %d 0 R >>",
		t.base, scale(bounds.Min.X), scale(-bounds.Max.Y), scale(bounds.Max.X), scale(-bounds.Min.Y),
		scale(m.Ascent), scale(-m.Descent), scale(capHeight), file))
	set(cid, fmt.Sprintf("<< /Type /Font /Subtype /CIDFontType2 /BaseFont /%s /CIDSystemInfo << /Registry (Adobe) /Ordering (Identity) /Supplement 0 >> /FontDescriptor %d 0 R /W [%s ] /CIDToGIDMap /Identity >>",
		t.base, desc, widths.String()))
	set(type0, fmt.Sprintf("<< /Type /Font /Subtype /Type0 /BaseFont /%s /Encoding /Identity-H /DescendantFonts [%d 0 R] /ToUnicode %d 0 R >>",
		t.base, cid, toUnicode))
	return type0, nil
}

// textString is s as a PDF text string: UTF-16, in hex.
func textString(s string) string {
	var b strings.Builder
	b.WriteString("<FEFF")
	for _, u := range utf16.Encode([]rune(s)) {
		fmt.Fprintf(&b, "%04X", u)
	}
	b.WriteString(">")
	return b.String()
}
