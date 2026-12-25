package css

import (
	"reflect"
	"sort"
	"strings"
	"sync"
)

// PropID identifies a property in the property table.
type PropID uint16

type parseFn func(p *vcur) (any, bool)
type computeFn func(cx *computeCtx, v any) any
type expandFn func(p *vcur) (map[PropID][]ComponentValue, bool)

type propDef struct {
	name      string
	id        PropID
	inherited bool
	initial   string
	parse     parseFn
	compute   computeFn
	format    func(v any) string // computed serialization override
	field     []int
	fieldType reflect.Type
	longhands []PropID // shorthands only
	expand    expandFn
	priority  uint8 // lower computes first
	rare      bool  // the field is in ComputedStyle.RareResetStyle (copy on write)
	inh       bool  // the field is in ComputedStyle.InheritedStyle (copy on write)
	resBit    uint8 // the field is in a reset sub-group (resBox, ...; copy on write)
	ignored   bool  // accepted and validated but not stored
	// stored: no ComputedStyle field; the computed value (a string or
	// fmt.Stringer from compute) is kept in ComputedStyle.Extra, absent
	// when equal to initial (storedProp; non-inherited only).
	stored bool
	// extraOverride: the compute function may record a computed value
	// the field cannot represent in ComputedStyle.Extra (column-rule
	// lists); it takes precedence in GetPropertyValue and is copied with
	// the field.
	extraOverride bool
	// specCanon: parse returns the canonical specified serialization as a
	// string (ignored_grammars.go), or rawCanon to keep the tokens.
	specCanon bool
	// unimplemented: parsed (CSSOM round-trips, the cascade accepts it)
	// but without effect on rendering, so @supports and CSS.supports()
	// report it unsupported and pages take their fallback path (sites
	// feature-detect anchor positioning, scroll snapping, initial-letter,
	// field-sizing...). See unimplementedProps.
	unimplemented bool
	initialTokens []ComponentValue
	animatable    bool
}

func (d *propDef) isShorthand() bool { return d.longhands != nil }

var (
	propTable  = []*propDef{nil} // index 0 unused
	propByName = map[string]*propDef{}
	propAlias  = map[string]string{}
	csType     = reflect.TypeOf(ComputedStyle{})
	rareIndex  = func() []int {
		f, _ := csType.FieldByName("RareResetStyle")
		return f.Index
	}()
	inhIndex = func() []int {
		f, _ := csType.FieldByName("InheritedStyle")
		return f.Index
	}()
	resetIndex = func() []int {
		f, _ := csType.FieldByName("ResetStyle")
		return f.Index
	}()
)

// PropertyID returns the ID of a property name (aliases resolved), or 0.
func PropertyID(name string) PropID {
	if d := lookupProp(name); d != nil {
		return d.id
	}
	return 0
}

// PropertyName returns the canonical name for an ID.
func PropertyName(id PropID) string {
	if int(id) < len(propTable) && id > 0 {
		return propTable[id].name
	}
	return ""
}

// IsKnownProperty reports whether name is a supported property (or alias)
// that Chromium exposes (CSSOM attributes, @supports); see internalProps.
func IsKnownProperty(name string) bool {
	return isCustomPropertyName(name) || (lookupProp(name) != nil && !internalProps[asciiLower(name)])
}

// internalProps are longhands that only exist internally (the
// mask-position shorthand stores its axes in them) and that Chromium does
// not expose: CSSOM, getComputedStyle enumeration and @supports don't
// know them. Their -webkit- aliases are real Chromium properties.
var internalProps = map[string]bool{"mask-position-x": true, "mask-position-y": true}

// IsShorthand reports whether name is a shorthand property.
func IsShorthand(name string) bool {
	d := lookupProp(name)
	return d != nil && d.isShorthand()
}

// IsInherited reports whether the property is inherited.
func IsInherited(name string) bool {
	if isCustomPropertyName(name) {
		return true
	}
	d := lookupProp(name)
	return d != nil && d.inherited
}

