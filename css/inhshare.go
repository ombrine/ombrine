package css

// Sharing of the inherited group (ComputedStyle.InheritedStyle) between a
// style and its parent, copy on write.
//
// The cascade builds a style's inherited values into a scratch group
// (beginInherited) initialised from the parent's; afterwards
// (endInherited) the style points at the parent's group when nothing
// changed, or else at a group equal to it that an earlier sibling (a
// child of a style holding the same parent group) made, or at a fresh
// copy of the scratch. On a typical page about 40% of the styles inherit
// everything unchanged (en.wikipedia: 11k of 29k), and most of the others
// differ from their parent the way their siblings do (every link of a
// list, every cell of a table); each shared group saves its ~1.2 KB.
//
// Sharing is guarded on both sides: every style holding a group that
// another style may hold is marked inhShared (the child, the parent it
// shares with, a style whose fresh group went into the sibling table),
// and the property setters (and any other write in this package outside
// the cascade) call ownInherited first, which copies a shared group.
// Clone gives the copy its own group, so code outside the package that
// writes inherited fields of a clone is unaffected.

// ownInherited gives cs its own copy of the inherited group if it may
// share it with another style (or holds the initial style's).
func (cs *ComputedStyle) ownInherited() {
	if cs.InheritedStyle == nil {
		cs.inhShared = false
		return
	}
	if cs.inhShared || initialStyle != nil && cs != initialStyle && cs.InheritedStyle == initialStyle.InheritedStyle {
		i := *cs.InheritedStyle
		cs.InheritedStyle = &i
	}
	cs.inhShared = false
}

// beginInherited points cs at a scratch inherited group holding a copy of
// parent's (the cascade writes into it).
func (e *Engine) beginInherited(cs, parent *ComputedStyle) {
	var g *InheritedStyle
	if n := len(e.inhScratch); n > 0 {
		g = e.inhScratch[n-1]
		e.inhScratch = e.inhScratch[:n-1]
	} else {
		g = new(InheritedStyle)
	}
	*g = *parent.InheritedStyle
	cs.InheritedStyle = g
	cs.inhShared = false
}

// maxInhScratch bounds the scratch groups an engine keeps (nested
// computes: container queries, @position-try).
const maxInhScratch = 8

// Bounds of the sibling table (Engine.inhShare): parent groups
// remembered (the table is dropped when full) and groups per parent.
const (
	maxInhShareParents = 512
	inhSharePerParent  = 4
)

// endInherited replaces cs's scratch inherited group (beginInherited)
// with parent's when equal, or with an equal group a sibling made, or
// with a copy of it.
func (e *Engine) endInherited(cs, parent *ComputedStyle) {
	g := cs.InheritedStyle
	pg := parent.InheritedStyle
	gen := styleDiffUseGen()
	switch {
	case pg != nil && gen && inheritedEqualGen(g, pg):
		cs.InheritedStyle = pg
		cs.inhShared = true
		if !parent.inhShared {
			parent.inhShared = true // (writes through the parent copy too)
		}
	case pg != nil && gen:
		kids := e.inhShare[pg]
		for _, k := range kids {
			if k != nil && inheritedEqualGen(g, k) {
				cs.InheritedStyle = k
				cs.inhShared = true
				break
			}
		}
		if cs.InheritedStyle == g {
			c := new(InheritedStyle)
			*c = *g
			cs.InheritedStyle = c
			cs.inhShared = true // (in the table: no longer cs's alone)
			if e.inhShare == nil || len(e.inhShare) >= maxInhShareParents {
				e.inhShare = make(map[*InheritedStyle][inhSharePerParent]*InheritedStyle)
			}
			copy(kids[1:], kids[:inhSharePerParent-1])
			kids[0] = c
			e.inhShare[pg] = kids
		}
	default:
		c := new(InheritedStyle)
		*c = *g
		cs.InheritedStyle = c
		cs.inhShared = false
	}
	*g = InheritedStyle{} // keep nothing alive
	if len(e.inhScratch) < maxInhScratch {
		e.inhScratch = append(e.inhScratch, g)
	}
}
