// Package controls draws the default media controls of <video> and
// <audio> elements (Chromium-like: play/pause, seek bar with buffered
// ranges, time, mute/volume, captions, playback speed menu, fullscreen)
// and the caption overlay, and hit-tests them. It is pure drawing: the
// engine supplies the element's State and maps hits to media commands.
package controls

import (
	"hash/maphash"
	"image/color"
	"math"
	"strconv"
	"strings"

	"browser/gfx"
	"browser/gfx/text"
	"browser/internal/geom"
)

// Part is a control under a point.
type Part int

const (
	None Part = iota
	Play            // play/pause button
	OverlayPlay     // large centered play button (video, before playback)
	Timeline        // seek bar (value: fraction 0..1)
	Mute            // mute button
	Volume          // volume slider (value: 0..1)
	Captions        // captions button (opens the captions menu)
	Speed           // playback speed button (opens the speed menu)
	Fullscreen      // fullscreen toggle
	MenuItem        // an item of the open menu (value: index)
	Panel           // elsewhere on the control panel (swallows the click)
	Video           // the video area outside the controls (click toggles playback)
)

// Menu is the open popup menu.
type Menu int

const (
	MenuNone Menu = iota
	MenuSpeed
	MenuCaptions
)

// Rates are the playback speed menu entries (Chromium's).
var Rates = []float64{0.25, 0.5, 0.75, 1, 1.25, 1.5, 1.75, 2}

// State is what the controls show.
type State struct {
	Audio          bool // an <audio> element (panel only, no video area)
	Controls       bool // the controls attribute is present
	Visible        bool // video: controls shown (hover, paused, focus)
	Paused, Ended  bool
	Muted, Waiting bool
	Error          bool
	Started        bool // playback started once (hides the overlay play button)
	Fullscreen     bool
	Current        float64 // seconds
	Duration       float64 // seconds (NaN unknown, +Inf live)
	Volume         float64
	Rate           float64
	Buffered       [][2]float64
	Captions       []string // caption/subtitle track labels
	CaptionShowing int      // index into Captions, -1 none
	Menu           Menu
	Hover          Part
	CueLines       []string // active cue text to render
	// Seeking: the seek bar thumb is being dragged to SeekFrac (0..1):
	// the thumb, the time text and a time bubble above the thumb show
	// that position until the drag ends.
	Seeking  bool
	SeekFrac float64
}

// Sig returns a signature of everything Paint draws from s.
func Sig(s *State) uint64 {
	var h maphash.Hash
	h.SetSeed(seed)
	b := func(v bool) {
		if v {
			h.WriteByte(1)
		} else {
			h.WriteByte(0)
		}
	}
	f := func(v float64) { h.WriteString(strconv.FormatFloat(v, 'g', 6, 64)) }
	b(s.Audio)
	b(s.Controls)
	b(s.Visible)
	b(s.Paused)
	b(s.Ended)
	b(s.Muted)
	b(s.Waiting)
	b(s.Error)
	b(s.Started)
	b(s.Fullscreen)
	// the time text has a 1 s resolution, the seek bar sub-pixel: 0.1 s
	f(math.Floor(s.Current * 10))
	f(s.Duration)
	f(s.Volume)
	f(s.Rate)
	for _, r := range s.Buffered {
		f(r[0])
		f(r[1])
	}
	for _, c := range s.Captions {
		h.WriteString(c)
		h.WriteByte(0)
	}
	f(float64(s.CaptionShowing))
	f(float64(s.Menu))
	f(float64(s.Hover))
	for _, c := range s.CueLines {
		h.WriteString(c)
		h.WriteByte(1)
	}
	b(s.Seeking)
	if s.Seeking {
		f(s.SeekFrac)
	}
	v := h.Sum64()
	if v == 0 {
		v = 1
	}
	return v
}

var seed = maphash.MakeSeed()