// Longhands returns the longhand names of a shorthand (nil for longhands).
func Longhands(name string) []string {
	d := lookupProp(name)
	if d == nil || !d.isShorthand() {
		return nil
	}
	out := make([]string, len(d.longhands))
	for i, id := range d.longhands {
		out[i] = propTable[id].name
	}
	return out
}

// AllProperties returns all longhand property names, sorted.
func AllProperties() []string {
	ensureInit()
	var out []string
	for _, d := range propTable[1:] {
		if !d.isShorthand() && !d.ignored && !internalProps[d.name] {
			out = append(out, d.name)
		}
	}
	sort.Strings(out)
	return out
}

func lookupProp(name string) *propDef {
	ensureInit()
	n := asciiLower(name)
	if a, ok := propAlias[n]; ok {
		n = a
	}
	return propByName[n]
}

func register(d *propDef) *propDef {
	d.id = PropID(len(propTable))
	propTable = append(propTable, d)
	propByName[d.name] = d
	return d
}

// longhand registers a longhand property stored in the named
// ComputedStyle field ("" for ignored properties).
func longhand(name string, inherited bool, initial, field string, parse parseFn, compute computeFn) *propDef {
	d := &propDef{name: name, inherited: inherited, initial: initial, parse: parse, compute: compute, priority: 5}
	if field != "" {
		f, ok := csType.FieldByName(field)
		if !ok {
			panic("css: no ComputedStyle field " + field)
		}
		d.field = f.Index
		d.fieldType = f.Type
		d.rare = len(f.Index) == 3 && f.Index[0] == rareIndex[0] && f.Index[1] == rareIndex[1]
		d.inh = len(f.Index) == 2 && f.Index[0] == inhIndex[0]
		if len(f.Index) == 3 && f.Index[0] == resetIndex[0] {
			d.resBit = resGroupBit(csType.Field(f.Index[0]).Type.Field(f.Index[1]).Name)
		}
	} else {
		d.ignored = true
	}
	return register(d)
}

// storedProp registers a non-inherited property without a ComputedStyle
// field: compute returns its computed value as a string (or fmt.Stringer),
// kept in ComputedStyle.Extra for getComputedStyle. initial must be the
// computed serialization of the initial value.
func storedProp(name, initial string, parse parseFn, compute computeFn) *propDef {
	d := &propDef{name: name, initial: initial, parse: parse, compute: compute, priority: 5, stored: true}
	return register(d)
}

// storedString converts a stored property's computed value to its
// serialization; ok is false for nil.
func storedString(v any) (string, bool) {
	switch x := v.(type) {
	case nil:
		return "", false
	case string:
		return x, true
	case interface{ String() string }:
		return x.String(), true
	}
	return formatComputed(v), true
}

// ExtraProps is the computed-value storage of ComputedStyle.Extra: one
// serialized value per property, absent meaning the initial value. It is
// immutable (shared between styles): with returns a modified copy.
type ExtraProps []extraKV

type extraKV struct {
	id PropID
	v  string
}

func (e ExtraProps) get(id PropID) (string, bool) {
	for _, x := range e {
		if x.id == id {
			return x.v, true
		}
	}
	return "", false
}

// with returns e with id set to v (present) or removed (!present).
func (e ExtraProps) with(id PropID, v string, present bool) ExtraProps {
	i := -1
	for k, x := range e {
		if x.id == id {
			i = k
			break
		}
	}
	switch {
	case !present && i < 0:
		return e
	case !present:
		out := make(ExtraProps, 0, len(e)-1)
		out = append(out, e[:i]...)
		out = append(out, e[i+1:]...)
		if len(out) == 0 {
			return nil
		}
		return out
	case i >= 0 && e[i].v == v:
		return e
	}
	out := make(ExtraProps, len(e), len(e)+1)
	copy(out, e)
	if i >= 0 {
		out[i].v = v
		return out
	}
	return append(out, extraKV{id, v})
}

// ignoredProp registers a property that is accepted (for @supports and
// CSSOM) but has no effect.
func ignoredProp(name string, inherited bool, initial string, parse parseFn) *propDef {
	if parse == nil {
		parse = parseAnything
	}
	return longhand(name, inherited, initial, "", parse, nil)
}

