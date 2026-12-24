package css

// RuleSubjects describes which elements can change their matched rules
// when rules are inserted into or removed from a style sheet in effect
// (CSSOM insertRule/deleteRule, a <style> or <link> sheet added or
// removed): the subjects of their selectors. Unlike a class or attribute
// change, a new or removed rule changes nothing for elements its
// selectors cannot match, so restyling the elements that have a feature
// of each selector's subject compound (type, id, class or attribute
// name) covers every change (Blink's RuleSet diff invalidation). A
// subject compound without such a feature (".a *", ".a > *") is narrowed
// by the compound left of it when a descendant or child combinator joins
// them: the subjects are then descendants (children) of elements with a
// feature of that compound; otherwise every element is a subject.
type RuleSubjects struct {
	Subj  FeatureFilter // elements with these features
	Desc  FeatureFilter // descendants of elements with these features
	Child FeatureFilter // children of elements with these features

	// Pseudo: a selector has a pseudo-element (the subjects'
	// pseudo-element styles and boxes can change too).
	Pseudo bool

	// Keyframes lists the names of @keyframes rules among the rules:
	// elements (and pseudo-elements) animated with them must restyle.
	Keyframes []string
}

// Empty reports whether no element is affected.
func (s *RuleSubjects) Empty() bool {
	return s.Subj.Empty() && s.Desc.Empty() && s.Child.Empty() && len(s.Keyframes) == 0
}

// Merge adds the subjects of o to s.
func (s *RuleSubjects) Merge(o *RuleSubjects) {
	s.Subj.merge(&o.Subj)
	s.Desc.merge(&o.Desc)
	s.Child.merge(&o.Child)
	s.Pseudo = s.Pseudo || o.Pseudo
	for _, k := range o.Keyframes {
		s.addKeyframes(k)
	}
}

func (s *RuleSubjects) addKeyframes(name string) {
	if len(s.Keyframes) >= maxSubjectKeyframes {
		s.Subj.all = true
		return
	}
	for _, k := range s.Keyframes {
		if k == name {
			return
		}
	}
	s.Keyframes = append(s.Keyframes, name)
}

// maxSubjectKeyframes bounds RuleSubjects.Keyframes; past it every
// element is a subject.
const maxSubjectKeyframes = 64

// RuleSubjectsOf returns the subjects of rules (and of their nested and
// conditional group rules). ok is false when the rules can affect more
// than the cascade of their subjects, and the caller must invalidate
// everything: @import (another sheet), named @layer blocks and @layer
// statements (the layer order of existing rules can change), @property,
// @counter-style, @namespace, @scope and unknown rules, and
// ::slotted()/::part() selectors (their subjects live in other trees).
// Style rules, the conditional group rules (@media, @supports,
// @container, @starting-style, anonymous @layer blocks) holding them and
// @keyframes are handled; @font-face and @page rules select no element
// (fonts and pages are not part of computed styles).
func RuleSubjectsOf(rules []Rule) (s RuleSubjects, ok bool) {
	budget := maxSubjectWork
	ok = ruleSubjects(rules, &s, &budget, 0)
	return s, ok
}

// maxSubjectWork bounds the selectors RuleSubjectsOf looks at; past it
// every element is a subject.
const maxSubjectWork = 1 << 16

func (s *RuleSubjects) addSelector(sel *Selector, budget *int) bool {
	if sel == nil || len(sel.compounds) == 0 {
		return true
	}
	if sel.slotted() != nil || sel.parts() != nil {
		return false
	}
	if sel.PseudoElement != PseudoNone {
		s.Pseudo = true
	}
	if *budget--; *budget < 0 {
		s.Subj.all = true
	}
	if s.Subj.all {
		return true
	}
	f := subjectFilter(&sel.compounds[0])
	if !f.all {
		s.Subj.merge(&f)
		return true
	}
	if len(sel.compounds) > 1 {
		// compounds[0].comb joins the subject to compounds[1]
		if c := sel.compounds[0].comb; c == CombDescendant || c == CombChild {
			if g := subjectFilter(&sel.compounds[1]); !g.all {
				if c == CombChild {
					s.Child.merge(&g)
				} else {
					s.Desc.merge(&g)
				}
				return true
			}
		}
	}
	s.Subj.all = true
	return true
}

func ruleSubjects(rules []Rule, s *RuleSubjects, budget *int, depth int) bool {
	if depth > maxRuleDepth+8 {
		return false
	}
	for _, r := range rules {
		switch r := r.(type) {
		case *StyleRule:
			for _, sel := range r.Selectors {
				if !s.addSelector(sel, budget) {
					return false
				}
			}
			if len(r.Rules) > 0 && !ruleSubjects(r.Rules, s, budget, depth+1) {
				return false
			}
		case *NestedDeclarationsRule:
			// applies to its parent rule's subjects
			if r.Parent == nil {
				s.Subj.all = true
				continue
			}
			for _, sel := range r.Parent.Selectors {
				if !s.addSelector(sel, budget) {
					return false
				}
			}
		case *MediaRule:
			if !ruleSubjects(r.Rules, s, budget, depth+1) {
				return false
			}
		case *SupportsRule:
			if !ruleSubjects(r.Rules, s, budget, depth+1) {
				return false
			}
		case *ContainerRule:
			if !ruleSubjects(r.Rules, s, budget, depth+1) {
				return false
			}
		case *StartingStyleRule:
			if !ruleSubjects(r.Rules, s, budget, depth+1) {
				return false
			}
		case *LayerBlockRule:
			if r.Name != nil {
				return false
			}
			if !ruleSubjects(r.Rules, s, budget, depth+1) {
				return false
			}
		case *KeyframesRule:
			s.addKeyframes(r.Name)
		case *FontFaceRule, *PageRule, nil:
		default:
			return false
		}
	}
	return true
}
