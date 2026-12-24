package windows

// Portable parts of the native file dialogs (filedialog_windows.go) and of
// file drops from other applications (drop_windows.go): COMDLG_FILTERSPEC
// building, HRESULT mapping, the DROPFILES (CF_HDROP) and UTF-16 decoders,
// drop-effect choice and key-state modifiers. Everything read from a drag
// source's IDataObject is hostile (another process wrote it): the
// decoders are bounded by the size of the memory block and never panic.
// No Win32 calls: this file is unit-tested on every OS.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"mime"
	"path"
	"strings"
	"unicode/utf16"

	"browser/internal/i18n"
	"browser/platform/internal/ptypes"
)

// Limits of the file dialogs.
const (
	maxDialogFilters  = 64   // filter choices (plus "All files")
	maxFilterPatterns = 256  // patterns of one choice
	maxFilterNameLen  = 120  // runes of a choice's label
	maxFilterSpecLen  = 4096 // runes of a choice's pattern list
	maxDialogResults  = 4096 // paths of one multi-selection
	maxDialogPathLen  = 32768
	maxDialogsOpen    = 8 // dialogs open at once (each has its own thread)
)

// Limits of the data read from a drag source.
const (
	maxDropBytes    = 16 << 20 // CF_HDROP / text blocks read
	maxDropPathLen  = 32768    // UTF-16 units of one path
	maxDropTextRune = 1 << 20  // runes of dropped text
)

// HRESULTs of the dialogs.
const (
	hrErrorCancelled = 0x800704C7 // HRESULT_FROM_WIN32(ERROR_CANCELLED)
)

// Vtable slots (shobjidl_core.h): IUnknown 0-2, IModalWindow::Show 3,
// IFileDialog 4-26, IFileOpenDialog 27-28.
const (
	vtFDShow                = 3
	vtFDSetFileTypes        = 4
	vtFDSetFileTypeIndex    = 5
	vtFDSetOptions          = 9
	vtFDGetOptions          = 10
	vtFDSetFolder           = 12
	vtFDSetFileName         = 15
	vtFDSetTitle            = 17
	vtFDGetResult           = 20
	vtFDSetDefaultExtension = 22
	vtFODGetResults         = 27

	vtSIGetDisplayName = 5 // IShellItem
	vtSIAGetCount      = 7 // IShellItemArray
	vtSIAGetItemAt     = 8

	vtDOGetData      = 3 // IDataObject (objidl.h)
	vtDOQueryGetData = 5
)

// filterSpec is one COMDLG_FILTERSPEC (pszName, pszSpec).
type filterSpec struct{ Name, Spec string }

// mimeWildcardExts are extensions for MIME wildcards (accept="image/*"),
// which mime.ExtensionsByType does not expand.
var mimeWildcardExts = map[string][]string{
	"image/*": {".png", ".jpg", ".jpeg", ".gif", ".webp", ".bmp", ".svg", ".ico", ".avif", ".tif", ".tiff", ".heic"},
	"video/*": {".mp4", ".webm", ".mkv", ".mov", ".avi", ".m4v", ".ogv", ".wmv", ".mpeg", ".mpg"},
	"audio/*": {".mp3", ".wav", ".ogg", ".oga", ".opus", ".m4a", ".aac", ".flac", ".weba", ".wma"},
	"text/*":  {".txt", ".csv", ".html", ".htm", ".css", ".js", ".md", ".xml", ".json"},
}

// cleanPattern makes one glob pattern safe for a filter spec: no ';'
// (the separator), no NUL or control characters, no path separators.
// "" means the pattern is dropped.
func cleanPattern(p string) string {
	p = strings.TrimSpace(p)
	if p == "" || len(p) > 260 {
		return ""
	}
	for _, r := range p {
		if r < 0x20 || r == ';' || r == '/' || r == '\\' || r == 0x7f || r == '"' || r == '<' || r == '>' || r == '|' {
			return ""
		}
	}
	return strings.ToLower(p)
}

// patternsFor returns the filter's patterns, expanding its MIME types to
// "*.ext" patterns when it has none, deduplicated and bounded.
func patternsFor(f ptypes.FileFilter) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		if p = cleanPattern(p); p != "" && !seen[p] && len(out) < maxFilterPatterns {
			seen[p] = true
			out = append(out, p)
		}
	}
	for _, p := range f.Patterns {
		add(p)
	}
	if len(out) == 0 {
		for _, m := range f.MIME {
			m = strings.ToLower(strings.TrimSpace(m))
			exts := mimeWildcardExts[m]
			if exts == nil && strings.Contains(m, "/") && !strings.Contains(m, "*") {
				exts, _ = mime.ExtensionsByType(m)
			}
			for _, e := range exts {
				add("*" + e)
			}
		}
	}
	return out
}

