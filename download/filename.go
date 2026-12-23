package download

import (
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// File name generation follows Chromium's net::GenerateFileName
// (net/base/filename_util_internal.cc), base::i18n::
// ReplaceIllegalCharactersInPath (base/i18n/file_util_icu.cc) and the
// download path uniquifier, with the Windows rules applied on every OS so a
// name is safe wherever the file ends up (shared drives, copies, archives).

// MaxNameBytes bounds a sanitized name (UTF-8 bytes), leaving room for
// " (NNN)" or a " - <timestamp>" suffix and ".crdownload" within the
// 255-byte limit of common file systems.
const MaxNameBytes = 200

const (
	// maxExtBytes is the longest extension (with its dot) that is kept
	// when a name is truncated or uniquified.
	maxExtBytes = 20
	// maxInputBytes caps the raw input of SanitizeFilename and URL path
	// processing.
	maxInputBytes = 16 << 10
	// fallbackName is Chromium's untranslated final fallback.
	fallbackName = "download"
)

// NameInput is what SuggestFilename derives a download name from.
type NameInput struct {
	Disposition string   // raw Content-Disposition header value ("" if none)
	URL         *url.URL // final response URL (may be nil)
	Suggested   string   // value of the <a download> attribute ("" if none)
	MIME        string   // response MIME type essence, lower case, e.g. "application/pdf" ("" unknown)
}

// SuggestFilename is net::GenerateFileName. Candidates in order: the
// Content-Disposition filename, the download attribute, the URL's last path
// segment (percent-decoded; UTF-8, else Latin-1; never for data:, blob:,
// about:, javascript: or other opaque URLs, and not when it is empty or only
// dots), the URL host name, then "download". The first candidate that is
// still usable after SanitizeFilename (not empty, not only '-' and '_') wins.
//
// A name without extension gets the MIME type's extension
// (EnsureSafeExtension), except a Content-Disposition name: like Chromium,
// the name the server chose explicitly is not extended. A host name always
// gets the MIME extension appended ("example.com" + application/zip →
// "example.com.zip"), so a bare host never looks like a .com executable when
// the type is known.
//
// The result is never "" and SanitizeFilename leaves it unchanged.
func SuggestFilename(in NameInput) string {
	mime := normalizeMIME(in.MIME)
	if in.Disposition != "" {
		if n := usableName(ParseContentDisposition(in.Disposition).Filename); n != "" {
			return n
		}
	}
	if n := usableName(in.Suggested); n != "" {
		return fixImageExtension(EnsureSafeExtension(n, mime), mime)
	}
	if n := usableName(nameFromURL(in.URL)); n != "" {
		return fixImageExtension(EnsureSafeExtension(n, mime), mime)
	}
	if h := hostFromURL(in.URL); h != "" {
		if ext := ExtensionForMIME(mime); ext != "" && !strings.HasSuffix(strings.ToLower(h), ext) {
			h += ext
		}
		if n := usableName(h); n != "" {
			return n
		}
	}
	return EnsureSafeExtension(fallbackName, mime)
}

// fixImageExtension replaces the extension of an image file named after
// its URL or download attribute when the response says it is another
// image format: CDNs serve WebP or AVIF for ".jpg" URLs, and a WebP file
// saved as "photo.jpg" does not open everywhere. Only image extensions are
// replaced, only by the extension of a known image type.
func fixImageExtension(name, mime string) string {
	want := ExtensionForMIME(mime)
	if !strings.HasPrefix(normalizeMIME(mime), "image/") || want == "" {
		return name
	}
	ext := strings.ToLower(extOf(name))
	if ext == "" || ext == want || !imageExtensions[ext] || sameImageExt(ext, want) {
		return name
	}
	if n := SanitizeFilename(name[:len(name)-len(ext)] + want); n != "" {
		return n
	}
	return name
}

// nameMIME is the type a download is named after: the declared type, or
// for a body already received whose declared type is an image type, empty
// or octet-stream, the image format its first bytes show (a server that
// labels WebP as image/jpeg).
func nameMIME(declared string, body []byte) string {
	d := normalizeMIME(declared)
	if len(body) == 0 || !(d == "" || d == "application/octet-stream" || strings.HasPrefix(d, "image/")) {
		return declared
	}
	if s := sniffImage(body); s != "" {
		return s
	}
	return declared
}

// sniffImage recognizes the common raster formats by signature (the
// image patterns of the MIME Sniffing standard, plus AVIF).
func sniffImage(b []byte) string {
	has := func(p string) bool { return len(b) >= len(p) && string(b[:len(p)]) == p }
	switch {
	case has("\x89PNG\r\n\x1a\n"):
		return "image/png"
	case has("\xff\xd8\xff"):
		return "image/jpeg"
	case has("GIF87a"), has("GIF89a"):
		return "image/gif"
	case len(b) >= 12 && string(b[:4]) == "RIFF" && string(b[8:12]) == "WEBP":
		return "image/webp"
	case has("BM"):
		return "image/bmp"
	case has("\x00\x00\x01\x00"):
		return "image/x-icon"
	case len(b) >= 12 && string(b[4:8]) == "ftyp" && (string(b[8:12]) == "avif" || string(b[8:12]) == "avis"):
		return "image/avif"
	}
	return ""
}

// imageExtensions are the extensions fixImageExtension may replace.
var imageExtensions = map[string]bool{".jpg": true, ".jpeg": true, ".jpe": true, ".jfif": true, ".png": true,
	".apng": true, ".gif": true, ".webp": true, ".avif": true, ".bmp": true, ".ico": true, ".tif": true,
	".tiff": true, ".heic": true, ".heif": true, ".jxl": true}

// sameImageExt reports whether two extensions name the same format.
func sameImageExt(a, b string) bool {
	canon := func(e string) string {
		switch e {
		case ".jpeg", ".jpe", ".jfif":
			return ".jpg"
		case ".tif":
			return ".tiff"
		case ".apng":
			return ".png"
		}
		return e
	}
	return canon(a) == canon(b)
}

// usableName sanitizes s and returns "" if nothing but '-' and '_' remains
// (Chromium then falls back to the default name).
func usableName(s string) string {
	n := SanitizeFilename(s)
	if strings.Trim(n, "-_") == "" {
		return ""
	}
	return n
}

// nameFromURL returns the decoded last path segment of u, like Chromium's
// GetFileNameFromURL (GURL::ExtractFileName drops ";params").
func nameFromURL(u *url.URL) string {
	if u == nil || u.Opaque != "" {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "data", "blob", "about", "javascript", "":
		return ""
	}
	p := u.EscapedPath()
	if len(p) > maxInputBytes {
		p = p[len(p)-maxInputBytes:]
	}
	// the last segment without its ";params" (from the first ';', as
	// Chromium's ExtractFileName; semicolons in parent segments do not count)
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		p = p[i+1:]
	}
	if i := strings.IndexByte(p, ';'); i >= 0 {
		p = p[:i]
	}
	seg := percentDecode(p)
	if !utf8.ValidString(seg) {
		seg = latin1ToUTF8(seg)
	}
	if strings.Trim(seg, ".") == "" {
		return ""
	}
	return seg
}

