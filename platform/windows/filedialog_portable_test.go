package windows

import (
	"encoding/binary"
	"strings"
	"testing"
	"unicode/utf16"

	"browser/platform/internal/ptypes"
)

// Method order from shobjidl_core.h / objidl.h / oleidl.h.
var fileDialogMethods = map[string][]string{
	"IFileOpenDialog": {"QueryInterface", "AddRef", "Release", "Show", // IModalWindow
		"SetFileTypes", "SetFileTypeIndex", "GetFileTypeIndex", "Advise", "Unadvise", "SetOptions", "GetOptions",
		"SetDefaultFolder", "SetFolder", "GetFolder", "GetCurrentSelection", "SetFileName", "GetFileName",
		"SetTitle", "SetOkButtonLabel", "SetFileNameLabel", "GetResult", "AddPlace", "SetDefaultExtension",
		"Close", "SetClientGuid", "ClearClientData", "SetFilter", // IFileDialog
		"GetResults", "GetSelectedItems"},
	"IShellItem": {"QueryInterface", "AddRef", "Release", "BindToHandler", "GetParent", "GetDisplayName",
		"GetAttributes", "Compare"},
	"IShellItemArray": {"QueryInterface", "AddRef", "Release", "BindToHandler", "GetPropertyStore",
		"GetPropertyDescriptionList", "GetAttributes", "GetCount", "GetItemAt", "EnumItems"},
	"IDataObject": {"QueryInterface", "AddRef", "Release", "GetData", "GetDataHere", "QueryGetData",
		"GetCanonicalFormatEtc", "SetData", "EnumFormatEtc", "DAdvise", "DUnadvise", "EnumDAdvise"},
}

func TestFileDialogSlots(t *testing.T) {
	for _, c := range []struct {
		iface, method string
		slot          int
	}{
		{"IFileOpenDialog", "Show", vtFDShow},
		{"IFileOpenDialog", "SetFileTypes", vtFDSetFileTypes},
		{"IFileOpenDialog", "SetFileTypeIndex", vtFDSetFileTypeIndex},
		{"IFileOpenDialog", "SetOptions", vtFDSetOptions},
		{"IFileOpenDialog", "GetOptions", vtFDGetOptions},
		{"IFileOpenDialog", "SetFolder", vtFDSetFolder},
		{"IFileOpenDialog", "SetFileName", vtFDSetFileName},
		{"IFileOpenDialog", "SetTitle", vtFDSetTitle},
		{"IFileOpenDialog", "GetResult", vtFDGetResult},
		{"IFileOpenDialog", "SetDefaultExtension", vtFDSetDefaultExtension},
		{"IFileOpenDialog", "GetResults", vtFODGetResults},
		{"IShellItem", "GetDisplayName", vtSIGetDisplayName},
		{"IShellItemArray", "GetCount", vtSIAGetCount},
		{"IShellItemArray", "GetItemAt", vtSIAGetItemAt},
		{"IDataObject", "GetData", vtDOGetData},
		{"IDataObject", "QueryGetData", vtDOQueryGetData},
	} {
		idx := -1
		for i, m := range fileDialogMethods[c.iface] {
			if m == c.method {
				idx = i
			}
		}
		if idx != c.slot {
			t.Errorf("%s::%s: slot %d, header order says %d", c.iface, c.method, c.slot, idx)
		}
	}
}

