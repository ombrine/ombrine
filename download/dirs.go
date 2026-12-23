package download

import (
	"path/filepath"
	"strings"
)

// maxUserDirsBytes caps how much of user-dirs.dirs is read.
const maxUserDirsBytes = 64 << 10

// parseUserDirsDownload extracts XDG_DOWNLOAD_DIR from the contents of an
// xdg-user-dirs file (user-dirs.dirs) the way xdg-user-dir-lookup.c does:
// lines of the form XDG_DOWNLOAD_DIR="$HOME/sub" or XDG_DOWNLOAD_DIR="/abs"
// (optional blanks around '='), backslash escapes inside the quotes, text
// after the last quote ignored, the last valid line wins. "$HOME" alone means
// the home directory. Any other value (relative paths, other variables) is
// ignored. It returns a cleaned absolute path, or "" if there is none.
func parseUserDirsDownload(data []byte, home string) string {
	if len(data) > maxUserDirsBytes {
		data = data[:maxUserDirsBytes]
	}
	result := ""
	for _, line := range strings.Split(string(data), "\n") {
		p := strings.TrimLeft(strings.TrimSuffix(line, "\r"), " \t")
		var ok bool
		if p, ok = strings.CutPrefix(p, "XDG_DOWNLOAD_DIR"); !ok {
			continue
		}
		p = strings.TrimLeft(p, " \t")
		if p, ok = strings.CutPrefix(p, "="); !ok {
			continue
		}
		p = strings.TrimLeft(p, " \t")
		if p, ok = strings.CutPrefix(p, `"`); !ok {
			continue
		}
		end := strings.LastIndexByte(p, '"')
		if end < 0 {
			continue
		}
		p = unescapeUserDir(p[:end])
		var dir string
		switch {
		case p == "$HOME":
			dir = home
		case strings.HasPrefix(p, "$HOME/"):
			if home == "" {
				continue
			}
			dir = home + "/" + p[len("$HOME/"):]
		case strings.HasPrefix(p, "/"):
			dir = p
		default:
			continue
		}
		if dir == "" || strings.IndexByte(dir, 0) >= 0 || !strings.HasPrefix(dir, "/") {
			continue
		}
		result = filepath.Clean(dir)
	}
	return result
}

// unescapeUserDir drops the backslash of each "\x" pair.
func unescapeUserDir(s string) string {
	if strings.IndexByte(s, '\\') < 0 {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+1 < len(s) {
			i++
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
