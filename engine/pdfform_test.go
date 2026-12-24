package engine

import (
	"bytes"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"browser/dom"
	"browser/pdfform"
	"browser/pdfread"
	"browser/platform"
)

// formPDF builds a one-page form: a text field, a comb field, a check
// box, a radio group, a combo box and a reset button (/AcroForm extra
// entries in acro; objects after the 12 listed may be added in extra).
func formPDF(acro string, extra ...string) []byte {
	ap := func(s string) string {
		return fmt.Sprintf("<< /Type /XObject /Subtype /Form /BBox [0 0 14 14] /Length %d >>\nstream\n%s\nendstream", len(s), s)
	}
	content := "BT /F1 14 Tf 72 740 Td (Form test: name, zip, agree, color, country) Tj ET"
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /AcroForm 4 0 R >>",
		"<< /Type /Pages /Kids [5 0 R] /Count 1 >>",
		"<< /Type /Font /Subtype /Type1 /BaseFont /Helvetica /Encoding /WinAnsiEncoding >>",
		"<< /Fields [7 0 R 8 0 R 9 0 R 12 0 R 15 0 R 16 0 R] /DA (/Helv 0 Tf 0 g) /DR << /Font << /Helv 3 0 R >> >> " + acro + " >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] /Contents 6 0 R /Resources << /Font << /F1 3 0 R >> >> /Annots [7 0 R 8 0 R 9 0 R 10 0 R 11 0 R 15 0 R 16 0 R] >>",
		fmt.Sprintf("<< /Length %d >>\nstream\n%s\nendstream", len(content), content),
		"<< /FT /Tx /T (name) /Subtype /Widget /Rect [72 680 300 704] /F 4 /P 5 0 R /DA (/Helv 14 Tf 0 0 0.6 rg) /MK << /BC [0 0 0] >> >>",
		"<< /FT /Tx /T (zip) /Ff 16777216 /MaxLen 5 /Subtype /Widget /Rect [72 630 172 654] /F 4 /P 5 0 R /DA (/Helv 14 Tf 0 g) /MK << /BC [0 0 0] >> >>",
		"<< /FT /Btn /T (agree) /Subtype /Widget /Rect [72 590 92 610] /F 4 /P 5 0 R /AS /Off /AP << /N << /Yes 13 0 R /Off 14 0 R >> >> /MK << /BC [0 0 0] >> >>",
		"<< /Subtype /Widget /Parent 12 0 R /Rect [72 550 92 570] /F 4 /P 5 0 R /AS /Off /AP << /N << /red 13 0 R /Off 14 0 R >> >> >>",
		"<< /Subtype /Widget /Parent 12 0 R /Rect [110 550 130 570] /F 4 /P 5 0 R /AS /Off /AP << /N << /blue 13 0 R /Off 14 0 R >> >> >>",
		"<< /FT /Btn /T (color) /Ff 49152 /Kids [10 0 R 11 0 R] >>",
		ap("0 g 3 3 14 14 re f"),
		ap("0 G 0.5 0.5 19 19 re S"),
		"<< /FT /Ch /T (country) /Ff 131072 /Opt [(France) (Germany) [(us) (United States)]] /Subtype /Widget /Rect [72 500 250 524] /F 4 /P 5 0 R /DA (/Helv 12 Tf 0 g) /MK << /BC [0 0 0] >> >>",
		"<< /FT /Btn /T (reset) /Ff 65536 /Subtype /Widget /Rect [320 500 400 524] /F 4 /P 5 0 R /A << /S /ResetForm >> /MK << /CA (Reset) /BG [0.85 0.85 0.85] >> >>",
	}
	objs = append(objs, extra...)
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x)
	return b.Bytes()
}

// formControl gives the control of field name an id and returns it.
func formControl(tp *testPage, name string, k int) string {
	tp.t.Helper()
	id := ""
	tp.do(func(d *Doc) {
		pf := d.ds.pdf.fm
		if pf == nil {
			return
		}
		for el, w := range pf.byEl {
			if w.Field.Name == name && (k < 0 || w == w.Field.Widgets[k]) {
				id = "pdff-" + name + strconv.Itoa(max(k, 0))
				el.SetAttribute("id", id)
			}
		}
	})
	if id == "" {
		tp.t.Fatalf("no control for %q", name)
	}
	return id
}

func pdfFormOf(tp *testPage) (f *pdfform.Form) {
	tp.do(func(d *Doc) { f = d.ds.pdf.fm.form })
	return f
}

