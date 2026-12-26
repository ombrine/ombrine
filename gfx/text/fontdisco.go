package text

import (
	"encoding/binary"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// System font discovery: per-OS font directories, per-OS generic family
// tables, and container formats (TrueType collections, Mac .dfont).
//
// Everything here is plain Go keyed on a GOOS string (no build tags), so
// the Windows and macOS behaviour is unit-tested on Linux with a fake
// directory tree (see fontdisco_test.go).

// Scan bounds.
const (
	maxScanFontFiles  = 20000   // font files indexed
	maxScanEntries    = 200000  // directory entries visited (all roots)
	maxScanDepth      = 8       // directory levels below a root
	maxScanGlob       = 16      // directories one glob pattern may expand to
	maxContainerBytes = 1 << 30 // .ttc/.otc/.dfont files (only headers are read at scan time)
	maxDfontFonts     = 512     // sfnt resources per .dfont
	maxDfontTypes     = 1024    // resource types per .dfont map
)

// fontDirsFor returns the system font directories for goos. getenv reads
// environment variables and home is the user's home directory ("" if
// unknown). Entries may contain a '*' glob in the last element; they are
// expanded (bounded) when the directories are scanned.
func fontDirsFor(goos string, getenv func(string) string, home string) []string {
	if getenv == nil {
		getenv = func(string) string { return "" }
	}
	var dirs []string
	switch goos {
	case "windows":
		win := getenv("WINDIR")
		if win == "" {
			win = getenv("SystemRoot")
		}
		if win == "" {
			win = `C:\Windows`
		}
		dirs = append(dirs, filepath.Join(win, "Fonts"))
		local := getenv("LOCALAPPDATA")
		if local == "" && home != "" {
			local = filepath.Join(home, "AppData", "Local")
		}
		if local != "" {
			dirs = append(dirs, filepath.Join(local, "Microsoft", "Windows", "Fonts"))
		}
	case "darwin":
		dirs = append(dirs, "/System/Library/Fonts", "/System/Library/Fonts/Supplemental", "/Library/Fonts")
		if home != "" {
			dirs = append(dirs, filepath.Join(home, "Library", "Fonts"))
		}
		// Fonts downloaded on demand by the OS (PingFang and other CJK
		// faces live here on recent macOS versions).
		dirs = append(dirs, "/System/Library/AssetsV2/com_apple_MobileAsset_Font*")
	case "ios":
		// iOS ships its system fonts in subdirectories of /System/Library/Fonts
		// (Core, CoreAddition, CoreUI, AppFonts, LanguageSupport, UnicodeSupport,
		// WebFonts) plus optional MobileAsset downloads.
		dirs = append(dirs, "/System/Library/Fonts", "/System/Library/AssetsV2/com_apple_MobileAsset_Font*")
	case "android": // also the GOOS=linux build under the Android shell (hostFontOS)
		dirs = append(dirs, "/system/fonts", "/product/fonts", "/system_ext/fonts", "/vendor/fonts")
	default: // Linux, BSDs, ...
		dirs = append(dirs, "/usr/share/fonts", "/usr/local/share/fonts", "/usr/share/texmf/fonts/opentype")
		if home != "" {
			dirs = append(dirs, filepath.Join(home, ".fonts"), filepath.Join(home, ".local", "share", "fonts"))
		}
	}
	return dirs
}

// platformFonts holds the family tables used for CSS generic families,
// aliases of common web font names, and per-character fallback.
type platformFonts struct {
	generic     map[string][]string
	aliases     map[string][]string
	fallback    []string
	cjkFallback map[byte][]string // 'j', 'k', 't', 's' -> preferred CJK fallback families
	// genericAliases maps vendor names of the system UI font family to
	// generic families. Chromium on Linux supports none of them (an
	// unknown family is skipped).
	genericAliases map[string]string
	// fileRefs: entries may name font files (fileRefPrefix, Android)
	fileRefs bool
}

// baseCJKFallback holds the Linux/fallback per-language CJK family orders.
var baseCJKFallback = map[byte][]string{
	'j': {"Noto Sans CJK JP", "Noto Serif CJK JP", "IPAexGothic", "IPAGothic", "VL Gothic", "TakaoPGothic"},
	'k': {"Noto Sans CJK KR", "Noto Serif CJK KR", "UnDotum", "NanumGothic"},
	't': {"Noto Sans CJK TC", "Noto Serif CJK TC", "AR PL UMing TW"},
	's': {"Noto Sans CJK SC", "Noto Serif CJK SC", "WenQuanYi Zen Hei", "AR PL UMing CN"},
}

// maxLangTagInspect caps how many bytes of a BCP 47 language tag
// cjkFallbackLang scans so hostile/huge HTML lang attributes stay O(1).
const maxLangTagInspect = 64

// cjkFallbackLang maps a BCP 47 language tag to a CJK script preference:
// 'j' (Japanese), 'k' (Korean), 't' (Traditional Chinese), 's' (Simplified
// Chinese), or 0 for none. Allocation-free and bounded against long tags.
func cjkFallbackLang(tag string) byte {
	if tag == "" {
		return 0
	}
	if len(tag) > maxLangTagInspect {
		tag = tag[:maxLangTagInspect]
	}
	nextSubtag := func(s string) (sub, rest string) {
		for len(s) > 0 && (s[0] == '-' || s[0] == '_') {
			s = s[1:]
		}
		i := 0
		for i < len(s) && s[i] != '-' && s[i] != '_' {
			i++
		}
		return s[:i], s[i:]
	}
	eqFoldASCII := func(s, lower string) bool {
		if len(s) != len(lower) {
			return false
		}
		for i := 0; i < len(s); i++ {
			c := s[i]
			if c >= 'A' && c <= 'Z' {
				c += 'a' - 'A'
			}
			if c != lower[i] {
				return false
			}
		}
		return true
	}
	primary, rest := nextSubtag(tag)
	switch {
	case eqFoldASCII(primary, "ja") || eqFoldASCII(primary, "jpn"):
		return 'j'
	case eqFoldASCII(primary, "ko") || eqFoldASCII(primary, "kor"):
		return 'k'
	case eqFoldASCII(primary, "zh") || eqFoldASCII(primary, "zho"):
		for len(rest) > 0 {
			var sub string
			sub, rest = nextSubtag(rest)
			if len(sub) == 1 {
				// Private-use ("x-...") or singleton extension subtags do not
				// carry script/region identifiers.
				break
			}
			switch {
			case eqFoldASCII(sub, "hant") || eqFoldASCII(sub, "tw") || eqFoldASCII(sub, "hk") || eqFoldASCII(sub, "mo"):
				return 't'
			case eqFoldASCII(sub, "hans") || eqFoldASCII(sub, "cn") || eqFoldASCII(sub, "sg"):
				return 's'
			}
		}
		return 's'
	case eqFoldASCII(primary, "yue"):
		for len(rest) > 0 {
			var sub string
			sub, rest = nextSubtag(rest)
			if len(sub) == 1 {
				break
			}
			if eqFoldASCII(sub, "hans") || eqFoldASCII(sub, "cn") || eqFoldASCII(sub, "sg") {
				return 's'
			}
		}
		return 't'
	}
	return 0
}

// isCJKFallbackRune reports whether r is a Han ideograph, CJK radical,
// Kana, Hangul, Bopomofo, or CJK/halfwidth/fullwidth punctuation character
// whose fallback font should follow the content language.
func isCJKFallbackRune(r rune) bool {
	switch {
	case r >= 0x1100 && r <= 0x11FF: // Hangul Jamo
		return true
	case r >= 0x2E80 && r <= 0x33FF: // CJK radicals/punctuation, Kana, Bopomofo, Hangul Compat Jamo, Kanbun, CJK strokes/compat
		return true
	case r >= 0x3400 && r <= 0x4DBF: // CJK Unified Ideographs Extension A
		return true
	case r >= 0x4E00 && r <= 0x9FFF: // CJK Unified Ideographs
		return true
	case r >= 0xA960 && r <= 0xA97F: // Hangul Jamo Extended-A
		return true
	case r >= 0xAC00 && r <= 0xD7FF: // Hangul Syllables & Hangul Jamo Extended-B
		return true
	case r >= 0xF900 && r <= 0xFAFF: // CJK Compatibility Ideographs
		return true
	case r >= 0xFE30 && r <= 0xFE4F: // CJK Compatibility Forms
		return true
	case r >= 0xFF01 && r <= 0xFF9F: // Fullwidth ASCII/punctuation & Halfwidth CJK/Katakana
		return true
	case r >= 0x20000 && r <= 0x323AF: // CJK Extensions B..I, Compatibility Supplement
		return true
	}
	return false
}

var platformCache = map[string]*platformFonts{}

func init() {
	for _, g := range []string{"linux", "windows", "darwin"} {
		platformCache[g] = buildPlatformFonts(g)
	}
}

// platformFontsFor returns the family tables for goos. The Linux tables
// (genericFamilies, familyAliases, fallbackFamilies) are the base; other
// systems put their native fonts first and keep the base entries after
// them (they cost nothing when absent).
func platformFontsFor(goos string) *platformFonts {
	if goos == "ios" {
		goos = "darwin"
	}
	if goos == "android" { // read from the system's fonts.xml on first use (androidfonts.go)
		androidPlatformOnce.Do(func() { androidPlatform = buildPlatformFonts("android") })
		return androidPlatform
	}
	if p, ok := platformCache[goos]; ok {
		return p
	}
	return platformCache["linux"]
}

func buildPlatformFonts(goos string) *platformFonts {
	var gen, ali map[string][]string
	var fb []string
	switch goos {
	case "windows":
		gen = map[string][]string{
			// Arial / Times New Roman / Consolas are what Chrome, Edge
			// and Firefox use on Windows by default; system-ui is Segoe UI.
			"serif":      {"Times New Roman", "Cambria"},
			"sans-serif": {"Arial", "Segoe UI"},
			"monospace":  {"Consolas", "Courier New", "Lucida Console"},
			"cursive":    {"Comic Sans MS", "Segoe Script"},
			"fantasy":    {"Impact", "Gabriola"},
			"system-ui":  {"Segoe UI", "Segoe UI Variable Text", "Tahoma", "Arial"},
			"math":       {"Cambria Math"},
			"emoji":      {"Segoe UI Emoji", "Segoe UI Symbol"},
			"fangsong":   {"FangSong", "SimSun"},
		}
		ali = map[string][]string{
			"helvetica":                 {"Arial"},
			"helvetica neue":            {"Arial", "Segoe UI"},
			"times":                     {"Times New Roman"},
			"courier":                   {"Courier New"},
			"menlo":                     {"Consolas"},
			"monaco":                    {"Consolas"},
			"sf mono":                   {"Consolas"},
			"sf pro":                    {"Segoe UI"},
			"sf pro text":               {"Segoe UI"},
			"sf pro display":            {"Segoe UI"},
			"lucida grande":             {"Segoe UI"},
			"roboto":                    {"Segoe UI", "Arial"},
			"ubuntu":                    {"Segoe UI"},
			"dejavu sans":               {"Verdana", "Segoe UI"},
			"dejavu serif":              {"Cambria", "Times New Roman"},
			"dejavu sans mono":          {"Consolas"},
			"liberation sans":           {"Arial"},
			"liberation serif":          {"Times New Roman"},
			"liberation mono":           {"Courier New"},
			"noto sans":                 {"Segoe UI"},
			"pingfang sc":               {"Microsoft YaHei"},
			"hiragino sans gb":          {"Microsoft YaHei"},
			"pingfang tc":               {"Microsoft JhengHei"},
			"hiragino sans":             {"Yu Gothic", "Meiryo"},
			"hiragino kaku gothic pro":  {"Yu Gothic", "Meiryo"},
			"hiragino kaku gothic pron": {"Yu Gothic", "Meiryo"},
			"apple sd gothic neo":       {"Malgun Gothic"},
			"noto sans cjk sc":          {"Microsoft YaHei"},
			"noto sans cjk jp":          {"Yu Gothic"},
			"noto sans cjk kr":          {"Malgun Gothic"},
			"apple color emoji":         {"Segoe UI Emoji"},
			"noto color emoji":          {"Segoe UI Emoji"},
		}
		fb = []string{
			"Segoe UI", "Arial", "Microsoft YaHei", "Yu Gothic", "Malgun Gothic", "Microsoft JhengHei",
			"Meiryo", "SimSun", "MS Gothic", "Segoe UI Symbol", "Segoe UI Historic", "Nirmala UI",
			"Leelawadee UI", "Ebrima", "Gadugi", "Myanmar Text", "Khmer UI", "Lao UI", "Mongolian Baiti",
			"Microsoft Himalaya", "Microsoft Yi Baiti", "Javanese Text", "Sylfaen", "Cambria Math",
			"Arial Unicode MS", "Times New Roman",
		}
	case "darwin":
		gen = map[string][]string{
			"serif":      {"Times", "Times New Roman"},
			"sans-serif": {"Helvetica", "Arial"},
			"monospace":  {"Menlo", "Courier New", "Courier", "Monaco", ".SFUI Mono", "SF Mono"},
			"cursive":    {"Apple Chancery", "Snell Roundhand"},
			"fantasy":    {"Papyrus", "Impact"},
			"system-ui":  {".AppleSystemUIFont", ".SFUI", ".SF UI Text", ".SF UI", "System Font", "SF Pro", "SF NS", ".SF NS", "Helvetica Neue", "Helvetica"},
			"math":       {"STIX Two Math", "STIX Two Text"},
			"emoji":      {"Apple Color Emoji", "Apple Symbols"},
			"fangsong":   {"STFangsong"},
		}
		ali = map[string][]string{
			"segoe ui":           {"Helvetica Neue", "Helvetica"},
			"segoe ui variable":  {"Helvetica Neue", "Helvetica"},
			"tahoma":             {"Verdana", "Helvetica"},
			"consolas":           {"Menlo"},
			"lucida console":     {"Menlo", "Monaco"},
			"cambria":            {"Georgia", "Times"},
			"calibri":            {"Helvetica Neue", "Helvetica"},
			"roboto":             {"Helvetica Neue", "Helvetica"},
			"ubuntu":             {"Helvetica Neue"},
			"dejavu sans":        {"Verdana", "Helvetica"},
			"dejavu serif":       {"Times"},
			"dejavu sans mono":   {"Menlo"},
			"liberation sans":    {"Arial", "Helvetica"},
			"liberation serif":   {"Times New Roman", "Times"},
			"liberation mono":    {"Courier New", "Menlo"},
			"noto sans":          {"Helvetica Neue", "Helvetica"},
			"microsoft yahei":    {"PingFang SC", "Hiragino Sans GB"},
			"simsun":             {"Songti SC", "STSong"},
			"simhei":             {"Heiti SC", "STHeiti"},
			"microsoft jhenghei": {"PingFang TC"},
			"yu gothic":          {"Hiragino Sans", "Hiragino Kaku Gothic ProN"},
			"meiryo":             {"Hiragino Sans", "Hiragino Kaku Gothic ProN"},
			"ms gothic":          {"Hiragino Sans", "Osaka"},
			"malgun gothic":      {"Apple SD Gothic Neo"},
			"noto sans cjk sc":   {"PingFang SC", "Hiragino Sans GB"},
			"noto sans cjk jp":   {"Hiragino Sans"},
			"noto sans cjk kr":   {"Apple SD Gothic Neo"},
			"segoe ui emoji":     {"Apple Color Emoji"},
			"noto color emoji":   {"Apple Color Emoji"},
		}
		fb = []string{
			"Helvetica", "Lucida Grande", "PingFang SC", "Hiragino Sans GB", "Hiragino Sans",
			"Hiragino Kaku Gothic ProN", "Apple SD Gothic Neo", "PingFang TC", "Heiti SC", "STHeiti",
			"Songti SC", "Apple Symbols", "Geeza Pro", "Thonburi", "Kohinoor Devanagari",
			"Arial Unicode MS", "STIX Two Math", "Times",
		}
	case "android":
		gen, ali, fb = androidTables(loadAndroidFontConfig())
	}
	return assemblePlatformFonts(goos, gen, ali, fb)
}

// assemblePlatformFonts merges the native tables of goos with the base
// (Linux) tables.
func assemblePlatformFonts(goos string, gen, ali map[string][]string, fb []string) *platformFonts {
	p := &platformFonts{generic: map[string][]string{}, aliases: map[string][]string{}, genericAliases: map[string]string{},
		cjkFallback: map[byte][]string{}, fileRefs: goos == "android"}
	var nativeCJK map[byte][]string
	switch goos {
	case "windows":
		nativeCJK = map[byte][]string{
			'j': {"Yu Gothic", "Meiryo", "MS Gothic", "Yu Mincho"},
			'k': {"Malgun Gothic", "Gulim", "Batang"},
			't': {"Microsoft JhengHei", "PMingLiU"},
			's': {"Microsoft YaHei", "SimSun"},
		}
	case "darwin":
		nativeCJK = map[byte][]string{
			'j': {"Hiragino Sans", "Hiragino Kaku Gothic ProN", "Hiragino Mincho ProN"},
			'k': {"Apple SD Gothic Neo"},
			't': {"PingFang TC", "Songti TC"},
			's': {"PingFang SC", "Hiragino Sans GB", "Songti SC"},
		}
	}
	for k, base := range baseCJKFallback {
		p.cjkFallback[k] = mergeFamilies(nativeCJK[k], base)
	}
	if goos == "windows" || goos == "darwin" {
		for k, v := range map[string]string{"ui-sans-serif": "sans-serif", "ui-serif": "serif", "ui-monospace": "monospace",
			"ui-rounded": "sans-serif", "-apple-system": "system-ui", "blinkmacsystemfont": "system-ui"} {
			p.genericAliases[k] = v
		}
	}
	for k, v := range genericFamilies {
		p.generic[k] = mergeFamilies(gen[k], v)
	}
	for k, v := range familyAliases {
		p.aliases[k] = mergeFamilies(ali[k], v)
	}
	for k, v := range ali {
		if _, ok := p.aliases[normKey(k)]; !ok {
			p.aliases[normKey(k)] = mergeFamilies(v, nil)
		}
	}
	// Native fonts first; the base list keeps its color emoji font last.
	p.fallback = mergeFamilies(fb, fallbackFamilies)
	if goos != "linux" && len(gen["emoji"]) > 0 {
		// pictographs no outline font covers: the native color font
		p.fallback = mergeFamilies(p.fallback, gen["emoji"][:1])
	}
	return p
}

// mergeFamilies returns a followed by the entries of b not in a.
func mergeFamilies(a, b []string) []string {
	out := make([]string, 0, len(a)+len(b))
	seen := map[string]bool{}
	for _, l := range [][]string{a, b} {
		for _, f := range l {
			if k := normKey(f); !seen[k] {
				seen[k] = true
				out = append(out, f)
			}
		}
	}
	return out
}

// isFontFileExt reports whether ext (lowercase, with dot) is a font file
// we can index.
func isFontFileExt(ext string) bool {
	switch ext {
	case ".ttf", ".otf", ".ttc", ".otc", ".dfont":
		return true
	}
	return false
}

// expandFontDirs resolves symlinks in the roots, expands '*' patterns
// (bounded) and drops duplicate or nested roots.
func expandFontDirs(dirs []string) []string {
	var out []string
	for _, d := range dirs {
		cands := []string{d}
		if strings.ContainsAny(filepath.Base(d), "*?[") {
			m, err := filepath.Glob(d)
			if err != nil {
				continue
			}
			sort.Strings(m)
			if len(m) > maxScanGlob {
				m = m[:maxScanGlob]
			}
			cands = m
		}
		for _, c := range cands {
			real, err := filepath.EvalSymlinks(c)
			if err != nil {
				continue
			}
			if st, err := os.Stat(real); err != nil || !st.IsDir() {
				continue
			}
			out = append(out, filepath.Clean(real))
		}
	}
	// drop duplicates and roots inside another root (walked anyway)
	var res []string
	for i, d := range out {
		dup := false
		for j, o := range out {
			if i == j {
				continue
			}
			if (o == d && j < i) || strings.HasPrefix(d, strings.TrimSuffix(o, string(os.PathSeparator))+string(os.PathSeparator)) {
				dup = true
				break
			}
		}
		if !dup {
			res = append(res, d)
		}
	}
	return res
}

// scanFontDirs walks the roots and calls index for every font file (real
// path, deduplicated). WalkDir does not follow symlinked directories, so
// symlink loops cannot occur; symlinked files are followed once.
func scanFontDirs(dirs []string, index func(path string)) {
	files, entries := 0, 0
	seen := map[string]bool{}
	sep := string(os.PathSeparator)
	for _, dir := range expandFontDirs(dirs) {
		if files >= maxScanFontFiles || entries >= maxScanEntries {
			return
		}
		base := strings.Count(dir, sep)
		filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			entries++
			if entries > maxScanEntries || files >= maxScanFontFiles {
				return fs.SkipAll
			}
			if err != nil {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				if strings.Count(path, sep)-base > maxScanDepth {
					return fs.SkipDir
				}
				return nil
			}
			if !isFontFileExt(strings.ToLower(filepath.Ext(path))) {
				return nil
			}
			real := path
			if d.Type()&fs.ModeSymlink != 0 {
				r, err := filepath.EvalSymlinks(path)
				if err != nil {
					return nil
				}
				real = r
			}
			if seen[real] {
				return nil
			}
			seen[real] = true
			files++
			index(real)
			return nil
		})
	}
}