func parseAnything(p *vcur) (any, bool) {
	p.i = len(p.v)
	return nil, true
}

// shorthandProp registers a shorthand.
func shorthandProp(name string, longhands []string, expand expandFn) *propDef {
	d := &propDef{name: name, expand: expand}
	for _, l := range longhands {
		ld := propByName[l]
		if ld == nil {
			panic("css: unknown longhand " + l + " for " + name)
		}
		d.longhands = append(d.longhands, ld.id)
	}
	return register(d)
}

func alias(from, to string) { propAlias[from] = to }

var initOnce sync.Once

func ensureInit() { initOnce.Do(initProperties) }

func initProperties() {
	defineProperties()
	defineGapProperties()
	defineAnimRangeProperties()
	defineIgnoredGrammars()
	defineLogical()
	defineShorthands()
	for _, n := range unimplementedProps {
		d := propByName[n]
		if d == nil {
			panic("css: unknown unimplemented property " + n)
		}
		d.unimplemented = true
	}
	// a shorthand whose longhands are all unimplemented is unimplemented
	for _, d := range propTable[1:] {
		if !d.isShorthand() {
			continue
		}
		all := true
		for _, id := range d.longhands {
			if !propTable[id].unimplemented {
				all = false
				break
			}
		}
		if all {
			d.unimplemented = true
		}
	}
	// initial tokens and initial style
	for _, d := range propTable[1:] {
		if d.isShorthand() {
			continue
		}
		d.initialTokens = trimWS(ParseComponentValues(d.initial))
	}
	buildInitialStyle()
}

// unimplementedProps lists the accepted properties that have no effect and
// that pages plausibly feature-detect. Ignored properties not listed here
// are cosmetic no-ops (font smoothing, tap highlight, text-size-adjust...)
// where claiming support is harmless and matches Chromium.
var unimplementedProps = []string{
	// scroll-driven animations
	"timeline-scope", "animation-timeline", "animation-range-start", "animation-range-end",
	"scroll-timeline-name", "scroll-timeline-axis", "view-timeline-name", "view-timeline-axis",
	"view-timeline-inset",
	// scrolling
	"scrollbar-gutter", "scroll-snap-type", "scroll-snap-align", "scroll-snap-stop",
	"overflow-clip-margin",
	// view transitions, sizing, intrinsic size
	"view-transition-name", "view-transition-class", "field-sizing", "interpolate-size",
	"contain-intrinsic-width", "contain-intrinsic-height",
	// motion path, masks, shapes
	"offset-path", "offset-distance", "offset-rotate", "offset-anchor", "offset-position",
	"-webkit-mask-box-image", "-webkit-box-reflect", "shape-image-threshold",
	// typography
	"initial-letter",
	"text-spacing-trim", "text-autospace",
	"hyphenate-character", "ruby-position", "ruby-align", "font-palette", "font-variant-alternates",
	"font-language-override", "-webkit-text-security",
	// stored in ComputedStyle but not used by layout/paint (yet): remove
	// an entry here when it gets implemented
	"zoom", "shape-outside", "shape-margin", "-webkit-line-clamp",
	"-webkit-text-stroke-width", "-webkit-text-stroke-color", "transform-style", "backface-visibility",
	"border-image-source", "border-image-slice", "border-image-width", "border-image-outset", "border-image-repeat",
	// MathML, misc
	"math-style", "math-depth", "math-shift", "reading-flow",
}

// fieldOf returns the addressable field of cs for d.
func (d *propDef) fieldOf(cs *ComputedStyle) reflect.Value {
	return reflect.ValueOf(cs).Elem().FieldByIndex(d.field)
}

