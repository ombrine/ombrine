package text

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"golang.org/x/image/font/gofont/goitalic"
	"golang.org/x/image/font/gofont/gomono"
	"golang.org/x/image/font/gofont/goregular"
)

// sampleFontsXML follows the layout of Android 12-17's fonts.xml.
const sampleFontsXML = `<?xml version="1.0" encoding="utf-8"?>
<!-- comment -->
<familyset version="23">
    <family name="sans-serif">
        <font weight="100" style="normal">Roboto-Regular.ttf
            <axis tag="ital" stylevalue="0" />
            <axis tag="wght" stylevalue="100" />
        </font>
        <font weight="400" style="normal">Roboto-Regular.ttf
            <axis tag="wght" stylevalue="400" />
        </font>
        <font weight="400" style="italic">Roboto-Italic.ttf</font>
    </family>
    <alias name="sans-serif-thin" to="sans-serif" weight="100" />
    <alias name="arial" to="sans-serif" />
    <alias name="helvetica" to="sans-serif" />
    <family name="sans-serif-condensed">
        <font weight="400" style="normal">RobotoCondensed-Regular.ttf</font>
    </family>
    <family name="serif">
        <font weight="400" style="normal" postScriptName="NotoSerif">NotoSerif-Regular.ttf</font>
    </family>
    <alias name="times new roman" to="serif" />
    <alias name="fantasy" to="serif" />
    <family name="monospace">
        <font weight="400" style="normal">DroidSansMono.ttf</font>
    </family>
    <alias name="sans-serif-monospace" to="monospace" />
    <family name="serif-monospace">
        <font weight="400" style="normal">CutiveMono.ttf</font>
    </family>
    <alias name="courier new" to="serif-monospace" />
    <alias name="courier" to="courier new" />
    <family name="cursive">
        <font weight="400" style="normal">DancingScript-Regular.ttf</font>
    </family>
    <!-- fallback fonts -->
    <family lang="und-Arab" variant="elegant">
        <font weight="400" style="normal" postScriptName="NotoNaskhArabic">NotoNaskhArabic-Regular.ttf</font>
    </family>
    <family lang="zh-Hans">
        <font weight="400" style="normal" index="2" postScriptName="NotoSansCJKjp-Regular">NotoSansCJK-Regular.ttc</font>
        <font weight="400" style="normal" index="2" fallbackFor="serif">NotoSerifCJK-Regular.ttc</font>
    </family>
    <family lang="ja">
        <font weight="400" style="normal" index="0">NotoSansCJK-Regular.ttc</font>
    </family>
    <family lang="und-Zsye">
        <font weight="400" style="normal">NotoColorEmoji.ttf</font>
    </family>
    <family lang="und-Zsye">
        <font weight="400" style="normal">NotoColorEmojiFlags.ttf</font>
    </family>
    <family>
        <font weight="400" style="normal">../../etc/passwd</font>
        <font weight="400" style="normal">bad name.ttf</font>
    </family>
</familyset>`

func ref(file string, idx int) string { return androidFont{file: file, index: idx}.ref() }