// hostFromURL returns the host name of a hierarchical URL, "" otherwise.
func hostFromURL(u *url.URL) string {
	if u == nil || u.Opaque != "" {
		return ""
	}
	switch strings.ToLower(u.Scheme) {
	case "data", "blob", "about", "javascript", "":
		return ""
	}
	h := u.Hostname()
	if len(h) > 255 {
		return ""
	}
	return strings.ToLower(h)
}

// EnsureSafeExtension appends the preferred extension of the MIME type when
// name has no extension (Chromium EnsureSafeExtension; an existing extension
// is kept even if it does not match the type). The result is sanitized; an
// empty name becomes "download" + extension.
func EnsureSafeExtension(name, mime string) string {
	n := SanitizeFilename(name)
	if n == "" {
		n = fallbackName
	}
	if extOf(n) == "" {
		if ext := ExtensionForMIME(mime); ext != "" {
			n = SanitizeFilename(n + ext)
		}
	}
	return n
}

// SanitizeFilename makes name safe as a single path component on every OS
// (Chromium rules, Windows rules everywhere). It returns "" if nothing
// usable remains. In order:
//
//   - input over 16 KiB is cut; invalid UTF-8 becomes U+FFFD; NFC;
//   - replaced by '_': path separators / and \, the Windows-illegal set
//     <>:"|?*, control characters (Cc: C0, DEL, C1), format characters (Cf:
//     bidi controls U+202A–U+202E, U+2066–U+2069, U+200E/U+200F, U+061C,
//     zero-width U+200B–U+200D, U+2060–U+2064, U+FEFF, soft hyphen, tags,
//     ...), line/paragraph separators U+2028/U+2029, noncharacters
//     (U+FDD0–U+FDEF, U+xxFFFE/F), U+FFFD, and the invisible Hangul fillers
//     and Khmer vowels U+115F, U+1160, U+3164, U+FFA0, U+17B4, U+17B5;
//   - leading and trailing white space and dots are trimmed (no hidden
//     files; Windows drops trailing dots and spaces), then a leading or
//     trailing '~' becomes '_' (8.3 short names);
//   - shell-integrated Windows extensions (.lnk, .local, .{CLSID}) and
//     .crdownload get ".download" appended;
//   - Windows reserved device names (CON, PRN, AUX, NUL, COM0–9, LPT0–9,
//     with superscript ¹²³ too, CONIN$, CONOUT$, CLOCK$, with any extension,
//     any case) and desktop.ini/thumbs.db get a leading '_';
//   - names over MaxNameBytes are cut at a rune boundary, keeping an
//     extension of up to 20 bytes.
//
// SanitizeFilename is idempotent.
func SanitizeFilename(name string) string {
	if len(name) > maxInputBytes {
		name = name[:maxInputBytes]
	}
	s := name
	// Each pass can expose new trimmable ends (truncation) or change the
	// normalization; a few passes always reach a fixed point.
	for range 8 {
		next := sanitizeOnce(s)
		if next == s {
			break
		}
		s = next
	}
	return s
}