// layout of the controls inside content box r
type geomL struct {
	panel    geom.Rect // control panel background
	timeline geom.Rect // seek bar hit area
	track    geom.Rect // seek bar track
	play     geom.Rect
	timeText geom.Point
	mute     geom.Rect
	volume   geom.Rect
	captions geom.Rect
	speed    geom.Rect
	full     geom.Rect
	overlay  geom.Rect // big play button
	menu     geom.Rect
	items    []geom.Rect
	compact  bool
}

const (
	btn       = 32.0 // button size
	panelH    = 48.0 // video panel height (buttons row + timeline)
	audioH    = 54.0
	maxMenu   = 16
	trackH    = 4.0
	thumbR    = 6.0
	minVolume = 90.0 // panel width needed for the volume slider
)

func layoutFor(r geom.Rect, s *State) geomL {
	var g geomL
	w := r.W()
	if s.Audio {
		g.panel = r
		cy := r.Min.Y + r.H()/2
		x := r.Min.X + 8
		g.play = geom.RectXYWH(x, cy-btn/2, btn, btn)
		x += btn + 4
		g.timeText = geom.Pt(x, cy)
		x += timeTextWidth(s) + 8
		right := r.Max.X - 8
		g.speed = geom.RectXYWH(right-btn, cy-btn/2, btn, btn)
		right -= btn
		if len(s.Captions) > 0 {
			g.captions = geom.RectXYWH(right-btn, cy-btn/2, btn, btn)
			right -= btn
		}
		g.mute = geom.RectXYWH(right-btn, cy-btn/2, btn, btn)
		right -= btn + 8
		if right-x < 24 {
			g.compact = true
		} else {
			g.timeline = geom.Rect{Min: geom.Pt(x, cy-8), Max: geom.Pt(right, cy+8)}
			g.track = geom.Rect{Min: geom.Pt(x, cy-trackH/2), Max: geom.Pt(right, cy+trackH/2)}
		}
	} else {
		h := math.Min(panelH, r.H())
		g.panel = geom.Rect{Min: geom.Pt(r.Min.X, r.Max.Y-h-16), Max: r.Max}
		by := r.Max.Y - btn - 4
		x := r.Min.X + 8
		g.play = geom.RectXYWH(x, by, btn, btn)
		x += btn + 4
		right := r.Max.X - 8
		g.full = geom.RectXYWH(right-btn, by, btn, btn)
		right -= btn
		g.speed = geom.RectXYWH(right-btn, by, btn, btn)
		right -= btn
		if len(s.Captions) > 0 {
			g.captions = geom.RectXYWH(right-btn, by, btn, btn)
			right -= btn
		}
		g.mute = geom.RectXYWH(x, by, btn, btn)
		x += btn
		if w >= 2*minVolume+160 {
			g.volume = geom.RectXYWH(x+4, by, 64, btn)
			x += 72
		}
		g.timeText = geom.Pt(x+4, by+btn/2)
		ty := by - 10
		g.timeline = geom.Rect{Min: geom.Pt(r.Min.X+16, ty-8), Max: geom.Pt(r.Max.X-16, ty+8)}
		g.track = geom.Rect{Min: geom.Pt(r.Min.X+16, ty-trackH/2), Max: geom.Pt(r.Max.X-16, ty+trackH/2)}
		if w < 160 || r.H() < 80 {
			g.compact = true
		}
		d := math.Min(64, math.Min(w, r.H())/3)
		c := center(r)
		g.overlay = geom.RectXYWH(c.X-d/2, c.Y-d/2, d, d)
	}
	// menu above the button that opened it
	var items []string
	var anchor geom.Rect
	switch s.Menu {
	case MenuSpeed:
		items = rateLabels()
		anchor = g.speed
	case MenuCaptions:
		items = captionItems(s)
		anchor = g.captions
	}
	if len(items) > 0 && !anchor.Empty() {
		if len(items) > maxMenu {
			items = items[:maxMenu]
		}
		const itemH, mw = 28.0, 140.0
		mh := itemH*float64(len(items)) + 8
		mx := math.Max(r.Min.X, math.Min(anchor.Max.X-mw, r.Max.X-mw))
		my := anchor.Min.Y - mh - 4
		if my < r.Min.Y && !s.Audio {
			my = r.Min.Y
		}
		g.menu = geom.RectXYWH(mx, my, mw, mh)
		for i := range items {
			g.items = append(g.items, geom.RectXYWH(mx, my+4+itemH*float64(i), mw, itemH))
		}
	}
	return g
}