func TestParseAndroidFontsXML(t *testing.T) {
	cfg, err := parseAndroidFontsXML([]byte(sampleFontsXML))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range cfg.families {
		names = append(names, f.name+"/"+f.lang)
	}
	want := []string{"sans-serif/", "sans-serif-condensed/", "serif/", "monospace/", "serif-monospace/", "cursive/",
		"/und-Arab", "/zh-Hans", "/ja", "/und-Zsye", "/und-Zsye"}
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("families %q\nwant %q", names, want)
	}
	ss := cfg.families[0].fonts
	if len(ss) != 3 || ss[0].file != "Roboto-Regular.ttf" || ss[0].weight != 100 || !ss[2].italic {
		t.Errorf("sans-serif fonts %+v", ss)
	}
	if f := cfg.families[7].fonts; len(f) != 2 || f[0].index != 2 || f[0].file != "NotoSansCJK-Regular.ttc" {
		t.Errorf("zh-Hans fonts %+v", f)
	}
	if len(cfg.aliases) != 8 || cfg.aliases[0].weight != 100 || cfg.aliases[1].name != "arial" {
		t.Errorf("aliases %+v", cfg.aliases)
	}

	gen, ali, fb := androidTables(cfg)
	if g := gen["sans-serif"]; g[0] != ref("Roboto-Regular.ttf", 0) || g[1] != ref("Roboto-Italic.ttf", 0) || g[2] != "Roboto" {
		t.Errorf("sans-serif %q", g)
	}
	if !reflect.DeepEqual(gen["system-ui"], gen["sans-serif"]) {
		t.Errorf("system-ui %q", gen["system-ui"])
	}
	if g := gen["emoji"]; len(g) < 3 || g[0] != ref("NotoColorEmoji.ttf", 0) || g[1] != ref("NotoColorEmojiFlags.ttf", 0) {
		t.Errorf("emoji %q", g)
	}
	if g := gen["monospace"]; g[0] != ref("DroidSansMono.ttf", 0) || g[1] != "Droid Sans Mono" {
		t.Errorf("monospace %q", g)
	}
	if a := ali["courier"]; len(a) != 1 || a[0] != ref("CutiveMono.ttf", 0) {
		t.Errorf("courier (alias of an alias) %q", a)
	}
	if a := ali["sans-serif-condensed"]; len(a) != 1 || a[0] != ref("RobotoCondensed-Regular.ttf", 0) {
		t.Errorf("named family alias %q", a)
	}
	if _, ok := ali["sans-serif-thin"]; ok {
		t.Error("weighted alias kept")
	}
	if !reflect.DeepEqual(ali["arial"], gen["sans-serif"]) || !reflect.DeepEqual(ali["times new roman"], gen["serif"]) {
		t.Errorf("arial %q times %q", ali["arial"], ali["times new roman"])
	}
	wantFB := []string{ref("Roboto-Regular.ttf", 0), ref("Roboto-Italic.ttf", 0), "Roboto", "Roboto Flex", "Noto Sans",
		ref("NotoNaskhArabic-Regular.ttf", 0), ref("NotoSansCJK-Regular.ttc", 2), ref("NotoSerifCJK-Regular.ttc", 2),
		ref("NotoSansCJK-Regular.ttc", 0), ref("NotoColorEmoji.ttf", 0), ref("NotoColorEmojiFlags.ttf", 0)}
	if !reflect.DeepEqual(fb, wantFB) {
		t.Errorf("fallback %q\nwant %q", fb, wantFB)
	}
}

func TestAndroidTablesDefaults(t *testing.T) {
	gen, ali, fb := androidTables(nil)
	if gen["sans-serif"][0] != "Roboto" || gen["serif"][0] != "Noto Serif" || gen["monospace"][0] != "Droid Sans Mono" ||
		gen["cursive"][0] != "Dancing Script" || gen["emoji"][0] != "Noto Color Emoji" || gen["system-ui"][0] != "Roboto" {
		t.Errorf("defaults %q", gen)
	}
	if ali["arial"][0] != "Roboto" || fb[0] != "Roboto" {
		t.Errorf("aliases %q fallback %q", ali["arial"], fb)
	}
	if _, err := parseAndroidFontsXML([]byte("not xml <<<")); err == nil {
		t.Error("garbage parsed")
	}
	if _, err := parseAndroidFontsXML([]byte(strings.Repeat("<a>", 100))); err == nil {
		t.Error("deep nesting accepted")
	}
}

func TestFontDirsAndroid(t *testing.T) {
	got := fontDirsFor("android", nil, "/data/user/0/org.ombrine.browser/files")
	want := []string{"/system/fonts", "/product/fonts", "/system_ext/fonts", "/vendor/fonts"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("android dirs %q", got)
	}
}