func (d *propDef) set(cs *ComputedStyle, v any) {
	if d.stored {
		s, ok := storedString(v)
		cs.Extra = cs.Extra.with(d.id, s, ok && s != d.initial)
		return
	}
	if d.rare && !d.ignored {
		cs.ownRare()
	}
	if d.inh {
		cs.ownInherited()
	}
	if d.resBit != 0 {
		cs.ownReset(d.resBit)
	}
	if d.ignored || v == nil {
		if !d.ignored && v == nil {
			d.fieldOf(cs).Set(reflect.Zero(d.fieldType))
		}
		return
	}
	f := d.fieldOf(cs)
	rv := reflect.ValueOf(v)
	if rv.Type() != d.fieldType {
		if rv.Type().ConvertibleTo(d.fieldType) {
			rv = rv.Convert(d.fieldType)
		} else {
			return
		}
	}
	f.Set(rv)
}

func (d *propDef) get(cs *ComputedStyle) any {
	if d.stored {
		if s, ok := cs.Extra.get(d.id); ok {
			return s
		}
		return d.initial
	}
	if d.ignored {
		return nil
	}
	return d.fieldOf(cs).Interface()
}

func (d *propDef) copyFrom(dst, src *ComputedStyle) {
	if d.stored || d.extraOverride {
		s, ok := src.Extra.get(d.id)
		dst.Extra = dst.Extra.with(d.id, s, ok)
		if d.stored {
			return
		}
	}
	if d.ignored {
		return
	}
	if d.rare {
		if dst.RareResetStyle == src.RareResetStyle {
			return // the same group (initial: both share the initial one)
		}
		dst.ownRare()
	}
	if d.inh {
		if dst.InheritedStyle == src.InheritedStyle {
			return // the same group
		}
		dst.ownInherited()
	}
	if d.resBit != 0 {
		if dst.ResetStyle.sameGroup(&src.ResetStyle, d.resBit) {
			return // the same group (initial: both share the initial one)
		}
		dst.ownReset(d.resBit)
	}
	d.fieldOf(dst).Set(d.fieldOf(src))
}

// parseLonghandValue parses a full longhand value.
func (d *propDef) parseValue(v []ComponentValue, base string) (any, bool) {
	p := &vcur{v: v, base: base}
	if p.done() {
		return nil, false
	}
	val, ok := d.parse(p)
	if !ok || !p.done() {
		return nil, false
	}
	return val, true
}

// ---------------------------------------------------------------------------
// compiled declarations

type globalKW uint8

const (
	gNone globalKW = iota
	gInherit
	gInitial
	gUnset
	gRevert
	gRevertLayer
)

func parseGlobal(v []ComponentValue) globalKW {
	v = trimWS(v)
	if len(v) != 1 || v[0].Type != IdentToken {
		return gNone
	}
	switch asciiLower(v[0].Value) {
	case "inherit":
		return gInherit
	case "initial":
		return gInitial
	case "unset":
		return gUnset
	case "revert":
		return gRevert
	case "revert-layer":
		return gRevertLayer
	}
	return gNone
}

// propDecl is a compiled longhand declaration.
type propDecl struct {
	id        PropID
	custom    string // custom property name (id == 0)
	value     any    // parsed specified value
	global    globalKW
	pending   []ComponentValue // contains var(): substitute at compute time
	mathToks  []ComponentValue // math needing the element (calc.go needsComputeMath): re-parsed at compute time
	shorthand PropID           // pending value belongs to this shorthand
	important bool
	elemDep   bool // pending uses attr() / if(): its substitution depends on the element (substfuncs.go)
	base      string
	refs      *NameBloom // custom properties the declaration reads (customdep.go), nil: none
}

// withRefs sets d.refs from its pending value (customdep.go).
func (d propDecl) withRefs() propDecl {
	if b := declRefs(d.custom, d.pending, d.global); !b.IsZero() {
		d.refs = &b
	}
	return d
}

func containsVar(v []ComponentValue) bool {
	return containsVarDepth(v, 0)
}

func containsVarDepth(v []ComponentValue, depth int) bool {
	if depth > maxCVDepth {
		return false
	}
	for i := range v {
		c := &v[i]
		if c.Type == FunctionToken {
			n := asciiLower(c.Value)
			if n == "var" || n == "env" || n == "attr" || n == "if" {
				return true
			}
		}
		if len(c.Children) > 0 && containsVarDepth(c.Children, depth+1) {
			return true
		}
	}
	return false
}