func rateLabels() []string {
	out := make([]string, len(Rates))
	for i, r := range Rates {
		if r == 1 {
			out[i] = "Normal"
		} else {
			out[i] = strconv.FormatFloat(r, 'g', -1, 64)
		}
	}
	return out
}

func captionItems(s *State) []string {
	return append([]string{"Off"}, s.Captions...)
}

// MenuItems returns the labels of the open menu.
func MenuItems(s *State) []string {
	switch s.Menu {
	case MenuSpeed:
		return rateLabels()
	case MenuCaptions:
		return captionItems(s)
	}
	return nil
}

// FormatTime formats seconds as Chromium's controls do (m:ss, h:mm:ss).
func FormatTime(t float64) string {
	if math.IsNaN(t) || math.IsInf(t, 0) || t < 0 {
		t = 0
	}
	if t > 1e9 {
		t = 1e9
	}
	sec := int64(t)
	h, m, s := sec/3600, sec/60%60, sec%60
	two := func(v int64) string {
		if v < 10 {
			return "0" + strconv.FormatInt(v, 10)
		}
		return strconv.FormatInt(v, 10)
	}
	if h > 0 {
		return strconv.FormatInt(h, 10) + ":" + two(m) + ":" + two(s)
	}
	return strconv.FormatInt(m, 10) + ":" + two(s)
}

// shownTime is the current time the controls show (the drag position
// while seeking).
func shownTime(s *State) float64 {
	if s.Seeking && s.Duration > 0 && !math.IsInf(s.Duration, 0) {
		return clamp01(s.SeekFrac) * s.Duration
	}
	return s.Current
}

func clamp01(v float64) float64 {
	if !(v > 0) {
		return 0
	}
	return math.Min(1, v)
}

// TrackFraction returns the value (0..1) of seek bar (Timeline) or volume
// slider (Volume) position x in content box r, clamped: a drag that
// leaves the control keeps tracking it horizontally. ok is false when
// the control is not shown.
func TrackFraction(r geom.Rect, s *State, part Part, x float64) (v float64, ok bool) {
	if r.Empty() {
		return 0, false
	}
	g := layoutFor(r, s)
	var q geom.Rect
	switch part {
	case Timeline:
		if g.compact {
			return 0, false
		}
		q = g.track
	case Volume:
		q = inset(g.volume, 6, 0)
	default:
		return 0, false
	}
	if q.Empty() || q.W() <= 0 {
		return 0, false
	}
	return clamp01((x - q.Min.X) / q.W()), true
}

func timeString(s *State) string {
	cur := FormatTime(shownTime(s))
	if math.IsInf(s.Duration, 1) || math.IsNaN(s.Duration) {
		return cur
	}
	return cur + " / " + FormatTime(s.Duration)
}

func timeTextWidth(s *State) float64 { return float64(len(timeString(s))) * 6.5 }

