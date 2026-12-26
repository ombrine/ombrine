package text

import (
	"bytes"
	"encoding/binary"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"

	"golang.org/x/image/font/gofont/goregular"
)

type testNameRec struct {
	lang uint16
	id   uint16
	val  string
}

func buildMultiNameTable(recs []testNameRec) []byte {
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
		binary.BigEndian.PutUint16(e[4:], r.lang)
		binary.BigEndian.PutUint16(e[6:], r.id)
		binary.BigEndian.PutUint16(e[8:], uint16(len(enc)))
		binary.BigEndian.PutUint16(e[10:], uint16(len(strs)))
		strs = append(strs, enc...)
	}
	return append(hdr, strs...)
}

func buildTestFontWithNamesAndRunes(t testing.TB, recs []testNameRec, runes []rune) []byte {
	t.Helper()
	src := goregular.TTF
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
	tables["name"] = buildMultiNameTable(recs)
	if len(runes) > 0 {
		// format 12 cmap mapping each rune to glyph 3 (a visible glyph in Go Regular)
		var groups []byte
		for _, r := range runes {
			groups = binary.BigEndian.AppendUint32(groups, uint32(r))
			groups = binary.BigEndian.AppendUint32(groups, uint32(r))
			groups = binary.BigEndian.AppendUint32(groups, 3)
		}
		var sub []byte
		sub = binary.BigEndian.AppendUint16(sub, 12)
		sub = binary.BigEndian.AppendUint16(sub, 0)
		sub = binary.BigEndian.AppendUint32(sub, uint32(16+len(groups)))
		sub = binary.BigEndian.AppendUint32(sub, 0)
		sub = binary.BigEndian.AppendUint32(sub, uint32(len(runes)))
		sub = append(sub, groups...)
		var cmap []byte
		cmap = binary.BigEndian.AppendUint16(cmap, 0)
		cmap = binary.BigEndian.AppendUint16(cmap, 1)
		cmap = binary.BigEndian.AppendUint16(cmap, 3)
		cmap = binary.BigEndian.AppendUint16(cmap, 10)
		cmap = binary.BigEndian.AppendUint32(cmap, 12)
		cmap = append(cmap, sub...)
		tables["cmap"] = cmap
	}
	return buildSFNT(binary.BigEndian.Uint32(src), tables)
}

func TestLocalizedFamilyAndLocalNames(t *testing.T) {
	dir := t.TempDir()
	yahei := buildTestFontWithNamesAndRunes(t, []testNameRec{
		{0x0409, 1, "Microsoft YaHei"},
		{0x0409, 2, "Regular"},
		{0x0409, 4, "Microsoft YaHei"},
		{0x0409, 6, "MicrosoftYaHei"},
		{0x0804, 1, "微软雅黑"},
		{0x0804, 4, "微软雅黑"},
	}, nil)
	hiragino := buildTestFontWithNamesAndRunes(t, []testNameRec{
		{0x0409, 1, "Hiragino Kaku Gothic ProN"},
		{0x0409, 16, "Hiragino Kaku Gothic ProN"},
		{0x0409, 2, "W3"},
		{0x0409, 4, "Hiragino Kaku Gothic ProN W3"},
		{0x0409, 6, "HiraKakuProN-W3"},
		{0x0411, 16, "ヒラギノ角ゴ ProN"},
		{0x0411, 4, "ヒラギノ角ゴ ProN W3"},
	}, nil)
	writeFile(t, filepath.Join(dir, "msyh.ttf"), yahei)
	writeFile(t, filepath.Join(dir, "hira.ttf"), hiragino)

	db := newFontDB("linux", []string{dir})

	// Localized CSS family matching (ID 1 and ID 16)
	if f := db.Match([]string{"微软雅黑"}, 400, StyleNormal, 100); primaryFamily(f) != "Microsoft YaHei" {
		t.Errorf("Match localized ID 1 family: got %q, want %q", primaryFamily(f), "Microsoft YaHei")
	}
	if f := db.Match([]string{"ヒラギノ角ゴ ProN"}, 400, StyleNormal, 100); primaryFamily(f) != "Hiragino Kaku Gothic ProN" {
		t.Errorf("Match localized ID 16 family: got %q, want %q", primaryFamily(f), "Hiragino Kaku Gothic ProN")
	}

	// Localized local() matching
	if !db.HasLocalFont("微软雅黑") {
		t.Errorf("HasLocalFont(微软雅黑) = false, want true")
	}
	if !db.HasLocalFont("ヒラギノ角ゴ ProN W3") {
		t.Errorf("HasLocalFont(ヒラギノ角ゴ ProN W3) = false, want true")
	}
	doc := db.NewDocumentDB()
	wf, err := doc.AddPendingWebFont("WebLocal", WebFontDescriptor{}, func() {})
	if err != nil {
		t.Fatal(err)
	}
	if err := wf.SetLocal("微软雅黑"); err != nil {
		t.Errorf("SetLocal(微软雅黑): %v", err)
	}

	// Canonical Families() should not be polluted with duplicate localized entries.
	fams := db.Families()
	for _, fam := range fams {
		if fam == "微软雅黑" || fam == "ヒラギノ角ゴ ProN" {
			t.Errorf("Families() should list canonical English family, got %q", fam)
		}
	}
}