// ---- containers ----

// fontLoc is one face inside a font file.
type fontLoc struct {
	index   int   // collection index (TTC) or 0
	off     int64 // start of the sfnt within the file (dfont resources)
	size    int64 // length of the sfnt data at off
	extract bool  // TTC member: build a standalone sfnt when loading
}

// fontLocations lists the faces of a font file (plain sfnt, TTC/OTC or
// dfont). size is the file size.
func fontLocations(r io.ReaderAt, size int64) ([]fontLoc, error) {
	h, err := readAt(r, size, 0, 12)
	if err != nil {
		return nil, err
	}
	if string(h[:4]) == "ttcf" {
		n, err := numFontsInFile(r, size)
		if err != nil {
			return nil, err
		}
		locs := make([]fontLoc, n)
		for i := range locs {
			locs[i] = fontLoc{index: i, size: size, extract: true}
		}
		return locs, nil
	}
	switch binary.BigEndian.Uint32(h[:4]) {
	case 0x00010000, 0x4F54544F, 0x74727565:
		if size > maxFontBytes {
			// too large for memory: loaded as a standalone sfnt without
			// its big bitmap tables, if the rest fits (lazyfont.go)
			return []fontLoc{{size: size, extract: true}}, nil
		}
		return []fontLoc{{size: size}}, nil
	}
	// Mac resource fork in the data fork (.dfont)
	res, err := dfontSFNTs(r, size)
	if err != nil {
		return nil, err
	}
	locs := make([]fontLoc, 0, len(res))
	for _, s := range res {
		locs = append(locs, fontLoc{off: s[0], size: s[1]})
	}
	return locs, nil
}