// HitTest returns the control at (x, y) in content box r and its value
// (seek fraction, volume, menu index).
func HitTest(r geom.Rect, s *State, x, y float64) (Part, float64) {
	if !s.Controls || r.Empty() {
		return None, 0
	}
	g := layoutFor(r, s)
	p := geom.Pt(x, y)
	in := func(q geom.Rect) bool { return !q.Empty() && q.Contains(p) }
	if !g.menu.Empty() {
		for i, it := range g.items {
			if in(it) {
				return MenuItem, float64(i)
			}
		}
		if in(g.menu) {
			return Panel, 0
		}
	}
	if !s.Audio && !s.Visible && !s.Paused {
		if in(r) {
			return Video, 0
		}
		return None, 0
	}
	frac := func(q geom.Rect) float64 {
		if q.W() <= 0 {
			return 0
		}
		return math.Max(0, math.Min(1, (x-q.Min.X)/q.W()))
	}
	switch {
	case in(g.play):
		return Play, 0
	case in(g.timeline) && !g.compact:
		return Timeline, frac(g.track)
	case in(g.mute):
		return Mute, 0
	case in(g.volume):
		return Volume, frac(inset(g.volume, 6, 0))
	case in(g.captions):
		return Captions, 0
	case in(g.speed):
		return Speed, 0
	case in(g.full):
		return Fullscreen, 0
	case !s.Audio && !s.Started && in(g.overlay):
		return OverlayPlay, 0
	case in(g.panel) && (s.Audio || s.Visible || s.Paused):
		return Panel, 0
	case !s.Audio && in(r):
		return Video, 0
	}
	return None, 0
}

var (
	white   = gfx.SolidRGBA(255, 255, 255, 255)
	dimW    = gfx.SolidRGBA(255, 255, 255, 115)
	bufW    = gfx.SolidRGBA(255, 255, 255, 160)
	dark    = gfx.SolidRGBA(0, 0, 0, 222)
	audioBg = gfx.SolidRGBA(241, 243, 244, 255)
	audioFg = gfx.SolidRGBA(0, 0, 0, 222)
	audioTr = gfx.SolidRGBA(0, 0, 0, 40)
	audioBu = gfx.SolidRGBA(0, 0, 0, 80)
	menuBg  = gfx.SolidRGBA(255, 255, 255, 255)
	menuSel = gfx.SolidRGBA(0, 0, 0, 20)
	cueBg   = gfx.SolidRGBA(0, 0, 0, 204)
)

