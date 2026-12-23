// Package webvtt parses WebVTT files (W3C WebVTT: the file parser, cue
// settings, cue text parsing into a node tree) for <track> elements and
// VTTCue. Input is hostile: sizes and counts are capped, parsing is linear.
package webvtt

import (
	"strconv"
	"strings"
	"time"
)

// Limits.
const (
	MaxFileSize = 8 << 20
	MaxCues     = 50000
	MaxCueText  = 64 << 10
	MaxNodes    = 4096 // nodes per cue text tree
	maxDepth    = 64
)

// Cue is one parsed cue with its settings (VTTCue defaults applied).
type Cue struct {
	ID         string
	Start, End time.Duration
	Text       string // raw cue text (VTTCue.text)

	Vertical     string  // "", "rl", "lr"
	SnapToLines  bool    // true unless line is a percentage
	Line         float64 // NaN-free: LineAuto when auto
	LineAuto     bool
	LineAlign    string  // "start", "center", "end"
	Position     float64 // 0..100
	PositionAuto bool
	PosAlign     string  // "line-left", "center", "line-right", "auto"
	Size         float64 // 0..100
	Align        string  // "start", "center", "end", "left", "right"
	Region       string
}

// NewCue returns a cue with the VTTCue constructor defaults.
func NewCue(start, end time.Duration, text string) *Cue {
	return &Cue{Start: start, End: end, Text: text, SnapToLines: true, LineAuto: true, LineAlign: "start",
		PositionAuto: true, PosAlign: "auto", Size: 100, Align: "center"}
}

// Region is a WebVTT region definition.
type Region struct {
	ID                   string
	Width                float64 // percent
	Lines                int
	RegionAnchorX        float64
	RegionAnchorY        float64
	ViewportAnchorX      float64
	ViewportAnchorY      float64
	Scroll               string // "" or "up"
}

// File is a parsed WebVTT file.
type File struct {
	Cues    []*Cue
	Regions []*Region
	Styles  []string // STYLE block contents (CSS for ::cue)
}

// Parse parses a WebVTT file. ok is false when the signature is missing
// (the track fails to load); otherwise every malformed block is skipped.
func Parse(data []byte) (f *File, ok bool) {
	if len(data) > MaxFileSize {
		data = data[:MaxFileSize]
	}
	s := string(data)
	s = strings.TrimPrefix(s, "\ufeff")
	s = strings.ReplaceAll(s, "\x00", "\ufffd")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	if len(lines) == 0 {
		return nil, false
	}
	first := lines[0]
	if !strings.HasPrefix(first, "WEBVTT") || (len(first) > 6 && first[6] != ' ' && first[6] != '\t') {
		return nil, false
	}
	f = &File{}
	i := 1
	// header: lines up to the first blank line
	for i < len(lines) && lines[i] != "" {
		i++
	}
	seenCue := false
	for i < len(lines) {
		for i < len(lines) && lines[i] == "" {
			i++
		}
		if i >= len(lines) {
			break
		}
		start := i
		for i < len(lines) && lines[i] != "" {
			i++
		}
		block := lines[start:i]
		if len(f.Cues) >= MaxCues {
			break
		}
		f.block(block, &seenCue)
	}
	return f, true
}

func (f *File) block(block []string, seenCue *bool) {
	head := block[0]
	switch {
	case strings.HasPrefix(head, "NOTE") && (len(head) == 4 || head[4] == ' ' || head[4] == '\t'):
		return
	case !*seenCue && head == "STYLE" || !*seenCue && strings.HasPrefix(head, "STYLE ") || !*seenCue && strings.HasPrefix(head, "STYLE\t"):
		if !containsArrow(block) {
			if len(f.Styles) < 64 {
				f.Styles = append(f.Styles, strings.Join(block[1:], "\n"))
			}
			return
		}
	case !*seenCue && (head == "REGION" || strings.HasPrefix(head, "REGION ") || strings.HasPrefix(head, "REGION\t")):
		if !containsArrow(block) {
			if r := parseRegion(block[1:]); r != nil && len(f.Regions) < 256 {
				f.Regions = append(f.Regions, r)
			}
			return
		}
	}
	id := ""
	j := 0
	if !strings.Contains(block[0], "-->") {
		id = block[0]
		j = 1
	}
	if j >= len(block) || !strings.Contains(block[j], "-->") {
		return
	}
	c := NewCue(0, 0, "")
	c.ID = id
	if !parseTimings(block[j], c) {
		return
	}
	text := strings.Join(block[j+1:], "\n")
	if len(text) > MaxCueText {
		text = text[:MaxCueText]
	}
	c.Text = text
	f.Cues = append(f.Cues, c)
	*seenCue = true
}

func containsArrow(block []string) bool {
	for _, l := range block {
		if strings.Contains(l, "-->") {
			return true
		}
	}
	return false
}

// ParseTimestamp parses a WebVTT timestamp ([hh:]mm:ss.ttt).
func ParseTimestamp(s string) (time.Duration, bool) {
	t, rest, ok := timestamp(s)
	return t, ok && rest == ""
}

