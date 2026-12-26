package text

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"unicode/utf16"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
)

// ---- synthetic font files ----

// nameTable builds a format-0 name table (Windows, English) with the
// family, subfamily, full and PostScript names.
func nameTable(family, sub string) []byte {
	type rec struct {
		id  uint16
		val string
	}
	recs := []rec{{1, family}, {2, sub}, {4, family + " " + sub}, {6, "PS-" + sub}}
	var strs []byte
	hdr := make([]byte, 6+12*len(recs))
	binary.BigEndian.PutUint16(hdr[2:], uint16(len(recs)))
	binary.BigEndian.PutUint16(hdr[4:], uint16(len(hdr)))
	for i, r := range recs {
		var enc []byte
		for _, u := range utf16.Encode([]rune(r.val)) {
			enc = binary.BigEndian.AppendUint16(enc, u)
		}
		e := hdr[6+12*i:]
		binary.BigEndian.PutUint16(e[0:], 3)
		binary.BigEndian.PutUint16(e[2:], 1)
		binary.BigEndian.PutUint16(e[4:], 0x409)
		binary.BigEndian.PutUint16(e[6:], r.id)
		binary.BigEndian.PutUint16(e[8:], uint16(len(enc)))
		binary.BigEndian.PutUint16(e[10:], uint16(len(strs)))
		strs = append(strs, enc...)
	}
	return append(hdr, strs...)
}

// renamed returns src (a plain sfnt) with its name table replaced.
func renamed(t testing.TB, src []byte, family, sub string) []byte {
	t.Helper()
	d, err := openDir(bytes.NewReader(src), int64(len(src)), 0)
	if err != nil {
		t.Fatal(err)
	}
	tables := map[string][]byte{}
	for tag := range d.tables {
		b, err := d.table(tag, len(src))
		if err != nil {
			t.Fatal(err)
		}
		tables[tag] = b
	}
	tables["name"] = nameTable(family, sub)
	return buildSFNT(binary.BigEndian.Uint32(src), tables)
}

// buildTTC concatenates plain sfnt fonts into a TrueType collection.
func buildTTC(fonts ...[]byte) []byte {
	out := make([]byte, 12+4*len(fonts))
	copy(out, "ttcf")
	binary.BigEndian.PutUint32(out[4:], 0x00010000)
	binary.BigEndian.PutUint32(out[8:], uint32(len(fonts)))
	for i, f := range fonts {
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
		base := len(out)
		binary.BigEndian.PutUint32(out[12+4*i:], uint32(base))
		out = append(out, f...)
		n := int(binary.BigEndian.Uint16(f[4:]))
		for j := 0; j < n; j++ {
			r := base + 12 + 16*j + 8
			binary.BigEndian.PutUint32(out[r:], binary.BigEndian.Uint32(out[r:])+uint32(base))
		}
	}
	return out
}

// buildDfont wraps fonts as 'sfnt' resources of a Mac resource fork.
func buildDfont(fonts ...[]byte) []byte {
	const dataOff = 256
	var data []byte
	var offs []int
	for _, f := range fonts {
		offs = append(offs, len(data))
		data = binary.BigEndian.AppendUint32(data, uint32(len(f)))
		data = append(data, f...)
	}
	m := make([]byte, 28)
	binary.BigEndian.PutUint16(m[24:], 28)  // type list offset
	binary.BigEndian.PutUint16(m[26:], 0)   // name list offset (unused)
	m = binary.BigEndian.AppendUint16(m, 0) // one type
	m = append(m, "sfnt"...)
	m = binary.BigEndian.AppendUint16(m, uint16(len(fonts)-1))
	m = binary.BigEndian.AppendUint16(m, 2+8) // ref list, from type list
	for i, o := range offs {
		m = binary.BigEndian.AppendUint16(m, uint16(128+i))
		m = binary.BigEndian.AppendUint16(m, 0xFFFF)
		m = binary.BigEndian.AppendUint32(m, uint32(o)) // attrs (0) + 24-bit offset
		m = binary.BigEndian.AppendUint32(m, 0)
	}
	out := make([]byte, dataOff)
	binary.BigEndian.PutUint32(out[0:], dataOff)
	binary.BigEndian.PutUint32(out[4:], uint32(dataOff+len(data)))
	binary.BigEndian.PutUint32(out[8:], uint32(len(data)))
	binary.BigEndian.PutUint32(out[12:], uint32(len(m)))
	out = append(out, data...)
	return append(out, m...)
}