// Paint draws the captions and (when s.Controls) the controls into
// content box r.
func Paint(c *gfx.Canvas, db *text.FontDB, r geom.Rect, s *State) {
	if r.Empty() || !(r.W() < 1e5) || !(r.H() < 1e5) {
		return
	}
	c.Save()
	defer c.Restore()
	c.ClipRect(r)
	face := (text.Face)(nil)
	if db != nil {
		face = db.Match([]string{"Roboto", "Arial", "Helvetica", "sans-serif"}, 400, text.StyleNormal, 100)
	}
	g := layoutFor(r, s)
	if !s.Audio {
		paintCues(c, face, r, s, s.Controls && (s.Visible || s.Paused))
	}
	if !s.Controls {
		return
	}
	fg, track, buf := white, dimW, bufW
	if s.Audio {
		fg, track, buf = audioFg, audioTr, audioBu
		p := gfx.NewPath()
		p.RoundRect(r.Min.X, r.Min.Y, r.W(), r.H(), gfx.UniformRadii(math.Min(27, r.H()/2)))
		c.Fill(p, gfx.NonZero, audioBg)
	} else {
		if !s.Started && !s.Error && !g.overlay.Empty() {
			paintOverlayPlay(c, g.overlay)
		}
		if s.Waiting && !s.Paused && !s.Error {
			paintSpinner(c, center(r), math.Min(24, math.Min(r.W(), r.H())/6))
		}
		if !s.Visible && !s.Paused {
			return
		}
		lg := gfx.NewLinearGradient(0, g.panel.Min.Y, 0, g.panel.Max.Y)
		lg.AddColorStop(0, color.NRGBA{0, 0, 0, 0})
		lg.AddColorStop(1, color.NRGBA{0, 0, 0, 140})
		c.FillRect(g.panel, lg)
	}
	// play / pause
	if s.Paused || s.Ended {
		paintPlayIcon(c, g.play, fg)
	} else {
		paintPauseIcon(c, g.play, fg)
	}
	// time
	if face != nil && (!g.compact || s.Audio) {
		drawText(c, face, 13, timeString(s), g.timeText.X, g.timeText.Y, fg)
	}
	// timeline
	if !g.compact && !g.track.Empty() {
		t := g.track
		roundBar(c, t, track)
		d := s.Duration
		if d > 0 && !math.IsInf(d, 0) {
			for _, b := range s.Buffered {
				x0 := t.Min.X + t.W()*math.Max(0, math.Min(1, b[0]/d))
				x1 := t.Min.X + t.W()*math.Max(0, math.Min(1, b[1]/d))
				if x1 > x0 {
					roundBar(c, geom.Rect{Min: geom.Pt(x0, t.Min.Y), Max: geom.Pt(x1, t.Max.Y)}, buf)
				}
			}
			px := t.Min.X + t.W()*clamp01(shownTime(s)/d)
			if px > t.Min.X {
				roundBar(c, geom.Rect{Min: t.Min, Max: geom.Pt(px, t.Max.Y)}, fg)
			}
			th := gfx.NewPath()
			rad := thumbR
			if s.Seeking {
				rad = thumbR + 2
			}
			th.Circle(px, center(t).Y, rad)
			c.Fill(th, gfx.NonZero, fg)
			if s.Seeking && face != nil && !s.Audio {
				paintTimeBubble(c, face, r, px, t.Min.Y-10, FormatTime(shownTime(s)))
			}
		}
	}
	// mute / volume
	paintSpeaker(c, g.mute, fg, s.Muted || s.Volume == 0)
	if !g.volume.Empty() {
		v := inset(g.volume, 6, 0)
		bar := geom.Rect{Min: geom.Pt(v.Min.X, center(v).Y-1.5), Max: geom.Pt(v.Max.X, center(v).Y+1.5)}
		roundBar(c, bar, track)
		vol := s.Volume
		if s.Muted {
			vol = 0
		}
		px := v.Min.X + v.W()*math.Max(0, math.Min(1, vol))
		roundBar(c, geom.Rect{Min: bar.Min, Max: geom.Pt(px, bar.Max.Y)}, fg)
		th := gfx.NewPath()
		th.Circle(px, center(bar).Y, 5)
		c.Fill(th, gfx.NonZero, fg)
	}
	if !g.captions.Empty() {
		paintCC(c, face, g.captions, fg, s.CaptionShowing >= 0)
	}
	if !g.speed.Empty() {
		paintDots(c, g.speed, fg)
	}
	if !g.full.Empty() {
		paintFullscreen(c, g.full, fg, s.Fullscreen)
	}
	if !g.menu.Empty() && face != nil {
		p := gfx.NewPath()
		p.RoundRect(g.menu.Min.X, g.menu.Min.Y, g.menu.W(), g.menu.H(), gfx.UniformRadii(6))
		c.Fill(p, gfx.NonZero, menuBg)
		labels := MenuItems(s)
		sel := -1
		switch s.Menu {
		case MenuSpeed:
			for i, rt := range Rates {
				if math.Abs(rt-s.Rate) < 1e-9 {
					sel = i
				}
			}
		case MenuCaptions:
			sel = s.CaptionShowing + 1
		}
		for i, it := range g.items {
			if i >= len(labels) {
				break
			}
			if i == sel || s.Hover == MenuItem && false {
				c.FillRect(it, menuSel)
			}
			drawText(c, face, 13, labels[i], it.Min.X+16, center(it).Y, dark)
		}
	}
}

// paintTimeBubble draws the drag preview time centered above x, its
// bottom at y, kept inside r.
func paintTimeBubble(c *gfx.Canvas, face text.Face, r geom.Rect, x, y float64, label string) {
	const size, padX, h = 12.0, 8.0, 22.0
	run := text.Shape(face, size, label, text.ShapeOptions{})
	w := run.Width() + 2*padX
	bx := math.Max(r.Min.X+2, math.Min(x-w/2, r.Max.X-2-w))
	by := math.Max(r.Min.Y+2, y-h)
	p := gfx.NewPath()
	p.RoundRect(bx, by, w, h, gfx.UniformRadii(4))
	c.Fill(p, gfx.NonZero, menuBg)
	drawText(c, face, size, label, bx+padX, by+h/2, dark)
}

