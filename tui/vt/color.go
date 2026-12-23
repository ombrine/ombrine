package vt

import (
	"strconv"
	"strings"
)

// Color is a terminal colour: Default (0), a 24-bit RGB value or an index
// into the 256-colour palette. Use RGB and Indexed to build one.
type Color uint32

// Default is the terminal's default foreground or background colour.
const Default Color = 0

const (
	colorRGB     = 1 << 24
	colorIndexed = 2 << 24
	colorTagMask = 0xff << 24
)

// RGB returns a 24-bit colour.
func RGB(r, g, b uint8) Color {
	return colorRGB | Color(r)<<16 | Color(g)<<8 | Color(b)
}

// Indexed returns palette colour i (0-15 the ANSI colours, 16-231 the
// 6x6x6 cube, 232-255 the gray ramp).
func Indexed(i uint8) Color { return colorIndexed | Color(i) }

// IsDefault reports whether c is the terminal default colour.
func (c Color) IsDefault() bool { return c&colorTagMask == 0 }

// RGB returns the components of an RGB colour; ok is false otherwise.
func (c Color) RGB() (r, g, b uint8, ok bool) {
	if c&colorTagMask != colorRGB {
		return 0, 0, 0, false
	}
	return uint8(c >> 16), uint8(c >> 8), uint8(c), true
}

// Index returns the palette index of an Indexed colour; ok is false
// otherwise.
func (c Color) Index() (i uint8, ok bool) {
	if c&colorTagMask != colorIndexed {
		return 0, false
	}
	return uint8(c), true
}

// Profile is the colour capability of a terminal.
type Profile int

// Profiles, from least to most capable.
const (
	Mono Profile = iota
	Colors16
	Colors256
	TrueColor
)

// DetectProfile guesses the terminal's colour profile from environment
// variables (pass os.Getenv). NO_COLOR (non-empty) and TERM=dumb give Mono;
// COLORTERM=truecolor/24bit, WT_SESSION (Windows Terminal), TERM_PROGRAM
// iTerm.app/WezTerm/vscode and TERM kitty/alacritty/foot give TrueColor;
// TERM *256color* and xterm* give Colors256; TERM=linux and anything else
// Colors16.
func DetectProfile(getenv func(string) string) Profile {
	if getenv == nil {
		return Colors16
	}
	term := strings.ToLower(getenv("TERM"))
	if getenv("NO_COLOR") != "" || term == "dumb" {
		return Mono
	}
	switch strings.ToLower(getenv("COLORTERM")) {
	case "truecolor", "24bit":
		return TrueColor
	}
	if getenv("WT_SESSION") != "" {
		return TrueColor
	}
	switch getenv("TERM_PROGRAM") {
	case "iTerm.app", "WezTerm", "vscode":
		return TrueColor
	}
	for _, t := range []string{"kitty", "alacritty", "foot", "wezterm", "direct"} {
		if strings.Contains(term, t) {
			return TrueColor
		}
	}
	switch {
	case term == "linux":
		return Colors16
	case strings.Contains(term, "256color"), strings.HasPrefix(term, "xterm"):
		return Colors256
	}
	return Colors16
}

// xterm's default palette for the 16 ANSI colours.
var ansi16 = [16][3]uint8{
	{0, 0, 0}, {205, 0, 0}, {0, 205, 0}, {205, 205, 0},
	{0, 0, 238}, {205, 0, 205}, {0, 205, 205}, {229, 229, 229},
	{127, 127, 127}, {255, 0, 0}, {0, 255, 0}, {255, 255, 0},
	{92, 92, 255}, {255, 0, 255}, {0, 255, 255}, {255, 255, 255},
}

var cubeLevels = [6]uint8{0, 95, 135, 175, 215, 255}

// paletteRGB returns the xterm default RGB value of palette entry i.
func paletteRGB(i uint8) (r, g, b uint8) {
	switch {
	case i < 16:
		c := ansi16[i]
		return c[0], c[1], c[2]
	case i < 232:
		i -= 16
		return cubeLevels[i/36], cubeLevels[i/6%6], cubeLevels[i%6]
	}
	v := 8 + 10*(i-232)
	return v, v, v
}