func TestBuildFilterSpecs(t *testing.T) {
	got := buildFilterSpecs([]ptypes.FileFilter{
		{Name: "Images", Patterns: []string{"*.PNG", "*.jpg", "*.png", "bad;pat", "a/b", ""}},
		{MIME: []string{"video/*"}},
		{Name: "Nothing usable", Patterns: []string{"x;y"}},
		{Name: "PDF (*.pdf)", Patterns: []string{"*.pdf"}},
		{Name: "evil\x00\nname", Patterns: []string{"*.txt"}},
	})
	if len(got) != 5 {
		t.Fatalf("got %d specs: %+v", len(got), got)
	}
	if got[0].Spec != "*.png;*.jpg" || got[0].Name != "Images (*.png; *.jpg)" {
		t.Errorf("images: %+v", got[0])
	}
	if !strings.HasPrefix(got[1].Spec, "*.mp4;*.webm") || !strings.Contains(got[1].Name, "*.mp4") {
		t.Errorf("video/*: %+v", got[1])
	}
	if got[2].Name != "PDF (*.pdf)" || got[2].Spec != "*.pdf" {
		t.Errorf("named with spec: %+v", got[2])
	}
	if strings.ContainsAny(got[3].Name, "\x00\n") {
		t.Errorf("control chars kept: %q", got[3].Name)
	}
	if last := got[len(got)-1]; last.Spec != "*.*" {
		t.Errorf("last is not All files: %+v", last)
	}
	if g := buildFilterSpecs(nil); len(g) != 1 || g[0].Spec != "*.*" {
		t.Errorf("no filters: %+v", g)
	}
	many := make([]ptypes.FileFilter, 500)
	for i := range many {
		many[i] = ptypes.FileFilter{Patterns: []string{"*.x", strings.Repeat("y", 300)}}
	}
	if g := buildFilterSpecs(many); len(g) != maxDialogFilters+1 {
		t.Errorf("filters not bounded: %d", len(g))
	}
	long := ptypes.FileFilter{Name: strings.Repeat("n", 1000)}
	for i := 0; i < 2000; i++ {
		long.Patterns = append(long.Patterns, "*.e"+strings.Repeat("x", i%50)+string(rune('a'+i%26)))
	}
	g := buildFilterSpecs([]ptypes.FileFilter{long})
	if len([]rune(g[0].Name)) > maxFilterNameLen || len(g[0].Spec) > maxFilterSpecLen || strings.HasSuffix(g[0].Spec, ";") {
		t.Errorf("long filter not bounded: name %d spec %d", len(g[0].Name), len(g[0].Spec))
	}
}

func TestDefaultExtension(t *testing.T) {
	for _, c := range []struct {
		opts ptypes.SaveFileOptions
		want string
	}{
		{ptypes.SaveFileOptions{Name: "page.pdf", Filters: []ptypes.FileFilter{{Patterns: []string{"*.pdf"}}}}, "pdf"},
		{ptypes.SaveFileOptions{Name: "a.tar.gz"}, "gz"},
		{ptypes.SaveFileOptions{Name: "noext"}, ""},
		{ptypes.SaveFileOptions{Name: "x.HTML", Filters: []ptypes.FileFilter{{Patterns: []string{"*"}}}}, "html"},
		{ptypes.SaveFileOptions{Name: "x", Filters: []ptypes.FileFilter{{MIME: []string{"image/*"}}}}, "png"},
	} {
		if got := defaultExtension(c.opts); got != c.want {
			t.Errorf("%+v: %q, want %q", c.opts, got, c.want)
		}
	}
}

func TestDialogError(t *testing.T) {
	if c, err := dialogError("Show", 0); c || err != nil {
		t.Error("S_OK")
	}
	if c, err := dialogError("Show", 1); c || err != nil {
		t.Error("S_FALSE")
	}
	if c, err := dialogError("Show", 0x800704C7); !c || err != nil {
		t.Error("ERROR_CANCELLED must be a cancel")
	}
	if c, err := dialogError("Show", 0x80004005); c || err == nil {
		t.Error("E_FAIL must be an error")
	}
	// a sign-extended HRESULT from a 64-bit return register
	if c, _ := dialogError("Show", uintptr(uint64(0xFFFFFFFF800704C7)&uint64(^uintptr(0)))); !c {
		t.Error("sign-extended ERROR_CANCELLED")
	}
}

