package pdfform

import (
	"math"
	"strings"

	"browser/pdfread"
)

// Appearance streams (PDF 32000-1 12.7.3.3, 12.5.5): generated from the
// field value and the default appearance string /DA (font, size, colour)
// with the widget's /MK background, border and rotation, as Acrobat and
// PDFium lay them out: one line centred vertically for single-line text
// fields and combo boxes, wrapped lines from the top for multi-line
// fields, one character per cell for comb fields, the visible options
// with the selection highlighted for list boxes.

const (
	maxAPBytes  = 1 << 20 // one generated appearance stream
	maxAPLines  = 1000
	maxCombs    = 1000
	lineFactor  = 1.15 // line height in ems (multi-line fields, list boxes)
	descentEm   = 0.22
	ascentEm    = 0.78
	autoMaxSize = 12.0 // multi-line and list boxes with auto size
	minSize     = 4.0
)

// Appearance returns the normal appearance to draw for widget annotation
// ref with the current values, or nil to draw the document's own: the
// field was not changed and has one (unless the document sets
// NeedAppearances). Safe for concurrent use.
func (f *Form) Appearance(ref pdfread.Ref) (s *pdfread.Stream) {
	if f == nil {
		return nil
	}
	w := f.byRef[ref]
	if w == nil {
		return nil
	}
	defer func() {
		if r := recover(); r != nil {
			s = nil
		}
	}()
	f.mu.Lock()
	if s, ok := f.aps[w]; ok {
		f.mu.Unlock()
		return s
	}
	gen := f.gen
	fd := w.Field
	val := append([]string(nil), fd.value...)
	changed := !equalStrings(fd.value, fd.orig)
	f.mu.Unlock()
	s = f.appearance(w, val, changed)
	f.mu.Lock()
	if f.gen == gen {
		var cost int64
		if s != nil {
			cost = int64(len(s.Raw()))
		}
		if f.apsBytes+cost > maxAPCacheBytes {
			clear(f.aps)
			f.apsBytes = 0
		}
		if cost <= maxAPCacheBytes {
			if old, ok := f.aps[w]; ok && old != nil {
				f.apsBytes -= int64(len(old.Raw()))
			}
			f.aps[w] = s
			f.apsBytes += cost
		}
	}
	f.mu.Unlock()
	return s
}

// appearance decides and builds a widget's appearance for value val.
func (f *Form) appearance(w *Widget, val []string, changed bool) *pdfread.Stream {
	fd := w.Field
	switch fd.Kind {
	case Text, Combo, List:
		if !changed && w.hasAP && !f.NeedAppearances {
			return nil
		}
		return f.generate(w, val)
	case Check, Radio:
		on := len(val) > 0 && val[0] == w.OnState
		if !changed && w.hasAP {
			return nil
		}
		if st := f.stateStream(w, on); st != nil {
			return st
		}
		if !w.hasAP || changed {
			return f.buttonAppearance(w, on)
		}
	case Push:
		if !w.hasAP {
			return f.buttonAppearance(w, false)
		}
	}
	return nil
}

// stateStream returns the document's normal appearance of a check box or
// radio widget for a state.
func (f *Form) stateStream(w *Widget, on bool) *pdfread.Stream {
	d := f.doc
	ap := d.Dict(w.dict["AP"])
	if ap == nil {
		return nil
	}
	n, ok := d.Resolve(ap["N"]).(pdfread.Dict)
	if !ok {
		return nil
	}
	state := pdfread.Name("Off")
	if on {
		state = pdfread.Name(w.OnState)
	}
	if s := d.Stream(n[state]); s != nil {
		return s
	}
	if !on {
		return empty // no "Off" appearance: nothing drawn
	}
	return nil
}

var empty = pdfread.NewStream(pdfread.Dict{"Type": pdfread.Name("XObject"), "Subtype": pdfread.Name("Form"),
	"BBox": pdfread.Array{0, 0, 1, 1}}, nil)