func dist(r1, g1, b1, r2, g2, b2 uint8) int {
	dr, dg, db := int(r1)-int(r2), int(g1)-int(g2), int(b1)-int(b2)
	return dr*dr + dg*dg + db*db
}

// cubeIndex returns the nearest 6x6x6 cube level for v.
func cubeIndex(v uint8) int {
	switch {
	case v < 48:
		return 0
	case v < 115:
		return 1
	}
	return int(v-35) / 40
}

// nearest256 maps an RGB value to the nearest entry of the xterm cube or
// gray ramp (16-255).
func nearest256(r, g, b uint8) uint8 {
	ci, cj, ck := cubeIndex(r), cubeIndex(g), cubeIndex(b)
	cube := uint8(16 + 36*ci + 6*cj + ck)
	cd := dist(r, g, b, cubeLevels[ci], cubeLevels[cj], cubeLevels[ck])
	avg := (int(r) + int(g) + int(b)) / 3
	gi := 0
	if avg > 8 {
		gi = min((avg-8+5)/10, 23)
	}
	gv := uint8(8 + 10*gi)
	if dist(r, g, b, gv, gv, gv) < cd {
		return uint8(232 + gi)
	}
	return cube
}

// nearest16 maps an RGB value to the nearest ANSI colour; skip (if >= 0)
// is excluded.
func nearest16(r, g, b uint8, skip int) uint8 {
	best, bd := 0, -1
	for i, c := range ansi16 {
		if i == skip {
			continue
		}
		if d := dist(r, g, b, c[0], c[1], c[2]); bd < 0 || d < bd {
			best, bd = i, d
		}
	}
	return uint8(best)
}

// mapped is a colour reduced to what a profile can show: -1 default, else a
// palette index (0-255) or, for TrueColor, an RGB value with bit 24 set.
type mapped int32

const mappedDefault mapped = -1

func mapColor(c Color, p Profile, skip mapped) mapped {
	if c.IsDefault() || p == Mono {
		return mappedDefault
	}
	if i, ok := c.Index(); ok {
		if p >= Colors256 || i < 16 {
			return mapped(i)
		}
		r, g, b := paletteRGB(i)
		return mapped(nearest16(r, g, b, int(skip)))
	}
	r, g, b, _ := c.RGB()
	switch p {
	case TrueColor:
		return mapped(colorRGB | int32(c&0xffffff))
	case Colors256:
		m := mapped(nearest256(r, g, b))
		if m == skip {
			// Distinct colours that collapse onto the background: nudge.
			if m < 231 {
				m++
			} else {
				m--
			}
		}
		return m
	}
	return mapped(nearest16(r, g, b, int(skip)))
}

// appendSGRColor appends the SGR parameters selecting m as foreground (or
// background) to b, preceded by ';' when b does not end in '['.
func appendSGRColor(b []byte, m mapped, bg bool) []byte {
	if b[len(b)-1] != '[' {
		b = append(b, ';')
	}
	base := 30
	if bg {
		base = 40
	}
	switch {
	case m == mappedDefault:
		return strconv.AppendInt(b, int64(base+9), 10)
	case m < 8:
		return strconv.AppendInt(b, int64(base+int(m)), 10)
	case m < 16:
		return strconv.AppendInt(b, int64(base+60+int(m)-8), 10)
	case m < 256:
		b = strconv.AppendInt(b, int64(base+8), 10)
		b = append(b, ";5;"...)
		return strconv.AppendInt(b, int64(m), 10)
	}
	b = strconv.AppendInt(b, int64(base+8), 10)
	b = append(b, ";2;"...)
	b = strconv.AppendInt(b, int64(m>>16&0xff), 10)
	b = append(b, ';')
	b = strconv.AppendInt(b, int64(m>>8&0xff), 10)
	b = append(b, ';')
	return strconv.AppendInt(b, int64(m&0xff), 10)
}