func (d *Declaration) compile() { d.compileBase("") }

func (d *Declaration) compileBase(base string) {
	if d.valid != 0 {
		return
	}
	d.compiled = compileOne(d.Name, d.Value, d.Important, base)
	if d.compiled == nil {
		d.valid = -1
	} else {
		d.valid = 1
	}
}

func compileDeclsBase(ds []Declaration, base string) []propDecl {
	n := 0
	for i := range ds {
		ds[i].compileBase(base)
		n += len(ds[i].compiled)
	}
	if n == 0 {
		return nil
	}
	out := make([]propDecl, 0, n)
	for i := range ds {
		out = append(out, ds[i].compiled...)
	}
	return out
}

func (p *parser) compileDecls(ds []Declaration) []propDecl {
	base := ""
	if p.sheet != nil {
		base = p.sheet.BaseURL
	}
	return compileDeclsBase(ds, base)
}

func compileDecls(ds []Declaration) []propDecl { return compileDeclsBase(ds, "") }

func compileOne(name string, value []ComponentValue, important bool, base string) []propDecl {
	if isCustomPropertyName(name) {
		v := trimWS(value)
		return []propDecl{propDecl{custom: name, pending: v, global: parseGlobal(v), important: important, elemDep: containsElemSubst(v, 0)}.withRefs()}
	}
	ensureInit()
	def := lookupProp(name)
	if def == nil {
		return nil
	}
	value = trimWS(value)
	if len(value) == 0 {
		return nil
	}
	if g := parseGlobal(value); g != gNone {
		if def.isShorthand() {
			out := make([]propDecl, 0, len(def.longhands))
			for _, id := range def.longhands {
				out = append(out, propDecl{id: id, global: g, important: important})
			}
			return out
		}
		return []propDecl{{id: def.id, global: g, important: important}}
	}
	if def.name == "all" {
		return nil // only CSS-wide keywords are valid for all
	}
	if containsVar(value) {
		dep := containsElemSubst(value, 0)
		if dep && !validSubstArgs(value, 0) {
			return nil
		}
		if def.isShorthand() {
			out := make([]propDecl, 0, len(def.longhands))
			for _, id := range def.longhands {
				out = append(out, propDecl{id: id, pending: value, shorthand: def.id, important: important, base: base, elemDep: dep}.withRefs())
			}
			return out
		}
		return []propDecl{propDecl{id: def.id, pending: value, important: important, base: base, elemDep: dep}.withRefs()}
	}
	if def.isShorthand() {
		vals, ok := expandShorthand(def, value, base)
		if !ok {
			return nil
		}
		var mtoks map[PropID][]ComponentValue
		if needsComputeMath(value) {
			mtoks, _ = expandTokens(def, value, base)
		}
		out := make([]propDecl, 0, len(def.longhands))
		for _, id := range def.longhands {
			pd := propDecl{id: id, value: vals[id], important: important}
			if t := mtoks[id]; t != nil && needsComputeMath(t) {
				pd.mathToks, pd.base = t, base
			}
			out = append(out, pd)
		}
		return out
	}
	v, ok := def.parseValue(value, base)
	if !ok {
		return nil
	}
	pd := propDecl{id: def.id, value: v, important: important}
	if needsComputeMath(value) {
		pd.mathToks, pd.base = value, base
	}
	return []propDecl{pd}
}

// expandShorthand expands and parses every longhand of a shorthand.
func expandShorthand(def *propDef, value []ComponentValue, base string) (map[PropID]any, bool) {
	toks, ok := expandTokens(def, value, base)
	if !ok {
		return nil, false
	}
	out := make(map[PropID]any, len(def.longhands))
	for _, id := range def.longhands {
		ld := propTable[id]
		v, ok := ld.parseValue(toks[id], base)
		if !ok {
			return nil, false
		}
		out[id] = v
	}
	return out, true
}