// dfontSFNTs returns (offset, length) of every 'sfnt' resource of a Mac
// resource-fork file (.dfont). Offsets are absolute within the file.
func dfontSFNTs(r io.ReaderAt, size int64) ([][2]int64, error) {
	h, err := readAt(r, size, 0, 16)
	if err != nil {
		return nil, err
	}
	dataOff := int64(binary.BigEndian.Uint32(h[0:]))
	mapOff := int64(binary.BigEndian.Uint32(h[4:]))
	dataLen := int64(binary.BigEndian.Uint32(h[8:]))
	mapLen := int64(binary.BigEndian.Uint32(h[12:]))
	if dataOff < 16 || mapLen < 30 || dataOff+dataLen > size || mapOff+mapLen > size || mapLen > 16<<20 {
		return nil, errBadFont
	}
	m, err := readAt(r, size, mapOff, int(mapLen))
	if err != nil {
		return nil, err
	}
	typeList := int(binary.BigEndian.Uint16(m[24:]))
	if typeList+2 > len(m) {
		return nil, errBadFont
	}
	nTypes := int(binary.BigEndian.Uint16(m[typeList:])) + 1
	if nTypes > maxDfontTypes {
		return nil, errBadFont
	}
	var out [][2]int64
	for t := 0; t < nTypes; t++ {
		e := typeList + 2 + 8*t
		if e+8 > len(m) {
			return nil, errBadFont
		}
		if string(m[e:e+4]) != "sfnt" {
			continue
		}
		nRefs := int(binary.BigEndian.Uint16(m[e+4:])) + 1
		refList := typeList + int(binary.BigEndian.Uint16(m[e+6:]))
		for i := 0; i < nRefs && len(out) < maxDfontFonts; i++ {
			ref := refList + 12*i
			if ref+12 > len(m) {
				return nil, errBadFont
			}
			ro := int64(binary.BigEndian.Uint32(m[ref+4:]) & 0xFFFFFF)
			lb, err := readAt(r, size, dataOff+ro, 4)
			if err != nil || ro+4 > dataLen {
				continue
			}
			l := int64(binary.BigEndian.Uint32(lb))
			start := dataOff + ro + 4
			if l < 12 || l > maxFontBytes || ro+4+l > dataLen {
				continue
			}
			out = append(out, [2]int64{start, l})
		}
	}
	if len(out) == 0 {
		return nil, errBadFont
	}
	return out, nil
}