// da is a parsed default appearance string.
type da struct {
	font  pdfread.Name
	size  float64
	color []float64 // 1, 3 or 4 components (nil: black)
}

func parseDA(s string) da {
	out := da{font: "Helv"}
	if len(s) > 4096 {
		s = s[:4096]
	}
	p := pdfread.NewContentParser([]byte(s))
	for n := 0; n < 256; n++ {
		op, args, ok := p.Next()
		if !ok {
			break
		}
		nums := func() []float64 {
			var v []float64
			for _, a := range args {
				if a.IsNum && a.Num == a.Num {
					v = append(v, a.Num)
				}
			}
			return v
		}
		switch string(op) {
		case "Tf":
			if len(args) == 2 {
				if nm, ok := args[0].Obj.(pdfread.Name); ok {
					out.font = nm
				}
				if x := args[1].Num; args[1].IsNum && x >= 0 && x < 1000 {
					out.size = x
				}
			}
		case "g":
			if v := nums(); len(v) == 1 {
				out.color = v
			}
		case "rg":
			if v := nums(); len(v) == 3 {
				out.color = v
			}
		case "k":
			if v := nums(); len(v) == 4 {
				out.color = v
			}
		}
	}
	return out
}

// colorOp appends a fill (or stroke) colour operator.
func colorOp(b []byte, c []float64, stroke bool) []byte {
	if len(c) == 0 {
		c = []float64{0}
	}
	for _, v := range c {
		b = pdfread.AppendNumber(b, math.Max(0, math.Min(1, v)))
		b = append(b, ' ')
	}
	ops := map[int][2]string{1: {"g", "G"}, 3: {"rg", "RG"}, 4: {"k", "K"}}[len(c)]
	if ops[0] == "" {
		return append(b, "0 g\n"...)
	}
	if stroke {
		return append(b, ops[1]+"\n"...)
	}
	return append(b, ops[0]+"\n"...)
}

func num(b []byte, vs ...float64) []byte {
	for _, v := range vs {
		b = pdfread.AppendNumber(b, v)
		b = append(b, ' ')
	}
	return b
}

// box returns the widget's layout box (width and height before the /MK
// rotation) and the form matrix for the rotation.
func (w *Widget) box() (bw, bh float64, m pdfread.Array) {
	bw, bh = w.Rect.W(), w.Rect.H()
	switch w.Rotate {
	case 90:
		return bh, bw, pdfread.Array{0, 1, -1, 0, 0, 0}
	case 180:
		return bw, bh, pdfread.Array{-1, 0, 0, -1, 0, 0}
	case 270:
		return bh, bw, pdfread.Array{0, -1, 1, 0, 0, 0}
	}
	return bw, bh, nil
}

// frame draws the widget's background and border.
func (w *Widget) frame(b []byte, bw, bh float64, round bool) []byte {
	if w.BG != nil {
		b = colorOp(b, w.BG, false)
		if round {
			b = circle(b, bw/2, bh/2, math.Min(bw, bh)/2)
			b = append(b, "f\n"...)
		} else {
			b = append(num(b, 0, 0, bw, bh), "re f\n"...)
		}
	}
	if w.BC != nil && w.Border > 0 {
		lw := w.Border
		b = colorOp(b, w.BC, true)
		b = append(num(b, lw), "w\n"...)
		if w.Style == 'D' {
			b = append(b, "[3] 0 d\n"...)
		}
		switch {
		case w.Style == 'U':
			b = append(num(b, 0, lw/2), "m "...)
			b = append(num(b, bw, lw/2), "l S\n"...)
		case round:
			b = circle(b, bw/2, bh/2, math.Min(bw, bh)/2-lw/2)
			b = append(b, "S\n"...)
		default:
			b = append(num(b, lw/2, lw/2, bw-lw, bh-lw), "re S\n"...)
		}
		if w.Style == 'D' {
			b = append(b, "[] 0 d\n"...)
		}
	}
	return b
}