// expandTokens expands a shorthand into per-longhand token lists; missing
// longhands get their initial value tokens.
func expandTokens(def *propDef, value []ComponentValue, base string) (map[PropID][]ComponentValue, bool) {
	p := &vcur{v: trimWS(value), base: base}
	m, ok := def.expand(p)
	if !ok || (!p.done() && p.i < len(p.v)) {
		return nil, false
	}
	for _, id := range def.longhands {
		if t, ok := m[id]; !ok || len(trimWS(t)) == 0 {
			m[id] = propTable[id].initialTokens
		}
	}
	return m, true
}

// ---------------------------------------------------------------------------
// initial style

var initialStyle *ComputedStyle

func buildInitialStyle() {
	cs, groups := newInitialStyle()
	initialRare = cs.RareResetStyle
	initialGroups = groups
	cs.resShared = resAll // (never written: styles share its groups)
	cs.inhShared = true   // (children share its inherited group)
	initialStyle = cs
}

// newInitialStyle computes the initial style, with reset sub-groups of
// its own (in groups).
func newInitialStyle() (*ComputedStyle, *resetGroups) {
	cs := &ComputedStyle{InheritedStyle: &InheritedStyle{}}
	cs.RareResetStyle = &RareResetStyle{}
	groups := new(resetGroups)
	cs.ResetStyle.point(groups)
	cs.FontSize = 16
	cs.rootFontSize = 16
	cx := &computeCtx{cs: cs, parent: cs, env: &MediaEnv{Width: 1024, Height: 768}}
	cx.lc = lengthCtx{fontSize: 16, rootFontSize: 16, lineHeight: 19.2, rootLineHeight: 19.2, vw: 1024, vh: 768}
	ordered := propsByPriority()
	for _, d := range ordered {
		if d.ignored || d.stored {
			continue
		}
		v, ok := d.parseValue(d.initialTokens, "")
		if !ok {
			if d.initial != "" {
				panic("css: bad initial value for " + d.name + ": " + d.initial)
			}
			continue
		}
		if d.compute != nil {
			v = d.compute(cx, v)
		}
		d.set(cs, v)
	}
	cs.Color = Black
	finalizeColors(cs)
	// Initial border styles are none, so their computed widths are 0 (as
	// Compute does for every element). Outline and column-rule widths
	// keep their value (medium = 3px).
	cs.BorderTopWidth, cs.BorderRightWidth, cs.BorderBottomWidth, cs.BorderLeftWidth = 0, 0, 0, 0
	return cs, groups
}

var priorityOrder []*propDef

func propsByPriority() []*propDef {
	if priorityOrder != nil {
		return priorityOrder
	}
	var out []*propDef
	for _, d := range propTable[1:] {
		if !d.isShorthand() {
			out = append(out, d)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].priority < out[j].priority })
	rank := make([]int32, len(propTable))
	for i := range rank {
		rank[i] = -1
	}
	for i, d := range out {
		rank[d.id] = int32(i)
	}
	priorityRank = rank
	priorityOrder = out
	return out
}

// priorityRank is the index of each property in propsByPriority (-1 for
// shorthands), so the cascade can visit only the properties that have a
// winner, in priority order.
var priorityRank []int32

