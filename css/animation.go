package css

import (
	"sort"
)

// InterpolateNumber linearly interpolates two numbers.
func InterpolateNumber(a, b, t float64) float64 { return a + (b-a)*t }

// ---------------------------------------------------------------------------
// keyframes

// KeyframeEntry is one offset of a keyframes rule.
type KeyframeEntry struct {
	Offset   float64
	Keyframe *Keyframe
}

// Sorted returns the keyframes expanded per offset and sorted (stable
// for equal offsets, preserving source order).
func (r *KeyframesRule) Sorted() []KeyframeEntry {
	var out []KeyframeEntry
	for _, k := range r.Keyframes {
		for _, o := range k.Offsets {
			out = append(out, KeyframeEntry{Offset: o, Keyframe: k})
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Offset < out[j].Offset })
	return out
}

// Properties lists the longhand names set by the keyframe.
func (k *Keyframe) Properties() []string {
	ensureInit()
	var out []string
	seen := map[PropID]bool{}
	for _, d := range k.parsed {
		if d.id == 0 || d.important || seen[d.id] {
			continue
		}
		seen[d.id] = true
		out = append(out, propTable[d.id].name)
	}
	return out
}

// TimingFunction returns the keyframe's animation-timing-function, if set.
func (k *Keyframe) TimingFunction() (TimingFunction, bool) {
	ensureInit()
	id := pid("animation-timing-function")
	for i := len(k.parsed) - 1; i >= 0; i-- {
		d := k.parsed[i]
		if d.id == id && d.global == gNone && d.pending == nil {
			if l, ok := d.value.([]TimingFunction); ok && len(l) > 0 {
				return l[0], true
			}
		}
	}
	return TimingFunction{}, false
}

// Composition returns the keyframe's animation-composition, if set (the
// composite operation of its values, CSS Animations 2).
func (k *Keyframe) Composition() (CompositeOperation, bool) {
	ensureInit()
	id := pid("animation-composition")
	for i := len(k.parsed) - 1; i >= 0; i-- {
		d := k.parsed[i]
		if d.id == id && d.global == gNone && d.pending == nil {
			if l, ok := d.value.([]CompositeOperation); ok && len(l) > 0 {
				return l[0], true
			}
		}
	}
	return CompositeReplace, false
}

// ApplyKeyframe returns base with the keyframe's declarations applied
// (computed against parent, the parent element's style). !important
// declarations in keyframes are ignored, as are animation-* properties.
func (e *Engine) ApplyKeyframe(base, parent *ComputedStyle, k *Keyframe) *ComputedStyle {
	e.ensureIndex()
	cs := base.Clone()
	if k == nil {
		return cs
	}
	isRoot := parent == nil
	if parent == nil {
		parent = initialStyle
	}
	wins := map[PropID]*propDecl{}
	var customs map[string]candidate
	for i := range k.parsed {
		d := &k.parsed[i]
		if d.important {
			continue
		}
		if d.id == 0 {
			if customs == nil {
				customs = map[string]candidate{}
			}
			customs[d.custom] = candidate{decl: d}
			continue
		}
		name := propTable[d.id].name
		if len(name) > 10 && name[:10] == "animation-" {
			continue
		}
		id := d.id
		if ld := logicalDefs[id]; ld != nil && int(base.WritingMode) < 5 && int(base.Direction) < 2 {
			id = ld.phys[int(base.WritingMode)*2+int(base.Direction)]
		}
		wins[id] = d
	}
	if customs != nil {
		cs.Custom = e.computeCustom(cs.Custom, parent, customs)
	}
	cx := &computeCtx{cs: cs, parent: parent, env: &e.media, baseURL: e.BaseURL, isRoot: isRoot}
	cx.dark = cs.ColorScheme.UsedDark(e.media.PrefersDark)
	cx.lc = lengthCtx{fontSize: cs.FontSize, rootFontSize: cs.RootFontSize(), lineHeight: cs.LineHeightPx(),
		rootLineHeight: cs.rootLineHeightPx(), vw: e.media.Width, vh: e.media.Height,
		vertical: cs.WritingMode != WritingModeHorizontalTb}
	budget := maxVarBudget
	for _, d := range propsByPriority() {
		decl, ok := wins[d.id]
		if !ok {
			continue
		}
		e.apply(d, decl, cs, parent, cx, &budget)
		switch d.name {
		case "font-size":
			if cs.fontSizeKW > 0 {
				f := cs.fontSizeFactor
				if f == 0 {
					f = 1
				}
				cs.FontSize = keywordFontSize(int(cs.fontSizeKW), isMonospaceOnly(cs.FontFamily)) * f
			}
			cx.lc.fontSize = cs.FontSize
		case "line-height":
			cx.lc.lineHeight = cs.LineHeightPx()
		}
	}
	finalizeColors(cs)
	return cs
}
