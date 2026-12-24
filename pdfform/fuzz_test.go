package pdfform

import (
	"strings"
	"testing"
	"time"

	"browser/pdfread"
)

// FuzzForm loads a form from hostile bytes, generates every appearance,
// changes every field and saves: no panic, no hang, bounded output.
func FuzzForm(f *testing.F) {
	f.Add(testForm("", false))
	f.Add(testForm("/XFA 6 0 R /NeedAppearances true", true))
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<20 {
			return
		}
		doc, err := pdfread.Open(data, pdfread.Options{MaxObjects: 1 << 16})
		if err != nil {
			return
		}
		start := time.Now()
		fm := Load(doc, nil)
		if fm == nil {
			return
		}
		for p := 0; p < min(doc.NumPages(), 50); p++ {
			for _, w := range fm.Widgets(p) {
				fm.Appearance(w.Ref)
			}
		}
		for i, fd := range fm.Fields {
			switch fd.Kind {
			case Text, Combo:
				fm.SetText(fd, strings.Repeat("Wy é ", i%50))
			case Check, Radio:
				fm.SetChecked(fd.Widgets[0], true)
			case List:
				fm.SetChoice(fd, []int{0, 1})
			}
		}
		for p := 0; p < min(doc.NumPages(), 50); p++ {
			for _, w := range fm.Widgets(p) {
				if s := fm.Appearance(w.Ref); s != nil && len(s.Raw()) > maxAPBytes {
					t.Fatalf("appearance of %d bytes", len(s.Raw()))
				}
			}
		}
		out, err := fm.Save()
		if err == nil && len(out) > 0 {
			if _, err := pdfread.Open(out, pdfread.Options{MaxObjects: 1 << 17}); err != nil {
				t.Errorf("saved file does not open: %v", err)
			}
		}
		if d := time.Since(start); d > 10*time.Second {
			t.Fatalf("took %v", d)
		}
	})
}

// FuzzAppearance generates appearances for hostile values, default
// appearance strings and widget geometry.
func FuzzAppearance(f *testing.F) {
	f.Add("/Helv 0 Tf 0 g", "hello world", 100.0, 20.0, 0, 0, 0)
	f.Add("/Helv 12 Tf 1 0 0 rg", "a\nb\nc", 50.0, 300.0, FlagMultiline, 2, 90)
	f.Add("/ZaDb 0 Tf", "12345", 0.1, 1e4, FlagComb, 1, 270)
	f.Fuzz(func(t *testing.T, daStr, value string, w, h float64, flags, q, rot int) {
		doc, err := pdfread.Open(testForm("", false), pdfread.Options{})
		if err != nil {
			t.Fatal(err)
		}
		fm := Load(doc, nil)
		for _, fd := range fm.Fields {
			fd.Flags = flags
			fd.MaxLen = len(value) % 40
			for _, wd := range fd.Widgets {
				wd.DA = daStr
				wd.Q = q
				wd.Rotate = ((rot%360 + 360) % 360) / 90 * 90
				wd.Rect = pdfread.Rect{X0: 0, Y0: 0, X1: w, Y1: h}
			}
			fm.mu.Lock()
			fd.value = []string{clip(value, MaxValueBytes)}
			fm.mu.Unlock()
			for _, wd := range fd.Widgets {
				if s := fm.generate(wd, fd.value); s != nil && len(s.Raw()) > maxAPBytes {
					t.Fatalf("appearance of %d bytes", len(s.Raw()))
				}
				fm.buttonAppearance(wd, true)
			}
		}
	})
}