func formField(t *testing.T, f *pdfform.Form, name string) *pdfform.Field {
	t.Helper()
	for _, fd := range f.Fields {
		if fd.Name == name {
			return fd
		}
	}
	t.Fatalf("no field %q", name)
	return nil
}

// waitFormBitmap waits until page i's bitmap shows the current values.
func waitFormBitmap(tp *testPage, i int) {
	tp.t.Helper()
	tp.waitFor("form bitmap", func(d *Doc) bool {
		v := d.ds.pdf
		d.ds.p.dirty = true
		d.ds.loadGen++
		bm := v.bitmaps[i]
		return bm != nil && bm.fgen >= v.fm.gen(i) && len(v.fm.pend) == 0
	})
}

func TestPDFFormFill(t *testing.T) {
	orig := formPDF("")
	s := pdfServer(t, orig)
	m, _ := newDownloadManager(t)
	var fmu sync.Mutex
	var frame *image.RGBA
	tp := newTestPage(t, false, func(c *Config) {
		c.Width, c.Height = 1000, 1150
		c.Downloads = m
		c.OnFrame = func(img *image.RGBA, _ image.Rectangle) {
			fmu.Lock()
			frame = image.NewRGBA(img.Rect)
			copy(frame.Pix, img.Pix)
			fmu.Unlock()
		}
	})
	shots := os.Getenv("PDFFORM_SHOTS")
	shot := func(name string) {
		if shots == "" {
			return
		}
		tp.do(func(d *Doc) { d.ds.p.dirty = true; d.ds.loadGen++ })
		tp.idle()
		fmu.Lock()
		defer fmu.Unlock()
		if frame == nil {
			return
		}
		if f, err := os.Create(filepath.Join(shots, name)); err == nil {
			png.Encode(f, frame)
			f.Close()
		}
	}
	tp.load(s.URL + "/form.pdf")
	tp.waitFor("viewer", func(d *Doc) bool { return d.ds.pdf != nil && d.ds.pdf.bind() && d.ds.pdf.bitmaps[0] != nil })
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		if v.fm == nil {
			t.Fatal("no form")
		}
		if d.ds.doc.GetElementByID("xfa") != nil {
			t.Errorf("XFA notice on an AcroForm")
		}
		n := 0
		for c := v.fm.layers[0].FirstChild; c != nil; c = c.NextSibling {
			if c.Type == dom.ElementNode {
				n++
			}
		}
		if n != 7 {
			t.Errorf("%d controls on page 1, want 7", n)
		}
	})
	shot("form-0-loaded.png")
	f := pdfFormOf(tp)

	// typing into the text field, then Tab to the comb field
	tp.click(formControl(tp, "name", 0))
	tp.typeText("Jöhn")
	shot("form-1-typing.png")
	tp.key("Tab", 0)
	tp.waitFor("value", func(d *Doc) bool { return f.Text(formField(t, f, "name")) == "Jöhn" })
	tp.do(func(d *Doc) {
		foc := d.ds.doc.Focused()
		if w := d.ds.pdf.fm.byEl[foc]; w == nil || w.Field.Name != "zip" {
			t.Errorf("Tab focused %v, want the zip field", foc)
		}
	})
	// input method composition into the comb field (maxlength 5)
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionStart})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionUpdate, Text: "750", Cursor: 3})
	tp.SendInput(platform.CompositionEvent{Kind: platform.CompositionEnd})
	tp.SendInput(platform.KeyEvent{Key: "75001", Text: "75001", Down: true})
	tp.SendInput(platform.KeyEvent{Key: "75001", Down: false})
	tp.typeText("99") // over maxlength: dropped
	tp.waitFor("ime value", func(d *Doc) bool { return f.Text(formField(t, f, "zip")) == "75001" })

	// check box, radio, combo box
	tp.click(formControl(tp, "agree", 0))
	tp.waitFor("checked", func(d *Doc) bool { return f.Checked(formField(t, f, "agree").Widgets[0]) })
	color := formField(t, f, "color")
	tp.click(formControl(tp, "color", 1))
	tp.waitFor("radio", func(d *Doc) bool { return f.Checked(color.Widgets[1]) && !f.Checked(color.Widgets[0]) })
	tp.click(formControl(tp, "color", 0))
	tp.waitFor("radio 2", func(d *Doc) bool { return f.Checked(color.Widgets[0]) && !f.Checked(color.Widgets[1]) })
	countryID := formControl(tp, "country", 0)
	tp.do(func(d *Doc) {
		sel := d.ds.doc.GetElementByID(countryID)
		sel.SetSelectedIndex(3) // after the empty entry: "United States"
		ev := dom.NewEvent("change", true, false)
		d.ds.dispatch(sel, ev)
	})
	if v := f.Value(formField(t, f, "country")); len(v) != 1 || v[0] != "us" {
		t.Errorf("combo value %v", v)
	}
	tp.do(func(d *Doc) { d.ds.focus(nil, false) })
	waitFormBitmap(tp, 0)
	shot("form-2-filled.png")
	// the page bitmap shows the values: dark blue text where "name" is
	tp.do(func(d *Doc) {
		v := d.ds.pdf
		bm := v.bitmaps[0]
		sc := bm.scale
		blue := 0
		for y := int((792 - 704) * sc); y < int((792-680)*sc); y++ {
			for x := int(72 * sc); x < int(300*sc); x++ {
				c := bm.img.RGBAAt(x, y)
				if c.B > 100 && c.R < 60 && c.G < 60 {
					blue++
				}
			}
		}
		if blue < 20 {
			t.Errorf("the filled value is not drawn (%d blue px)", blue)
		}
	})

	// an untrusted input event changes nothing
	nameID := formControl(tp, "name", 0)
	tp.do(func(d *Doc) {
		el := d.ds.doc.GetElementByID(nameID)
		el.SetValue("evil")
		dom.Dispatch(el, dom.NewEvent("input", true, false), invokeGoListener)
	})
	if got := f.Text(formField(t, f, "name")); got != "Jöhn" {
		t.Errorf("untrusted input applied: %q", got)
	}
	tp.do(func(d *Doc) { d.ds.doc.GetElementByID(nameID).SetValue("Jöhn") })

	// download: the filled document, as an incremental update
	clickPDFButton(tp, "download")
	items := waitDownloads(t, m, 1)
	got := []byte(readDownload(t, items[0]))
	if !bytes.HasPrefix(got, orig) || len(got) <= len(orig) {
		t.Fatalf("download: %d bytes, not an update of the %d original bytes", len(got), len(orig))
	}
	doc, err := pdfread.Open(got, pdfread.Options{})
	if err != nil {
		t.Fatal(err)
	}
	f2 := pdfform.Load(doc, nil)
	for name, want := range map[string]string{"name": "Jöhn", "zip": "75001", "agree": "Yes", "color": "red", "country": "us"} {
		if v := f2.Value(formField(t, f2, name)); len(v) != 1 || v[0] != want {
			t.Errorf("saved %s = %v, want %q", name, v, want)
		}
	}
	if shots != "" {
		os.WriteFile(filepath.Join(shots, "form-saved.pdf"), got, 0o644)
	}

	// print renders the values
	tp.do(func(d *Doc) {
		img := d.ds.pdf.printBitmap(0)
		if img == nil {
			t.Fatal("no print bitmap")
		}
		sc := float64(img.Rect.Dx()) / 612
		blue := 0
		for y := int((792 - 704) * sc); y < int((792-680)*sc); y++ {
			for x := int(72 * sc); x < int(300*sc); x++ {
				if c := img.RGBAAt(x, y); c.B > 100 && c.R < 60 && c.G < 60 {
					blue++
				}
			}
		}
		if blue < 20 {
			t.Errorf("print bitmap without the value (%d px)", blue)
		}
	})

	// the reset button
	tp.click(formControl(tp, "reset", 0))
	tp.waitFor("reset", func(d *Doc) bool { return f.Text(formField(t, f, "name")) == "" })
	agreeID := formControl(tp, "agree", 0)
	tp.do(func(d *Doc) {
		if v := d.ds.doc.GetElementByID(nameID).Value(); v != "" {
			t.Errorf("control not reset: %q", v)
		}
		if d.ds.doc.GetElementByID(agreeID).Checked() {
			t.Errorf("check box not reset")
		}
	})
}

