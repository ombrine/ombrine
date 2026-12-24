package ui

import (
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"browser/internal/i18n"
)

// Saving printed PDFs to the downloads folder.

const maxFileNameBytes = 150 // before " (n).pdf"

// pdfFileName derives a safe file name from the page title (or the URL's
// host when untitled), as Chromium names "Save as PDF" files.
func pdfFileName(title, pageURL string) string {
	base := sanitizeFileName(title)
	if base == "" {
		if u, err := url.Parse(pageURL); err == nil && u.Hostname() != "" {
			base = sanitizeFileName(u.Hostname())
		}
	}
	if base == "" {
		base = "document"
	}
	return base + ".pdf"
}

// sanitizeFileName makes s usable as a file name on every OS: no path
// separators, reserved or control characters, no leading dots, no
// trailing dots or spaces, no Windows device names, at most
// maxFileNameBytes bytes.
func sanitizeFileName(s string) string {
	var sb strings.Builder
	for _, r := range s {
		switch {
		case r == utf8.RuneError:
			continue
		case strings.ContainsRune(`/\:*?"<>|`, r):
			r = '_'
		case r == '\t' || r == '\n' || r == '\r':
			r = ' '
		case unicode.IsControl(r), unicode.Is(unicode.Bidi_Control, r), r == '\u200e', r == '\u200f', r == '\u061c',
			r == '\ufeff', unicode.Is(unicode.Cf, r) && r != '\u200d':
			continue
		}
		sb.WriteRune(r)
	}
	out := strings.Join(strings.Fields(sb.String()), " ")
	out = strings.TrimLeft(out, ". ")
	if len(out) > maxFileNameBytes {
		cut := maxFileNameBytes
		for cut > 0 && !utf8.RuneStart(out[cut]) {
			cut--
		}
		out = out[:cut]
	}
	out = strings.TrimRight(out, ". ")
	stem := strings.ToUpper(out)
	if i := strings.IndexByte(stem, '.'); i >= 0 {
		stem = stem[:i]
	}
	stem = strings.TrimRight(stem, " ")
	switch stem {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$", "CLOCK$",
		"COM0", "COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9", "COM¹", "COM²", "COM³",
		"LPT0", "LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9", "LPT¹", "LPT²", "LPT³":
		out = "_" + out
	}
	return out
}

// downloadDir is where Save as PDF writes: the DownloadDir pref, else
// the user's Downloads folder.
func (b *Browser) downloadDir() string {
	if b.prof != nil && b.prof.Prefs() != nil {
		if d := b.prof.Prefs().Get().DownloadDir; d != "" {
			return d
		}
	}
	return userDownloadsDir()
}

// userDownloadsDir is the platform Downloads folder (XDG_DOWNLOAD_DIR
// on Linux when set in user-dirs.dirs).
func userDownloadsDir() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return os.TempDir()
	}
	if d := xdgDownloadDir(home); d != "" {
		return d
	}
	return filepath.Join(home, "Downloads")
}

func xdgDownloadDir(home string) string {
	cfg := os.Getenv("XDG_CONFIG_HOME")
	if cfg == "" {
		cfg = filepath.Join(home, ".config")
	}
	f, err := os.Open(filepath.Join(cfg, "user-dirs.dirs"))
	if err != nil {
		return ""
	}
	defer f.Close()
	buf := make([]byte, 16<<10)
	n, _ := f.Read(buf)
	for _, line := range strings.Split(string(buf[:n]), "\n") {
		line = strings.TrimSpace(line)
		v, ok := strings.CutPrefix(line, "XDG_DOWNLOAD_DIR=")
		if !ok {
			continue
		}
		v = strings.Trim(v, `"`)
		if strings.HasPrefix(v, "$HOME") {
			v = home + v[len("$HOME"):]
		}
		if filepath.IsAbs(v) && filepath.Clean(v) != filepath.Clean(home) {
			return v
		}
	}
	return ""
}

// writeUniqueFile writes data to dir/name, or "stem (n).ext" when that
// exists, never replacing a file (exclusive create). It returns the path.
func writeUniqueFile(dir, name string, data []byte) (string, error) {
	if dir == "" {
		return "", errors.New(i18n.T("printfile.no_folder", "no downloads folder"))
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	ext := filepath.Ext(name)
	stem := strings.TrimSuffix(name, ext)
	for i := 0; i < 1000; i++ {
		n := name
		if i > 0 {
			n = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		path := filepath.Join(dir, n)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, werr := f.Write(data)
		if serr := f.Sync(); werr == nil {
			werr = serr
		}
		if cerr := f.Close(); werr == nil {
			werr = cerr
		}
		return path, werr
	}
	return "", errors.New(i18n.T("printfile.too_many", "too many files with the same name"))
}