func writeFile(t testing.TB, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func primaryFamily(f Face) string { return baseFace(f).Family() }

// checkRenders shapes "Hag" with f and fails if nothing has an outline.
func checkRenders(t *testing.T, f Face) {
	t.Helper()
	gs := Shape(f, 16, "Hag", ShapeOptions{})
	if len(gs) != 3 || gs.Width() <= 0 {
		t.Fatalf("%s: shaped %d glyphs, width %v", primaryFamily(f), len(gs), gs.Width())
	}
	if p := baseFace(f).GlyphPath(gs[0].ID); p == nil || p.Bounds().Empty() {
		t.Fatalf("%s: no outline for H", primaryFamily(f))
	}
}

// ---- tests ----

func TestFontDirsFor(t *testing.T) {
	env := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }
	got := fontDirsFor("windows", env(map[string]string{`WINDIR`: `D:\Win`, `LOCALAPPDATA`: `C:\Users\u\AppData\Local`}), `C:\Users\u`)
	want := []string{filepath.Join(`D:\Win`, "Fonts"), filepath.Join(`C:\Users\u\AppData\Local`, "Microsoft", "Windows", "Fonts")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("windows: %q, want %q", got, want)
	}
	got = fontDirsFor("windows", env(map[string]string{"SystemRoot": `C:\WINDOWS`}), `C:\Users\u`)
	want = []string{filepath.Join(`C:\WINDOWS`, "Fonts"), filepath.Join(`C:\Users\u`, "AppData", "Local", "Microsoft", "Windows", "Fonts")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("windows/SystemRoot: %q, want %q", got, want)
	}
	if got = fontDirsFor("windows", nil, ""); len(got) != 1 || got[0] != filepath.Join(`C:\Windows`, "Fonts") {
		t.Errorf("windows/no env: %q", got)
	}
	got = fontDirsFor("darwin", nil, "/Users/u")
	want = []string{"/System/Library/Fonts", "/System/Library/Fonts/Supplemental", "/Library/Fonts",
		filepath.Join("/Users/u", "Library", "Fonts"), "/System/Library/AssetsV2/com_apple_MobileAsset_Font*"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("darwin: %q", got)
	}
	got = fontDirsFor("linux", nil, "/home/u")
	want = []string{"/usr/share/fonts", "/usr/local/share/fonts", "/usr/share/texmf/fonts/opentype", filepath.Join("/home/u", ".fonts"), filepath.Join("/home/u", ".local", "share", "fonts")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("linux: %q", got)
	}
}

func TestPlatformFamilyTables(t *testing.T) {
	lin := platformFontsFor("linux")
	if !reflect.DeepEqual(lin.generic["serif"], genericFamilies["serif"]) ||
		!reflect.DeepEqual(lin.fallback, fallbackFamilies) || !reflect.DeepEqual(lin.aliases["arial"], familyAliases["arial"]) {
		t.Error("linux tables changed")
	}
	if platformFontsFor("freebsd") != lin {
		t.Error("unknown GOOS should use the base tables")
	}
	win := platformFontsFor("windows")
	for k, first := range map[string]string{"sans-serif": "Arial", "serif": "Times New Roman", "monospace": "Consolas",
		"system-ui": "Segoe UI", "emoji": "Segoe UI Emoji"} {
		if win.generic[k][0] != first {
			t.Errorf("windows %s: %q", k, win.generic[k])
		}
	}
	if got := win.generic["sans-serif"]; got[len(got)-1] != "Go" {
		t.Errorf("windows sans-serif should keep the Go fallback: %q", got)
	}
	mac := platformFontsFor("darwin")
	for k, first := range map[string]string{"sans-serif": "Helvetica", "serif": "Times", "monospace": "Menlo",
		"emoji": "Apple Color Emoji"} {
		if mac.generic[k][0] != first {
			t.Errorf("darwin %s: %q", k, mac.generic[k])
		}
	}
	if platformFontsFor("ios") != mac {
		t.Error("ios should use the darwin tables")
	}
	idx := func(l []string, s string) int {
		for i, v := range l {
			if v == s {
				return i
			}
		}
		return -1
	}
	for _, c := range []struct {
		l    []string
		a, b string
	}{
		{win.fallback, "Microsoft YaHei", "Malgun Gothic"}, {win.fallback, "Yu Gothic", "Segoe UI Emoji"},
		{win.fallback, "Malgun Gothic", "Noto Color Emoji"},
		{mac.fallback, "PingFang SC", "Apple Color Emoji"}, {mac.fallback, "Hiragino Sans", "Apple SD Gothic Neo"},
	} {
		if ia, ib := idx(c.l, c.a), idx(c.l, c.b); ia < 0 || ib < 0 || ia > ib {
			t.Errorf("fallback order %q (%d) before %q (%d)", c.a, ia, c.b, ib)
		}
	}
	if a := win.aliases["helvetica"]; len(a) == 0 || a[0] != "Arial" {
		t.Errorf("windows helvetica alias %q", a)
	}
	if a := mac.aliases["consolas"]; len(a) == 0 || a[0] != "Menlo" {
		t.Errorf("darwin consolas alias %q", a)
	}
}