func clipRunes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// buildFilterSpecs turns the dialog filters into COMDLG_FILTERSPECs,
// always ending with "All files (*.*)". Filters with no usable pattern
// are skipped. Names are built from the patterns when empty.
func buildFilterSpecs(filters []ptypes.FileFilter) []filterSpec {
	var out []filterSpec
	for _, f := range filters {
		if len(out) >= maxDialogFilters {
			break
		}
		pats := patternsFor(f)
		if len(pats) == 0 {
			continue
		}
		spec := clipSpec(pats)
		name := strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f {
				return -1
			}
			return r
		}, strings.TrimSpace(f.Name))
		if name == "" {
			name = strings.Join(pats, ", ")
		}
		name = clipRunes(name, maxFilterNameLen)
		if f.Name == "" || !strings.Contains(name, "(") {
			name = clipRunes(name+" ("+strings.ReplaceAll(spec, ";", "; ")+")", maxFilterNameLen)
		}
		out = append(out, filterSpec{Name: name, Spec: spec})
	}
	return append(out, filterSpec{Name: i18n.T("windows_filedialog.all_files", "All files (*.*)"), Spec: "*.*"})
}

// clipSpec joins patterns with ';' without cutting one in half.
func clipSpec(pats []string) string {
	var b strings.Builder
	for _, p := range pats {
		if b.Len() > 0 && b.Len()+1+len(p) > maxFilterSpecLen {
			break
		}
		if b.Len() > 0 {
			b.WriteByte(';')
		}
		b.WriteString(p)
	}
	return b.String()
}

// defaultExtension is the extension (without the dot) a save dialog
// appends to a typed name without one: the first "*.ext" pattern of the
// first filter, or the suggested name's own extension.
func defaultExtension(opts ptypes.SaveFileOptions) string {
	for _, f := range opts.Filters {
		for _, p := range patternsFor(f) {
			if strings.HasPrefix(p, "*.") && !strings.ContainsAny(p[2:], "*?.") && p[2:] != "" {
				return p[2:]
			}
		}
		break
	}
	if e := path.Ext(strings.ReplaceAll(opts.Name, `\`, "/")); len(e) > 1 && len(e) <= 16 && !strings.ContainsAny(e[1:], "*? ") {
		return strings.ToLower(e[1:])
	}
	return ""
}

// dialogError maps a failing HRESULT of a dialog call to the reply:
// cancelled (nil error) for ERROR_CANCELLED, else an error.
func dialogError(op string, hr uintptr) (cancelled bool, err error) {
	if int32(uint32(hr)) >= 0 {
		return false, nil
	}
	if uint32(hr) == hrErrorCancelled {
		return true, nil
	}
	return false, fmt.Errorf("windows: file dialog: %s: HRESULT %#08x", op, uint32(hr))
}

// errDialogBusy: too many dialogs are open at once.
var errDialogBusy = errors.New("windows: too many file dialogs open")

// cleanDialogName is the suggested file name of a save dialog: its last
// path component, without characters Windows rejects in file names.
func cleanDialogName(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || strings.ContainsRune(`<>:"|?*`, r) {
			return '_'
		}
		return r
	}, name)
	return clipRunes(strings.TrimRight(name, ". "), 255)
}

// --- drops -------------------------------------------------------------------

// Clipboard formats and constants of IDropTarget.
const (
	dragCFText  = 13 // CF_UNICODETEXT
	dragCFHDrop = 15 // CF_HDROP

	dropEffectNone = 0
	dropEffectCopy = 1
	dropEffectMove = 2
	dropEffectLink = 4

	dragKeyShift   = 0x0004 // MK_SHIFT
	dragKeyControl = 0x0008 // MK_CONTROL
	dragKeyAlt     = 0x0020 // MK_ALT (grfKeyState only)
)

// dropFilesHeader is sizeof(DROPFILES): pFiles DWORD, pt POINT, fNC BOOL,
// fWide BOOL.
const dropFilesHeader = 20

