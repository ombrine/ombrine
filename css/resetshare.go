package css

import (
	"errors"
	"reflect"
)

// Sharing of the reset sub-groups (ResetStyle.BoxResetStyle,
// SpacingResetStyle, BorderResetStyle, BackgroundResetStyle,
// FlexResetStyle, MiscResetStyle) with the initial style, copy on write.
//
// The cascade builds a style's grouped reset values into a scratch block
// (beginReset) initialised from the initial style's groups; afterwards
// (endReset) each group equal to the initial one points at the initial
// style's, and the others at fresh copies of the scratch. Most styles
// set a few groups only (en.wikipedia: 95% of the styles keep the
// initial box group, 92% the initial background group), and each shared
// group saves its 120-350 bytes. The groups that are not initial are
// then shared between styles built from the same cascade inputs when
// equal (shareReset, after shareRare: the items of a list, the cells of
// a table). Styles that hold a group another style may hold have its bit
// in resShared; the property setters (and any other write in this
// package outside the cascade) call ownReset first, which also copies a
// group that is the initial style's whatever the bits say. Clone gives
// the copy its own groups (one allocation), so code outside the package
// that writes grouped fields of a clone is unaffected.

// Reset sub-group bits (ComputedStyle.resShared, propDef.resBit).
const (
	resBox uint8 = 1 << iota
	resSpacing
	resBorder
	resBackground
	resFlex
	resMisc

	resAll = resBox | resSpacing | resBorder | resBackground | resFlex | resMisc
)

// resetGroups holds one value of each reset sub-group: the scratch
// groups of the cascade, the groups of a Clone (one allocation) and the
// initial style's.
type resetGroups struct {
	box        BoxResetStyle
	spacing    SpacingResetStyle
	border     BorderResetStyle
	background BackgroundResetStyle
	flex       FlexResetStyle
	misc       MiscResetStyle
}

// initialGroups holds the initial style's reset sub-groups, shared
// (read-only) by every style that keeps a group's initial values.
var initialGroups *resetGroups

// noGroups stands for initialGroups before the initial style exists
// (never written: ownReset only compares addresses).
var noGroups resetGroups

// resGroupBit maps the name of a ResetStyle field holding a sub-group to
// its bit (0 for other fields; properties.go).
func resGroupBit(name string) uint8 {
	switch name {
	case "BoxResetStyle":
		return resBox
	case "SpacingResetStyle":
		return resSpacing
	case "BorderResetStyle":
		return resBorder
	case "BackgroundResetStyle":
		return resBackground
	case "FlexResetStyle":
		return resFlex
	case "MiscResetStyle":
		return resMisc
	}
	return 0
}

// point makes rs's sub-groups point into g.
func (rs *ResetStyle) point(g *resetGroups) {
	rs.BoxResetStyle = &g.box
	rs.SpacingResetStyle = &g.spacing
	rs.BorderResetStyle = &g.border
	rs.BackgroundResetStyle = &g.background
	rs.FlexResetStyle = &g.flex
	rs.MiscResetStyle = &g.misc
}

// load copies rs's sub-groups into g (a nil group, as in a zero
// ResetStyle, gives the initial values, or zero ones before the initial
// style exists).
func (g *resetGroups) load(rs *ResetStyle) {
	var ini resetGroups
	if initialGroups != nil {
		ini = *initialGroups
	}
	g.box, g.spacing, g.border = ini.box, ini.spacing, ini.border
	g.background, g.flex, g.misc = ini.background, ini.flex, ini.misc
	if rs.BoxResetStyle != nil {
		g.box = *rs.BoxResetStyle
	}
	if rs.SpacingResetStyle != nil {
		g.spacing = *rs.SpacingResetStyle
	}
	if rs.BorderResetStyle != nil {
		g.border = *rs.BorderResetStyle
	}
	if rs.BackgroundResetStyle != nil {
		g.background = *rs.BackgroundResetStyle
	}
	if rs.FlexResetStyle != nil {
		g.flex = *rs.FlexResetStyle
	}
	if rs.MiscResetStyle != nil {
		g.misc = *rs.MiscResetStyle
	}
}

// ownGroups gives rs its own copy of every sub-group, in one allocation
// (Clone).
func (rs *ResetStyle) ownGroups() {
	g := new(resetGroups)
	g.load(rs)
	rs.point(g)
}

