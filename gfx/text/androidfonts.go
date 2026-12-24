package text

import (
	"bytes"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"browser/internal/androidenv"
)

// Android system fonts. Android has no fontconfig: its font families,
// the aliases of common web font names and the per-script fallback chain
// are described by /system/etc/fonts.xml (Android 15 and later also ship
// font_fallback.xml, the file the system itself now reads; fonts.xml is
// kept for applications). Both name font *files* (relative to the font
// directories), not family names, so the tables built here refer to
// faces by file: a family entry fileRefPrefix+"roboto-regular.ttf#0"
// stands for the family of the face indexed from that file (and its
// collection index), resolved by FontDB.famKey once the system fonts are
// scanned. The plain family names that follow each file reference
// (Roboto, Noto Serif, ...) cover a missing or unreadable fonts.xml.
//
// The CSS generic families map as Chrome on Android does: sans-serif and
// system-ui to the "sans-serif" family (Roboto), serif to "serif" (Noto
// Serif), monospace to "monospace" (Droid Sans Mono), cursive to
// "cursive" (Dancing Script), emoji to the emoji fallback family (Noto
// Color Emoji). Other named families (sans-serif-condensed, casual,
// serif-monospace, ...) and the weight-less aliases of fonts.xml (arial,
// helvetica, times new roman, courier new, ...) become family aliases,
// used when the named family is not installed (it never is on Android).
// Character fallback follows fonts.xml: the default family, then the
// unnamed fallback families in file order.

// androidFontsXML are Android's font configuration files, newest first.
var androidFontsXML = []string{"/system/etc/font_fallback.xml", "/system/etc/fonts.xml"}

// Parser bounds (fonts.xml is a system file, but parse it defensively).
const (
	maxFontsXMLBytes   = 1 << 20
	maxFontsXMLTokens  = 400000
	maxFontsXMLDepth   = 32
	maxAndroidFamilies = 1024
	maxAndroidFonts    = 64 // per family
	maxAndroidAliases  = 1024
	maxAndroidFileName = 128
)

// fileRefPrefix starts a family table entry that names a font file
// (lower-case base name, '#', collection index) instead of a family.
const fileRefPrefix = "\x00file:"

// androidFont is one <font> element of fonts.xml.
type androidFont struct {
	file   string // base name as written (validated)
	index  int    // collection index
	weight int
	italic bool
}

// ref returns the family table entry of the font's file.
func (f androidFont) ref() string {
	return fileRefPrefix + strings.ToLower(f.file) + "#" + strconv.Itoa(f.index)
}

// androidFamily is one <family> element: named, or a fallback family
// (no name, usually a lang attribute such as "und-Arab" or "ja").
type androidFamily struct {
	name, lang string
	fonts      []androidFont
}

// androidAlias is one <alias> element.
type androidAlias struct {
	name, to string
	weight   int // 0: no weight attribute
}

type androidFontConfig struct {
	families []androidFamily
	aliases  []androidAlias
}

