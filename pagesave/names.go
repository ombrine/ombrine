package pagesave

import (
	"net/url"
	"path"
	"strconv"
	"strings"
)

// Namer gives the resources of a "Webpage, complete" save unique, safe
// file names inside its "_files" folder: ASCII letters, digits, '.', '-'
// and '_' only, no leading dot, no Windows device names, at most 64
// bytes, an extension that matches the content type, and no two names
// equal ignoring case (case-insensitive file systems).
type Namer struct {
	used map[string]bool
	next map[string]int // stem+ext (lower case) -> next suffix to try
}

// NewNamer returns an empty Namer.
func NewNamer() *Namer { return &Namer{used: map[string]bool{}, next: map[string]int{}} }

const maxStem = 48

var typeExt = map[string]string{
	"image/png": ".png", "image/apng": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp",
	"image/svg+xml": ".svg", "image/avif": ".avif", "image/x-icon": ".ico", "image/vnd.microsoft.icon": ".ico",
	"image/bmp": ".bmp", "text/css": ".css", "text/html": ".html", "application/xhtml+xml": ".xhtml",
	"font/woff2": ".woff2", "font/woff": ".woff", "font/ttf": ".ttf", "font/otf": ".otf", "font/sfnt": ".ttf",
	"application/font-woff": ".woff", "application/font-woff2": ".woff2", "application/x-font-ttf": ".ttf",
	"application/vnd.ms-fontobject": ".eot", "text/plain": ".txt", "image/jxl": ".jxl",
}

// safeExt lists the extensions kept from a URL when the content type is
// unknown (nothing a desktop would execute).
var safeExt = map[string]bool{
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".svg": true, ".avif": true,
	".ico": true, ".bmp": true, ".css": true, ".woff": true, ".woff2": true, ".ttf": true, ".otf": true,
	".eot": true, ".txt": true, ".jxl": true,
}

// ExtForType returns the file extension for a media type ("" if unknown).
func ExtForType(ct string) string { return typeExt[strings.ToLower(ct)] }

// Name returns a new file name for the resource at rawURL whose media
// type is ct.
func (n *Namer) Name(rawURL, ct string) string {
	stem, ext := "", ""
	if u, err := url.Parse(rawURL); err == nil && u.Scheme != "data" {
		seg := path.Base(u.Path)
		if seg == "/" || seg == "." {
			seg = ""
		}
		ext = strings.ToLower(path.Ext(seg))
		stem = strings.TrimSuffix(seg, path.Ext(seg))
	}
	if e := ExtForType(ct); e != "" {
		if !(e == ".jpg" && ext == ".jpeg") {
			ext = e
		}
	} else if !safeExt[ext] {
		ext = ".bin"
	}
	stem = safeStem(stem)
	if stem == "" {
		stem = "file"
	}
	name := stem + ext
	key := strings.ToLower(name)
	k := max(2, n.next[key])
	for n.used[strings.ToLower(name)] {
		name = stem + "-" + strconv.Itoa(k) + ext
		k++
	}
	n.next[key] = k
	n.used[strings.ToLower(name)] = true
	return name
}

// Reserve marks name as taken (e.g. a file written by the caller).
func (n *Namer) Reserve(name string) { n.used[strings.ToLower(name)] = true }

// safeStem keeps [A-Za-z0-9_-.], turns runs of anything else into one
// '_', trims dots, dashes and underscores at the ends, cuts to maxStem
// bytes and prefixes Windows device names with '_'.
func safeStem(s string) string {
	var b strings.Builder
	under := false
	for i := 0; i < len(s) && b.Len() < maxStem; i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '.' || c == '_' {
			b.WriteByte(c)
			under = false
		} else if !under {
			b.WriteByte('_')
			under = true
		}
	}
	out := strings.Trim(b.String(), "._-")
	if windowsReserved(out) {
		out = "_" + out
	}
	return out
}

// windowsReserved reports a Windows device name (any case, with or
// without an extension): CON, PRN, AUX, NUL, COM0-9, LPT0-9 (and the
// superscript COM¹-³, LPT¹-³), CONIN$, CONOUT$, CLOCK$.
func windowsReserved(name string) bool {
	stem := strings.ToUpper(name)
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	stem = strings.TrimRight(stem, " ")
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$", "CLOCK$":
		return true
	}
	if strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT") {
		switch stem[3:] {
		case "0", "1", "2", "3", "4", "5", "6", "7", "8", "9", "¹", "²", "³":
			return true
		}
	}
	return false
}

// FolderName returns the resource folder name for a saved page file
// name: "Page.html" -> "Page_files". The file name should already be
// sanitized (download.SanitizeFilename).
func FolderName(fileName string) string {
	stem := strings.TrimSuffix(fileName, path.Ext(fileName))
	stem = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`/\:*?"<>|`, r) {
			return '_'
		}
		return r
	}, stem)
	stem = strings.Trim(stem, " .")
	if len(stem) > 120 {
		stem = stem[:120]
		for len(stem) > 0 && stem[len(stem)-1]&0xc0 == 0x80 {
			stem = stem[:len(stem)-1]
		}
		if len(stem) > 0 && stem[len(stem)-1] >= 0xc0 {
			stem = stem[:len(stem)-1]
		}
	}
	if stem == "" {
		stem = "page"
	}
	if windowsReserved(stem) { // "CON.foo" is the CON device on Windows
		stem = "_" + stem
	}
	return stem + "_files"
}
