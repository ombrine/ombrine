package css

import "math"

// FontRatios are the font-relative unit sizes of an element's primary
// font, in em (CSS Values 4 §6.1.1): Ex is the x-height, Ch the advance of
// "0", Cap the cap height and Ic the advance of "水".
type FontRatios struct {
	Ex, Ch, Cap, Ic float64
}

// fallbackRatios are used without font metrics (no Engine.FontRatios hook,
// or a font without the measured glyphs or tables).
var fallbackRatios = FontRatios{Ex: 0.5, Ch: 0.5, Cap: 0.7, Ic: 1}

// fontUnits lazily measures the primary font of cs for ex/ch/cap/ic.
type fontUnits struct {
	e    *Engine
	cs   *ComputedStyle // whose font the units refer to
	done bool
	r    FontRatios
}

// reset points the units at cs (the parent's font while font-size itself
// is computed, the element's own font afterwards).
func (f *fontUnits) reset(cs *ComputedStyle) {
	f.cs, f.done = cs, false
}

func (f *fontUnits) ratios() FontRatios {
	if f == nil || f.e == nil || f.e.FontRatios == nil || f.cs == nil {
		return fallbackRatios
	}
	if !f.done {
		f.done = true
		f.e.fontUnitsUsed = true
		f.e.elemDeps |= depFontUnits // (matchcache.go)
		r := f.e.FontRatios(f.cs)
		ok := func(v float64) bool { return v > 0 && v < 10 && !math.IsInf(v, 0) }
		if !ok(r.Ex) {
			r.Ex = fallbackRatios.Ex
		}
		if !ok(r.Ch) {
			r.Ch = fallbackRatios.Ch
		}
		if !ok(r.Cap) {
			r.Cap = fallbackRatios.Cap
		}
		if !ok(r.Ic) {
			r.Ic = fallbackRatios.Ic
		}
		f.r = r
	}
	return f.r
}

// FontUnitsUsed reports whether a computed style has depended on font
// metrics (ex, ch, cap, ic): such styles must be recomputed when the fonts
// change (web fonts arriving).
func (e *Engine) FontUnitsUsed() bool { return e.fontUnitsUsed }

// UsesFontUnits reports whether a value of cs depended on font metrics
// (ex, ch, cap, ic of its own or its parent's font): only such styles (and
// the descendants inheriting from them) change when the fonts do.
func (cs *ComputedStyle) UsesFontUnits() bool { return cs != nil && cs.fontDep }