func TestCleanDialogName(t *testing.T) {
	for in, want := range map[string]string{
		"report.pdf":          "report.pdf",
		`C:\x\y\z.txt`:        "z.txt",
		"a/b/../c?.pdf":       "c_.pdf",
		"name.  ":             "name",
		"tab\there<>:\"|*.md": "tab_here______.md",
	} {
		if got := cleanDialogName(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func mkDropFiles(wide bool, paths ...string) []byte {
	b := make([]byte, dropFilesHeader)
	binary.LittleEndian.PutUint32(b, dropFilesHeader)
	if wide {
		binary.LittleEndian.PutUint32(b[16:], 1)
	}
	for _, p := range append(paths, "") {
		if wide {
			for _, u := range utf16.Encode([]rune(p)) {
				b = binary.LittleEndian.AppendUint16(b, u)
			}
			b = append(b, 0, 0)
		} else {
			b = append(append(b, p...), 0)
		}
	}
	return b
}

func TestDecodeHDROP(t *testing.T) {
	got := decodeHDROP(mkDropFiles(true, `C:\Users\me\notes.txt`, `\\srv\share\é.png`, `relative.txt`, `D:/x`), 100)
	want := []string{`C:\Users\me\notes.txt`, `\\srv\share\é.png`, `D:/x`}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("wide: %q", got)
	}
	if got := decodeHDROP(mkDropFiles(false, `C:\a.txt`, `C:\b.txt`), 100); len(got) != 2 || got[1] != `C:\b.txt` {
		t.Errorf("ansi: %q", got)
	}
	if got := decodeHDROP(mkDropFiles(true, `C:\a`, `C:\b`, `C:\c`), 2); len(got) != 2 {
		t.Errorf("max: %q", got)
	}
	// hostile blocks
	full := mkDropFiles(true, `C:\a.txt`, `C:\b.txt`)
	for i := 0; i <= len(full); i++ {
		decodeHDROP(full[:i], 100) // truncated: no panic
	}
	bad := append([]byte(nil), full...)
	binary.LittleEndian.PutUint32(bad, 0xFFFFFFF0)
	if decodeHDROP(bad, 100) != nil {
		t.Error("bad offset accepted")
	}
	binary.LittleEndian.PutUint32(bad, 3)
	if decodeHDROP(bad, 100) != nil {
		t.Error("offset inside header accepted")
	}
	// no terminator, unpaired surrogate
	nt := mkDropFiles(true)
	nt = nt[:dropFilesHeader]
	nt = binary.LittleEndian.AppendUint16(nt, 'C')
	nt = binary.LittleEndian.AppendUint16(nt, ':')
	nt = binary.LittleEndian.AppendUint16(nt, '\\')
	nt = binary.LittleEndian.AppendUint16(nt, 0xD800)
	if got := decodeHDROP(nt, 100); len(got) != 0 {
		t.Errorf("unterminated: %q", got)
	}
}

func FuzzDecodeHDROP(f *testing.F) {
	f.Add(mkDropFiles(true, `C:\a.txt`))
	f.Add(mkDropFiles(false, `C:\a.txt`, `\\x\y`))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, p := range decodeHDROP(b, 10) {
			if !isAbsWinPath(p) || len(p) > 4*maxDropPathLen {
				t.Fatalf("bad path %q", p)
			}
		}
		decodeUTF16Z(b, 100)
	})
}

func TestDecodeUTF16Z(t *testing.T) {
	var b []byte
	for _, u := range utf16.Encode([]rune("héllo\r\nwörld 😀")) {
		b = binary.LittleEndian.AppendUint16(b, u)
	}
	b = append(b, 0, 0, 'x', 0)
	if got := decodeUTF16Z(b, 100); got != "héllo\nwörld 😀" {
		t.Errorf("%q", got)
	}
	if got := decodeUTF16Z(b, 3); got != "hél" {
		t.Errorf("bounded: %q", got)
	}
	if got := decodeUTF16Z([]byte{'a'}, 10); got != "" {
		t.Errorf("odd length: %q", got)
	}
}

func TestDropHelpers(t *testing.T) {
	if chooseDropEffect(dropEffectCopy|dropEffectMove|dropEffectLink, true) != dropEffectCopy {
		t.Error("copy preferred")
	}
	if chooseDropEffect(dropEffectMove, true) != dropEffectMove || chooseDropEffect(dropEffectLink|dropEffectMove, true) != dropEffectLink {
		t.Error("fallback effects")
	}
	if chooseDropEffect(dropEffectCopy, false) != dropEffectNone || chooseDropEffect(0, true) != dropEffectNone {
		t.Error("none")
	}
	if m := keyStateMods(dragKeyShift | dragKeyControl | dragKeyAlt | 1); m != ptypes.ModShift|ptypes.ModCtrl|ptypes.ModAlt {
		t.Errorf("mods %v", m)
	}
	neg := int32(-5)
	pt := uint64(uint32(neg)) | uint64(uint32(1234))<<32
	if x, y := unpackPointL(pt); x != -5 || y != 1234 {
		t.Errorf("point %d,%d", x, y)
	}
	got := splitDropURLs("https://example.com/a\r\n# comment\nfile:///C:/x\nnot a url\njavascript:alert(1)\n\nmailto:x@y", 10)
	if strings.Join(got, "|") != "https://example.com/a|mailto:x@y" {
		t.Errorf("urls %q", got)
	}
}