// circle appends a closed circle path (four Bézier arcs).
func circle(b []byte, cx, cy, r float64) []byte {
	k := r * 0.5523
	b = append(num(b, cx+r, cy), "m\n"...)
	b = append(num(b, cx+r, cy+k, cx+k, cy+r, cx, cy+r), "c\n"...)
	b = append(num(b, cx-k, cy+r, cx-r, cy+k, cx-r, cy), "c\n"...)
	b = append(num(b, cx-r, cy-k, cx-k, cy-r, cx, cy-r), "c\n"...)
	b = append(num(b, cx+k, cy-r, cx+r, cy-k, cx+r, cy), "c h\n"...)
	return b
}

func formStream(bw, bh float64, m pdfread.Array, res pdfread.Dict, data []byte) *pdfread.Stream {
	d := pdfread.Dict{"Type": pdfread.Name("XObject"), "Subtype": pdfread.Name("Form"),
		"BBox": pdfread.Array{0.0, 0.0, round4(bw), round4(bh)}}
	if m != nil {
		d["Matrix"] = m
	}
	if res != nil {
		d["Resources"] = res
	}
	if len(data) > maxAPBytes {
		data = nil
	}
	return pdfread.NewStream(d, data)
}

func round4(v float64) float64 { return math.Round(v*10000) / 10000 }

// textStyle is the font and size text is drawn with.
type textStyle struct {
	f       *Form
	name    pdfread.Name
	font    pdfread.Object
	size    float64
	outline bool // draw glyph outlines (Fonts.Outline) instead of text
	// limitX: outline text past it is not drawn (the box width)
	limitX float64
	// widths of short strings at size 1 (layout measures every word,
	// and every rune of long words, at each auto size step)
	wc map[string]float64
}

const (
	maxWidthCache   = 4096
	maxOutlineChunk = 64 // runes outlined at once
)

func (t *textStyle) width(s string) float64 {
	if s == "" {
		return 0
	}
	if w, ok := t.wc[s]; ok {
		return w * t.size
	}
	var w float64
	switch {
	case !t.outline:
		_, w, _ = t.f.fonts.Encode(t.font, s)
	default:
		if m, ok := t.f.fonts.(OutlineMeasurer); ok {
			w = m.OutlineWidth(s) // shaping only, no path
		} else {
			_, w = t.f.fonts.Outline(s)
		}
	}
	if len(s) <= 64 {
		if t.wc == nil {
			t.wc = map[string]float64{}
		}
		if len(t.wc) < maxWidthCache {
			t.wc[s] = w
		}
	}
	return w * t.size
}

// outlineChunk returns the head of s to outline at once: at most
// maxOutlineChunk runes, ending after a space when there is one.
func outlineChunk(s string) string {
	n, end, sp := 0, len(s), -1
	for i, r := range s {
		if n == maxOutlineChunk {
			end = i
			break
		}
		if r == ' ' {
			sp = i + 1
		}
		n++
	}
	if end < len(s) && sp > 0 {
		end = sp
	}
	return s[:end]
}

// sampleRunes returns the first n runes of s.
func sampleRunes(s string, n int) string {
	for i := range s {
		if n == 0 {
			return s[:i]
		}
		n--
	}
	return s
}

// show appends the operators drawing s with its baseline origin at
// (x, y), inside BT/ET (outline text ends and restarts the text object).
func (t *textStyle) show(b []byte, s string, x, y float64) []byte {
	if s == "" {
		return b
	}
	if t.outline {
		// in chunks: the outline of a long value would exceed the
		// Outline and stream limits and leave the field blank
		for s != "" && (t.limitX <= 0 || x < t.limitX) {
			c := outlineChunk(s)
			s = s[len(c):]
			ops, w := t.f.fonts.Outline(c)
			if ops != nil {
				if len(b)+len(ops)+128 > maxAPBytes {
					break
				}
				b = append(b, "ET q\n"...)
				b = append(num(b, t.size, 0, 0, t.size, x, y), "cm\n"...)
				b = append(b, ops...)
				b = append(b, "\nf Q BT\n"...)
			}
			x += w * t.size
		}
		return b
	}
	codes, _, _ := t.f.fonts.Encode(t.font, s)
	b = append(b, "1 0 0 1 "...)
	b = append(num(b, x, y), "Tm "...)
	b, _ = pdfread.AppendObject(b, pdfread.String(codes))
	return append(b, " Tj\n"...)
}