// TestWindowsFontDiscovery indexes a fake %WINDIR%\Fonts and per-user
// font directory with the Windows tables.
func TestWindowsFontDiscovery(t *testing.T) {
	root := t.TempDir()
	win, local := filepath.Join(root, "Windows"), filepath.Join(root, "Local")
	fonts := filepath.Join(win, "Fonts")
	writeFile(t, filepath.Join(fonts, "arial.ttf"), renamed(t, goregular.TTF, "Arial", "Regular"))
	writeFile(t, filepath.Join(fonts, "arialbd.ttf"), renamed(t, gobold.TTF, "Arial", "Bold"))
	writeFile(t, filepath.Join(fonts, "CONSOLA.TTF"), renamed(t, gomono.TTF, "Consolas", "Regular"))
	writeFile(t, filepath.Join(fonts, "times.ttc"), buildTTC(
		renamed(t, goregular.TTF, "Times New Roman", "Regular"),
		renamed(t, gomono.TTF, "Yu Gothic", "Regular")))
	colr, err := os.ReadFile("testdata/colrv0.ttf")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(fonts, "seguiemj.ttf"), renamed(t, colr, "Segoe UI Emoji", "Regular"))
	// noise: bitmap fonts, junk with font extensions, desktop.ini
	writeFile(t, filepath.Join(fonts, "desktop.ini"), []byte("[.ShellClassInfo]"))
	writeFile(t, filepath.Join(fonts, "serife.fon"), []byte("MZ\x00\x00"))
	writeFile(t, filepath.Join(fonts, "broken.ttf"), []byte("\x00\x01\x00\x00garbage"))
	writeFile(t, filepath.Join(fonts, "broken.ttc"), []byte("ttcf\x00\x01\x00\x00\x00\x00\x00\x09"))
	writeFile(t, filepath.Join(local, "Microsoft", "Windows", "Fonts", "segoeui.ttf"), renamed(t, goregular.TTF, "Segoe UI", "Regular"))

	env := map[string]string{"WINDIR": win, "LOCALAPPDATA": local}
	db := newFontDB("windows", fontDirsFor("windows", func(k string) string { return env[k] }, ""))

	for fam, want := range map[string]string{
		"sans-serif": "Arial", "serif": "Times New Roman", "monospace": "Consolas", "system-ui": "Segoe UI",
		"Helvetica": "Arial", "Menlo": "Consolas", "-apple-system": "Segoe UI", "emoji": "Segoe UI Emoji",
		"Yu Gothic": "Yu Gothic", "Hiragino Sans": "Yu Gothic", "Apple Color Emoji": "Segoe UI Emoji",
	} {
		f := db.Match([]string{fam}, 400, StyleNormal, 100)
		if got := primaryFamily(f); got != want {
			t.Errorf("%s -> %q, want %q", fam, got, want)
			continue
		}
		if fam != "emoji" && fam != "Apple Color Emoji" {
			checkRenders(t, f)
		}
	}
	b := db.Match([]string{"sans-serif"}, 700, StyleNormal, 100)
	if bold, _ := syntheticFlags(b); bold || b.Weight() < 600 {
		t.Errorf("Arial bold: weight %d synthetic %v", b.Weight(), bold)
	}
	// collection members are loaded as standalone fonts
	for _, e := range db.byKey["times new roman"] {
		if !e.extract || e.index != 0 {
			t.Errorf("times.ttc entry %+v", e)
		}
	}
	if es := db.byKey["yu gothic"]; len(es) != 1 || es[0].index != 1 {
		t.Errorf("yu gothic entries %d", len(es))
	}
	if es := db.byKey["segoe ui emoji"]; len(es) == 1 {
		var r rune = -1
		if cov := db.coverage(es[0]); len(cov) > 0 {
			r = cov[0][0]
		}
		if ec := db.emojiFace(r, 400, StyleNormal, 100); ec == nil || primaryFamily(ec) != "Segoe UI Emoji" {
			t.Errorf("emoji face for %U: %v", r, ec)
		}
	}
}

