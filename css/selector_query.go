package css

// Query support: cheap necessary conditions of a selector's subject, so that
// querySelector-style callers can reject most elements without running the
// generic matcher, and can look up candidates by ID.

// SubjectFilter holds simple conditions that every element matched by a
// selector satisfies: those of its subject (rightmost) compound.
type SubjectFilter struct {
	// Never: the selector never matches an element (it has a
	// pseudo-element, or an always-failing simple selector).
	Never bool
	// Type is the lowercased local name of a type selector and TypeRaw the
	// name as written ("" if none). HTML elements in HTML documents are
	// compared with Type, others with TypeRaw.
	Type, TypeRaw string
	// ID is a required ID ("" if none), compared case-sensitively except
	// in quirks mode.
	ID string
	// Classes are required classes (case-sensitive except in quirks mode).
	Classes []string
}

// SubjectFilter returns the subject conditions of s.
func (s *Selector) SubjectFilter() SubjectFilter {
	var f SubjectFilter
	if s.PseudoElement != PseudoNone || len(s.compounds) == 0 {
		f.Never = true
		return f
	}
	c := &s.compounds[0]
	for i := range c.simples {
		sm := &c.simples[i]
		switch sm.kind {
		case skType:
			f.Type, f.TypeRaw = sm.name, sm.nameRaw
		case skID:
			f.ID = sm.name
		case skClass:
			f.Classes = append(f.Classes, sm.name)
		case skNever:
			f.Never = true
		}
	}
	return f
}