// decodeHDROP decodes a DROPFILES block (the memory of a CF_HDROP
// HGLOBAL): the file list at offset pFiles, NUL-separated and ended by
// an empty string, in UTF-16 (fWide) or the ANSI code page (decoded as
// Latin-1, which only matters for non-Unicode drag sources). At most
// max paths are returned; relative or overlong paths are skipped.
func decodeHDROP(b []byte, max int) []string {
	if len(b) < dropFilesHeader || max <= 0 {
		return nil
	}
	off := binary.LittleEndian.Uint32(b)
	wide := binary.LittleEndian.Uint32(b[16:]) != 0
	if off < dropFilesHeader || uint64(off) >= uint64(len(b)) {
		return nil
	}
	data := b[off:]
	var out []string
	if wide {
		var cur []uint16
		for i := 0; i+1 < len(data) && len(out) < max; i += 2 {
			c := binary.LittleEndian.Uint16(data[i:])
			if c != 0 {
				if len(cur) <= maxDropPathLen {
					cur = append(cur, c)
				}
				continue
			}
			if len(cur) == 0 {
				break // the empty string ends the list
			}
			if len(cur) <= maxDropPathLen {
				if p := string(utf16.Decode(cur)); isAbsWinPath(p) {
					out = append(out, p)
				}
			}
			cur = cur[:0]
		}
		return out
	}
	var cur []rune
	for _, c := range data {
		if len(out) >= max {
			break
		}
		if c != 0 {
			if len(cur) <= maxDropPathLen {
				cur = append(cur, rune(c))
			}
			continue
		}
		if len(cur) == 0 {
			break
		}
		if len(cur) <= maxDropPathLen {
			if p := string(cur); isAbsWinPath(p) {
				out = append(out, p)
			}
		}
		cur = cur[:0]
	}
	return out
}

// isAbsWinPath reports whether p is an absolute Windows path (drive
// letter or UNC), with no NUL.
func isAbsWinPath(p string) bool {
	if strings.ContainsRune(p, 0) {
		return false
	}
	if len(p) >= 3 && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
		c := p[0] | 0x20
		return c >= 'a' && c <= 'z'
	}
	return len(p) > 2 && (strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "//"))
}

// decodeUTF16Z decodes UTF-16LE text up to the first NUL or the end of
// b, bounded to maxRunes runes; CRLF line ends become LF.
func decodeUTF16Z(b []byte, maxRunes int) string {
	n := len(b) / 2
	if n > maxRunes*2 {
		n = maxRunes * 2
	}
	u := make([]uint16, 0, min(n, 4096))
	for i := 0; i < n; i++ {
		c := binary.LittleEndian.Uint16(b[2*i:])
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	s := string(utf16.Decode(u))
	if r := []rune(s); len(r) > maxRunes {
		s = string(r[:maxRunes])
	}
	return strings.ReplaceAll(s, "\r\n", "\n")
}

// chooseDropEffect picks the operation offered back to the drag source:
// copy when it is allowed (else link, else move), none when the drag
// offers nothing usable.
func chooseDropEffect(allowed uint32, usable bool) uint32 {
	switch {
	case !usable:
		return dropEffectNone
	case allowed&dropEffectCopy != 0:
		return dropEffectCopy
	case allowed&dropEffectLink != 0:
		return dropEffectLink
	case allowed&dropEffectMove != 0:
		return dropEffectMove
	}
	return dropEffectNone
}

// keyStateMods maps an IDropTarget grfKeyState to modifiers.
func keyStateMods(ks uint32) ptypes.Mods {
	var m ptypes.Mods
	if ks&dragKeyShift != 0 {
		m |= ptypes.ModShift
	}
	if ks&dragKeyControl != 0 {
		m |= ptypes.ModCtrl
	}
	if ks&dragKeyAlt != 0 {
		m |= ptypes.ModAlt
	}
	return m
}

// unpackPointL splits a POINTL passed by value in one 64-bit register
// (x64, arm64) into its signed coordinates.
func unpackPointL(v uint64) (x, y int) {
	return int(int32(uint32(v))), int(int32(uint32(v >> 32)))
}

// splitDropURLs returns the non-file URLs of dropped URL text: one URL
// per line, '#' lines skipped (text/uri-list), only absolute URLs with a
// scheme; file: URLs are left to CF_HDROP and script URLs are dropped.
func splitDropURLs(s string, max int) []string {
	var out []string
	for _, line := range strings.Split(s, "\n") {
		if len(out) >= max {
			break
		}
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || len(line) > 8192 {
			continue
		}
		i := strings.Index(line, ":")
		if i <= 1 || strings.ContainsAny(line, " \t") {
			continue
		}
		scheme := strings.ToLower(line[:i])
		ok := true
		for _, r := range scheme {
			if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '+' || r == '-' || r == '.') {
				ok = false
				break
			}
		}
		if !ok || scheme == "file" || scheme == "javascript" || scheme == "vbscript" {
			continue
		}
		out = append(out, line)
	}
	return out
}