// parseAndroidFontsXML parses a fonts.xml (or font_fallback.xml)
// document. Invalid elements are skipped; a document that is not XML
// returns what was read before the error, and an error only when that is
// nothing.
func parseAndroidFontsXML(data []byte) (*androidFontConfig, error) {
	if len(data) > maxFontsXMLBytes {
		return nil, errors.New("text: fonts.xml too large")
	}
	cfg := &androidFontConfig{}
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = false
	d.Entity = map[string]string{}
	d.CharsetReader = func(string, io.Reader) (io.Reader, error) {
		return nil, errors.New("text: unsupported fonts.xml charset")
	}
	var (
		depth      int
		famDepth   = -1 // depth of the open <family>, -1 when none
		fontDepth  = -1 // depth of the open <font>
		fam        androidFamily
		font       androidFont
		fontText   strings.Builder
		parseError error
	)
	for tokens := 0; tokens < maxFontsXMLTokens; tokens++ {
		tok, err := d.RawToken()
		if err != nil {
			if err != io.EOF {
				parseError = err
			}
			break
		}
		switch t := tok.(type) {
		case xml.StartElement:
			depth++
			if depth > maxFontsXMLDepth {
				parseError = errors.New("text: fonts.xml nested too deeply")
				tokens = maxFontsXMLTokens
				break
			}
			switch t.Name.Local {
			case "family":
				if famDepth < 0 {
					famDepth = depth
					fam = androidFamily{name: normKey(attr(t, "name")), lang: attr(t, "lang")}
					if len(fam.lang) > 64 {
						fam.lang = fam.lang[:64]
					}
				}
			case "font":
				if famDepth >= 0 && fontDepth < 0 {
					fontDepth = depth
					font = androidFont{weight: 400}
					if w, err := strconv.Atoi(attr(t, "weight")); err == nil && w >= 1 && w <= 1000 {
						font.weight = w
					}
					font.italic = attr(t, "style") == "italic"
					if i, err := strconv.Atoi(attr(t, "index")); err == nil && i >= 0 && i < 256 {
						font.index = i
					}
					fontText.Reset()
				}
			case "alias":
				if famDepth < 0 && len(cfg.aliases) < maxAndroidAliases {
					a := androidAlias{name: normKey(attr(t, "name")), to: normKey(attr(t, "to"))}
					if w, err := strconv.Atoi(attr(t, "weight")); err == nil {
						a.weight = w
					}
					if validAndroidFamilyName(a.name) && validAndroidFamilyName(a.to) {
						cfg.aliases = append(cfg.aliases, a)
					}
				}
			}
		case xml.CharData:
			if fontDepth >= 0 && depth == fontDepth && fontText.Len() < 4*maxAndroidFileName {
				fontText.Write(t)
			}
		case xml.EndElement:
			if depth == fontDepth {
				fontDepth = -1
				font.file = strings.TrimSpace(fontText.String())
				if validAndroidFontFile(font.file) && len(fam.fonts) < maxAndroidFonts {
					fam.fonts = append(fam.fonts, font)
				}
			}
			if depth == famDepth {
				famDepth = -1
				if len(fam.fonts) > 0 && len(cfg.families) < maxAndroidFamilies &&
					(fam.name == "" || validAndroidFamilyName(fam.name)) {
					cfg.families = append(cfg.families, fam)
				}
			}
			if depth > 0 {
				depth--
			}
		}
	}
	if len(cfg.families) == 0 {
		if parseError == nil {
			parseError = errors.New("text: no font family in fonts.xml")
		}
		return nil, parseError
	}
	return cfg, nil
}

func attr(t xml.StartElement, name string) string {
	for _, a := range t.Attr {
		if a.Name.Local == name {
			return strings.TrimSpace(a.Value)
		}
	}
	return ""
}

// validAndroidFontFile accepts a plain font file base name.
func validAndroidFontFile(s string) bool {
	if s == "" || len(s) > maxAndroidFileName || s[0] == '.' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '-' || c == '_') {
			return false
		}
	}
	dot := strings.LastIndexByte(s, '.')
	return dot > 0 && isFontFileExt(strings.ToLower(s[dot:]))
}

// validAndroidFamilyName accepts a family or alias name of fonts.xml
// (already normKey'd): printable, short, no NUL.
func validAndroidFamilyName(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return false
		}
	}
	return true
}

// androidDefaults are the families of a stock Android when fonts.xml
// cannot be read, and follow the file references otherwise.
var androidDefaults = map[string][]string{
	"sans-serif": {"Roboto", "Roboto Flex", "Noto Sans"},
	"serif":      {"Noto Serif"},
	"monospace":  {"Droid Sans Mono", "Cutive Mono", "Noto Sans Mono"},
	"cursive":    {"Dancing Script"},
	"emoji":      {"Noto Color Emoji", "Noto Color Emoji Flags"},
}

// androidCSSGenerics maps CSS generic families to fonts.xml families.
var androidCSSGenerics = map[string]string{
	"sans-serif": "sans-serif",
	"system-ui":  "sans-serif",
	"serif":      "serif",
	"monospace":  "monospace",
	"cursive":    "cursive",
}