// ownReset gives cs its own copy of the sub-groups in bits that it may
// share with another style (its bit in resShared) or that are the
// initial style's (whatever the bits say: a write there would change
// every style of the process).
func (cs *ComputedStyle) ownReset(bits uint8) {
	ini := initialGroups
	if ini == nil || cs == initialStyle {
		ini = &noGroups // (building the initial style: nothing to share)
	}
	sh := cs.resShared
	cs.resShared &^= bits
	if bits&resBox != 0 && (sh&resBox != 0 || cs.BoxResetStyle == &ini.box) && cs.BoxResetStyle != nil {
		g := *cs.BoxResetStyle
		cs.BoxResetStyle = &g
	}
	if bits&resSpacing != 0 && (sh&resSpacing != 0 || cs.SpacingResetStyle == &ini.spacing) && cs.SpacingResetStyle != nil {
		g := *cs.SpacingResetStyle
		cs.SpacingResetStyle = &g
	}
	if bits&resBorder != 0 && (sh&resBorder != 0 || cs.BorderResetStyle == &ini.border) && cs.BorderResetStyle != nil {
		g := *cs.BorderResetStyle
		cs.BorderResetStyle = &g
	}
	if bits&resBackground != 0 && (sh&resBackground != 0 || cs.BackgroundResetStyle == &ini.background) && cs.BackgroundResetStyle != nil {
		g := *cs.BackgroundResetStyle
		cs.BackgroundResetStyle = &g
	}
	if bits&resFlex != 0 && (sh&resFlex != 0 || cs.FlexResetStyle == &ini.flex) && cs.FlexResetStyle != nil {
		g := *cs.FlexResetStyle
		cs.FlexResetStyle = &g
	}
	if bits&resMisc != 0 && (sh&resMisc != 0 || cs.MiscResetStyle == &ini.misc) && cs.MiscResetStyle != nil {
		g := *cs.MiscResetStyle
		cs.MiscResetStyle = &g
	}
}

// sameGroup reports whether a and b hold the same sub-group (bit: one
// of resBox, ...).
func (a *ResetStyle) sameGroup(b *ResetStyle, bit uint8) bool {
	switch bit {
	case resBox:
		return a.BoxResetStyle == b.BoxResetStyle
	case resSpacing:
		return a.SpacingResetStyle == b.SpacingResetStyle
	case resBorder:
		return a.BorderResetStyle == b.BorderResetStyle
	case resBackground:
		return a.BackgroundResetStyle == b.BackgroundResetStyle
	case resFlex:
		return a.FlexResetStyle == b.FlexResetStyle
	case resMisc:
		return a.MiscResetStyle == b.MiscResetStyle
	}
	return false
}

// maxResScratch bounds the scratch blocks an engine keeps (nested
// computes: container queries, @position-try).
const maxResScratch = 8

// beginReset points cs's sub-groups at a scratch block holding a copy of
// the initial style's (the cascade writes into it) and returns the block
// for endReset.
func (e *Engine) beginReset(cs *ComputedStyle) *resetGroups {
	var g *resetGroups
	if n := len(e.resScratch); n > 0 {
		g = e.resScratch[n-1]
		e.resScratch = e.resScratch[:n-1]
	} else {
		g = new(resetGroups)
	}
	*g = *initialGroups
	cs.ResetStyle.point(g)
	cs.resShared = 0
	return g
}

// endReset replaces cs's scratch sub-groups (beginReset's g) with the
// initial style's where equal, or with copies.
func (e *Engine) endReset(cs *ComputedStyle, g *resetGroups) {
	ini := initialGroups
	gen := styleDiffUseGen()
	if gen && boxEqualGen(&g.box, &ini.box) {
		cs.BoxResetStyle = &ini.box
		cs.resShared |= resBox
	} else {
		c := g.box
		cs.BoxResetStyle = &c
	}
	if gen && spacingEqualGen(&g.spacing, &ini.spacing) {
		cs.SpacingResetStyle = &ini.spacing
		cs.resShared |= resSpacing
	} else {
		c := g.spacing
		cs.SpacingResetStyle = &c
	}
	if gen && borderEqualGen(&g.border, &ini.border) {
		cs.BorderResetStyle = &ini.border
		cs.resShared |= resBorder
	} else {
		c := g.border
		cs.BorderResetStyle = &c
	}
	if gen && backgroundEqualGen(&g.background, &ini.background) {
		cs.BackgroundResetStyle = &ini.background
		cs.resShared |= resBackground
	} else {
		c := g.background
		cs.BackgroundResetStyle = &c
	}
	if gen && flexEqualGen(&g.flex, &ini.flex) {
		cs.FlexResetStyle = &ini.flex
		cs.resShared |= resFlex
	} else {
		c := g.flex
		cs.FlexResetStyle = &c
	}
	if gen && miscEqualGen(&g.misc, &ini.misc) {
		cs.MiscResetStyle = &ini.misc
		cs.resShared |= resMisc
	} else {
		c := g.misc
		cs.MiscResetStyle = &c
	}
	*g = resetGroups{} // keep nothing alive
	if len(e.resScratch) < maxResScratch {
		e.resScratch = append(e.resScratch, g)
	}
}