// sfntVersionAt returns the sfnt version tag of font idx of a file.
func sfntVersionAt(r io.ReaderAt, size int64, idx int) (uint32, error) {
	h, err := readAt(r, size, 0, 12)
	if err != nil {
		return 0, err
	}
	if string(h[:4]) != "ttcf" {
		return binary.BigEndian.Uint32(h[:4]), nil
	}
	ob, err := readAt(r, size, 12+4*int64(idx), 4)
	if err != nil {
		return 0, err
	}
	v, err := readAt(r, size, int64(binary.BigEndian.Uint32(ob)), 4)
	if err != nil {
		return 0, err
	}
	return binary.BigEndian.Uint32(v), nil
}

var errFontTooLarge = errors.New("text: font too large")

// extractedSize returns the size of the standalone sfnt extractSFNT would
// build for d.
func extractedSize(d *sfntDir) int64 {
	n := int64(12 + 16*len(d.tables))
	for _, t := range d.tables {
		n += (int64(t.length) + 3) &^ 3
	}
	return n
}

// extractSFNT copies font idx of a collection into a standalone sfnt
// holding only its own tables (TTC members share tables at absolute
// offsets, so the whole collection would otherwise have to be loaded).
func extractSFNT(r io.ReaderAt, size int64, idx int, max int64) ([]byte, error) {
	ver, err := sfntVersionAt(r, size, idx)
	if err != nil {
		return nil, err
	}
	d, err := openDir(r, size, idx)
	if err != nil {
		return nil, err
	}
	if extractedSize(d) > max {
		return nil, errFontTooLarge
	}
	tables := make(map[string][]byte, len(d.tables))
	for tag, t := range d.tables {
		b, err := readAt(r, size, int64(t.off), int(t.length))
		if err != nil {
			return nil, err
		}
		tables[tag] = b
	}
	return buildSFNT(ver, tables), nil
}