func sanitizeOnce(s string) string {
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	if !isASCII(s) {
		s = norm.NFC.String(s)
	}
	s = strings.TrimFunc(s, isTrimmedAtEnds)
	if strings.IndexFunc(s, illegalAnywhere) >= 0 {
		var b strings.Builder
		b.Grow(len(s))
		for _, r := range s {
			if illegalAnywhere(r) {
				b.WriteByte('_')
			} else {
				b.WriteRune(r)
			}
		}
		s = b.String()
	}
	s = strings.TrimFunc(s, isTrimmedAtEnds)
	if s == "" {
		return ""
	}
	if s[0] == '~' {
		s = "_" + s[1:]
	}
	if s[len(s)-1] == '~' {
		s = s[:len(s)-1] + "_"
	}
	if ext := lastExt(s); isShellIntegratedExt(ext) || strings.EqualFold(ext, ".crdownload") {
		s += ".download"
	}
	if isReservedWindowsName(s) {
		s = "_" + s
	}
	return truncateName(s, MaxNameBytes)
}

// isTrimmedAtEnds reports runes removed from both ends of a name: white
// space (including tabs and newlines) and dots.
func isTrimmedAtEnds(r rune) bool {
	return r == '.' || unicode.IsSpace(r)
}

// illegalAnywhere reports runes that are replaced wherever they occur.
func illegalAnywhere(r rune) bool {
	if r < 0x80 {
		return r < 0x20 || r == 0x7f || strings.ContainsRune(`/\<>:"|?*`, r)
	}
	switch {
	case r <= 0x9f: // C1 controls
		return true
	case r >= 0xFDD0 && r <= 0xFDEF, r&0xFFFE == 0xFFFE:
		return true
	case r == utf8.RuneError, r == 0x2028, r == 0x2029:
		return true
	case r == 0x115F, r == 0x1160, r == 0x3164, r == 0xFFA0, r == 0x17B4, r == 0x17B5:
		return true
	}
	return unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Cc, r)
}