// style resolves the widget's /DA font and decides whether value can be
// shown with it (else the standard Helvetica, else glyph outlines).
func (f *Form) style(w *Widget, value string) (*textStyle, da, pdfread.Dict) {
	a := parseDA(w.DA)
	d := f.doc
	t := &textStyle{f: f, name: a.font, size: a.size}
	fonts := d.Dict(f.dr["Font"])
	if o, ok := fonts[a.font]; ok && d.Dict(o) != nil {
		t.font = o
	} else {
		t.font = fallbackFont(a.font)
	}
	if _, _, ok := f.fonts.Encode(t.font, value); !ok {
		alt := fallbackFont("Helv")
		if _, _, ok := f.fonts.Encode(alt, value); ok {
			t.font, t.name = alt, "Helv0"
		} else if ops, _ := f.fonts.Outline(sampleRunes(value, 16)); ops != nil {
			t.outline = true // (shown in chunks: show)
		}
	}
	res := pdfread.Dict{}
	if !t.outline {
		res["Font"] = pdfread.Dict{t.name: t.font}
	}
	return t, a, res
}

// generate builds the appearance of a text, combo or list widget.
func (f *Form) generate(w *Widget, val []string) *pdfread.Stream {
	fd := w.Field
	bw, bh, m := w.box()
	if bw <= 0 || bh <= 0 || bw > 1e5 || bh > 1e5 {
		return nil
	}
	value := ""
	if len(val) > 0 {
		value = val[0]
	}
	if fd.Kind == Combo {
		for _, o := range fd.Options {
			if o.Export == value {
				value = o.Label
				break
			}
		}
	}
	if fd.Kind == Text && fd.Flags&FlagPassword != 0 {
		value = strings.Repeat("*", min(len([]rune(value)), 4096))
	}
	probe := value
	if fd.Kind == List {
		var sb strings.Builder
		for i, o := range fd.Options {
			if i >= 200 {
				break
			}
			sb.WriteString(o.Label)
		}
		probe = sb.String()
	}
	t, a, res := f.style(w, probe)
	t.limitX = bw
	var b []byte
	b = w.frame(b, bw, bh, false)
	border := 0.0
	if w.BC != nil {
		border = w.Border
		if w.Style == 'B' || w.Style == 'I' {
			border *= 2
		}
	}
	pad := border + 2
	b = append(b, "/Tx BMC\nq\n"...)
	b = append(num(b, border, border, math.Max(0, bw-2*border), math.Max(0, bh-2*border)), "re W n\n"...)
	switch {
	case fd.Kind == List:
		b = f.listLines(b, w, t, a, bw, bh, border, val)
	case fd.Kind == Text && fd.Flags&FlagComb != 0 && fd.MaxLen > 0 && fd.MaxLen <= maxCombs &&
		fd.Flags&(FlagMultiline|FlagPassword|FlagFileSelect) == 0:
		b = f.combLine(b, w, t, a, bw, bh, value)
	case fd.Kind == Text && fd.Flags&FlagMultiline != 0:
		b = f.multiLines(b, w, t, a, bw, bh, pad, border, value)
	default:
		b = f.singleLine(b, w, t, a, bw, bh, pad, border, value)
	}
	b = append(b, "Q\nEMC\n"...)
	return formStream(bw, bh, m, res, b)
}