// buildSFNT serializes tables into an sfnt file with the given version
// tag (tables sorted by tag, 4-byte aligned, checksums filled in).
func buildSFNT(version uint32, tables map[string][]byte) []byte {
	tags := make([]string, 0, len(tables))
	total := 12 + 16*len(tables)
	for t, b := range tables {
		if len(t) != 4 {
			continue
		}
		tags = append(tags, t)
		total += (len(b) + 3) &^ 3
	}
	sort.Strings(tags)
	n := len(tags)
	out := make([]byte, 12+16*n, total)
	binary.BigEndian.PutUint32(out[0:], version)
	binary.BigEndian.PutUint16(out[4:], uint16(n))
	es := 0
	for 1<<(es+1) <= n {
		es++
	}
	sr := (1 << es) * 16
	if n == 0 {
		sr = 0
	}
	binary.BigEndian.PutUint16(out[6:], uint16(sr))
	binary.BigEndian.PutUint16(out[8:], uint16(es))
	binary.BigEndian.PutUint16(out[10:], uint16(n*16-sr))
	for i, t := range tags {
		b := tables[t]
		rec := out[12+16*i:]
		copy(rec[0:4], t)
		binary.BigEndian.PutUint32(rec[4:], tableChecksum(b))
		binary.BigEndian.PutUint32(rec[8:], uint32(len(out)))
		binary.BigEndian.PutUint32(rec[12:], uint32(len(b)))
		out = append(out, b...)
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
	}
	return out
}