// lastExt returns the final extension of name including the dot, "" if
// none (a leading dot does not start an extension).
func lastExt(name string) string {
	i := strings.LastIndexByte(name, '.')
	if i <= 0 {
		return ""
	}
	return name[i:]
}

// extOf returns the extension of name used for truncation and MIME
// extensions: the final extension if it is 2..maxExtBytes bytes with its
// dot and contains no white space ("Mr. Smith" has none), else "".
func extOf(name string) string {
	ext := lastExt(name)
	if len(ext) < 2 || len(ext) > maxExtBytes || strings.IndexFunc(ext, unicode.IsSpace) >= 0 {
		return ""
	}
	return ext
}

// isShellIntegratedExt is Chromium's IsShellIntegratedExtension.
func isShellIntegratedExt(ext string) bool {
	if ext == "" {
		return false
	}
	e := strings.ToLower(ext[1:])
	if e == "lnk" || e == "local" {
		return true
	}
	return len(e) >= 2 && e[0] == '{' && e[len(e)-1] == '}'
}

// isReservedWindowsName reports names that Windows maps to devices (or that
// the shell treats specially), whatever the extension or case.
func isReservedWindowsName(s string) bool {
	if strings.EqualFold(s, "desktop.ini") || strings.EqualFold(s, "thumbs.db") {
		return true
	}
	// Only the stem before the first dot matters, and Windows ignores
	// any number of trailing spaces in it ("CON      .txt").
	stem := s
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	stem = strings.TrimRight(stem, " ")
	if len(stem) > 16 {
		return false // reserved stems are short; skip case folding
	}
	stem = strings.ToLower(stem)
	switch stem {
	case "con", "prn", "aux", "nul", "conin$", "conout$", "clock$":
		return true
	}
	if strings.HasPrefix(stem, "com") || strings.HasPrefix(stem, "lpt") {
		switch d := stem[3:]; d {
		case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
			return true
		}
	}
	return false
}

// truncateName cuts name to at most max bytes at a rune boundary, keeping
// its extension (extOf) when it has one.
func truncateName(name string, max int) string {
	if len(name) <= max {
		return name
	}
	ext := extOf(name)
	stem := name[:len(name)-len(ext)]
	return truncateRunes(stem, max-len(ext)) + ext
}