func TestPDFFormXFANotice(t *testing.T) {
	objs := "%PDF-1.7\n1 0 obj\n<< /Type /Catalog /Pages 2 0 R /AcroForm << /Fields [] /XFA 4 0 R >> /NeedsRendering true >>\nendobj\n" +
		"2 0 obj\n<< /Type /Pages /Kids [3 0 R] /Count 1 >>\nendobj\n3 0 obj\n<< /Type /Page /Parent 2 0 R /MediaBox [0 0 612 792] >>\nendobj\n" +
		"4 0 obj\n<< /Length 10 >>\nstream\n<xdp:xdp/>\nendstream\nendobj\ntrailer\n<< /Root 1 0 R >>\n%%EOF\n"
	s := pdfServer(t, []byte(objs))
	tp := newTestPage(t, false)
	tp.load(s.URL + "/xfa.pdf")
	tp.do(func(d *Doc) {
		n := d.ds.doc.GetElementByID("xfa")
		if n == nil || !strings.Contains(n.TextContent(), "XFA") {
			t.Errorf("no XFA notice")
		}
	})
}

// TestPDFFormShots fills a real form (PDFFORM_FILE) by typing into its
// first text fields and writes screenshots and the saved PDF to
// PDFFORM_SHOTS (dev only).
func TestPDFFormShots(t *testing.T) {
	file, dir := os.Getenv("PDFFORM_FILE"), os.Getenv("PDFFORM_SHOTS")
	if file == "" || dir == "" {
		t.Skip("PDFFORM_FILE / PDFFORM_SHOTS not set")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	base := strings.TrimSuffix(filepath.Base(file), ".pdf")
	s := pdfServer(t, data)
	m, _ := newDownloadManager(t)
	var fmu sync.Mutex
	var frame *image.RGBA
	tp := newTestPage(t, false, func(c *Config) {
		c.Width, c.Height = 1100, 1000
		c.Downloads = m
		c.OnFrame = func(img *image.RGBA, _ image.Rectangle) {
			fmu.Lock()
			frame = image.NewRGBA(img.Rect)
			copy(frame.Pix, img.Pix)
			fmu.Unlock()
		}
	})
	shot := func(name string) {
		tp.do(func(d *Doc) { d.ds.p.dirty = true; d.ds.loadGen++ })
		tp.idle()
		fmu.Lock()
		defer fmu.Unlock()
		if f, err := os.Create(filepath.Join(dir, base+"-"+name)); err == nil {
			png.Encode(f, frame)
			f.Close()
		}
	}
	tp.load(s.URL + "/" + filepath.Base(file))
	tp.waitFor("viewer", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bind() && d.ds.pdf.bitmaps[0] != nil
	})
	shot("0-loaded.png")
	var ids []string
	var checks []string
	tp.do(func(d *Doc) {
		pf := d.ds.pdf.fm
		if pf == nil {
			return
		}
		for i, w := range pf.form.Widgets(0) {
			el := pf.els[w.Index()]
			if el == nil {
				continue
			}
			id := "pdff-" + strconv.Itoa(i)
			el.SetAttribute("id", id)
			switch {
			case el.IsHTMLElement("input") && el.InputType() == "text" && len(ids) < 6:
				ids = append(ids, id)
			case el.IsHTMLElement("input") && el.InputType() == "checkbox" && len(checks) < 2:
				checks = append(checks, id)
			}
		}
	})
	if len(ids) == 0 {
		t.Skip("no text field on page 1")
	}
	for k, id := range ids {
		tp.click(id)
		if k == 0 {
			tp.do(func(d *Doc) {
				if n := d.ds.doc.Focused(); n != nil {
					n.SetValue("")
					d.ds.syncEdit(n)
				}
			})
			tp.typeText("Jeanne Dupré")
			shot("1-typing.png")
			continue
		}
		tp.typeText("Test " + strconv.Itoa(k) + " 123")
	}
	for _, id := range checks {
		tp.click(id)
		tp.do(func(d *Doc) {
			el := d.ds.doc.GetElementByID(id)
			w := d.ds.pdf.fm.byEl[el]
			t.Logf("check box %s (%s, on state %q): checked %v, form %v; style %s", id, w.Field.Name, w.OnState, el.Checked(), d.ds.pdf.fm.form.Checked(w), el.GetAttr("style"))
		})
	}
	tp.do(func(d *Doc) { d.ds.focus(nil, false) })
	waitFormBitmap(tp, 0)
	shot("2-filled.png")
	clickPDFButton(tp, "download")
	items := waitDownloads(t, m, 1)
	out := []byte(readDownload(t, items[0]))
	if !bytes.HasPrefix(out, data) {
		t.Errorf("original bytes changed")
	}
	os.WriteFile(filepath.Join(dir, base+"-saved.pdf"), out, 0o644)
	t.Logf("saved %d bytes (original %d)", len(out), len(data))
	// re-open the saved file in the viewer
	s2 := pdfServer(t, out)
	tp.load(s2.URL + "/" + base + "-saved.pdf")
	tp.waitFor("viewer 2", func(d *Doc) bool {
		d.ds.p.dirty = true
		return d.ds.pdf != nil && d.ds.pdf.bind() && d.ds.pdf.bitmaps[0] != nil
	})
	shot("3-reopened.png")
}