func roundBar(c *gfx.Canvas, r geom.Rect, p gfx.Paint) {
	if r.W() <= 0 || r.H() <= 0 {
		return
	}
	path := gfx.NewPath()
	path.RoundRect(r.Min.X, r.Min.Y, r.W(), r.H(), gfx.UniformRadii(math.Min(r.H(), r.W())/2))
	c.Fill(path, gfx.NonZero, p)
}

func drawText(c *gfx.Canvas, face text.Face, size float64, s string, x, cy float64, p gfx.Paint) {
	if face == nil || s == "" {
		return
	}
	run := text.Shape(face, size, s, text.ShapeOptions{})
	m := face.Metrics()
	asc, desc := m.Ascent*size, m.Descent*size
	if asc > size*2 || asc <= 0 {
		asc, desc = size*0.8, size*0.2
	}
	text.DrawText(c, run, geom.Pt(x, cy+(asc-math.Abs(desc))/2), p)
}

func paintPlayIcon(c *gfx.Canvas, r geom.Rect, p gfx.Paint) {
	cx, cy := center(r).X, center(r).Y
	s := r.H() * 0.28
	path := gfx.NewPath()
	path.MoveTo(cx-s*0.7, cy-s)
	path.LineTo(cx+s, cy)
	path.LineTo(cx-s*0.7, cy+s)
	path.Close()
	c.Fill(path, gfx.NonZero, p)
}

func paintPauseIcon(c *gfx.Canvas, r geom.Rect, p gfx.Paint) {
	cx, cy := center(r).X, center(r).Y
	s := r.H() * 0.26
	c.FillRect(geom.Rect{Min: geom.Pt(cx-s*0.8, cy-s), Max: geom.Pt(cx-s*0.25, cy+s)}, p)
	c.FillRect(geom.Rect{Min: geom.Pt(cx+s*0.25, cy-s), Max: geom.Pt(cx+s*0.8, cy+s)}, p)
}

func paintOverlayPlay(c *gfx.Canvas, r geom.Rect) {
	path := gfx.NewPath()
	path.Circle(center(r).X, center(r).Y, r.W()/2)
	c.Fill(path, gfx.NonZero, gfx.SolidRGBA(0, 0, 0, 115))
	paintPlayIcon(c, inset(r, r.W()*0.18, r.H()*0.18), white)
}

func paintSpinner(c *gfx.Canvas, ctr geom.Point, rad float64) {
	if rad < 4 {
		return
	}
	path := gfx.NewPath()
	path.Circle(ctr.X, ctr.Y, rad)
	c.Stroke(path, gfx.StrokeStyle{Width: 3}, gfx.SolidRGBA(255, 255, 255, 180))
}

func paintSpeaker(c *gfx.Canvas, r geom.Rect, p gfx.Paint, muted bool) {
	cx, cy := center(r).X, center(r).Y
	s := r.H() * 0.22
	path := gfx.NewPath()
	path.MoveTo(cx-s*1.3, cy-s*0.5)
	path.LineTo(cx-s*0.5, cy-s*0.5)
	path.LineTo(cx+s*0.3, cy-s*1.2)
	path.LineTo(cx+s*0.3, cy+s*1.2)
	path.LineTo(cx-s*0.5, cy+s*0.5)
	path.LineTo(cx-s*1.3, cy+s*0.5)
	path.Close()
	c.Fill(path, gfx.NonZero, p)
	st := gfx.StrokeStyle{Width: 1.6, Cap: gfx.RoundCap}
	if muted {
		l := gfx.NewPath()
		l.MoveTo(cx+s*0.7, cy-s*0.6)
		l.LineTo(cx+s*1.7, cy+s*0.6)
		l.MoveTo(cx+s*1.7, cy-s*0.6)
		l.LineTo(cx+s*0.7, cy+s*0.6)
		c.Stroke(l, st, p)
		return
	}
	w := gfx.NewPath()
	w.MoveTo(cx+s*0.8, cy-s*0.6)
	w.LineTo(cx+s*1.1, cy)
	w.LineTo(cx+s*0.8, cy+s*0.6)
	c.Stroke(w, st, p)
}

