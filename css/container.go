package css

import "strings"

// Container queries (css-conditional-5): @container rules, container-type /
// container-name and the cq* units.
//
// Container sizes come from layout, so the cascade needs layout results:
// the Engine asks a ContainerHost (style.Resolver implements it) for the
// flat-tree parent, the cached computed style of an ancestor and the
// content-box size of a laid-out container. Layout lays the document out,
// hands the container sizes to the host, and lays out again with styles
// recomputed when a size changed (see layout's container passes). Until a
// container has been laid out, size queries against it are false and cq
// units fall back to the viewport (the spec's "no container" behavior).

// ContainerHost provides what container queries need from the document and
// from layout. Implementations must not compute styles from these calls
// (the Engine is not reentrant): ContainerStyle returns only styles that are
// already computed (ancestors are computed before their descendants).
type ContainerHost interface {
	// ContainerParent returns el's flat-tree parent element (nil at the
	// root).
	ContainerParent(el Element) Element
	// ContainerStyle returns the computed style of el, or nil if unknown.
	ContainerStyle(el Element) *ComputedStyle
	// ContainerSize returns the content-box size of el's principal box
	// from the latest layout (ok=false when el has not been laid out).
	ContainerSize(el Element) (w, h float64, ok bool)
}

// StyleFeature is one style() container query test: "--name: value" or a
// bare "--name" (true when the property has a non-initial value).
type StyleFeature struct {
	Name    string
	Value   []ComponentValue
	Boolean bool
}

func (f *StyleFeature) String() string {
	name := SerializeIdent(f.Name)
	if f.Boolean {
		return name
	}
	return name + ": " + SerializeValue(f.Value)
}

const maxContainerWalk = 4096 // ancestors examined per lookup

// axis requirements of a query
const (
	needInline = 1 << iota
	needBlock
	needWidth  // physical, resolved against the container's writing mode
	needHeight // physical
	needStyle
)

// containerNeeds reports which axes / style information a condition uses.
func containerNeeds(c *MediaCondition, depth int) int {
	if c == nil || depth > maxCVDepth {
		return 0
	}
	switch c.Kind {
	case MCFeature:
		switch c.Feature.Name {
		case "width":
			return needWidth
		case "height":
			return needHeight
		case "inline-size":
			return needInline
		case "block-size":
			return needBlock
		case "aspect-ratio", "orientation":
			return needInline | needBlock
		}
		return 0
	case MCStyle:
		return needStyle
	}
	n := 0
	for _, a := range c.Args {
		n |= containerNeeds(a, depth+1)
	}
	return n
}

// containerAxes reports whether cs establishes size containment on its
// inline and block axes.
func containerAxes(cs *ComputedStyle) (inline, block bool) {
	switch cs.ContainerType {
	case ContainerTypeSize:
		return true, true
	case ContainerTypeInlineSize:
		return true, false
	}
	return false, false
}

func isVertical(cs *ComputedStyle) bool { return cs.WritingMode != WritingModeHorizontalTb }

// supportsNeeds reports whether container style cs can answer a query with
// the given needs (Chromium selects the nearest container that does).
func supportsNeeds(cs *ComputedStyle, needs int) bool {
	need := needs &^ needStyle
	if need == 0 {
		return true // style queries: every element is a style container
	}
	in, bl := containerAxes(cs)
	if isVertical(cs) {
		if need&needWidth != 0 {
			need |= needBlock
		}
		if need&needHeight != 0 {
			need |= needInline
		}
	} else {
		if need&needWidth != 0 {
			need |= needInline
		}
		if need&needHeight != 0 {
			need |= needBlock
		}
	}
	if need&needInline != 0 && !in {
		return false
	}
	if need&needBlock != 0 && !bl {
		return false
	}
	return true
}

func hasContainerName(cs *ComputedStyle, name string) bool {
	for _, n := range cs.ContainerName {
		if n == name {
			return true
		}
	}
	return false
}