func tableChecksum(b []byte) uint32 {
	var s uint32
	for i := 0; i < len(b); i += 4 {
		var w [4]byte
		copy(w[:], b[i:])
		s += binary.BigEndian.Uint32(w[:])
	}
	return s
}

// readFaceData returns the sfnt bytes of a system face and the index to
// parse it with. A face too large for memory (a collection member or
// plain sfnt over maxFontBytes) is loaded without its big bitmap tables,
// returned as lazy tables read from the file per glyph (lazyfont.go).
func readFaceData(e *faceEntry) ([]byte, int, *lazyTables, error) {
	f, err := os.Open(e.path)
	if err != nil {
		return nil, 0, nil, err
	}
	defer f.Close()
	switch {
	case e.extract:
		st, err := f.Stat()
		if err != nil {
			return nil, 0, nil, err
		}
		b, err := extractSFNT(f, st.Size(), e.index, maxFontBytes)
		if err == errFontTooLarge && e.origin == 1 && st.Size() <= maxContainerBytes {
			b, lt, err := extractLazySFNT(e.path, f, st.Size(), e.index, maxFontBytes)
			return b, 0, lt, err
		}
		return b, 0, nil, err
	case e.off > 0:
		if e.size > maxFontBytes {
			return nil, 0, nil, errFontTooLarge
		}
		b := make([]byte, e.size)
		if _, err := f.ReadAt(b, e.off); err != nil {
			return nil, 0, nil, err
		}
		return b, 0, nil, nil
	}
	st, err := f.Stat()
	if err != nil {
		return nil, 0, nil, err
	}
	if st.Size() > maxFontBytes {
		return nil, 0, nil, errFontTooLarge
	}
	b, err := io.ReadAll(io.LimitReader(f, maxFontBytes+1))
	if err != nil {
		return nil, 0, nil, err
	}
	return b, e.index, nil, nil
}

// entryReader opens the sfnt data of a system face for table reads.
func entryReader(e *faceEntry) (io.ReaderAt, int64, io.Closer, error) {
	f, err := os.Open(e.path)
	if err != nil {
		return nil, 0, nil, err
	}
	if e.off > 0 {
		return io.NewSectionReader(f, e.off, e.size), e.size, f, nil
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, nil, err
	}
	return f, st.Size(), f, nil
}