func paintCC(c *gfx.Canvas, face text.Face, r geom.Rect, p gfx.Paint, on bool) {
	b := inset(r, r.W()*0.2, r.H()*0.28)
	path := gfx.NewPath()
	path.RoundRect(b.Min.X, b.Min.Y, b.W(), b.H(), gfx.UniformRadii(2))
	if on {
		c.Fill(path, gfx.NonZero, p)
	} else {
		c.Stroke(path, gfx.StrokeStyle{Width: 1.5}, p)
	}
	if face != nil {
		tp := p
		if on {
			tp = gfx.SolidRGBA(0, 0, 0, 200)
		}
		drawText(c, face, 9, "CC", b.Min.X+b.W()/2-6, center(b).Y, tp)
	}
}

func paintDots(c *gfx.Canvas, r geom.Rect, p gfx.Paint) {
	cx, cy := center(r).X, center(r).Y
	for i := -1; i <= 1; i++ {
		d := gfx.NewPath()
		d.Circle(cx, cy+float64(i)*5, 1.8)
		c.Fill(d, gfx.NonZero, p)
	}
}

func paintFullscreen(c *gfx.Canvas, r geom.Rect, p gfx.Paint, on bool) {
	b := inset(r, r.W()*0.28, r.H()*0.3)
	l := b.W() * 0.35
	st := gfx.StrokeStyle{Width: 2}
	corners := [4][2]float64{{b.Min.X, b.Min.Y}, {b.Max.X, b.Min.Y}, {b.Max.X, b.Max.Y}, {b.Min.X, b.Max.Y}}
	dirs := [4][2]float64{{1, 1}, {-1, 1}, {-1, -1}, {1, -1}}
	path := gfx.NewPath()
	for i, k := range corners {
		dx, dy := dirs[i][0], dirs[i][1]
		if on {
			// inward corners
			path.MoveTo(k[0]+dx*l, k[1])
			path.LineTo(k[0]+dx*l, k[1]+dy*l)
			path.LineTo(k[0], k[1]+dy*l)
		} else {
			path.MoveTo(k[0]+dx*l, k[1])
			path.LineTo(k[0], k[1])
			path.LineTo(k[0], k[1]+dy*l)
		}
	}
	c.Stroke(path, st, p)
}

// paintCues draws the active cue lines centered at the bottom of the video
// (above the controls when they show), as Chromium's default rendering of
// cues without positioning settings.
func paintCues(c *gfx.Canvas, face text.Face, r geom.Rect, s *State, controls bool) {
	if face == nil || len(s.CueLines) == 0 {
		return
	}
	size := math.Max(10, math.Min(40, r.H()*0.05))
	lineH := size * 1.25
	lines := s.CueLines
	if len(lines) > 8 {
		lines = lines[len(lines)-8:]
	}
	bottom := r.Max.Y - size*0.6
	if controls {
		bottom -= panelH + 8
	}
	y := bottom - lineH*float64(len(lines))
	for _, l := range lines {
		l = strings.TrimSpace(l)
		if len(l) > 500 {
			l = l[:500]
		}
		run := text.Shape(face, size, l, text.ShapeOptions{})
		w := run.Width()
		x := r.Min.X + (r.W()-w)/2
		c.FillRect(geom.RectXYWH(x-size*0.25, y, w+size*0.5, lineH), cueBg)
		drawText(c, face, size, l, x, y+lineH/2, white)
		y += lineH
	}
}

// inset shrinks r by dx horizontally and dy vertically on each side.
func inset(r geom.Rect, dx, dy float64) geom.Rect {
	return geom.Rect{Min: geom.Pt(r.Min.X+dx, r.Min.Y+dy), Max: geom.Pt(r.Max.X-dx, r.Max.Y-dy)}
}

func center(r geom.Rect) geom.Point {
	return geom.Pt((r.Min.X+r.Max.X)/2, (r.Min.Y+r.Max.Y)/2)
}
