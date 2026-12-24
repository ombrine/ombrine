package css

import (
	"maps"
	"reflect"
	"sync/atomic"
)

// Matched-properties cache (after Blink's MatchedPropertiesCache), per
// element.
//
// Most restyles compute a style equal to the old one: a :hover or class
// change restyles a subtree whose matched rules mostly stay the same, and
// a full flush recomputes every element. A computed style remembers the
// inputs the cascade read (matchKey): the matched rule entries in cascade
// order with their tree contexts, the inline style and presentational
// hint declaration blocks (by identity), the parent style (by pointer;
// styles are immutable) and the compute environment. ComputeReusing,
// given the element's old style, matches the rules again (that part
// still runs) and returns the old style itself, without building a new
// one, when the inputs are the same.
//
// The entry is per element and the reused style is the element's own, so
// style pointers stay unique per element (layout keys boxes on them), and
// element-type adjustments are covered: the element is the same. A style
// gets no entry when it read anything else about its element while it
// was built:
//   - attr() / if() (ComputedStyle.attrDep, also set by content: attr());
//   - sibling-index() / sibling-count() (siblingCache.used);
//   - container query units (cqCtx.physical: container sizes change with
//     layout);
//   - ex/ch/cap/ic measured from fonts (fontUnits.ratios: web fonts
//     arrive);
//   - pseudo-element styles and @position-try styles are never keyed;
//   - nor are styles naming an animation (animation-name): the animation
//     hook (anim.Timeline.Apply) resolves @keyframes only for a new base
//     style pointer, and @keyframes edits change no matched entry.
//
// A matched entry is identified by what the cascade takes from it (entID):
// its compiled declaration block (by identity: a rule's compiled
// declarations are memoized in the rule, and CSSOM edits of a rule's
// declarations replace the rule), the specificity of its selector, its
// origin, layer rank and order. Identities survive rule index rebuilds
// (a sheet added or edited elsewhere), as long as those values do. The
// rest of the environment the cascade reads is the media (vw/vh, DPR,
// color scheme preferences), quirks mode and the @property registrations
// (envGen: they change only with an index rebuild, which compares them).
// Sheets and CSSOM edits change what matches; :hover, :visited, form states, :lang(), :dir(),
// :has(), @container conditions and @scope are part of matching; rem,
// em, currentColor, inherited custom properties and zoom come from the
// parent style. The parent is compared by pointer and by its custom
// property set (RebaseCustom, the one in-place change of a style, swaps
// the set). A copy of a style (Clone: animated values, forced dark,
// fullscreen) carries the original's key, which names the original
// (matchKey.self), so a copy is never handed back.

// entIDs numbers entry identities; ids are never reused (a key naming an
// identity the engine forgot never matches a new one).
var entIDs atomic.Uint64

// entIdent is what the cascade takes from a matched rule entry.
type entIdent struct {
	decls  *propDecl // &ent.decls[0], nil for none
	n      int
	order  int
	rank   int
	spec   Specificity
	origin Origin
}

// maxIntern bounds the identities an engine remembers; past it they are
// forgotten (entries get new ids: the keys naming the old ones miss).
const maxIntern = 1 << 17

// entID returns the identity of a matched entry (its declarations are
// fetched), the same for entries of different index builds that cascade
// alike.
func (e *Engine) entID(ent *ruleEntry) uint64 {
	if ent.id != 0 {
		return ent.id
	}
	k := entIdent{n: len(ent.decls), order: ent.order, rank: ent.layer.rank, spec: ent.sel.Specificity, origin: ent.origin}
	if len(ent.decls) > 0 {
		k.decls = &ent.decls[0]
	}
	if e.entIntern == nil || len(e.entIntern) >= maxIntern {
		e.entIntern = map[entIdent]uint64{}
	}
	id, ok := e.entIntern[k]
	if !ok {
		id = entIDs.Add(1)
		e.entIntern[k] = id
	}
	ent.id = id
	return id
}

// noteEnv is called after every rule index build: it moves envGen when
// the compute environment changed.
func (e *Engine) noteEnv() {
	same := e.envGen != 0 && e.media == e.envMedia && e.quirks == e.envQuirks && len(e.registered) == len(e.envReg)
	if same {
		for n, r := range e.registered {
			if e.envReg[n] != r {
				same = false
				break
			}
		}
	}
	if !same {
		e.envGen++
		e.envMedia, e.envQuirks = e.media, e.quirks
		e.envReg = maps.Clone(e.registered)
	}
}