func (t *textStyle) begin(b []byte, a da) []byte {
	b = append(b, "BT\n"...)
	b = colorOp(b, a.color, false)
	if !t.outline {
		b = append(b, '/')
		b = append(b, nameBytes(t.name)...)
		b = append(b, ' ')
		b = append(num(b, t.size), "Tf\n"...)
	}
	return b
}

func nameBytes(n pdfread.Name) []byte {
	b, _ := pdfread.AppendObject(nil, n)
	return b[1:]
}

func (f *Form) singleLine(b []byte, w *Widget, t *textStyle, a da, bw, bh, pad, border float64, value string) []byte {
	if t.size == 0 {
		t.size = math.Max(minSize, (bh-2*border-2)/lineFactor)
		if tw := t.width(value); tw > 0 && tw > bw-2*pad {
			t.size = math.Max(minSize, t.size*(bw-2*pad)/tw)
		}
	}
	tw := t.width(value)
	x := pad
	switch {
	case tw > bw-2*pad:
		// overflowing text starts at the left edge whatever the quadding
	case w.Q == 1:
		x = (bw - tw) / 2
	case w.Q == 2:
		x = bw - pad - tw
	}
	y := (bh-t.size)/2 + descentEm*t.size
	b = t.begin(b, a)
	b = t.show(b, value, x, y)
	return append(b, "ET\n"...)
}

func (f *Form) combLine(b []byte, w *Widget, t *textStyle, a da, bw, bh float64, value string) []byte {
	n := w.Field.MaxLen
	cell := bw / float64(n)
	if t.size == 0 {
		t.size = math.Max(minSize, math.Min((bh-2)/lineFactor, cell*1.4))
	}
	y := (bh-t.size)/2 + descentEm*t.size
	b = t.begin(b, a)
	i := 0
	for _, r := range value {
		if i >= n {
			break
		}
		s := string(r)
		x := float64(i)*cell + (cell-t.width(s))/2
		b = t.show(b, s, x, y)
		i++
	}
	return append(b, "ET\n"...)
}

// wrap splits value into lines no wider than maxW (words, then runes),
// stopping after maxLines.
func (t *textStyle) wrap(value string, maxW float64, maxLines int) []string {
	var lines []string
	value = strings.ReplaceAll(value, "\r\n", "\n")
	value = strings.ReplaceAll(value, "\r", "\n")
	space := t.width(" ")
	for _, para := range strings.Split(value, "\n") {
		if len(lines) >= maxLines {
			break
		}
		var cur strings.Builder
		curW := 0.0
		flush := func() {
			lines = append(lines, cur.String())
			cur.Reset()
			curW = 0
		}
		for _, word := range strings.Split(para, " ") {
			if len(lines) >= maxLines {
				break
			}
			ww := t.width(word)
			if cur.Len() > 0 && curW+space+ww > maxW {
				flush()
			}
			if ww > maxW {
				// a word longer than the line: break it between runes
				for _, r := range word {
					rw := t.width(string(r))
					if cur.Len() > 0 && curW+rw > maxW {
						flush()
						if len(lines) >= maxLines {
							break
						}
					}
					cur.WriteRune(r)
					curW += rw
				}
				continue
			}
			if cur.Len() > 0 {
				cur.WriteByte(' ')
				curW += space
			}
			cur.WriteString(word)
			curW += ww
		}
		if len(lines) < maxLines {
			flush()
		}
	}
	return lines
}

func (f *Form) multiLines(b []byte, w *Widget, t *textStyle, a da, bw, bh, pad, border float64, value string) []byte {
	maxW := math.Max(1, bw-2*pad)
	if t.size == 0 {
		// the largest size up to autoMaxSize at which the text fits
		t.size = autoMaxSize
		for t.size > minSize {
			rows := min(maxAPLines, int((bh-2*border-2)/(t.size*lineFactor)))
			if len(t.wrap(value, maxW, rows+1)) <= max(rows, 1) {
				break
			}
			t.size = math.Max(minSize, t.size-1)
		}
	}
	lead := t.size * lineFactor
	rows := min(maxAPLines, int(bh/math.Max(lead, 0.5))+1)
	lines := t.wrap(value, maxW, rows)
	y := bh - border - 2 - ascentEm*t.size
	b = t.begin(b, a)
	for _, ln := range lines {
		if y < -t.size {
			break
		}
		x := pad
		switch w.Q {
		case 1:
			x = (bw - t.width(ln)) / 2
		case 2:
			x = bw - pad - t.width(ln)
		}
		nb := t.show(b, ln, x, y)
		if len(nb) > maxAPBytes-16 {
			break // (an over-long stream would be dropped whole)
		}
		b = nb
		y -= lead
	}
	return append(b, "ET\n"...)
}