// truncateRunes returns the longest prefix of s of at most n bytes that
// ends on a rune boundary.
func truncateRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	if n <= 0 {
		return ""
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// splitExt splits name like Chromium's FilePath::Extension: common double
// extensions stay together (".tar.gz", ".tar.bz2", ".tar.xz", ".user.js").
// Extensions longer than maxExtBytes or containing white space are not
// treated as extensions.
func splitExt(name string) (stem, ext string) {
	last := strings.LastIndexByte(name, '.')
	if last <= 0 || extOf(name) == "" {
		return name, ""
	}
	if pen := strings.LastIndexByte(name[:last], '.'); pen > 0 {
		if strings.EqualFold(name[pen+1:], "user.js") {
			return name[:pen], name[pen:]
		}
		switch strings.ToLower(name[last+1:]) {
		case "bz", "bz2", "gz", "lz", "lzma", "lzo", "xz", "z", "zst":
			if d := last - pen; d > 1 && d <= 5 && strings.IndexFunc(name[pen:last], unicode.IsSpace) < 0 {
				return name[:pen], name[pen:]
			}
		}
	}
	return name[:last], name[last:]
}

// maxUniqueNumber is Chromium's kMaxUniqueFiles.
const maxUniqueNumber = 100

// now is the clock of UniqueName's timestamp fallback (tests replace it).
var now = time.Now

// UniqueName returns name if exists(name) is false, else Chromium's
// "stem (1).ext", "stem (2).ext", ... up to (100), then a name with a
// timestamp "stem - 2026-12-23T150405.123.ext" (local time). Double
// extensions stay together ("a (1).tar.gz"). A name longer than MaxNameBytes
// is first truncated, so results stay under MaxNameBytes+24 bytes. exists is
// called at most 110 times; if every candidate exists, the last candidate is
// returned, so callers must still create the file exclusively (O_EXCL).
// An empty name is treated as "download".
func UniqueName(name string, exists func(name string) bool) string {
	if name == "" {
		name = fallbackName
	}
	name = truncateName(name, MaxNameBytes)
	if !exists(name) {
		return name
	}
	stem, ext := splitExt(name)
	for i := 1; i <= maxUniqueNumber; i++ {
		c := stem + " (" + strconv.Itoa(i) + ")" + ext
		if !exists(c) {
			return c
		}
	}
	ts := stem + " - " + now().Format("2006-01-02T150405.000")
	c := ts + ext
	if !exists(c) {
		return c
	}
	for i := 1; i <= 8; i++ {
		c = ts + " (" + strconv.Itoa(i) + ")" + ext
		if !exists(c) {
			break
		}
	}
	return c
}

// normalizeMIME lower-cases a MIME type and drops parameters.
func normalizeMIME(m string) string {
	if i := strings.IndexByte(m, ';'); i >= 0 {
		m = m[:i]
	}
	m = strings.TrimSpace(m)
	if len(m) > 255 {
		return ""
	}
	return strings.ToLower(m)
}

// ExtensionForMIME returns the preferred extension (".pdf") for a MIME
// type, "" if unknown or generic (application/octet-stream). Parameters
// and case are ignored. The table is built in, so results do not depend on
// the system's mime.types.
func ExtensionForMIME(mime string) string {
	return mimeExtensions[normalizeMIME(mime)]
}

var mimeExtensions = map[string]string{
	// Documents.
	"application/pdf":               ".pdf",
	"application/postscript":        ".ps",
	"application/rtf":               ".rtf",
	"text/rtf":                      ".rtf",
	"application/msword":            ".doc",
	"application/vnd.ms-excel":      ".xls",
	"application/vnd.ms-powerpoint": ".ppt",
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document":   ".docx",
	"application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":         ".xlsx",
	"application/vnd.openxmlformats-officedocument.presentationml.presentation": ".pptx",
	"application/vnd.oasis.opendocument.text":                                   ".odt",
	"application/vnd.oasis.opendocument.spreadsheet":                            ".ods",
	"application/vnd.oasis.opendocument.presentation":                           ".odp",
	"application/vnd.oasis.opendocument.graphics":                               ".odg",
	"application/epub+zip":           ".epub",
	"application/x-mobipocket-ebook": ".mobi",
	"application/vnd.apple.pages":    ".pages",
	"application/x-ipynb+json":       ".ipynb",

	// Text and data.
	"text/plain":                           ".txt",
	"text/html":                            ".html",
	"application/xhtml+xml":                ".xhtml",
	"text/css":                             ".css",
	"text/csv":                             ".csv",
	"text/tab-separated-values":            ".tsv",
	"text/markdown":                        ".md",
	"text/calendar":                        ".ics",
	"text/vcard":                           ".vcf",
	"text/x-vcard":                         ".vcf",
	"text/xml":                             ".xml",
	"application/xml":                      ".xml",
	"application/json":                     ".json",
	"application/ld+json":                  ".jsonld",
	"application/geo+json":                 ".geojson",
	"application/yaml":                     ".yaml",
	"text/yaml":                            ".yaml",
	"application/toml":                     ".toml",
	"application/sql":                      ".sql",
	"application/rss+xml":                  ".rss",
	"application/atom+xml":                 ".atom",
	"application/x-subrip":                 ".srt",
	"text/vtt":                             ".vtt",
	"message/rfc822":                       ".eml",
	"application/mbox":                     ".mbox",
	"application/x-bittorrent":             ".torrent",
	"application/gpx+xml":                  ".gpx",
	"application/vnd.google-earth.kml+xml": ".kml",
	"application/vnd.google-earth.kmz":     ".kmz",
	"application/pgp-signature":            ".sig",
	"application/pgp-keys":                 ".asc",
	"application/x-x509-ca-cert":           ".crt",
	"application/pkix-cert":                ".cer",
	"application/x-pem-file":               ".pem",

	// Scripts and code (classified by DangerOf where relevant).
	"text/javascript":              ".js",
	"application/javascript":       ".js",
	"application/x-javascript":     ".js",
	"application/wasm":             ".wasm",
	"application/x-sh":             ".sh",
	"text/x-python":                ".py",
	"text/x-c":                     ".c",
	"text/x-go":                    ".go",
	"application/java-archive":     ".jar",
	"application/x-java-jnlp-file": ".jnlp",

	// Archives.
	"application/zip":                   ".zip",
	"application/x-zip-compressed":      ".zip",
	"application/gzip":                  ".gz",
	"application/x-gzip":                ".gz",
	"application/x-tar":                 ".tar",
	"application/x-bzip2":               ".bz2",
	"application/x-xz":                  ".xz",
	"application/zstd":                  ".zst",
	"application/x-7z-compressed":       ".7z",
	"application/x-rar-compressed":      ".rar",
	"application/x-rar":                 ".rar",
	"application/vnd.rar":               ".rar",
	"application/x-lzip":                ".lz",
	"application/x-compress":            ".z",
	"application/vnd.ms-cab-compressed": ".cab",
	"application/x-iso9660-image":       ".iso",

	// Executables and packages.
	"application/x-msdownload":                      ".exe",
	"application/x-msdos-program":                   ".exe",
	"application/vnd.microsoft.portable-executable": ".exe",
	"application/x-msi":                             ".msi",
	"application/x-ms-installer":                    ".msi",
	"application/x-apple-diskimage":                 ".dmg",
	"application/vnd.android.package-archive":       ".apk",
	"application/x-debian-package":                  ".deb",
	"application/vnd.debian.binary-package":         ".deb",
	"application/x-rpm":                             ".rpm",
	"application/x-redhat-package-manager":          ".rpm",
	"application/x-shockwave-flash":                 ".swf",
	"application/x-xpinstall":                       ".xpi",
	"application/x-chrome-extension":                ".crx",

	// Images.
	"image/png":                 ".png",
	"image/apng":                ".png",
	"image/jpeg":                ".jpg",
	"image/pjpeg":               ".jpg",
	"image/gif":                 ".gif",
	"image/webp":                ".webp",
	"image/avif":                ".avif",
	"image/svg+xml":             ".svg",
	"image/bmp":                 ".bmp",
	"image/x-ms-bmp":            ".bmp",
	"image/x-icon":              ".ico",
	"image/vnd.microsoft.icon":  ".ico",
	"image/tiff":                ".tiff",
	"image/heic":                ".heic",
	"image/heif":                ".heif",
	"image/jxl":                 ".jxl",
	"image/vnd.adobe.photoshop": ".psd",

	// Audio.
	"audio/mpeg":   ".mp3",
	"audio/mp3":    ".mp3",
	"audio/mp4":    ".m4a",
	"audio/x-m4a":  ".m4a",
	"audio/aac":    ".aac",
	"audio/ogg":    ".ogg",
	"audio/opus":   ".opus",
	"audio/webm":   ".weba",
	"audio/wav":    ".wav",
	"audio/x-wav":  ".wav",
	"audio/wave":   ".wav",
	"audio/flac":   ".flac",
	"audio/x-flac": ".flac",
	"audio/midi":   ".mid",
	"audio/x-midi": ".mid",

	// Video.
	"video/mp4":                     ".mp4",
	"video/webm":                    ".webm",
	"video/ogg":                     ".ogv",
	"video/mpeg":                    ".mpeg",
	"video/quicktime":               ".mov",
	"video/x-msvideo":               ".avi",
	"video/x-matroska":              ".mkv",
	"video/3gpp":                    ".3gp",
	"video/mp2t":                    ".ts",
	"video/x-flv":                   ".flv",
	"application/vnd.apple.mpegurl": ".m3u8",
	"application/x-mpegurl":         ".m3u8",
	"application/dash+xml":          ".mpd",

	// Fonts.
	"font/ttf":              ".ttf",
	"font/otf":              ".otf",
	"font/woff":             ".woff",
	"font/woff2":            ".woff2",
	"application/font-woff": ".woff",
}
