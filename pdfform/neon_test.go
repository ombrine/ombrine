package pdfform

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"browser/pdfread"
)

// Regression tests for an external review (lan parsers / PDF forms).

// clip was quadratic for long values with an invalid first byte (a
// /V name with #FF escapes): every one-byte step re-validated the rest.
func TestClipLinear(t *testing.T) {
	s := "\xff" + strings.Repeat("a", 1<<20)
	start := time.Now()
	got := clip(s, MaxValueBytes)
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("clip took %v", d)
	}
	if len(got) != MaxValueBytes {
		t.Errorf("clip kept %d bytes, want %d", len(got), MaxValueBytes)
	}
	// never ends in a partial sequence
	for _, tc := range []struct {
		s    string
		n    int
		want string
	}{
		{"abcé", 4, "abc"},
		{"abcé", 5, "abcé"},
		{"ab日本", 4, "ab"},
		{"ab日本", 5, "ab日"},
		{"日本", 2, ""},
		{"a\xffb", 2, "a\xff"},
		{"\x80\x80\x80\x80\x80", 3, "\x80\x80\x80"},
	} {
		if got := clip(tc.s, tc.n); got != tc.want {
			t.Errorf("clip(%q, %d) = %q, want %q", tc.s, tc.n, got, tc.want)
		}
	}
	// the whole Load path: a field whose /V is a long invalid-UTF-8 name
	val := "/" + strings.Repeat("#FF", 30000)
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /AcroForm 4 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Annots [5 0 R] >>",
		"<< /Fields [5 0 R] >>",
		"<< /FT /Tx /T (n) /Subtype /Widget /Rect [0 0 100 20] /P 3 0 R /V " + val + " >>",
	}
	start = time.Now()
	doc, err := pdfread.Open(buildPDF(objs, false), pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	if Load(doc, nil) == nil {
		t.Fatal("no form")
	}
	if d := time.Since(start); d > 500*time.Millisecond {
		t.Errorf("Load took %v", d)
	}
}

// buttonForm is a one-check-box form; ap is the widget's /AP entry
// (empty: none) and rect its /Rect.
func buttonForm(ap, rect string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /AcroForm 4 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Annots [5 0 R] >>",
		"<< /Fields [5 0 R] >>",
		"<< /FT /Btn /T (c) /Subtype /Widget /Rect " + rect + " /P 3 0 R /AS /Off " + ap + " >>",
		stream("/Type /XObject /Subtype /Form /BBox [0 0 14 14]", "0 g 0 0 14 14 re f"),
	}
	return buildPDF(objs, false)
}

// A check box without /AP and a degenerate /Rect: buttonAppearance is a
// typed nil that WriteUpdate dereferenced (the save failed).
func TestSaveDegenerateButton(t *testing.T) {
	_, f := open(t, buttonForm("", "[10 10 10 10]"))
	fd := field(t, f, "c")
	if !f.SetChecked(fd.Widgets[0], true) {
		t.Fatal("not toggled")
	}
	out, err := f.Save()
	if err != nil {
		t.Fatalf("Save: %v", err)
	}
	doc2, f2 := open(t, out)
	if got := f2.Value(field(t, f2, "c")); len(got) != 1 || got[0] != "Yes" {
		t.Errorf("value %q", got)
	}
	if as := doc2.Name(field(t, f2, "c").Widgets[0].dict["AS"]); as != "Yes" {
		t.Errorf("/AS %q", as)
	}
}

// A toggled check box whose /AP /N has no stream for the on state (a
// single stream, or only /Off): the saved file must carry appearances of
// both states, or viewers keep drawing the old one.
func TestSaveButtonWithoutOnStateAP(t *testing.T) {
	for name, ap := range map[string]string{
		"single stream": "/AP << /N 6 0 R >>",
		"only Off":      "/AP << /N << /Off 6 0 R >> >>",
	} {
		_, f := open(t, buttonForm(ap, "[72 500 86 514]"))
		fd := field(t, f, "c")
		w := fd.Widgets[0]
		if !f.SetChecked(w, true) {
			t.Fatalf("%s: not toggled", name)
		}
		out, err := f.Save()
		if err != nil {
			t.Fatalf("%s: Save: %v", name, err)
		}
		doc2, f2 := open(t, out)
		w2 := field(t, f2, "c").Widgets[0]
		n, ok := doc2.Resolve(doc2.Dict(w2.dict["AP"])["N"]).(pdfread.Dict)
		if !ok {
			t.Fatalf("%s: /AP /N is %T, want a state dictionary", name, doc2.Resolve(doc2.Dict(w2.dict["AP"])["N"]))
		}
		if doc2.Stream(n[pdfread.Name(w.OnState)]) == nil || doc2.Stream(n["Off"]) == nil {
			t.Errorf("%s: states %v", name, n)
		}
	}
	// a complete state dictionary is kept
	_, f := open(t, buttonForm("/AP << /N << /Yes 6 0 R /Off 6 0 R >> >>", "[72 500 86 514]"))
	f.SetChecked(field(t, f, "c").Widgets[0], true)
	out, err := f.Save()
	if err != nil {
		t.Fatal(err)
	}
	doc2, f2 := open(t, out)
	n := doc2.Dict(doc2.Dict(field(t, f2, "c").Widgets[0].dict["AP"])["N"])
	if r, ok := n["Yes"].(pdfread.Ref); !ok || r.Num != 6 {
		t.Errorf("own on-state appearance replaced: %v", n)
	}
}