func (f *Form) listLines(b []byte, w *Widget, t *textStyle, a da, bw, bh, border float64, val []string) []byte {
	fd := w.Field
	if t.size == 0 {
		t.size = autoMaxSize
	}
	lead := t.size * lineFactor
	sel := map[string]bool{}
	for _, v := range val {
		sel[v] = true
	}
	top := fd.TopIdx
	// keep the first selected option visible
	rows := max(1, int((bh-2*border)/lead))
	for i, o := range fd.Options {
		if sel[o.Export] {
			if i < top || i >= top+rows {
				top = max(0, min(i, len(fd.Options)-rows))
			}
			break
		}
	}
	y := bh - border
	for i := top; i < len(fd.Options) && y > border-lead && i-top <= maxAPLines; i++ {
		if sel[fd.Options[i].Export] {
			b = append(b, "0.6 0.7569 0.8549 rg\n"...)
			b = append(num(b, border, y-lead, bw-2*border, lead), "re f\n"...)
		}
		y -= lead
	}
	y = bh - border
	b = t.begin(b, a)
	for i := top; i < len(fd.Options) && y > border-lead && i-top <= maxAPLines; i++ {
		b = t.show(b, fd.Options[i].Label, border+2, y-lead+descentEm*t.size+(lead-t.size)/2)
		y -= lead
		if len(b) > maxAPBytes {
			break
		}
	}
	return append(b, "ET\n"...)
}

// buttonAppearance draws a check box, radio button or push button
// without a document appearance: background, border, and a check mark,
// a dot or the caption.
func (f *Form) buttonAppearance(w *Widget, on bool) *pdfread.Stream {
	bw, bh, m := w.box()
	if bw <= 0 || bh <= 0 || bw > 1e5 || bh > 1e5 {
		return nil
	}
	fd := w.Field
	a := parseDA(w.DA)
	round := fd.Kind == Radio
	var b []byte
	b = w.frame(b, bw, bh, round)
	var res pdfread.Dict
	switch {
	case fd.Kind == Push:
		if w.Caption != "" {
			t, _, r := f.style(w, w.Caption)
			res = r
			if t.size == 0 {
				t.size = math.Max(minSize, math.Min(autoMaxSize, (bh-4)/lineFactor))
			}
			x := (bw - t.width(w.Caption)) / 2
			y := (bh-t.size)/2 + descentEm*t.size
			b = t.begin(b, a)
			b = t.show(b, w.Caption, x, y)
			b = append(b, "ET\n"...)
		}
	case on && round:
		b = colorOp(b, a.color, false)
		b = circle(b, bw/2, bh/2, math.Min(bw, bh)/4)
		b = append(b, "f\n"...)
	case on:
		s := math.Min(bw, bh) * 0.8
		x0, y0 := (bw-s)/2, (bh-s)/2
		b = colorOp(b, a.color, true)
		b = append(num(b, math.Max(0.5, s*0.12)), "w 1 J 1 j\n"...)
		b = append(num(b, x0+0.18*s, y0+0.52*s), "m "...)
		b = append(num(b, x0+0.4*s, y0+0.25*s), "l "...)
		b = append(num(b, x0+0.84*s, y0+0.78*s), "l S\n"...)
	}
	return formStream(bw, bh, m, res, b)
}
