package css

import (
	"cmp"
	"slices"
	"strconv"
)

// Kinds of limit Engine.Warn reports (once each per Engine).
const (
	warnCustomProps uint8 = 1 << iota
)

// warnOnce sends msg to e.Warn the first time limit kind is hit.
func (e *Engine) warnOnce(kind uint8, msg string) {
	if e.warnedCaps&kind != 0 {
		return
	}
	e.warnedCaps |= kind
	if e.Warn != nil {
		e.Warn(msg)
	}
}

// capCustomWins returns the first maxCustomProps custom properties of
// wins in declaration order (stylesheet order, then position in the
// block, then name): the last declared are the ones dropped, the same
// ones on every run (a cut inside a range over the map would drop a
// random set, a different one on every page load).
func (e *Engine) capCustomWins(wins map[string]candidate) map[string]candidate {
	type ent struct {
		name string
		key  cascadeKey
	}
	ents := make([]ent, 0, len(wins))
	for n, c := range wins {
		ents = append(ents, ent{n, c.key})
	}
	slices.SortFunc(ents, func(a, b ent) int {
		if c := cmp.Compare(a.key.order, b.key.order); c != 0 {
			return c
		}
		if c := cmp.Compare(a.key.sub, b.key.sub); c != 0 {
			return c
		}
		return cmp.Compare(a.name, b.name)
	})
	out := make(map[string]candidate, maxCustomProps)
	for _, x := range ents[:maxCustomProps] {
		out[x.name] = wins[x.name]
	}
	e.warnOnce(warnCustomProps, "An element has "+strconv.Itoa(len(wins))+
		" custom properties; only the first "+strconv.Itoa(maxCustomProps)+" declared are used.")
	return out
}