// SetText on a combo box: only editable ones take free text, and never
// line breaks.
func TestSetTextCombo(t *testing.T) {
	_, f := open(t, testForm("", false))
	country := field(t, f, "country")
	if country.Flags&FlagEdit != 0 {
		t.Fatal("test form's combo is editable")
	}
	if f.SetText(country, "Atlantis") {
		t.Error("free text set on a non-editable combo box")
	}
	country.Flags |= FlagEdit
	if !f.SetText(country, "Atl\r\nantis") {
		t.Fatal("editable combo refused text")
	}
	if got := f.Text(country); got != "Atl  antis" {
		t.Errorf("combo text %q", got)
	}
}

// A hybrid form with an indirect /AcroForm: saving drops the XFA and the
// catalog's /NeedsRendering (as the direct /AcroForm branch does).
func TestXFAIndirectNeedsRendering(t *testing.T) {
	data := testForm("/XFA 6 0 R", false)
	data = bytes.Replace(data, []byte("/AcroForm 4 0 R >>"), []byte("/AcroForm 4 0 R /NeedsRendering true>>"), 1)
	_, f := open(t, data)
	f.SetText(field(t, f, "name"), "x")
	out, err := f.Save()
	if err != nil {
		t.Fatal(err)
	}
	doc2, _ := open(t, out)
	if doc2.Catalog()["NeedsRendering"] != nil {
		t.Error("/NeedsRendering kept")
	}
	if doc2.Dict(doc2.Catalog()["AcroForm"])["XFA"] != nil {
		t.Error("/XFA kept")
	}
}

// outlineFonts draws every character as outline (no font can encode
// it), ~900 bytes of path per rune like a real face, with Outline's
// 1 MiB limit; it counts the runes outlined and measured.
type outlineFonts struct {
	outlined, measured int
	measure            bool
}

func (o *outlineFonts) Encode(_ pdfread.Object, s string) ([]byte, float64, bool) {
	return nil, 0, s == ""
}

func (o *outlineFonts) Outline(s string) ([]byte, float64) {
	n := utf8.RuneCountInString(s)
	o.outlined += n
	if n*900 > 1<<20 {
		return nil, 0
	}
	return bytes.Repeat([]byte("0 0 m 1 1 l 1 0 l h\n"), n*45), 0.6 * float64(n)
}

type measuringFonts struct{ *outlineFonts }

func (m measuringFonts) OutlineWidth(s string) float64 {
	n := utf8.RuneCountInString(s)
	m.measured += n
	return 0.6 * float64(n)
}

func outlineField(ff string, rect string) []byte {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /AcroForm 4 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Annots [5 0 R] >>",
		"<< /Fields [5 0 R] /DA (/Helv 0 Tf 0 g) >>",
		"<< /FT /Tx /T (t) " + ff + " /Subtype /Widget /Rect " + rect + " /P 3 0 R >>",
	}
	return buildPDF(objs, false)
}

// Text no font can show is drawn as outlines: a long value was blanked
// (the outline of the whole value exceeded the limit), and layout
// outlined every word and rune again at each auto size step.
func TestOutlineLongValue(t *testing.T) {
	for _, tc := range []struct {
		name, ff, rect string
	}{
		{"single line", "", "[0 0 400 20]"},
		{"multi-line", "/Ff 4096", "[0 0 400 300]"},
	} {
		for _, measure := range []bool{false, true} {
			for _, n := range []int{800, 3000} {
				doc, err := pdfread.Open(outlineField(tc.ff, tc.rect), pdfread.Options{})
				if err != nil {
					t.Fatal(err)
				}
				of := &outlineFonts{}
				var fonts Fonts = of
				if measure {
					fonts = measuringFonts{of}
				}
				f := Load(doc, fonts)
				fd := field(t, f, "t")
				f.SetText(fd, strings.Repeat("Ω", n))
				s := f.Appearance(fd.Widgets[0].Ref)
				if s == nil {
					t.Fatalf("%s n=%d: no appearance", tc.name, n)
				}
				if !bytes.Contains(s.Raw(), []byte(" l h\n")) {
					t.Errorf("%s n=%d measure=%v: blank appearance (%d bytes)", tc.name, n, measure, len(s.Raw()))
				}
				if len(s.Raw()) > maxAPBytes {
					t.Errorf("%s n=%d: %d bytes", tc.name, n, len(s.Raw()))
				}
				// path building stays bounded: what is drawn plus one
				// sample, not the value times the layout passes
				if measure && of.outlined > 2*n+64 {
					t.Errorf("%s n=%d: %d runes outlined", tc.name, n, of.outlined)
				}
			}
		}
	}
}