// Element-dependent inputs read while a style is built (Engine.elemDeps).
const (
	depSiblingIndex   = 1 << iota // sibling-index(), sibling-count()
	depContainerUnits             // cqw, cqh, cqi, cqb, cqmin, cqmax
	depFontUnits                  // ex, ch, cap, ic from font metrics
)

// maxKeyEntries bounds the matched entries a key records; elements
// matching more rules get no entry.
const maxKeyEntries = 4096

// matchKey records the cascade inputs of a computed style (see above).
type matchKey struct {
	self         *ComputedStyle // the style the key was made for
	parent       *ComputedStyle
	parentCustom *CustomProps // parent.Custom when the style was computed
	gen          uint64       // Engine.envGen
	base         string       // Engine.BaseURL (url() in inline styles)
	inline       []Declaration
	hints        []Declaration
	ents         []uint64 // per matched entry: id<<16 | tree context+0x8000
}

// entKey packs a matched entry; ok is false for a tree context or an id
// that does not fit.
func (e *Engine) entKey(m matched) (uint64, bool) {
	id := e.entID(m.ent)
	if m.ctx < -0x8000 || m.ctx > 0x7fff || id >= 1<<48 {
		return 0, false
	}
	return id<<16 | uint64(m.ctx+0x8000), true
}

// sameDecls reports whether a and b are the same declaration block
// (identity: the resolver hands out one parsed slice per text).
func sameDecls(a, b []Declaration) bool {
	if len(a) != len(b) {
		return false
	}
	return len(a) == 0 || &a[0] == &b[0]
}

// newMatchKey returns the key of cs, computed from these inputs, or nil
// when they cannot be recorded.
func (e *Engine) newMatchKey(cs, parent *ComputedStyle, inline, hints []Declaration, ents []matched) *matchKey {
	if len(ents) > maxKeyEntries {
		return nil
	}
	k := &matchKey{self: cs, parent: parent, gen: e.envGen, base: e.BaseURL, inline: inline, hints: hints}
	if parent != nil {
		k.parentCustom = parent.Custom
	}
	if len(ents) > 0 {
		k.ents = make([]uint64, len(ents))
		for i, m := range ents {
			v, ok := e.entKey(m)
			if !ok {
				return nil
			}
			k.ents[i] = v
		}
	}
	return k
}

// reusable reports whether old, whose key k is, was computed by e from
// these inputs (sorted matched entries ents): old is then the style a new
// computation would produce.
func (k *matchKey) reusable(old *ComputedStyle, e *Engine, parent *ComputedStyle, inline, hints []Declaration, ents []matched) bool {
	if k == nil || k.self != old || k.parent != parent || k.gen != e.envGen || len(k.ents) != len(ents) ||
		!sameDecls(k.inline, inline) || !sameDecls(k.hints, hints) || k.base != e.BaseURL {
		return false
	}
	if parent != nil && k.parentCustom != parent.Custom {
		return false
	}
	for i, m := range ents {
		if v, ok := e.entKey(m); !ok || v != k.ents[i] {
			return false
		}
	}
	return true
}

// SameStyle reports whether a and b are the same style value: every
// field equal (reflect.DeepEqual) but the matched-properties cache
// bookkeeping, which names the style object and its parent. For tests
// that compare whole styles; DiffStyles compares computed values.
func SameStyle(a, b *ComputedStyle) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	x, y := *a, *b
	x.mpc, y.mpc = nil, nil
	x.rareShared, y.rareShared = false, false
	x.inhShared, y.inhShared = false, false
	x.resShared, y.resShared = 0, 0
	return reflect.DeepEqual(x, y)
}

// namesAnimation reports whether cs names an animation.
func (cs *ComputedStyle) namesAnimation() bool {
	for _, n := range cs.AnimationName {
		if n != "none" {
			return true
		}
	}
	return false
}

// MatchCacheStats returns how many ComputeReusing calls with an old style
// reused it (hits) and how many computed a new style (misses).
func (e *Engine) MatchCacheStats() (hits, misses uint64) { return e.mpcHits, e.mpcMisses }

// adoptKey gives cs the key of fresh, a style computed for the same
// element that cs replaces as an equal style (DiffStyles: the resolver
// keeps the old pointer), so that the next restyle from fresh's inputs
// reuses cs.
func (cs *ComputedStyle) adoptKey(fresh *ComputedStyle) {
	if k := fresh.mpc; k != nil && k.self == fresh {
		k.self = cs
		cs.mpc = k
	}
}