// groupNilMismatch reports whether a group held by pointer in ResetStyle
// is nil in one of a and b only (DiffStyles: they differ).
func groupNilMismatch(a, b *ComputedStyle) bool {
	return (a.BoxResetStyle == nil) != (b.BoxResetStyle == nil) ||
		(a.SpacingResetStyle == nil) != (b.SpacingResetStyle == nil) ||
		(a.BorderResetStyle == nil) != (b.BorderResetStyle == nil) ||
		(a.BackgroundResetStyle == nil) != (b.BackgroundResetStyle == nil) ||
		(a.FlexResetStyle == nil) != (b.FlexResetStyle == nil) ||
		(a.MiscResetStyle == nil) != (b.MiscResetStyle == nil) ||
		(a.RareResetStyle == nil) != (b.RareResetStyle == nil)
}

// resetShareEntry holds the reset sub-groups last built from some cascade
// inputs (Engine.resShare; nil: none or initial).
type resetShareEntry struct {
	box        *BoxResetStyle
	spacing    *SpacingResetStyle
	border     *BorderResetStyle
	background *BackgroundResetStyle
	flex       *FlexResetStyle
	misc       *MiscResetStyle
}

// shareReset replaces each reset sub-group of cs that is its own with the
// equal group last built from the same cascade inputs (key h:
// shareKey), or remembers it for the next style built from them. A group
// put in the table is marked shared: it is no longer cs's alone.
func (e *Engine) shareReset(cs *ComputedStyle, h uint64) {
	en := e.resShare[h]
	if en == nil {
		if e.resShare == nil || len(e.resShare) >= maxRareShare {
			e.resShare = make(map[uint64]*resetShareEntry)
		}
		en = new(resetShareEntry)
		e.resShare[h] = en
	}
	sh := cs.resShared
	cs.resShared = resAll
	if sh&resBox == 0 {
		if en.box != nil && boxEqualGen(en.box, cs.BoxResetStyle) {
			cs.BoxResetStyle = en.box
		} else {
			en.box = cs.BoxResetStyle
		}
	}
	if sh&resSpacing == 0 {
		if en.spacing != nil && spacingEqualGen(en.spacing, cs.SpacingResetStyle) {
			cs.SpacingResetStyle = en.spacing
		} else {
			en.spacing = cs.SpacingResetStyle
		}
	}
	if sh&resBorder == 0 {
		if en.border != nil && borderEqualGen(en.border, cs.BorderResetStyle) {
			cs.BorderResetStyle = en.border
		} else {
			en.border = cs.BorderResetStyle
		}
	}
	if sh&resBackground == 0 {
		if en.background != nil && backgroundEqualGen(en.background, cs.BackgroundResetStyle) {
			cs.BackgroundResetStyle = en.background
		} else {
			en.background = cs.BackgroundResetStyle
		}
	}
	if sh&resFlex == 0 {
		if en.flex != nil && flexEqualGen(en.flex, cs.FlexResetStyle) {
			cs.FlexResetStyle = en.flex
		} else {
			en.flex = cs.FlexResetStyle
		}
	}
	if sh&resMisc == 0 {
		if en.misc != nil && miscEqualGen(en.misc, cs.MiscResetStyle) {
			cs.MiscResetStyle = en.misc
		} else {
			en.misc = cs.MiscResetStyle
		}
	}
}

// CheckInitialStyle reports an error when the shared initial style (its
// inherited group, reset sub-groups and rare group, which every style
// keeping initial values points at) no longer holds the initial values:
// something wrote through a shared group. For tests.
func CheckInitialStyle() error {
	ensureInit()
	fresh, _ := newInitialStyle()
	a, b := *fresh, *initialStyle
	a.resShared, b.resShared = 0, 0
	a.inhShared, b.inhShared = false, false
	a.rareShared, b.rareShared = false, false
	if !reflect.DeepEqual(a, b) {
		return errors.New("css: the shared initial style was written")
	}
	if b.RareResetStyle != initialRare || b.BoxResetStyle != &initialGroups.box || b.MiscResetStyle != &initialGroups.misc {
		return errors.New("css: the initial style does not hold the shared groups")
	}
	return nil
}