func timestamp(s string) (time.Duration, string, bool) {
	digits := func(s string) (int64, int, string) {
		n := 0
		var v int64
		for n < len(s) && s[n] >= '0' && s[n] <= '9' {
			if v < 1<<40 {
				v = v*10 + int64(s[n]-'0')
			}
			n++
		}
		return v, n, s[n:]
	}
	a, na, s := digits(s)
	if na < 2 || len(s) == 0 || s[0] != ':' {
		return 0, s, false
	}
	b, nb, s := digits(s[1:])
	if nb != 2 {
		return 0, s, false
	}
	var h, m, sec int64
	if len(s) > 0 && s[0] == ':' {
		c, nc, rest := digits(s[1:])
		if nc != 2 {
			return 0, s, false
		}
		h, m, sec, s = a, b, c, rest
	} else {
		if na != 2 {
			return 0, s, false
		}
		m, sec = a, b
	}
	if len(s) == 0 || s[0] != '.' {
		return 0, s, false
	}
	ms, nms, s := digits(s[1:])
	if nms != 3 || m > 59 || sec > 59 {
		return 0, s, false
	}
	if h > 1<<20 {
		return 0, s, false
	}
	d := time.Duration(h)*time.Hour + time.Duration(m)*time.Minute + time.Duration(sec)*time.Second + time.Duration(ms)*time.Millisecond
	return d, s, true
}

func skipWS(s string) string { return strings.TrimLeft(s, " \t") }

func parseTimings(line string, c *Cue) bool {
	s := skipWS(line)
	st, s, ok := timestamp(s)
	if !ok {
		return false
	}
	s = skipWS(s)
	if !strings.HasPrefix(s, "-->") {
		return false
	}
	s = skipWS(s[3:])
	en, s, ok := timestamp(s)
	if !ok {
		return false
	}
	if s != "" && s[0] != ' ' && s[0] != '\t' {
		return false
	}
	c.Start, c.End = st, en
	ParseSettings(c, s)
	return true
}

// ParseSettings applies a cue settings list to c.
func ParseSettings(c *Cue, s string) {
	for _, tok := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '\t' }) {
		k, v, ok := strings.Cut(tok, ":")
		if !ok || k == "" || v == "" {
			continue
		}
		switch k {
		case "region":
			c.Region = v
		case "vertical":
			if v == "rl" || v == "lr" {
				c.Vertical = v
			}
		case "line":
			val, align, _ := strings.Cut(v, ",")
			if align != "" && align != "start" && align != "center" && align != "end" {
				continue
			}
			if strings.HasSuffix(val, "%") {
				p, ok := percentage(val)
				if !ok {
					continue
				}
				c.Line, c.LineAuto, c.SnapToLines = p, false, false
			} else {
				n, err := strconv.ParseFloat(val, 64)
				if err != nil || strings.ContainsAny(val, "eE+") || val == "" {
					continue
				}
				c.Line, c.LineAuto, c.SnapToLines = n, false, true
			}
			if align != "" {
				c.LineAlign = align
			}
		case "position":
			val, align, _ := strings.Cut(v, ",")
			if align != "" && align != "line-left" && align != "center" && align != "line-right" {
				continue
			}
			p, ok := percentage(val)
			if !ok {
				continue
			}
			c.Position, c.PositionAuto = p, false
			if align != "" {
				c.PosAlign = align
			}
		case "size":
			if p, ok := percentage(v); ok {
				c.Size = p
			}
		case "align":
			switch v {
			case "start", "center", "end", "left", "right":
				c.Align = v
			}
		}
	}
}

func percentage(s string) (float64, bool) {
	if !strings.HasSuffix(s, "%") {
		return 0, false
	}
	n := s[:len(s)-1]
	if n == "" || strings.ContainsAny(n, "eE+-") {
		return 0, false
	}
	v, err := strconv.ParseFloat(n, 64)
	if err != nil || v < 0 || v > 100 {
		return 0, false
	}
	return v, true
}

func parseRegion(lines []string) *Region {
	r := &Region{Width: 100, Lines: 3, RegionAnchorY: 100, ViewportAnchorY: 100}
	for _, l := range lines {
		for _, tok := range strings.Fields(l) {
			k, v, ok := strings.Cut(tok, ":")
			if !ok {
				continue
			}
			switch k {
			case "id":
				if !strings.Contains(v, "-->") {
					r.ID = v
				}
			case "width":
				if p, ok := percentage(v); ok {
					r.Width = p
				}
			case "lines":
				if n, err := strconv.Atoi(v); err == nil && n >= 0 && n < 1000 {
					r.Lines = n
				}
			case "regionanchor", "viewportanchor":
				a, b, ok := strings.Cut(v, ",")
				x, ok1 := percentage(a)
				y, ok2 := percentage(b)
				if !ok || !ok1 || !ok2 {
					continue
				}
				if k == "regionanchor" {
					r.RegionAnchorX, r.RegionAnchorY = x, y
				} else {
					r.ViewportAnchorX, r.ViewportAnchorY = x, y
				}
			case "scroll":
				if v == "up" {
					r.Scroll = "up"
				}
			}
		}
	}
	if r.ID == "" {
		return nil
	}
	return r
}