// TestDarwinFontDiscovery covers .dfont and .ttc files in a fake macOS
// layout with the macOS tables.
func TestDarwinFontDiscovery(t *testing.T) {
	root := t.TempDir()
	sys, home := filepath.Join(root, "System", "Library", "Fonts"), filepath.Join(root, "home")
	writeFile(t, filepath.Join(sys, "Helvetica.dfont"), buildDfont(
		renamed(t, goregular.TTF, "Helvetica", "Regular"), renamed(t, gobold.TTF, "Helvetica", "Bold")))
	writeFile(t, filepath.Join(sys, "Menlo.ttc"), buildTTC(renamed(t, gomono.TTF, "Menlo", "Regular")))
	writeFile(t, filepath.Join(sys, "Supplemental", "Times New Roman.ttf"), renamed(t, goregular.TTF, "Times New Roman", "Regular"))
	writeFile(t, filepath.Join(home, "Library", "Fonts", "PingFang.ttc"), buildTTC(
		renamed(t, goregular.TTF, "PingFang SC", "Regular"), renamed(t, goregular.TTF, "PingFang TC", "Regular")))
	writeFile(t, filepath.Join(sys, "junk.dfont"), buildDfont([]byte("not a font at all")))
	dirs := []string{sys, filepath.Join(sys, "Supplemental"), filepath.Join(home, "Library", "Fonts"), filepath.Join(root, "Assets", "Font*")}
	db := newFontDB("darwin", dirs)
	for fam, want := range map[string]string{
		"sans-serif": "Helvetica", "monospace": "Menlo", "serif": "Times New Roman", "Consolas": "Menlo",
		"Microsoft YaHei": "PingFang SC", "PingFang TC": "PingFang TC", "Segoe UI": "Helvetica",
	} {
		f := db.Match([]string{fam}, 400, StyleNormal, 100)
		if got := primaryFamily(f); got != want {
			t.Errorf("%s -> %q, want %q", fam, got, want)
			continue
		}
		checkRenders(t, f)
	}
	b := db.Match([]string{"Helvetica"}, 700, StyleNormal, 100)
	if bold, _ := syntheticFlags(b); bold || b.Weight() < 600 {
		t.Errorf("Helvetica bold from dfont: weight %d synthetic %v", b.Weight(), bold)
	}
	if n := len(db.byKey["helvetica"]); n != 2 {
		t.Errorf("dfont faces %d", n)
	}
	for _, e := range db.byKey["helvetica"] {
		if e.off == 0 {
			t.Errorf("dfont entry without offset")
		}
		if !db.coverage(e).contains('H') {
			t.Errorf("dfont coverage")
		}
	}
}

func TestFontScanSymlinksAndGlob(t *testing.T) {
	root := t.TempDir()
	a := filepath.Join(root, "a")
	writeFile(t, filepath.Join(a, "x.ttf"), renamed(t, goregular.TTF, "Fake Sans", "Regular"))
	// directory loop and a duplicate file link
	if err := os.Symlink(a, filepath.Join(a, "loop")); err != nil {
		t.Skip("symlinks unsupported:", err)
	}
	if err := os.Symlink(filepath.Join(a, "x.ttf"), filepath.Join(a, "y.ttf")); err != nil {
		t.Fatal(err)
	}
	// a symlinked root is followed
	if err := os.Symlink(a, filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(root, "g1", "z.otf"), renamed(t, goregular.TTF, "Glob Sans", "Regular"))
	var got []string
	scanFontDirs([]string{filepath.Join(root, "link"), a, filepath.Join(root, "g*"), filepath.Join(root, "missing")},
		func(p string) { got = append(got, p) })
	want := []string{filepath.Join(a, "x.ttf"), filepath.Join(root, "g1", "z.otf")}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("scanned %q, want %q", got, want)
	}
}

