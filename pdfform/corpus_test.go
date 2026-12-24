package pdfform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/pdfread"
)

// TestCorpusFill is a dev-only check over real forms: every PDF in
// $PDFFORM_CORPUS is loaded, every editable field filled, the result
// saved to $PDFFORM_OUT (when set), re-opened and compared.
func TestCorpusFill(t *testing.T) {
	dir := os.Getenv("PDFFORM_CORPUS")
	if dir == "" {
		t.Skip("PDFFORM_CORPUS not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.pdf"))
	for _, path := range files {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		name := filepath.Base(path)
		doc, err := pdfread.Open(data, pdfread.Options{})
		if err != nil {
			t.Errorf("%s: open: %v", name, err)
			continue
		}
		f := Load(doc, nil)
		if f == nil {
			t.Logf("%s: no form", name)
			continue
		}
		kinds := map[Kind]int{}
		for _, fd := range f.Fields {
			kinds[fd.Kind]++
		}
		t.Logf("%s: %d fields %v, %d widgets, XFA=%v NeedsXFA=%v NeedAppearances=%v signed=%v",
			name, len(f.Fields), kinds, len(f.widgets), f.XFA, f.NeedsXFA, f.NeedAppearances, f.Signed)
		want := fillAll(f)
		for p := 0; p < doc.NumPages(); p++ {
			for _, w := range f.Widgets(p) {
				f.Appearance(w.Ref)
			}
		}
		out, err := f.Save()
		if err != nil {
			t.Errorf("%s: save: %v", name, err)
			continue
		}
		if !strings.HasPrefix(string(out), string(data)) {
			t.Errorf("%s: original bytes changed", name)
		}
		if o := os.Getenv("PDFFORM_OUT"); o != "" {
			os.WriteFile(filepath.Join(o, strings.TrimSuffix(name, ".pdf")+"-filled.pdf"), out, 0o644)
		}
		doc2, err := pdfread.Open(out, pdfread.Options{})
		if err != nil {
			t.Errorf("%s: reopen: %v", name, err)
			continue
		}
		f2 := Load(doc2, nil)
		if f2 == nil {
			t.Errorf("%s: reopened without form", name)
			continue
		}
		got := map[string][]string{}
		for _, fd := range f2.Fields {
			got[fd.Name] = f2.Value(fd)
		}
		bad := 0
		for k, v := range want {
			if !equalStrings(got[k], v) {
				if bad < 5 {
					t.Errorf("%s: field %q = %q after save, want %q", name, k, got[k], v)
				}
				bad++
			}
		}
		if f2.XFA && f.XFA && !f.NeedsXFA {
			t.Errorf("%s: XFA kept in a filled hybrid form", name)
		}
	}
}

// fillAll fills every editable field with a value and returns the
// expected values by name.
func fillAll(f *Form) map[string][]string {
	want := map[string][]string{}
	for i, fd := range f.Fields {
		if fd.ReadOnly() {
			continue
		}
		switch fd.Kind {
		case Text:
			v := "Test é " + fd.Name
			if fd.Flags&FlagComb != 0 || fd.MaxLen > 0 && fd.MaxLen < 12 {
				v = "1234567890123"
			}
			f.SetText(fd, v)
		case Check, Radio:
			f.SetChecked(fd.Widgets[i%len(fd.Widgets)], true)
		case Combo, List:
			if len(fd.Options) > 0 {
				f.SetChoice(fd, []int{len(fd.Options) - 1})
			}
		default:
			continue
		}
		want[fd.Name] = f.Value(fd)
	}
	return want
}