// containerStart returns the first candidate container for el: the
// originating element for pseudo-elements, the flat-tree parent otherwise.
func (e *Engine) containerStart(el Element, pseudo PseudoElement) Element {
	if pseudo != PseudoNone {
		return el
	}
	return norm(e.Containers.ContainerParent(el))
}

// containerMatches evaluates an @container rule for el (or its
// pseudo-element).
func (e *Engine) containerMatches(el Element, pseudo PseudoElement, r *ContainerRule) bool {
	e.usesContainers = true
	if e.Containers == nil || isNilElement(el) {
		return false
	}
	needs := containerNeeds(r.Condition, 0)
	if r.Condition == nil && r.Name == "" {
		return false
	}
	a := e.containerStart(el, pseudo)
	for n := 0; a != nil && n < maxContainerWalk; n++ {
		cs := e.Containers.ContainerStyle(a)
		if cs == nil {
			return false
		}
		if (r.Name == "" || hasContainerName(cs, r.Name)) && supportsNeeds(cs, needs) {
			return e.evalContainer(a, cs, r.Condition, needs)
		}
		a = norm(e.Containers.ContainerParent(a))
	}
	return false
}

func (e *Engine) evalContainer(a Element, cs *ComputedStyle, cond *MediaCondition, needs int) bool {
	if cond == nil {
		return true // name-only query: a matching container exists
	}
	var w, h float64
	sized := false
	if needs&^needStyle != 0 {
		var ok bool
		w, h, ok = e.Containers.ContainerSize(a)
		if !ok {
			e.containerPending = true
			return false
		}
		sized = true
	}
	vert := isVertical(cs)
	// relative lengths in the query resolve against the query container's
	// computed font metrics and the viewport (css-contain-3 6.1)
	var lc *lengthCtx
	return cond.eval(func(f *MediaFeature) tri {
		if !sized {
			return triUnknown
		}
		iw, ih := w, h
		if vert && (f.Name == "inline-size" || f.Name == "block-size") {
			iw, ih = h, w
		}
		if lc == nil {
			lc = &lengthCtx{fontSize: cs.FontSize, rootFontSize: cs.RootFontSize(), lineHeight: cs.LineHeightPx(),
				rootLineHeight: cs.rootLineHeightPx(), vw: e.media.Width, vh: e.media.Height, vertical: vert,
				el: a, sib: &e.bloom.sib} // sibling-index() counts the query container
		}
		r, ok := evalSizeFeature(f, iw, ih, lc)
		if !ok {
			return triUnknown
		}
		return boolTri(r)
	}, func(sf *StyleFeature) tri {
		e.styleQueries = true // (CustomRebaseSafe)
		q := *sf
		if containsVar(sf.Value) {
			// var() / attr() in the query value resolve against the
			// container (substfuncs.go)
			budget := maxVarBudget
			v, ok := newSubstCtx(e, cs.Custom, &budget, nil, a, nil).subst(sf.Value, 0)
			if !ok {
				return triFalse
			}
			q.Value = trimWS(v)
		}
		if r := e.registered[sf.Name]; r != nil && !sf.Boolean {
			// a registered property's query value is computed with its
			// syntax, as the property's own value (css-conditional-5)
			if kind := registeredSyntaxKind(r.Syntax); kind != regAny {
				cx := &computeCtx{cs: cs, parent: cs, env: &e.media, el: a,
					lc: lengthCtx{fontSize: cs.FontSize, rootFontSize: cs.RootFontSize(), lineHeight: cs.LineHeightPx(),
						rootLineHeight: cs.rootLineHeightPx(), vw: e.media.Width, vh: e.media.Height, vertical: vert, el: a, sib: &e.bloom.sib}}
				cx.dark = cs.ColorScheme.UsedDark(e.media.PrefersDark)
				out, ok := computeTypedCustom(kind, q.Value, cx)
				if !ok {
					return triFalse
				}
				q.Value = out
			}
		}
		return evalStyleFeature(cs, &q)
	}) == triTrue
}

