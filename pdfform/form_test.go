package pdfform

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"browser/pdfread"
)

// buildPDF writes objects (1-based, already in PDF syntax) with a classic
// cross-reference table (or an xref stream).
func buildPDF(objs []string, xrefStream bool) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	if xrefStream {
		var data []byte
		data = append(data, 0, 0, 0, 0, 0, 0xff, 0xff)
		for _, o := range offs {
			data = append(data, 1, byte(o>>24), byte(o>>16), byte(o>>8), byte(o), 0, 0)
		}
		data = append(data, 1, byte(x>>24), byte(x>>16), byte(x>>8), byte(x), 0, 0)
		fmt.Fprintf(&b, "%d 0 obj\n<< /Type /XRef /Size %d /W [1 4 2] /Root 1 0 R /Length %d >>\nstream\n", len(objs)+1, len(objs)+2, len(data))
		b.Write(data)
		fmt.Fprintf(&b, "\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n", x)
		return b.Bytes()
	}
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.Bytes()
}

func stream(dict, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

// testForm builds a one-page form with every field kind. extraAcro is
// added to the AcroForm dictionary (e.g. "/XFA 20 0 R").
func testForm(extraAcro string, xrefStream bool) []byte {
	ap := func(s string) string {
		return stream("/Type /XObject /Subtype /Form /BBox [0 0 14 14]", s)
	}
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /AcroForm 4 0 R >>",                                 // 1
		"<< /Type /Pages /Kids [5 0 R] /Count 1 >>",                                         // 2
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>", // 3
		"<< /Fields [7 0 R 8 0 R 9 0 R 10 0 R 13 0 R 16 0 R 17 0 R 18 0 R 19 0 R] /DA (/Helv 0 Tf 0 g) /DR << /Font << /Helv 3 0 R >> >> " + extraAcro + " >>",                                        // 4
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 6 0 R /Resources << /Font << /F1 3 0 R >> >> /Annots [7 0 R 8 0 R 9 0 R 10 0 R 11 0 R 12 0 R 16 0 R 17 0 R 18 0 R 19 0 R] >>", // 5
		stream("", "BT /F1 12 Tf 72 740 Td (Form test) Tj ET"), // 6
		"<< /FT /Tx /T (name) /TU (Your name) /Subtype /Widget /Rect [72 700 300 720] /F 4 /P 5 0 R /DA (/Helv 12 Tf 0 0 1 rg) /MK << /BC [0 0 0] >> /V (Ann) >>", // 7
		"<< /FT /Tx /T (notes) /Ff 4096 /Subtype /Widget /Rect [72 600 300 680] /F 4 /P 5 0 R /MK << /BC [0 0 0] >> >>",                                           // 8
		"<< /FT /Tx /T (zip) /Ff 16777216 /MaxLen 5 /Subtype /Widget /Rect [72 560 172 580] /F 4 /P 5 0 R /DA (/Helv 10 Tf 0 g) >>",                               // 9
		"<< /FT /Btn /T (agree) /Subtype /Widget /Rect [72 520 86 534] /F 4 /P 5 0 R /AS /Off /AP << /N << /Yes 14 0 R /Off 15 0 R >> >> >>",                      // 10
		"<< /Subtype /Widget /Parent 13 0 R /Rect [72 480 86 494] /F 4 /P 5 0 R /AS /red /AP << /N << /red 14 0 R /Off 15 0 R >> >> >>",                           // 11
		"<< /Subtype /Widget /Parent 13 0 R /Rect [100 480 114 494] /F 4 /P 5 0 R /AS /Off /AP << /N << /blue 14 0 R /Off 15 0 R >> >> >>",                        // 12
		"<< /FT /Btn /T (color) /Ff 49152 /Kids [11 0 R 12 0 R] /V /red >>",                                                                                       // 13
		ap("0 g 2 2 10 10 re f"), // 14
		ap(""),                   // 15
		"<< /FT /Ch /T (country) /Ff 131072 /Opt [(France) (Germany) [(us) (United States)]] /Subtype /Widget /Rect [72 440 250 460] /F 4 /P 5 0 R >>",              // 16
		"<< /FT /Ch /T (langs) /Ff 2097152 /Opt [(Go) (C) (Lisp) (Rust)] /V [(C) (Lisp)] /Subtype /Widget /Rect [320 600 450 680] /F 4 /P 5 0 R >>",                 // 17
		"<< /FT /Btn /T (reset) /Ff 65536 /Subtype /Widget /Rect [320 440 400 460] /F 4 /P 5 0 R /A << /S /ResetForm >> /MK << /CA (Reset) /BG [0.8 0.8 0.8] >> >>", // 18
		"<< /FT /Tx /T (js) /Subtype /Widget /Rect [320 520 450 540] /F 4 /P 5 0 R /AA << /K << /S /JavaScript /JS (app.alert(1)) >> >> >>",                         // 19
	}
	return buildPDF(objs, xrefStream)
}