// GetPropertyValue serializes a computed value by property name (as
// getComputedStyle does). Shorthands serialize from their longhands when
// possible.
func (cs *ComputedStyle) GetPropertyValue(name string) string {
	if isCustomPropertyName(name) {
		if v, ok := cs.Custom.Get(name); ok {
			return serializeCustomValue(v)
		}
		return ""
	}
	d := lookupProp(name)
	if d == nil {
		return ""
	}
	if d.isShorthand() {
		vals := map[string]string{}
		for _, id := range d.longhands {
			ld := propTable[id]
			vals[ld.name] = cs.GetPropertyValue(ld.name)
		}
		return serializeComputedShorthand(d.name, vals, cs)
	}
	if ld := logicalDefs[d.id]; ld != nil {
		wm, dir := int(cs.WritingMode), int(cs.Direction)
		if wm < 5 && dir < 2 {
			return cs.GetPropertyValue(PropertyName(ld.phys[wm*2+dir]))
		}
	}
	if d.ignored {
		return d.initial
	}
	if d.stored {
		s := d.get(cs).(string)
		if s == "currentcolor" { // initial currentcolor (row-rule-color)
			return formatComputed(cs.Color)
		}
		return s
	}
	if d.extraOverride {
		if s, ok := cs.Extra.get(d.id); ok {
			return s
		}
	}
	if d.name == "line-height" && cs.LineHeight.Kind == LineHeightNumber {
		// resolved value: numbers serialize as px (as browsers do)
		return FormatNumber(cs.LineHeight.Value*cs.FontSize) + "px"
	}
	v := d.get(cs)
	if d.format != nil {
		return d.format(v)
	}
	out := formatComputed(v)
	if d.name == "border-image-slice" && cs.BorderImageFill {
		out += " fill"
	}
	return out
}

// formatComputed serializes a computed field value by type.
func formatComputed(v any) string {
	switch x := v.(type) {
	case nil:
		return "none"
	case string:
		if x == "" {
			return "none"
		}
		return x
	case float64:
		return FormatNumber(x)
	case int:
		return FormatNumber(float64(x))
	case bool:
		if x {
			return "true"
		}
		return "false"
	case Length:
		return x.String()
	case Image:
		if x == nil || reflect.ValueOf(x).IsNil() {
			return "none"
		}
		return x.String()
	case []Image:
		parts := make([]string, len(x))
		for i, im := range x {
			if im == nil {
				parts[i] = "none"
			} else {
				parts[i] = im.String()
			}
		}
		return joinList(parts, "none")
	case []Length:
		parts := make([]string, len(x))
		for i, l := range x {
			parts[i] = l.String()
		}
		return joinList(parts, "none")
	case []Shadow:
		parts := make([]string, len(x))
		for i, s := range x {
			parts[i] = s.String()
		}
		return joinList(parts, "none")
	case []string:
		return joinList(x, "none")
	case []float64:
		parts := make([]string, len(x))
		for i, f := range x {
			parts[i] = FormatNumber(f)
		}
		return joinList(parts, "0")
	case []FilterFunc:
		parts := make([]string, len(x))
		for i, f := range x {
			parts[i] = f.String()
		}
		if len(parts) == 0 {
			return "none"
		}
		return strings.Join(parts, " ")
	case []FontFeature:
		return formatFeatures(x, false)
	case []TrackSize:
		parts := make([]string, len(x))
		for i, t := range x {
			parts[i] = t.String()
		}
		if len(parts) == 0 {
			return "auto"
		}
		return strings.Join(parts, " ")
	case interface{ String() string }:
		return x.String()
	}
	// slices of Stringers
	rv := reflect.ValueOf(v)
	if rv.Kind() == reflect.String {
		if rv.String() == "" {
			return "none"
		}
		return rv.String()
	}
	if rv.Kind() == reflect.Array {
		parts := make([]string, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			parts[i] = formatComputed(rv.Index(i).Interface())
		}
		return minimizeBox(parts)
	}
	if rv.Kind() == reflect.Slice {
		parts := make([]string, rv.Len())
		for i := 0; i < rv.Len(); i++ {
			parts[i] = formatComputed(rv.Index(i).Interface())
		}
		return joinList(parts, "none")
	}
	return ""
}

// minimizeBox serializes 2- or 4-value box lists in their shortest form.
func minimizeBox(p []string) string {
	switch len(p) {
	case 2:
		if p[0] == p[1] {
			return p[0]
		}
	case 4:
		t, r, b, l := p[0], p[1], p[2], p[3]
		switch {
		case t == r && r == b && b == l:
			return t
		case t == b && r == l:
			return t + " " + r
		case r == l:
			return t + " " + r + " " + b
		}
	}
	return strings.Join(p, " ")
}

func joinList(parts []string, empty string) string {
	if len(parts) == 0 {
		return empty
	}
	return strings.Join(parts, ", ")
}