func evalStyleFeature(cs *ComputedStyle, sf *StyleFeature) tri {
	if !isCustomPropertyName(sf.Name) {
		return triFalse // only custom properties are supported (as Chromium)
	}
	v, ok := cs.Custom.Get(sf.Name)
	if sf.Boolean {
		return boolTri(ok && len(trimWS(v)) > 0)
	}
	if !ok {
		return boolTri(len(trimWS(sf.Value)) == 0)
	}
	return boolTri(serializeCustomValue(v) == serializeCustomValue(sf.Value))
}

// cqCtx resolves container query length units for one element, lazily.
type cqCtx struct {
	e      *Engine
	el     Element
	pseudo PseudoElement
	done   [2]bool
	size   [2]float64
	found  [2]bool
}

// physical returns the size of the nearest container with containment on
// the physical axis (0 = horizontal / width, 1 = vertical / height).
func (q *cqCtx) physical(axis int) (float64, bool) {
	if q == nil || q.e == nil || q.e.Containers == nil {
		return 0, false
	}
	q.e.elemDeps |= depContainerUnits // (matchcache.go)
	if q.done[axis] {
		return q.size[axis], q.found[axis]
	}
	q.done[axis] = true
	q.e.usesContainers = true
	a := q.e.containerStart(q.el, q.pseudo)
	for n := 0; a != nil && n < maxContainerWalk; n++ {
		cs := q.e.Containers.ContainerStyle(a)
		if cs == nil {
			break
		}
		in, bl := containerAxes(cs)
		horiz, vert := in, bl
		if isVertical(cs) {
			horiz, vert = bl, in
		}
		if (axis == 0 && horiz) || (axis == 1 && vert) {
			w, h, ok := q.e.Containers.ContainerSize(a)
			if !ok {
				q.e.containerPending = true
				break // not laid out yet: viewport fallback for now
			}
			q.size[axis] = h
			if axis == 0 {
				q.size[axis] = w
			}
			q.found[axis] = true
			break
		}
		a = norm(q.e.Containers.ContainerParent(a))
	}
	return q.size[axis], q.found[axis]
}

// cqUnit converts v cq-units to px; ok=false means "no container": the
// caller falls back to the (small) viewport size.
func (c *lengthCtx) cqUnit(v float64, u Unit) (float64, bool) {
	if c.cq == nil {
		return 0, false
	}
	hAxis, vAxis := 0, 1
	if c.vertical {
		hAxis, vAxis = 1, 0 // inline axis is vertical
	}
	axis := func(a int) (float64, bool) { return c.cq.physical(a) }
	switch u {
	case UnitCqw:
		s, ok := axis(0)
		return v * s / 100, ok
	case UnitCqh:
		s, ok := axis(1)
		return v * s / 100, ok
	case UnitCqi:
		s, ok := axis(hAxis)
		return v * s / 100, ok
	case UnitCqb:
		s, ok := axis(vAxis)
		return v * s / 100, ok
	case UnitCqmin, UnitCqmax:
		w, okw := axis(0)
		h, okh := axis(1)
		if !okw {
			w = c.vw
		}
		if !okh {
			h = c.vh
		}
		if !okw && !okh {
			return 0, false
		}
		if (u == UnitCqmin) == (w < h) {
			return v * w / 100, true
		}
		return v * h / 100, true
	}
	return 0, false
}

// UsesContainerQueries reports whether styles computed since the last
// ResetContainerState depended on container queries (an @container rule
// was evaluated or a cq unit was resolved), and whether one of them met a
// container that has not been laid out yet.
func (e *Engine) UsesContainerQueries() (used, pending bool) {
	return e.usesContainers, e.containerPending
}

// ResetContainerState clears the UsesContainerQueries flags (layout calls
// it before a pass).
func (e *Engine) ResetContainerState() {
	e.usesContainers, e.containerPending = false, false
}