func TestCJKFallbackByLanguage(t *testing.T) {
	dir := t.TempDir()
	const han = '骨'    // U+9AA8
	const hangul = '한' // U+D55C
	const bopomofo = 'ㄅ'
	const hwKata = 'ｱ' // U+FF71
	for _, spec := range []struct {
		file, fam string
	}{
		{"sc.ttf", "Noto Sans CJK SC"},
		{"jp.ttf", "Noto Sans CJK JP"},
		{"kr.ttf", "Noto Sans CJK KR"},
		{"tc.ttf", "Noto Sans CJK TC"},
	} {
		data := buildTestFontWithNamesAndRunes(t, []testNameRec{
			{0x0409, 1, spec.fam},
			{0x0409, 2, "Regular"},
			{0x0409, 4, spec.fam},
			{0x0409, 6, spec.fam},
		}, []rune{han, hangul, bopomofo, hwKata})
		writeFile(t, filepath.Join(dir, spec.file), data)
	}

	db := newFontDB("linux", []string{dir})
	mf := db.Match([]string{"Go"}, 400, StyleNormal, 100)

	cases := []struct {
		lang string
		r    rune
		want string
	}{
		{"", han, "Noto Sans CJK SC"},
		{"zh-CN", han, "Noto Sans CJK SC"},
		{"zh-Hans", han, "Noto Sans CJK SC"},
		{"zh-x-tw", han, "Noto Sans CJK SC"}, // private-use subtag must not trigger Traditional
		{"ja", han, "Noto Sans CJK JP"},
		{"ja-JP", han, "Noto Sans CJK JP"},
		{"ja", hwKata, "Noto Sans CJK JP"},
		{"ko", han, "Noto Sans CJK KR"},
		{"ko-KR", han, "Noto Sans CJK KR"},
		{"ko", hangul, "Noto Sans CJK KR"},
		{"zh-Hant", han, "Noto Sans CJK TC"},
		{"zh-TW", han, "Noto Sans CJK TC"},
		{"zh-TW", bopomofo, "Noto Sans CJK TC"},
		{"zh-HK", han, "Noto Sans CJK TC"},
		{"yue", han, "Noto Sans CJK TC"},
	}
	for _, tc := range cases {
		gs := Shape(mf, 16, string(tc.r), ShapeOptions{Language: tc.lang})
		if len(gs) != 1 {
			t.Fatalf("lang=%q rune=%U: shaped %d glyphs, want 1", tc.lang, tc.r, len(gs))
		}
		got := baseFace(gs[0].Face).Family()
		if got != tc.want {
			t.Errorf("lang=%q rune=%U: fallback font = %q, want %q", tc.lang, tc.r, got, tc.want)
		}
	}

	// Hostile unbounded lang attribute: cjkFallbackLang must be allocation-free
	// and bounded in inspected length.
	hugeLang := "zh-x-" + strings.Repeat("a", 100_000) + "-tw"
	if got := cjkFallbackLang(hugeLang); got != 's' {
		t.Errorf("cjkFallbackLang(huge) = %q, want 's'", got)
	}
	if allocs := testing.AllocsPerRun(100, func() {
		_ = cjkFallbackLang(hugeLang)
		_ = cjkFallbackLang("ja-JP")
		_ = cjkFallbackLang("zh-Hant-TW")
	}); allocs != 0 {
		t.Errorf("cjkFallbackLang allocated %.1f times per run, want 0", allocs)
	}
}

func TestLinuxTexmfMathDir(t *testing.T) {
	dirs := fontDirsFor("linux", nil, "/home/u")
	found := false
	for _, d := range dirs {
		if d == "/usr/share/texmf/fonts/opentype" {
			found = true
			break
		}
	}
	if !found {
		t.Errorf("fontDirsFor(linux) = %q, missing /usr/share/texmf/fonts/opentype for math generic family", dirs)
	}
}
