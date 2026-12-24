package vt

import (
	"encoding/hex"
	"strconv"
	"strings"
)

// ImageProto is a terminal graphics protocol for inline images.
type ImageProto int

// Image protocols. ImageNone means [alt] placeholders only.
const (
	ImageNone ImageProto = iota
	ImageSixel
	ImageKitty
	ImageITerm2
)

func (p ImageProto) String() string {
	switch p {
	case ImageSixel:
		return "sixel"
	case ImageKitty:
		return "kitty"
	case ImageITerm2:
		return "iterm2"
	}
	return "none"
}

// ParseImageProto parses a protocol name (-image-proto); ok is false for
// "auto", "" and unknown names.
func ParseImageProto(s string) (p ImageProto, ok bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "sixel":
		return ImageSixel, true
	case "kitty":
		return ImageKitty, true
	case "iterm2", "iterm":
		return ImageITerm2, true
	case "none", "off", "no", "alt":
		return ImageNone, true
	}
	return ImageNone, false
}

// Caps are what the terminal says it can do (Probe and Reply).
type Caps struct {
	Sixel  bool // DA1 lists 4 (sixel graphics)
	Kitty  bool // answered the kitty graphics query
	ITerm2 bool // XTVERSION / XTGETTCAP / environment name a terminal with the iTerm2 image protocol
	// CellW, CellH are the size of a cell in pixels (0: unknown).
	CellW, CellH int
	// Name is the terminal's name (XTVERSION or XTGETTCAP TN), cut to
	// 64 bytes, for diagnostics.
	Name string
	// Done: the DA1 answer arrived (every terminal answers DA1, and
	// after the other queries, so their answers are in).
	Done bool

	winW, winH int // window pixels (CSI 14 t), for CellW/CellH when CSI 16 t is not answered
	cols, rows int
}

// probeKittyID is the image id of the kitty graphics query.
const probeKittyID = "31"

// ProbeQuery returns the queries that detect the image protocols and the
// cell size: a kitty graphics query (a 1x1 image that is not stored),
// XTVERSION, XTGETTCAP for the terminal name, the cell and window sizes in
// pixels, and DA1 last (answered by everything; see Caps.Done). Terminals
// ignore the queries they do not know; write them before the first full
// repaint (Screen.Flush clears the screen) so that a terminal which prints
// them leaves nothing behind.
func ProbeQuery() []byte {
	return []byte("\x1b_Gi=" + probeKittyID + ",s=1,v=1,a=q,t=d,f=24;AAAA\x1b\\" +
		"\x1b[>0q" +
		"\x1bP+q544E\x1b\\" +
		"\x1b[16t\x1b[14t" +
		"\x1b[c")
}

// CellSizeQuery asks for the cell size in pixels again (after a resize).
func CellSizeQuery() []byte { return []byte("\x1b[16t\x1b[14t") }

// Reply takes in a reply event (EvReply); it reports whether ev was one.
// cols and rows are the terminal's size in cells (for the cell size from
// the window size).
func (c *Caps) Reply(ev Event, cols, rows int) bool {
	if ev.Kind != EvReply {
		return false
	}
	c.cols, c.rows = cols, rows
	t := ev.Text
	switch ev.Rune {
	case 'c':
		if strings.HasPrefix(t, "?") {
			for _, f := range strings.Split(t[1:], ";") {
				if f == "4" {
					c.Sixel = true
				}
			}
			c.Done = true
		}
	case '_':
		// ESC _ G i=31;OK ESC \ (an error such as ENOTSUPPORTED is not OK)
		if strings.HasPrefix(t, "G") {
			if k, msg, ok := strings.Cut(t[1:], ";"); ok && msg == "OK" && strings.Contains(","+k+",", ",i="+probeKittyID+",") {
				c.Kitty = true
			}
		}
	case 'P':
		switch {
		case strings.HasPrefix(t, ">|"): // XTVERSION
			c.setName(t[2:])
		case strings.HasPrefix(t, "1+r"): // XTGETTCAP: 1+r 544E=hex
			if _, v, ok := strings.Cut(t[3:], "="); ok {
				if b, err := hex.DecodeString(v); err == nil && c.Name == "" {
					c.setName(string(b))
				}
			}
		}
	case 't':
		f := strings.Split(t, ";")
		if len(f) != 3 {
			return true
		}
		h, err1 := strconv.Atoi(f[1])
		w, err2 := strconv.Atoi(f[2])
		if err1 != nil || err2 != nil || h <= 0 || w <= 0 || h > 1<<16 || w > 1<<16 {
			return true
		}
		switch f[0] {
		case "6":
			c.CellW, c.CellH = w, h
		case "4":
			c.winW, c.winH = w, h
		}
		if c.CellW == 0 && c.winW > 0 && cols > 0 && rows > 0 {
			c.CellW, c.CellH = c.winW/cols, c.winH/rows
		}
		if c.CellW < 2 || c.CellH < 2 || c.CellW > 512 || c.CellH > 512 {
			c.CellW, c.CellH = 0, 0
		}
	}
	return true
}

func (c *Caps) setName(s string) {
	if len(s) > 64 {
		s = s[:64]
	}
	c.Name = strings.Map(func(r rune) rune {
		if r < 0x20 || r >= 0x7f {
			return '?'
		}
		return r
	}, s)
	n := strings.ToLower(c.Name)
	if strings.Contains(n, "iterm2") || strings.Contains(n, "wezterm") {
		c.ITerm2 = true
	}
}

// Best returns the protocol to use: kitty, then iTerm2, then sixel.
func (c *Caps) Best() ImageProto {
	switch {
	case c.Kitty:
		return ImageKitty
	case c.ITerm2:
		return ImageITerm2
	case c.Sixel:
		return ImageSixel
	}
	return ImageNone
}

// EnvImages decides from the environment alone. probe is false when the
// terminal must not be queried at all: multiplexers (tmux and screen
// swallow or garble graphics), the Linux console and dumb terminals
// (which print unknown sequences), Emacs. known is the protocol the
// environment names for sure (ImageNone: ask the terminal).
func EnvImages(getenv func(string) string) (known ImageProto, probe bool) {
	termName := strings.ToLower(getenv("TERM"))
	switch {
	case getenv("TMUX") != "", getenv("STY") != "", strings.HasPrefix(termName, "screen"), strings.HasPrefix(termName, "tmux"):
		return ImageNone, false
	case termName == "" || termName == "dumb" || termName == "linux" || strings.HasPrefix(termName, "vt1") || strings.HasPrefix(termName, "vt2"):
		return ImageNone, false
	case getenv("INSIDE_EMACS") != "" || getenv("TERM_PROGRAM") == "vscode" && getenv("VSCODE_IMAGES") == "":
		// VS Code's terminal answers queries but draws images only when
		// enabled in its settings
		return ImageNone, false
	}
	switch {
	case getenv("KITTY_WINDOW_ID") != "" || termName == "xterm-kitty" || termName == "xterm-ghostty" || getenv("GHOSTTY_RESOURCES_DIR") != "":
		return ImageKitty, true
	case getenv("TERM_PROGRAM") == "iTerm.app" || getenv("LC_TERMINAL") == "iTerm2" || getenv("TERM_PROGRAM") == "WezTerm":
		return ImageITerm2, true
	}
	return ImageNone, true
}