// parseContainerPrelude parses "@container [name] [condition]".
func parseContainerPrelude(prelude []ComponentValue) (cr *ContainerRule, ok bool) {
	cr = &ContainerRule{}
	pr := trimWS(prelude)
	if len(pr) > 0 && pr[0].Type == IdentToken {
		switch asciiLower(pr[0].Value) {
		case "not", "and", "or":
			if asciiLower(pr[0].Value) != "not" {
				return cr, false
			}
		case "none", "initial", "inherit", "unset", "default", "revert", "revert-layer":
			return cr, false
		default:
			cr.Name = pr[0].Value
			pr = trimWS(pr[1:])
		}
	}
	cr.ConditionText = SerializeValue(pr)
	if len(pr) == 0 {
		return cr, cr.Name != ""
	}
	mp := &mqParser{v: pr, container: true}
	cond, ok := mp.condition(true)
	if !ok || !mp.done() {
		return cr, false
	}
	cr.Condition = cond
	return cr, true
}

// parseStyleQuery parses the argument of style(): a style feature or a
// boolean combination of parenthesized ones.
func parseStyleQuery(v []ComponentValue, depth int) (*MediaCondition, bool) {
	v = trimWS(v)
	if len(v) == 0 || depth > 32 {
		return nil, false
	}
	if v[0].Type == LeftParenToken || (v[0].Type == IdentToken && strings.EqualFold(v[0].Value, "not")) {
		m := &mqParser{v: v}
		var inParens func() (*MediaCondition, bool)
		inParens = func() (*MediaCondition, bool) {
			c := m.peek()
			if c == nil {
				return nil, false
			}
			m.i++
			if c.Type == FunctionToken {
				return &MediaCondition{Kind: MCGeneral}, true
			}
			if c.Type != LeftParenToken {
				return nil, false
			}
			if q, ok := parseStyleQuery(c.Children, depth+1); ok {
				return q, true
			}
			return &MediaCondition{Kind: MCGeneral}, true
		}
		if c := m.peek(); c.Type == IdentToken {
			m.i++
			in, ok := inParens()
			if !ok || !m.done() {
				return nil, false
			}
			return &MediaCondition{Kind: MCNot, Args: []*MediaCondition{in}}, true
		}
		first, ok := inParens()
		if !ok {
			return nil, false
		}
		args := []*MediaCondition{first}
		var kind MediaCondKind
		for !m.done() {
			k, ok := m.ident()
			if !ok || (k != "and" && k != "or") {
				return nil, false
			}
			nk := MCAnd
			if k == "or" {
				nk = MCOr
			}
			if len(args) > 1 && nk != kind {
				return nil, false
			}
			kind = nk
			n, ok := inParens()
			if !ok {
				return nil, false
			}
			args = append(args, n)
		}
		if len(args) == 1 {
			return first, true
		}
		return &MediaCondition{Kind: kind, Args: args}, true
	}
	// <style-feature>: <declaration> | <property-name>
	if v[0].Type != IdentToken {
		return nil, false
	}
	name := v[0].Value
	if !isCustomPropertyName(name) {
		name = asciiLower(name)
	}
	rest := trimWS(v[1:])
	if len(rest) == 0 {
		return &MediaCondition{Kind: MCStyle, Style: &StyleFeature{Name: name, Boolean: true}}, true
	}
	if rest[0].Type != ColonToken {
		return nil, false
	}
	val := trimWS(rest[1:])
	if n := len(val); n >= 2 && val[n-1].Type == IdentToken && strings.EqualFold(val[n-1].Value, "important") {
		// "!important" is not allowed in a style query; a bare trailing
		// "important" ident is part of the value
		if p := trimWS(val[:n-1]); len(p) > 0 && p[len(p)-1].Delim('!') {
			return nil, false
		}
	}
	return &MediaCondition{Kind: MCStyle, Style: &StyleFeature{Name: name, Value: val}}, true
}