func open(t *testing.T, data []byte) (*pdfread.Document, *Form) {
	t.Helper()
	doc, err := pdfread.Open(data, pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	f := Load(doc, nil)
	if f == nil {
		t.Fatal("no form")
	}
	return doc, f
}

func field(t *testing.T, f *Form, name string) *Field {
	t.Helper()
	for _, fd := range f.Fields {
		if fd.Name == name {
			return fd
		}
	}
	t.Fatalf("no field %q", name)
	return nil
}

func TestLoad(t *testing.T) {
	_, f := open(t, testForm("", false))
	want := map[string]Kind{"name": Text, "notes": Text, "zip": Text, "agree": Check, "color": Radio,
		"country": Combo, "langs": List, "reset": Push, "js": Text}
	if len(f.Fields) != len(want) {
		t.Fatalf("%d fields", len(f.Fields))
	}
	for n, k := range want {
		if fd := field(t, f, n); fd.Kind != k {
			t.Errorf("%s: kind %v, want %v", n, fd.Kind, k)
		}
	}
	if got := f.Text(field(t, f, "name")); got != "Ann" {
		t.Errorf("name = %q", got)
	}
	if fd := field(t, f, "name"); fd.Label != "Your name" {
		t.Errorf("label %q", fd.Label)
	}
	color := field(t, f, "color")
	if len(color.Widgets) != 2 || color.Widgets[0].OnState != "red" || color.Widgets[1].OnState != "blue" {
		t.Fatalf("radio widgets %+v", color.Widgets)
	}
	if !f.Checked(color.Widgets[0]) || f.Checked(color.Widgets[1]) {
		t.Errorf("radio state")
	}
	langs := field(t, f, "langs")
	if !f.Selected(langs, 1) || !f.Selected(langs, 2) || f.Selected(langs, 0) {
		t.Errorf("list selection %v", f.Value(langs))
	}
	country := field(t, f, "country")
	if len(country.Options) != 3 || country.Options[2] != (Option{"us", "United States"}) {
		t.Errorf("options %+v", country.Options)
	}
	if field(t, f, "reset").Widgets[0].Action.Kind != "ResetForm" {
		t.Errorf("reset action")
	}
	if len(f.Widgets(0)) != 10 {
		t.Errorf("%d widgets on page 1", len(f.Widgets(0)))
	}
	// tab order: the /Annots order
	if f.Widgets(0)[0].Field.Name != "name" || f.Widgets(0)[1].Field.Name != "notes" {
		t.Errorf("tab order %s, %s", f.Widgets(0)[0].Field.Name, f.Widgets(0)[1].Field.Name)
	}
	if f.Modified() {
		t.Errorf("modified after load")
	}
}

func TestValues(t *testing.T) {
	_, f := open(t, testForm("", false))
	zip := field(t, f, "zip")
	f.SetText(zip, "1234567")
	if got := f.Text(zip); got != "12345" {
		t.Errorf("maxlen: %q", got)
	}
	name := field(t, f, "name")
	f.SetText(name, "a\nb")
	if got := f.Text(name); got != "a b" {
		t.Errorf("single-line value %q", got)
	}
	color := field(t, f, "color")
	f.SetChecked(color.Widgets[1], true)
	if f.Checked(color.Widgets[0]) || !f.Checked(color.Widgets[1]) {
		t.Errorf("radio exclusivity")
	}
	if f.SetChecked(color.Widgets[1], false) {
		t.Errorf("NoToggleToOff radio turned off")
	}
	country := field(t, f, "country")
	f.SetChoice(country, []int{2, 0})
	if v := f.Value(country); len(v) != 1 || v[0] != "us" {
		t.Errorf("combo value %v", v)
	}
	g := f.Generation()
	f.Reset()
	if f.Generation() == g {
		t.Errorf("reset did not bump the generation")
	}
	if f.Text(name) != "" || f.Text(zip) != "" {
		t.Errorf("reset: %q %q", f.Text(name), f.Text(zip))
	}
}

func TestAppearance(t *testing.T) {
	_, f := open(t, testForm("", false))
	name := field(t, f, "name")
	w := name.Widgets[0]
	if s := f.Appearance(w.Ref); s == nil {
		t.Errorf("field without an appearance: none generated")
	}
	f.SetText(name, "Zoë (x)")
	s := f.Appearance(w.Ref)
	if s == nil {
		t.Fatal("no appearance after change")
	}
	data := string(s.Raw())
	// WinAnsi: ë = 0xEB, parentheses escaped
	if !strings.Contains(data, "(Zo\\353 \\(x\\)) Tj") || !strings.Contains(data, "/Helv 12 Tf") || !strings.Contains(data, "0 0 1 rg") {
		t.Errorf("appearance:\n%s", data)
	}
	if f.Appearance(w.Ref) != s {
		t.Errorf("appearance not cached")
	}
	zip := field(t, f, "zip")
	f.SetText(zip, "12345")
	if data := string(f.Appearance(zip.Widgets[0].Ref).Raw()); strings.Count(data, " Tj") != 5 {
		t.Errorf("comb: %s", data)
	}
	notes := field(t, f, "notes")
	f.SetText(notes, strings.Repeat("lorem ipsum dolor ", 40))
	if data := string(f.Appearance(notes.Widgets[0].Ref).Raw()); strings.Count(data, " Tj") < 4 {
		t.Errorf("multi-line not wrapped: %s", data)
	}
	agree := field(t, f, "agree")
	f.SetChecked(agree.Widgets[0], true)
	if s := f.Appearance(agree.Widgets[0].Ref); s == nil || s.Ref().Num != 14 {
		t.Errorf("check box on: the document's /Yes appearance expected, got %v", s)
	}
	langs := field(t, f, "langs")
	f.SetChoice(langs, []int{3})
	if data := string(f.Appearance(langs.Widgets[0].Ref).Raw()); !strings.Contains(data, "re f") || !strings.Contains(data, "(Rust) Tj") {
		t.Errorf("list box: %s", data)
	}
	reset := field(t, f, "reset")
	if data := string(f.Appearance(reset.Widgets[0].Ref).Raw()); !strings.Contains(data, "(Reset) Tj") {
		t.Errorf("push button caption: %s", data)
	}
}

func TestSave(t *testing.T) {
	for _, xs := range []bool{false, true} {
		orig := testForm("", xs)
		_, f := open(t, orig)
		f.SetText(field(t, f, "name"), "Bob Ñ 日本")
		f.SetText(field(t, f, "zip"), "75001")
		f.SetChecked(field(t, f, "agree").Widgets[0], true)
		f.SetChecked(field(t, f, "color").Widgets[1], true)
		f.SetChoice(field(t, f, "country"), []int{2})
		f.SetChoice(field(t, f, "langs"), []int{0, 3})
		out, err := f.Save()
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(out, orig) {
			t.Fatalf("xref stream %v: original bytes changed", xs)
		}
		doc2, f2 := open(t, out)
		if w := doc2.Warnings(); len(w) > 0 {
			t.Errorf("xref stream %v: reopened with warnings %v", xs, w)
		}
		check := map[string][]string{"name": {"Bob Ñ 日本"}, "zip": {"75001"}, "agree": {"Yes"}, "color": {"blue"},
			"country": {"us"}, "langs": {"Go", "Rust"}, "notes": nil}
		for n, v := range check {
			if got := f2.Value(field(t, f2, n)); !equalStrings(got, v) {
				t.Errorf("xref stream %v: %s = %q, want %q", xs, n, got, v)
			}
		}
		if f2.Modified() {
			t.Errorf("reopened form modified")
		}
		// widgets got their state and appearances
		color := field(t, f2, "color")
		if as := doc2.Name(color.Widgets[1].dict["AS"]); as != "blue" {
			t.Errorf("radio /AS %q", as)
		}
		if as := doc2.Name(color.Widgets[0].dict["AS"]); as != "Off" {
			t.Errorf("radio /AS %q", as)
		}
		zip := field(t, f2, "zip")
		ap := doc2.Dict(zip.Widgets[0].dict["AP"])
		if s := doc2.Stream(ap["N"]); s == nil || !strings.Contains(string(s.Raw()), "(5) Tj") {
			t.Errorf("saved appearance missing")
		}
		// a second save of the reopened, re-edited document chains
		f2.SetText(field(t, f2, "notes"), "second")
		out2, err := f2.Save()
		if err != nil {
			t.Fatal(err)
		}
		_, f3 := open(t, out2)
		if got := f3.Text(field(t, f3, "notes")); got != "second" {
			t.Errorf("second update: %q", got)
		}
		if got := f3.Text(field(t, f3, "name")); got != "Bob Ñ 日本" {
			t.Errorf("second update lost the first: %q", got)
		}
	}
}

func TestSaveUnchanged(t *testing.T) {
	orig := testForm("", false)
	_, f := open(t, orig)
	out, err := f.Save()
	if err != nil || !bytes.Equal(out, orig) {
		t.Errorf("unchanged save: %v, %d bytes", err, len(out))
	}
}

func TestXFA(t *testing.T) {
	// a hybrid form: fillable through the AcroForm; saving drops the XFA
	data := testForm("/XFA 6 0 R", false)
	_, f := open(t, data)
	if !f.XFA || f.NeedsXFA {
		t.Fatalf("XFA %v NeedsXFA %v", f.XFA, f.NeedsXFA)
	}
	f.SetText(field(t, f, "name"), "x")
	out, err := f.Save()
	if err != nil {
		t.Fatal(err)
	}
	doc2, _ := open(t, out)
	if doc2.Dict(doc2.Catalog()["AcroForm"])["XFA"] != nil {
		t.Errorf("XFA kept after filling")
	}
	// XFA only: no fields
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /AcroForm << /Fields [] /XFA 4 0 R >> /NeedsRendering true >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>",
		stream("", "<xdp:xdp/>"),
	}
	doc, err := pdfread.Open(buildPDF(objs, false), pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	f = Load(doc, nil)
	if f == nil || !f.NeedsXFA {
		t.Errorf("XFA-only form not detected: %+v", f)
	}
}

func TestHostileTree(t *testing.T) {
	// a field tree with a cycle, deep nesting and a self-parented kid
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /AcroForm << /Fields [4 0 R 4 0 R 5 0 R] >> >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Annots [6 0 R] >>",
		"<< /T (a) /Kids [5 0 R 4 0 R] >>",
		"<< /T (b) /Kids [4 0 R 6 0 R] /FT /Tx >>",
		"<< /T (c) /Subtype /Widget /Rect [0 0 10 10] /Kids [6 0 R] /Opt [1 2 3] /MaxLen -5 /Q 99 /DA (/Helv -3 Tf) >>",
	}
	doc, err := pdfread.Open(buildPDF(objs, false), pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	f := Load(doc, nil)
	if f != nil {
		for p := 0; p < 1; p++ {
			for _, w := range f.Widgets(p) {
				f.Appearance(w.Ref)
			}
		}
		for _, fd := range f.Fields {
			f.SetText(fd, "x")
		}
		f.Save()
	}
}

func TestDA(t *testing.T) {
	a := parseDA("/Helv 0 Tf 0 g")
	if a.font != "Helv" || a.size != 0 || len(a.color) != 1 {
		t.Errorf("%+v", a)
	}
	a = parseDA("0.5 0 0 rg /F3 9.5 Tf")
	if a.font != "F3" || a.size != 9.5 || len(a.color) != 3 {
		t.Errorf("%+v", a)
	}
	a = parseDA("garbage ((( /Tf 1e400")
	if a.font != "Helv" {
		t.Errorf("%+v", a)
	}
}