// TestTTCExtraction checks that a collection member extracted as a
// standalone sfnt renders like the member parsed from the collection.
func TestTTCExtraction(t *testing.T) {
	ttc := buildTTC(goregular.TTF, gomono.TTF)
	r := bytes.NewReader(ttc)
	b, err := extractSFNT(r, int64(len(ttc)), 1, maxFontBytes)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := extractSFNT(r, int64(len(ttc)), 1, 1000); err == nil {
		t.Error("size cap not applied")
	}
	compareFaces(t, ttc, 1, b, []rune("Hello, wörld"))

	// a real system collection (shared tables), when installed
	const noto = "/usr/share/fonts/opentype/noto/NotoSansCJK-Regular.ttc"
	data, err := os.ReadFile(noto)
	if err != nil {
		t.Skip("no system TTC")
	}
	b, err = extractSFNT(bytes.NewReader(data), int64(len(data)), 2, maxFontBytes)
	if err != nil {
		t.Fatal(err)
	}
	compareFaces(t, data, 2, b, []rune("Aa漢字かな한글"))
}

func compareFaces(t *testing.T, coll []byte, idx int, single []byte, rs []rune) {
	t.Helper()
	fc, err := newSFNTFace(coll, idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	fs, err := newSFNTFace(single, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if fc.Family() != fs.Family() || fc.Metrics() != fs.Metrics() {
		t.Errorf("family/metrics differ: %q %q", fc.Family(), fs.Family())
	}
	for _, r := range rs {
		gc, ok1 := fc.GlyphIndex(r)
		gs, ok2 := fs.GlyphIndex(r)
		if ok1 != ok2 || gc != gs || fc.Advance(gc) != fs.Advance(gs) {
			t.Errorf("%q: glyph %d/%d adv %v/%v", r, gc, gs, fc.Advance(gc), fs.Advance(gs))
		}
		if pc, ps := fc.GlyphPath(gc), fs.GlyphPath(gs); (pc == nil) != (ps == nil) || (pc != nil && pc.Bounds() != ps.Bounds()) {
			t.Errorf("%q: outlines differ", r)
		}
	}
}

// TestFontContainersMalformed feeds truncated and corrupted containers to
// the discovery parsers: they must fail cleanly.
func TestFontContainersMalformed(t *testing.T) {
	df := buildDfont(goregular.TTF, gomono.TTF)
	ttc := buildTTC(goregular.TTF, gomono.TTF)
	for _, src := range [][]byte{df, ttc} {
		for n := 0; n < len(src); n += 1 + n/16 {
			b := src[:n]
			locs, _ := fontLocations(bytes.NewReader(b), int64(len(b)))
			for _, l := range locs {
				var r = bytes.NewReader(b)
				if l.off > 0 {
					if l.off+l.size > int64(len(b)) {
						t.Fatalf("location past EOF: %+v (len %d)", l, len(b))
					}
					continue
				}
				extractSFNT(r, int64(len(b)), l.index, maxFontBytes)
			}
		}
		// bit flips in the headers/maps
		for i := 0; i < 64 && i < len(src); i++ {
			b := append([]byte(nil), src...)
			b[i] ^= 0xFF
			b[len(b)-1-i] ^= 0x7F
			locs, _ := fontLocations(bytes.NewReader(b), int64(len(b)))
			for _, l := range locs {
				if l.off+l.size > int64(len(b)) && !l.extract {
					t.Fatalf("location past EOF: %+v", l)
				}
			}
		}
	}
}

// TestSystemCollectionFace loads a member of an installed TTC through the
// default (host) discovery path.
func TestSystemCollectionFace(t *testing.T) {
	db := NewFontDB()
	f := requireFamily(t, db, "Noto Sans CJK JP")
	gs := Shape(f, 16, "漢字", ShapeOptions{})
	if len(gs) != 2 || gs.Width() <= 0 {
		t.Fatalf("shaped %d glyphs", len(gs))
	}
	if p := baseFace(f).GlyphPath(gs[0].ID); p == nil || p.Bounds().Empty() {
		t.Fatal("no outline")
	}
}