// androidTables returns the generic, alias and fallback tables for the
// configuration cfg (nil: the defaults only).
func androidTables(cfg *androidFontConfig) (gen, ali map[string][]string, fb []string) {
	named := map[string][]string{}
	var fallbacks [][]string
	var emoji []string
	if cfg != nil {
		for _, f := range cfg.families {
			var refs []string
			for _, ft := range f.fonts {
				refs = append(refs, ft.ref())
			}
			isEmoji := strings.Contains(strings.ToLower(f.lang), "zsye")
			for _, ft := range f.fonts {
				if strings.Contains(strings.ToLower(ft.file), "emoji") {
					isEmoji = true
				}
			}
			if f.name == "" {
				fallbacks = append(fallbacks, refs)
				if isEmoji {
					emoji = mergeFamilies(emoji, refs)
				}
				continue
			}
			if _, ok := named[f.name]; !ok { // the first definition wins
				named[f.name] = refs
			}
		}
	}
	gen = map[string][]string{}
	for css, fam := range androidCSSGenerics {
		gen[css] = mergeFamilies(named[fam], androidDefaults[fam])
	}
	gen["emoji"] = mergeFamilies(emoji, androidDefaults["emoji"])
	ali = map[string][]string{}
	for name, refs := range named {
		if _, ok := gen[name]; !ok {
			ali[name] = refs
		}
	}
	if cfg != nil {
		for _, a := range cfg.aliases {
			if a.weight != 0 {
				continue // sans-serif-thin and friends: a weight, not a family
			}
			to := a.to
			for i := 0; i < 4; i++ { // aliases of aliases, bounded
				if _, ok := named[to]; ok {
					break
				}
				next := ""
				for _, b := range cfg.aliases {
					if b.name == to && b.weight == 0 {
						next = b.to
						break
					}
				}
				if next == "" {
					break
				}
				to = next
			}
			refs, ok := named[to]
			if css, isGen := androidCSSGenerics[to]; isGen {
				refs, ok = gen[css], true
			}
			if _, isGen := gen[a.name]; !ok || isGen {
				continue
			}
			if _, dup := ali[a.name]; !dup {
				ali[a.name] = refs
			}
		}
	}
	// Common web names when fonts.xml says nothing about them.
	for _, n := range []string{"arial", "helvetica", "verdana", "tahoma"} {
		if _, ok := ali[n]; !ok {
			ali[n] = gen["sans-serif"]
		}
	}
	for _, n := range []string{"times", "times new roman", "georgia"} {
		if _, ok := ali[n]; !ok {
			ali[n] = gen["serif"]
		}
	}
	for _, n := range []string{"courier", "courier new"} {
		if _, ok := ali[n]; !ok {
			ali[n] = gen["monospace"]
		}
	}
	// The default family first (as Android's fallback chain), then the
	// fallback families in order.
	fb = append([]string(nil), gen["sans-serif"]...)
	for _, refs := range fallbacks {
		fb = mergeFamilies(fb, refs)
	}
	return gen, ali, fb
}

// loadAndroidFontConfig reads the system's font configuration (nil when
// none is readable).
func loadAndroidFontConfig() *androidFontConfig {
	for _, p := range androidFontsXML {
		b, err := readFileCapped(p, maxFontsXMLBytes)
		if err != nil {
			continue
		}
		if cfg, err := parseAndroidFontsXML(b); err == nil {
			return cfg
		}
	}
	return nil
}

func readFileCapped(name string, max int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > max {
		return nil, errors.New("text: file too large")
	}
	return b, nil
}

var (
	androidPlatformOnce sync.Once
	androidPlatform     *platformFonts
)

// hostFontOS is the GOOS whose fonts the process uses: "android" under
// the Android shell (whose x86_64 build is a GOOS=linux binary) or on
// GOOS=android, else runtime.GOOS.
func hostFontOS() string {
	if androidenv.Active() || runtime.GOOS == "android" {
		return "android"
	}
	return runtime.GOOS
}
