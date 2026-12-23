package flex

import (
	"math"
	"sync"

	"browser/css"
	"browser/layout/fc"
)

// maxFactor bounds flex-grow / flex-shrink so sums stay finite.
const maxFactor = 1e9

var (
	defaultStyleOnce sync.Once
	defaultStyle     *css.ComputedStyle
)

// styleOf returns cs, or the initial style when cs is nil (defensive: the
// contract promises non-nil styles).
func styleOf(cs *css.ComputedStyle) *css.ComputedStyle {
	if cs != nil {
		return cs
	}
	defaultStyleOnce.Do(func() { defaultStyle = css.InitialStyle() })
	return defaultStyle
}

// nonneg makes v finite, within ±MaxSize and >= 0.
func nonneg(v float64) float64 {
	v = fc.Clamp(v)
	if v < 0 {
		return 0
	}
	return v
}

// factor sanitizes a flex factor.
func factor(v float64) float64 {
	if v != v || v <= 0 {
		return 0
	}
	if v > maxFactor {
		return maxFactor
	}
	return v
}

// toBorderBox converts a specified (content- or border-box, per box-sizing)
// size to a border-box size.
func toBorderBox(cs *css.ComputedStyle, v, bp float64) float64 {
	v = math.Max(v, 0)
	if cs.BoxSizing == css.BoxSizingBorderBox {
		return math.Max(v, bp)
	}
	return v + bp
}

// isScrollContainer reports overflow hidden/scroll/auto in either axis.
func isScrollContainer(cs *css.ComputedStyle) bool {
	sc := func(o css.Overflow) bool {
		return o == css.OverflowHidden || o == css.OverflowScroll || o == css.OverflowAuto
	}
	return sc(cs.OverflowX) || sc(cs.OverflowY)
}

// alignKind is the resolved align-self behaviour of an item.
type alignKind uint8

const (
	alignPlace alignKind = iota // start/end/center (see place)
	alignStretch
	alignBaseline
	alignLastBaseline
)

// place is a logical position along an axis (relative to its flex start).
type place uint8

const (
	placeStart place = iota
	placeEnd
	placeCenter
)

func (p place) opposite() place {
	switch p {
	case placeStart:
		return placeEnd
	case placeEnd:
		return placeStart
	}
	return p
}

// offset returns the offset of the subject for free space free.
func (p place) offset(free float64) float64 {
	switch p {
	case placeEnd:
		return free
	case placeCenter:
		return free / 2
	}
	return 0
}

// item is the per-call working state of one flex item.
type item struct {
	it fc.Item
	cs *css.ComputedStyle

	m     fc.Edges // physical margins (auto → 0)
	autoM [4]bool  // top, right, bottom, left
	bp    fc.Edges // border + padding

	mainBP, crossBP float64

	// logical margins
	mMainStart, mMainEnd   float64
	mCrossStart, mCrossEnd float64
	autoMainStart          bool
	autoMainEnd            bool
	autoCrossStart         bool
	autoCrossEnd           bool

	grow, shrink float64

	// main axis, border-box sizes
	base, hyp        float64
	minMain, maxMain float64
	target           float64
	frozen           bool
	violation        float64

	// cross axis, border-box sizes
	minCross, maxCross float64
	crossAuto          bool    // cross size property behaves as auto
	colW               float64 // column: pre-line cross size (width)
	hypCross           float64
	cross              float64

	align     alignKind
	alignAt   place
	alignSafe bool

	baseline, lastBaseline float64 // from border-box top, physical (NaN none)

	mainPos      float64 // logical border-box start within the line's main axis
	crossOff     float64 // physical border-box start relative to the line's physical start
	physX, physY float64

	ratio float64

	// caches
	cwOK       bool
	minC, maxC float64
	lastOK     bool
	lastW      float64
	lastH      float64
	lastRes    fc.Result
	measOK     bool
	measH      float64
	measC      float64 // content height of the measurement (see fc.Result.ContentHeight)
}

// cw returns the cached, sanitized ContentWidths.
func (f *item) cw(cbW float64) (float64, float64) {
	if !f.cwOK {
		mn, mx := f.it.ContentWidths(cbW)
		mn, mx = nonneg(mn), nonneg(mx)
		if mx < mn {
			mx = mn
		}
		f.minC, f.maxC, f.cwOK = mn, mx, true
	}
	return f.minC, f.maxC
}

// layout calls Item.Layout unless the previous call had identical sizes.
func (f *item) layout(w, h, cbW, cbH float64) fc.Result {
	if f.lastOK && f.lastW == w && f.lastH == h {
		return f.lastRes
	}
	r := f.it.Layout(w, h, cbW, cbH)
	r.Height = nonneg(r.Height)
	r.ContentHeight = fc.Clamp(nonneg(r.ContentHeight))
	if h >= 0 {
		// A forced size is authoritative.
		r.Height = h
	}
	r.Baseline = sanitizeBaseline(r.Baseline)
	r.LastBaseline = sanitizeBaseline(r.LastBaseline)
	f.lastOK, f.lastW, f.lastH, f.lastRes = true, w, h, r
	return r
}

func sanitizeBaseline(b float64) float64 {
	if b != b || math.IsInf(b, 0) {
		return math.NaN()
	}
	return fc.Clamp(b)
}

// widthProp resolves the width property to a border-box width, including
// the intrinsic keywords and stretch. avail (<0: unknown) is the margin-box
// space used for fit-content and stretch.
func (f *item) widthProp(cbW, avail float64) (float64, bool) {
	bpH := f.bp.H()
	if v, ok := fc.Width(f.cs, cbW, bpH); ok {
		return v, true
	}
	return f.sizeKeyword(f.cs.Width, cbW, avail)
}

// sizeKeyword resolves the intrinsic size keywords (min-content,
// max-content, fit-content) and stretch (-webkit-fill-available,
// -moz-available) of a width-axis sizing property to a border-box width.
// avail (<0: unknown) is the margin-box space; stretch fills it.
func (f *item) sizeKeyword(l css.Length, cbW, avail float64) (float64, bool) {
	switch l.Unit {
	case css.UnitMinContent:
		mn, _ := f.cw(cbW)
		return mn, true
	case css.UnitMaxContent:
		_, mx := f.cw(cbW)
		return mx, true
	case css.UnitFitContent:
		if avail >= 0 {
			mn, mx := f.cw(cbW)
			return math.Max(mn, math.Min(avail, mx)), true
		}
		if l.Calc == nil {
			_, mx := f.cw(cbW)
			return mx, true
		}
	case css.UnitStretch:
		if avail >= 0 {
			return math.Max(avail, f.bp.H()), true
		}
	}
	return 0, false
}

// minMaxWidth returns the border-box min-width and max-width, resolving
// the intrinsic keywords and stretch like widthProp.
func (f *item) minMaxWidth(cbW, avail float64) (lo, hi float64) {
	lo, hi = fc.MinMaxWidth(f.cs, cbW, f.bp.H())
	if v, ok := f.sizeKeyword(f.cs.MinWidth, cbW, avail); ok {
		lo = v
	}
	if v, ok := f.sizeKeyword(f.cs.MaxWidth, cbW, avail); ok {
		hi = v
	}
	return lo, hi
}

// sanitizeRatio returns a usable aspect ratio or 0.
func sanitizeRatio(r float64) float64 {
	if r != r || r <= 1e-7 || r >= 1e7 || math.IsInf(r, 0) {
		return 0
	}
	return r
}