// TestAndroidFontDiscovery resolves fonts.xml file references to the
// families of a fake /system/fonts.
func TestAndroidFontDiscovery(t *testing.T) {
	sys := filepath.Join(t.TempDir(), "system", "fonts")
	writeFile(t, filepath.Join(sys, "Roboto-Regular.ttf"), renamed(t, goregular.TTF, "Roboto", "Regular"))
	writeFile(t, filepath.Join(sys, "Roboto-Italic.ttf"), renamed(t, goitalic.TTF, "Roboto", "Italic"))
	writeFile(t, filepath.Join(sys, "NotoSerif-Regular.ttf"), renamed(t, goregular.TTF, "Noto Serif", "Regular"))
	writeFile(t, filepath.Join(sys, "DroidSansMono.ttf"), renamed(t, gomono.TTF, "Droid Sans Mono", "Regular"))
	writeFile(t, filepath.Join(sys, "DancingScript-Regular.ttf"), renamed(t, goitalic.TTF, "Dancing Script", "Regular"))
	writeFile(t, filepath.Join(sys, "NotoSansCJK-Regular.ttc"), buildTTC(
		renamed(t, goregular.TTF, "Noto Sans CJK JP", "Regular"), renamed(t, goregular.TTF, "Noto Sans CJK KR", "Regular"),
		renamed(t, goregular.TTF, "Noto Sans CJK SC", "Regular")))
	cfg, err := parseAndroidFontsXML([]byte(sampleFontsXML))
	if err != nil {
		t.Fatal(err)
	}
	db := newFontDB("linux", []string{sys})
	gen, ali, fb := androidTables(cfg)
	db.plat = assemblePlatformFonts("android", gen, ali, fb)
	for fam, want := range map[string]string{
		"sans-serif": "Roboto", "system-ui": "Roboto", "serif": "Noto Serif", "monospace": "Droid Sans Mono",
		"cursive": "Dancing Script", "Arial": "Roboto", "Helvetica": "Roboto", "Times New Roman": "Noto Serif",
		"sans-serif-monospace": "Droid Sans Mono",
	} {
		f := db.Match([]string{fam}, 400, StyleNormal, 100)
		if got := primaryFamily(f); got != want {
			t.Errorf("%s -> %q, want %q", fam, got, want)
			continue
		}
		checkRenders(t, f)
	}
	if f := db.Match([]string{"sans-serif"}, 400, StyleItalic, 100); primaryFamily(f) != "Roboto" || f.Style() != StyleItalic {
		t.Errorf("Roboto italic: %s %v", primaryFamily(f), f.Style())
	}
	// the collection index of fonts.xml selects the member
	db.mu.Lock()
	k := db.famKey(ref("NotoSansCJK-Regular.ttc", 2))
	k0 := db.famKey(ref("NotoSansCJK-Regular.ttc", 0))
	miss := db.famKey(ref("Missing.ttf", 0))
	db.mu.Unlock()
	if k != "noto sans cjk sc" || k0 != "noto sans cjk jp" || miss != "" {
		t.Errorf("file refs: %q %q %q", k, k0, miss)
	}
	// character fallback starts with the default family
	if f := db.fallbackFor('A', 400, StyleNormal, 100); f == nil || primaryFamily(f) != "Roboto" {
		t.Errorf("fallback for A: %v", f)
	}
}

// Desktop tables never contain file references.
func TestDesktopTablesHaveNoFileRefs(t *testing.T) {
	for _, g := range []string{"linux", "windows", "darwin"} {
		p := platformFontsFor(g)
		if p.fileRefs {
			t.Errorf("%s: fileRefs", g)
		}
		for _, l := range append(append([][]string{p.fallback}, mapValues(p.generic)...), mapValues(p.aliases)...) {
			for _, f := range l {
				if strings.HasPrefix(f, fileRefPrefix) {
					t.Fatalf("%s: file ref %q", g, f)
				}
			}
		}
	}
}

func mapValues(m map[string][]string) [][]string {
	var out [][]string
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

func FuzzParseAndroidFontsXML(f *testing.F) {
	f.Add([]byte(sampleFontsXML))
	f.Add([]byte(`<familyset><family name="x"><font index="999" weight="-5">a.ttf<axis/></font></family><alias name="a" to="a"/><alias name="b" to="a"/></familyset>`))
	f.Add([]byte(`<family><font>a.ttc</font></family></family></font><font>b.ttf`))
	f.Fuzz(func(t *testing.T, b []byte) {
		cfg, err := parseAndroidFontsXML(b)
		if err != nil {
			return
		}
		if len(cfg.families) == 0 || len(cfg.families) > maxAndroidFamilies || len(cfg.aliases) > maxAndroidAliases {
			t.Fatalf("bounds: %d families %d aliases", len(cfg.families), len(cfg.aliases))
		}
		for _, fam := range cfg.families {
			if len(fam.fonts) == 0 || len(fam.fonts) > maxAndroidFonts {
				t.Fatalf("fonts per family %d", len(fam.fonts))
			}
			for _, ft := range fam.fonts {
				if !validAndroidFontFile(ft.file) || strings.ContainsAny(ft.file, "/\\") {
					t.Fatalf("bad file %q", ft.file)
				}
			}
		}
		gen, _, _ := androidTables(cfg)
		if len(gen["sans-serif"]) == 0 {
			t.Fatal("no sans-serif")
		}
	})
}
