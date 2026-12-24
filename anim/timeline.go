// Package anim runs CSS transitions and CSS animations (@keyframes) for a
// document. The style resolver hands every freshly computed element style
// to Apply (the style.Resolver.Override hook): that is the style change
// event, where transitions start (comparing the new base style with the
// previous one, only for the properties the element transitions) and
// animation-name lists are matched to running animations. Update advances
// the elements that have animations or transitions once per frame; its
// cost is proportional to the number of animated elements, not to the
// size of the document. See README.md for the integration contract with
// the engine and style packages.
package anim

import (
	"math"
	"strings"
	"time"

	"browser/css"
	"browser/dom"
	"browser/style"
)

// Event types reported through Timeline.OnEvent.
const (
	AnimationStart     = "animationstart"
	AnimationIteration = "animationiteration"
	AnimationEnd       = "animationend"
	AnimationCancel    = "animationcancel"
	TransitionRun      = "transitionrun"
	TransitionStart    = "transitionstart"
	TransitionEnd      = "transitionend"
	TransitionCancel   = "transitioncancel"
)

// Event is an AnimationEvent or TransitionEvent to dispatch on Target.
// Name is the animationName or the propertyName; ElapsedTime is in seconds
// (as the DOM events report it).
type Event struct {
	Type          string
	Target        *dom.Node
	Name          string
	ElapsedTime   float64
	PseudoElement string // always "" (pseudo-elements are not animated yet)
}

// Limits that keep the timeline bounded on hostile documents.
const (
	maxElements      = 200000 // elements with animation state
	maxAnimsPerElem  = 32
	maxTransPerElem  = 128
	maxKeyframes     = 256
	maxDepth         = 4096 // ancestor walks
	maxAllProperties = 512
)

// Timeline holds the animation state of one document.
type Timeline struct {
	// OnEvent, if set, receives animation and transition events during
	// Update and Apply. It must not run script synchronously: queue a
	// task instead.
	OnEvent func(Event)

	res *style.Resolver

	// elems are the elements with animations, transitions or an effect;
	// order lists those Update must visit (live or pending), in the order
	// they became active (event order within a frame).
	elems    map[*dom.Node]*elemState
	order    []orderEntry
	sweepVer uint64 // doc.Version of the last connectivity sweep

	// prev is the last base style seen by Apply per element: the
	// before-change style of the next style change. Entries of removed
	// elements are dropped by Forget or by the periodic prune.
	prev    map[*dom.Node]*css.ComputedStyle
	pruneAt int

	now     time.Duration
	running bool
	dirty   []*dom.Node // elements whose effect changed in the last Update
	scratch []orderEntry
	allProp []string // "all": interpolable longhands
	allDisc []string // "all" with allow-discrete: every animatable longhand
	// allSet and allDiscSet hold allProp and allDisc as sets
	allSet, allDiscSet map[string]bool

	script *scriptLayer // script-driven effects (script.go)

	// suspended: styles are computed for a temporary context (print
	// media); see SetSuspended
	suspended bool
}

type orderEntry struct {
	n  *dom.Node
	st *elemState
}

// New returns an empty timeline.
func New() *Timeline {
	return &Timeline{elems: map[*dom.Node]*elemState{}, prev: map[*dom.Node]*css.ComputedStyle{}}
}

type elemState struct {
	anims []*animation
	trans []*transition

	base *css.ComputedStyle // latest base (un-animated) style

	// effect: the animated longhands and the base style with their values
	// applied (what Apply returns for base)
	props    []string
	animated *css.ComputedStyle
	inher    bool // props include an inherited property

	// live: the effect changes over time (a running animation or
	// transition). Elements that are neither live nor waiting for a start
	// time (finished or paused animations) leave the per-frame list.
	live    bool
	inOrder bool

	// the base style and timeline time of the last compose
	composedBase *css.ComputedStyle
	composedAt   time.Duration
}

// stateSig identifies the animations and transitions of an element and
// their pending flags (Apply skips composing again when it is unchanged).
type stateSig struct {
	anims, trans [4]any
	nA, nT       int
	pending      bool
}

// sig returns st's stateSig; ok is false for elements with more than 4
// animations or transitions (not tracked).
func (st *elemState) sig() (s stateSig, ok bool) {
	if len(st.anims) > len(s.anims) || len(st.trans) > len(s.trans) {
		return s, false
	}
	for i, a := range st.anims {
		s.anims[i] = a
	}
	for i, t := range st.trans {
		s.trans[i] = t
	}
	s.nA, s.nT, s.pending = len(st.anims), len(st.trans), st.pending()
	return s, true
}

// pending reports whether a start time or play-state change waits for the
// next Update.
func (st *elemState) pending() bool {
	for _, a := range st.anims {
		if a.pending || a.playPending {
			return true
		}
	}
	for _, t := range st.trans {
		if t.pending {
			return true
		}
	}
	return false
}

type phase uint8

const (
	phaseIdle phase = iota // not started (before phase, no events yet)
	phaseActive
	phaseDone
)

type animation struct {
	name     string
	rule     *css.KeyframesRule
	start    time.Duration // timeline time of creation
	pending  bool          // created since the last Update: start not resolved yet
	paused   bool
	pausedAt float64 // elapsed seconds when paused
	offset   float64 // seconds subtracted from elapsed (accumulated pauses)
	// play-state change requested by a style change, applied at the next
	// Update (with that frame's time)
	playPending bool
	wantPaused  bool

	dur, delay, iters float64
	dir               css.AnimationDirection
	fill              css.AnimationFillMode
	tf                css.TimingFunction
	comp              css.CompositeOperation // animation-composition

	ph       phase
	lastIter int

	kfBase   *css.ComputedStyle
	kfStyles []*css.ComputedStyle
	kfList   []css.KeyframeEntry
	// what kfStyles were computed from besides kfBase (kfReusable)
	kfParent *css.ComputedStyle
	kfIdx    uint64
	kfURL    string
}

type transition struct {
	prop       string
	from, to   *css.ComputedStyle // styles holding the end point values of prop
	start      time.Duration      // timeline time of creation
	pending    bool               // start resolved by the next Update
	delay, dur float64
	tf         css.TimingFunction
	ph         phase
	// reversing support (CSS Transitions §3.1)
	revStart  *css.ComputedStyle
	revFactor float64
}

// Running reports whether an animation or transition still progresses
// (the engine should schedule another frame).
func (tl *Timeline) Running() bool { return tl != nil && (tl.running || tl.scriptRunning()) }

// SetResolver sets the resolver whose styles the timeline animates (Update
// also sets it). Keyframes rules are looked up through it.
func (tl *Timeline) SetResolver(r *style.Resolver) {
	if tl != nil {
		tl.res = r
	}
}

// SetSuspended suspends the handling of style changes while styles are
// computed for a temporary context, such as print media (CSS Transitions
// §3: a change of media is no style change to transition from; Chromium
// runs no transitions in print). While suspended, Apply starts no
// transitions or animations and cancels none, leaves the before-change
// styles alone (so returning to the regular context starts nothing
// either), and returns the base style with the current values of the
// element's running CSS animations; transitions show their end values, as
// if finished.
func (tl *Timeline) SetSuspended(on bool) {
	if tl != nil {
		tl.suspended = on
	}
}

// suspendedStyle is Apply while suspended.
func (tl *Timeline) suspendedStyle(n *dom.Node, base *css.ComputedStyle) *css.ComputedStyle {
	st := tl.elems[n]
	if st == nil || len(st.anims) == 0 || len(st.props) == 0 || st.animated == nil {
		return base
	}
	out := base.CloneSharedRare()
	for _, p := range st.props {
		css.CopyProperty(p, st.animated, out)
	}
	return out
}

// Dirty returns the elements whose animated values changed in the last
// Update: their cached styles (and those of their descendants, which
// inherit from them) must be recomputed. Valid until the next Update.
func (tl *Timeline) Dirty() []*dom.Node {
	if tl == nil {
		return nil
	}
	return tl.dirty
}

// Apply is the style change hook (style.Resolver.Override): base is the
// freshly computed, un-animated style of n. It starts transitions for the
// transitioned properties whose value changed since the previous base
// style, matches animation-name to running animations, and returns base
// with the current animated values applied (base itself when n is not
// animated). New transitions and animations start at the next Update.
func (tl *Timeline) Apply(n *dom.Node, base *css.ComputedStyle) *css.ComputedStyle {
	if tl == nil || base == nil || n == nil || n.Type != dom.ElementNode {
		return base
	}
	if out, ok := tl.applyScript(n, base); ok {
		return out // script effects on top of this Apply (script.go)
	}
	if tl.suspended {
		return tl.suspendedStyle(n, base)
	}
	if tl.elems == nil {
		tl.elems = map[*dom.Node]*elemState{}
	}
	if tl.prev == nil {
		tl.prev = map[*dom.Node]*css.ComputedStyle{}
	}
	st := tl.elems[n]
	if st != nil && base == st.animated {
		return base // already applied (a caller passed the hook's result)
	}
	prev := tl.prev[n]
	if prev == base {
		return tl.overlay(st, base)
	}
	// an element inside a display: none subtree runs no animations
	// either: Chromium computes no style for it (a getComputedStyle or
	// getAnimations there starts none). Only elements that name
	// animations walk their ancestors.
	noneAnc := base.Display != css.DisplayNone && hasAnimationNames(base) && tl.inNoneSubtree(n)
	if base.Display == css.DisplayNone || noneAnc {
		// display: none cancels the element's animations and transitions,
		// and leaves no before-change style (showing it again starts no
		// transition)
		delete(tl.prev, n)
		if st != nil {
			tl.cancel(n, st)
			tl.drop(n, st)
		}
		return base
	}
	tl.prev[n] = base
	needs := st != nil || hasAnimationNames(base)
	trans := prev != nil && hasTransitions(base)
	if !needs && !trans {
		return base
	}
	fresh := st == nil
	if fresh {
		if len(tl.elems) >= maxElements {
			return base
		}
		st = &elemState{}
	}
	st.base = base
	sig, sigOK := st.sig()
	if prev != nil && (trans || len(st.trans) > 0) {
		tl.startTransitions(n, st, prev, base)
	}
	tl.syncAnimations(n, st, base)
	if sigOK && !fresh && st.animated != nil && st.composedBase != nil && st.composedAt == tl.now {
		// the element was restyled because its animated values moved
		// (Update composed them at this time): an equal base style with
		// unchanged animations and transitions composes to the same
		// values, already in st.animated
		if s2, ok := st.sig(); ok && s2 == sig && css.DiffStyles(st.composedBase, base) == 0 {
			tl.running = tl.running || st.live
			return st.animated
		}
	}
	if len(st.anims) == 0 && len(st.trans) == 0 && len(st.props) == 0 {
		if !fresh {
			tl.drop(n, st)
		}
		return base
	}
	if fresh {
		tl.elems[n] = st
	}
	tl.compose(n, st)
	if len(st.anims) == 0 && len(st.trans) == 0 && len(st.props) == 0 {
		tl.drop(n, st)
		return base
	}
	if (st.live || st.pending()) && !st.inOrder {
		st.inOrder = true
		tl.order = append(tl.order, orderEntry{n, st})
	}
	return tl.overlay(st, base)
}

// overlay returns the animated style of n for base.
func (tl *Timeline) overlay(st *elemState, base *css.ComputedStyle) *css.ComputedStyle {
	if st == nil || len(st.props) == 0 || st.animated == nil {
		return base
	}
	if st.base == base {
		return st.animated
	}
	out := base.CloneSharedRare()
	for _, p := range st.props {
		css.CopyProperty(p, st.animated, out)
	}
	return out
}

// Style returns the animated style of n given its base style (an alias of
// Apply for callers that prefer a lookup).
func (tl *Timeline) Style(n *dom.Node, base *css.ComputedStyle) *css.ComputedStyle {
	return tl.Apply(n, base)
}

// Animated reports whether n currently has animated values.
func (tl *Timeline) Animated(n *dom.Node) bool {
	if tl == nil {
		return false
	}
	st := tl.elems[n]
	return st != nil && len(st.props) > 0
}

// Forget is called when n is removed from the document: its animations
// and transitions are cancelled and its before-change style is dropped
// (a re-inserted element starts without transitions).
func (tl *Timeline) Forget(n *dom.Node) {
	if tl == nil || n == nil {
		return
	}
	delete(tl.prev, n)
	if st := tl.elems[n]; st != nil {
		tl.cancel(n, st)
		tl.drop(n, st)
	}
}

// Update advances the timeline to now (the document timeline time, e.g.
// time since navigation start): it resolves the start times of the
// animations and transitions created since the last Update, fires
// events, cancels the animations of elements that were removed or are in
// a display: none subtree, and recomputes the animated values. Only
// elements with animations or transitions are visited. It reports whether
// any animated value changed; Dirty lists the elements whose cached
// styles must then be dropped before the next layout and paint.
func (tl *Timeline) Update(doc *dom.Document, r *style.Resolver, now time.Duration) (changed bool) {
	if tl == nil || doc == nil || r == nil {
		return false
	}
	if tl.elems == nil {
		tl.elems = map[*dom.Node]*elemState{}
	}
	if tl.prev == nil {
		tl.prev = map[*dom.Node]*css.ComputedStyle{}
	}
	tl.res = r
	if now < tl.now {
		now = tl.now // the timeline never goes backwards
	}
	tl.now = now
	tl.running = false
	tl.dirty = tl.dirty[:0]
	tl.prune()
	if doc.Version != tl.sweepVer {
		// settled elements (finished or paused animations) are not visited
		// per frame; drop those that left the document
		tl.sweepVer = doc.Version
		for n, st := range tl.elems {
			if !st.inOrder && (n.OwnerDocument != doc || !n.IsConnected()) {
				tl.cancel(n, st)
				tl.drop(n, st)
			}
		}
	}

	// iterate over a snapshot: style lookups below may run Apply, which
	// adds and drops elements
	work := append(tl.scratch[:0], tl.order...)
	for _, e := range work {
		n, st := e.n, e.st
		if tl.elems[n] != st {
			continue
		}
		if n.OwnerDocument != doc || !n.IsConnected() || tl.hidden(n, st) {
			had := len(st.props) > 0
			if tl.elems[n] == st {
				tl.cancel(n, st)
				tl.drop(n, st)
			}
			if had && n.IsConnected() {
				tl.dirty = append(tl.dirty, n)
			}
			continue
		}
		if tl.elems[n] != st {
			continue // replaced while computing ancestor styles
		}
		for _, a := range st.anims {
			tl.resolveAnimation(a)
		}
		for _, t := range st.trans {
			if t.pending {
				t.pending, t.start = false, now
			}
		}
		if tl.compose(n, st) {
			tl.dirty = append(tl.dirty, n)
		}
		if len(st.anims) == 0 && len(st.trans) == 0 && len(st.props) == 0 {
			tl.drop(n, st)
		} else if !st.live && !st.pending() {
			st.inOrder = false // settled: no per-frame work until restyled
		}
	}
	for i := range work {
		work[i] = orderEntry{}
	}
	tl.scratch = work[:0]
	// compact the order list
	keep := tl.order[:0]
	for _, e := range tl.order {
		if tl.elems[e.n] == e.st && e.st.inOrder {
			keep = append(keep, e)
		}
	}
	for i := len(keep); i < len(tl.order); i++ {
		tl.order[i] = orderEntry{}
	}
	tl.order = keep
	return len(tl.dirty) > 0
}

// resolveAnimation applies the pending start time and play-state change of
// a at the current time.
func (tl *Timeline) resolveAnimation(a *animation) {
	if a.pending {
		a.pending, a.start = false, tl.now
		a.offset = 0
		if a.playPending && a.wantPaused {
			a.paused, a.pausedAt = true, 0
		}
		a.playPending = false
		return
	}
	if !a.playPending {
		return
	}
	a.playPending = false
	el := a.rawElapsed(tl.now)
	switch {
	case a.wantPaused && !a.paused:
		a.paused, a.pausedAt = true, el
	case !a.wantPaused && a.paused:
		a.paused = false
		a.offset += el - a.pausedAt
	}
}

// hidden reports whether n or a flat-tree ancestor is display: none.
func (tl *Timeline) hidden(n *dom.Node, st *elemState) bool {
	if st.base != nil && st.base.Display == css.DisplayNone {
		return true
	}
	return tl.inNoneSubtree(n)
}

// inNoneSubtree reports whether a flat-tree ancestor of n is display:
// none (or has no style).
func (tl *Timeline) inNoneSubtree(n *dom.Node) bool {
	if tl.res == nil {
		return false
	}
	depth := 0
	for p := n.StyleParent(); p != nil && p.Type == dom.ElementNode && depth < maxDepth; p = p.StyleParent() {
		depth++
		if cs := tl.res.Style(p); cs == nil || cs.Display == css.DisplayNone {
			return true
		}
	}
	return false
}

// prune drops the before-change styles of elements that left the document
// (amortized: when the map doubled since the last prune).
func (tl *Timeline) prune() {
	if len(tl.prev) <= tl.pruneAt {
		return
	}
	for n := range tl.prev {
		if !n.IsConnected() {
			delete(tl.prev, n)
		}
	}
	tl.pruneAt = 2*len(tl.prev) + 4096
}

// cancel fires the cancel events of n's running animations and transitions.
func (tl *Timeline) cancel(n *dom.Node, st *elemState) {
	for _, a := range st.anims {
		if a.ph == phaseActive && !a.pending {
			tl.emit(AnimationCancel, n, a.name, a.elapsedActive(tl.now))
		}
	}
	for _, t := range st.trans {
		if t.ph != phaseDone && !t.pending {
			tl.emit(TransitionCancel, n, t.prop, t.elapsed(tl.now))
		}
	}
	st.anims, st.trans = nil, nil
}

func (tl *Timeline) drop(n *dom.Node, st *elemState) {
	if tl.elems[n] == st {
		delete(tl.elems, n)
	}
}

func (tl *Timeline) emit(typ string, n *dom.Node, name string, elapsed float64) {
	if tl.OnEvent == nil {
		return
	}
	if !(elapsed >= 0) || math.IsInf(elapsed, 0) {
		elapsed = 0
	}
	tl.OnEvent(Event{Type: typ, Target: n, Name: name, ElapsedTime: elapsed})
}

// hasAnimationNames reports whether cs names at least one animation.
func hasAnimationNames(cs *css.ComputedStyle) bool {
	for _, n := range cs.AnimationName {
		if n != "" && n != "none" {
			return true
		}
	}
	return false
}

// hasTransitions reports whether cs declares a transition with a positive
// combined duration.
func hasTransitions(cs *css.ComputedStyle) bool {
	if len(cs.TransitionProperty) == 0 {
		return false
	}
	for i := range cs.TransitionProperty {
		if cs.TransitionProperty[i] == "none" {
			continue
		}
		d := at(cs.TransitionDuration, i)
		dl := at(cs.TransitionDelay, i)
		if d+dl > 0 || d > 0 {
			return true
		}
	}
	return false
}

func at(l []float64, i int) float64 {
	if len(l) == 0 {
		return 0
	}
	v := l[i%len(l)]
	if math.IsNaN(v) {
		return 0
	}
	return v
}

func atTF(l []css.TimingFunction, i int) css.TimingFunction {
	if len(l) == 0 {
		return css.Ease
	}
	return l[i%len(l)]
}

// compose recomputes the effect of n (animations in animation-name order,
// then transitions) on its base style at the current time and reports
// whether the animated values changed.
func (tl *Timeline) compose(n *dom.Node, st *elemState) bool {
	base := st.base
	oldProps, oldAnimated := st.props, st.animated
	if base == nil || len(st.anims) == 0 && len(st.trans) == 0 {
		st.props, st.animated, st.inher, st.live = nil, nil, false, false
		return len(oldProps) > 0
	}
	out := base.CloneSharedRare()
	var props []string
	var seen map[string]bool
	add := func(p string) {
		if seen == nil && len(props) >= 16 {
			seen = make(map[string]bool, 2*len(props))
			for _, q := range props {
				seen[q] = true
			}
		}
		if seen != nil {
			if seen[p] {
				return
			}
			seen[p] = true
		} else {
			for _, q := range props {
				if q == p {
					return
				}
			}
		}
		props = append(props, p)
	}
	var parent *css.ComputedStyle
	parentDone := false
	parentStyle := func() *css.ComputedStyle {
		if !parentDone {
			parentDone = true
			if p := n.StyleParent(); p != nil && p.Type == dom.ElementNode && tl.res != nil {
				parent = tl.res.Style(p)
			}
		}
		return parent
	}
	wasRunning := tl.running
	tl.running = false
	for _, a := range st.anims {
		tl.sampleAnimation(n, a, base, parentStyle, out, add)
	}
	keep := st.trans[:0]
	for _, t := range st.trans {
		if tl.sampleTransition(n, t, out) {
			add(t.prop)
		}
		if t.ph != phaseDone {
			keep = append(keep, t)
		}
	}
	for i := len(keep); i < len(st.trans); i++ {
		st.trans[i] = nil
	}
	st.trans = keep
	st.live = tl.running
	tl.running = wasRunning || st.live
	st.composedBase, st.composedAt = base, tl.now
	st.inher = false
	if len(props) == 0 {
		st.props, st.animated = nil, nil
	} else {
		st.props, st.animated = props, out
		for _, p := range props {
			if css.IsInherited(p) {
				st.inher = true
				break
			}
		}
	}
	if len(props) == 0 && len(oldProps) == 0 {
		return false
	}
	return !sameEffect(oldProps, oldAnimated, props, out)
}

func sameEffect(p1 []string, s1 *css.ComputedStyle, p2 []string, s2 *css.ComputedStyle) bool {
	if len(p1) != len(p2) {
		return false
	}
	for i := range p1 {
		if p1[i] != p2[i] {
			return false
		}
	}
	for _, p := range p1 {
		if !quickSame(p, s1, s2) {
			return false
		}
	}
	return true
}

// ancestorAnimatesInherited reports whether a flat-tree ancestor of n
// animates an inherited property.
func (tl *Timeline) ancestorAnimatesInherited(n *dom.Node) bool {
	depth := 0
	for p := n.StyleParent(); p != nil && depth < maxDepth; p = p.StyleParent() {
		depth++
		if st := tl.elems[p]; st != nil && st.inher {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// transitions

// expandProps returns the longhands named by a transition-property entry
// (discrete: transition-behavior is allow-discrete, so "all" covers the
// discretely animatable longhands too).
// lists reports whether transition-property entry name (expanded to
// props) lists p.
func (tl *Timeline) lists(name string, discrete bool, props []string, p string) bool {
	if name == "all" || strings.EqualFold(name, "all") {
		set := &tl.allSet
		if discrete {
			set = &tl.allDiscSet
		}
		if *set == nil {
			*set = make(map[string]bool, len(props))
			for _, q := range props {
				(*set)[q] = true
			}
		}
		return (*set)[p]
	}
	for _, q := range props {
		if q == p {
			return true
		}
	}
	return false
}

func (tl *Timeline) expandProps(name string, discrete bool) []string {
	if name == "all" || strings.EqualFold(name, "all") {
		if discrete {
			if tl.allDisc == nil {
				tl.allDisc = css.TransitionableProperties()
				if len(tl.allDisc) > maxAllProperties {
					tl.allDisc = tl.allDisc[:maxAllProperties]
				}
			}
			return tl.allDisc
		}
		if tl.allProp == nil {
			tl.allProp = css.AnimatableProperties()
			if len(tl.allProp) > maxAllProperties {
				tl.allProp = tl.allProp[:maxAllProperties]
			}
		}
		return tl.allProp
	}
	name = strings.ToLower(name)
	if css.IsShorthand(name) {
		var out []string
		for _, l := range css.Longhands(name) {
			if css.IsShorthand(l) {
				out = append(out, css.Longhands(l)...)
			} else {
				out = append(out, l)
			}
		}
		return out
	}
	if !css.IsKnownProperty(name) || strings.HasPrefix(name, "--") {
		return nil
	}
	return []string{name}
}

func (tl *Timeline) findTrans(st *elemState, prop string) *transition {
	for _, t := range st.trans {
		if t.prop == prop && t.ph != phaseDone {
			return t
		}
	}
	return nil
}

// transitionChange reports whether a property listed in base's
// transition-property changed value between prev and base (typed
// comparisons of only those properties).
func (tl *Timeline) transitionChange(prev, base *css.ComputedStyle) bool {
	for i, name := range base.TransitionProperty {
		if name == "none" {
			continue
		}
		for _, p := range tl.expandProps(name, allowDiscrete(base, i)) {
			if !sameValue(p, prev, base) {
				return true
			}
		}
	}
	return false
}

// allowDiscrete reports whether the i-th transition of cs has
// transition-behavior: allow-discrete.
func allowDiscrete(cs *css.ComputedStyle, i int) bool {
	l := cs.TransitionBehavior
	return len(l) > 0 && l[i%len(l)] == css.TransitionBehaviorAllowDiscrete
}

func (tl *Timeline) startTransitions(n *dom.Node, st *elemState, prev, base *css.ComputedStyle) {
	if len(st.trans) == 0 && !tl.transitionChange(prev, base) {
		return
	}
	// the transitionable properties of the after-change style
	type spec struct {
		delay, dur float64
		tf         css.TimingFunction
		discrete   bool
	}
	var specs map[string]spec
	var order []string
	var one spec // the spec of every property when a single entry lists them
	single := len(base.TransitionProperty) == 1 && base.TransitionProperty[0] != "none"
	if single {
		// the common case (transition: all, or one property): no map
		one = spec{delay: at(base.TransitionDelay, 0), dur: math.Max(0, at(base.TransitionDuration, 0)), tf: atTF(base.TransitionTimingFunction, 0)}
		one.discrete = allowDiscrete(base, 0)
		order = tl.expandProps(base.TransitionProperty[0], one.discrete)
	} else {
		specs = map[string]spec{}
		for i, name := range base.TransitionProperty {
			if name == "none" {
				continue
			}
			s := spec{delay: at(base.TransitionDelay, i), dur: math.Max(0, at(base.TransitionDuration, i)), tf: atTF(base.TransitionTimingFunction, i)}
			s.discrete = allowDiscrete(base, i)
			for _, p := range tl.expandProps(name, s.discrete) {
				if _, ok := specs[p]; !ok {
					order = append(order, p)
				}
				specs[p] = s // later entries win
			}
		}
	}
	listed := func(p string) bool {
		if !single {
			_, ok := specs[p]
			return ok
		}
		return tl.lists(base.TransitionProperty[0], one.discrete, order, p)
	}
	// running transitions of properties no longer listed are cancelled
	for _, t := range st.trans {
		if !listed(t.prop) && t.ph != phaseDone {
			if !t.pending {
				tl.emit(TransitionCancel, n, t.prop, t.elapsed(tl.now))
			}
			t.ph = phaseDone
		}
	}
	inherChecked, inherAni := false, false
	for _, p := range order {
		s := one
		if !single {
			s = specs[p]
		}
		running := tl.findTrans(st, p)
		if running == nil && sameValue(p, prev, base) {
			continue // nothing changed, nothing running
		}
		if css.IsNotAnimatable(p) {
			continue
		}
		if running == nil && tl.scriptAnimates(n, p, base) {
			// a script animation covers both the before- and after-change
			// value: the change starts no transition (as in browsers)
			continue
		}
		if css.IsInherited(p) {
			if !inherChecked {
				inherChecked, inherAni = true, tl.ancestorAnimatesInherited(n)
			}
			if inherAni {
				continue // the change comes from an ancestor's animation
			}
		}
		var before *css.ComputedStyle
		if running != nil && st.animated != nil {
			before = st.animated // current value of the running transition
		} else {
			before = prev
		}
		if running != nil {
			if sameValue(p, running.to, base) {
				continue // already heading there
			}
			if s.dur+s.delay <= 0 || sameValue(p, before, base) {
				if !running.pending {
					tl.emit(TransitionCancel, n, p, running.elapsed(tl.now))
				}
				running.ph = phaseDone
				continue
			}
		}
		if s.dur+s.delay <= 0 || s.dur <= 0 && s.delay <= 0 || sameValue(p, before, base) {
			continue
		}
		if !s.discrete && !css.Interpolable(p, before, base) {
			// not transitionable (CSS Transitions 2 §3): the value changes
			// at once; a running transition to another value is cancelled
			if running != nil {
				if !running.pending {
					tl.emit(TransitionCancel, n, p, running.elapsed(tl.now))
				}
				running.ph = phaseDone
			}
			continue
		}
		if len(st.trans) >= maxTransPerElem {
			break
		}
		t := &transition{prop: p, from: before, to: base, start: tl.now, pending: true, delay: s.delay, dur: s.dur, tf: s.tf, revStart: before, revFactor: 1}
		if running != nil {
			// reversing a running transition shortens it (§3.1)
			if running.revStart != nil && sameValue(p, running.revStart, base) {
				portion := running.outputProgress(tl.now)
				f := math.Abs(portion*running.revFactor + (1 - running.revFactor))
				f = math.Min(1, math.Max(0, f))
				t.revFactor = f
				t.revStart = running.to
				t.dur *= f
				if t.delay < 0 {
					t.delay *= f
				}
			}
			if !running.pending {
				tl.emit(TransitionCancel, n, p, running.elapsed(tl.now))
			}
			running.ph = phaseDone
		}
		st.trans = append(st.trans, t)
		tl.emit(TransitionRun, n, p, 0)
	}
}

// local is the time since the end of the delay at now (a pending
// transition is at its start).
func (t *transition) local(now time.Duration) float64 {
	if t.pending {
		return -t.delay
	}
	return (now - t.start).Seconds() - t.delay
}

func (t *transition) elapsed(now time.Duration) float64 {
	return math.Min(math.Max(t.local(now), 0), t.dur)
}

// outputProgress is the eased progress at now.
func (t *transition) outputProgress(now time.Duration) float64 {
	if t.dur <= 0 {
		return 1
	}
	x := t.local(now) / t.dur
	x = math.Min(1, math.Max(0, x))
	return t.tf.Eval(x)
}

// eased returns the eased progress tf(x), rounded to 1e-6: timing
// functions serialized with 6 decimals (inline styles set through the
// CSSOM are re-parsed from their serialization) carry errors of ~1e-7
// that would otherwise flip rounded results (integers, 8-bit colors,
// snapped widths) at exact halves.
func eased(tf css.TimingFunction, x float64) float64 {
	y := tf.Eval(x)
	if math.IsNaN(y) || math.IsInf(y, 0) || math.Abs(y) > 1e9 {
		return y
	}
	return math.Round(y*1e6) / 1e6
}

// sampleTransition writes the transition's value into out and reports
// whether it contributes this frame. Pending transitions are sampled at
// their start without phase changes (their events come with the next
// Update).
func (tl *Timeline) sampleTransition(n *dom.Node, t *transition, out *css.ComputedStyle) bool {
	if t.ph == phaseDone {
		return false
	}
	local := t.local(tl.now)
	if local < 0 {
		// delay phase: the start value applies
		css.InterpolateProperty(t.prop, t.from, t.to, out, 0)
		tl.running = true
		return true
	}
	if t.pending {
		css.InterpolateProperty(t.prop, t.from, t.to, out, eased(t.tf, math.Min(1, local/math.Max(t.dur, 1e-9))))
		tl.running = true
		return true
	}
	if t.ph == phaseIdle {
		t.ph = phaseActive
		tl.emit(TransitionStart, n, t.prop, math.Max(0, -t.delay))
	}
	if local >= t.dur {
		t.ph = phaseDone
		tl.emit(TransitionEnd, n, t.prop, t.dur)
		return false
	}
	css.InterpolateProperty(t.prop, t.from, t.to, out, eased(t.tf, local/t.dur))
	tl.running = true
	return true
}

// ---------------------------------------------------------------------------
// animations

func (tl *Timeline) syncAnimations(n *dom.Node, st *elemState, base *css.ComputedStyle) {
	names := base.AnimationName
	old := st.anims
	if len(old) == 0 && !hasAnimationNames(base) {
		return
	}
	r := tl.res
	used := make([]bool, len(old))
	var next []*animation
	for i, name := range names {
		if i >= maxAnimsPerElem {
			break
		}
		if name == "" || name == "none" {
			continue
		}
		var a *animation
		for j, o := range old {
			if !used[j] && o.name == name {
				used[j] = true
				a = o
				break
			}
		}
		if r == nil {
			if a != nil {
				next = append(next, a)
			}
			continue
		}
		if a == nil {
			rule := r.Engine.Keyframes(name)
			if rule == nil {
				continue
			}
			a = &animation{name: name, rule: rule, start: tl.now, pending: true}
		} else if rule := r.Engine.Keyframes(name); rule != nil && rule != a.rule {
			a.rule, a.kfBase = rule, nil // @keyframes changed
		}
		a.dur = math.Max(0, at(base.AnimationDuration, i))
		a.delay = at(base.AnimationDelay, i)
		a.iters = 1
		if len(base.AnimationIterationCount) > 0 {
			a.iters = base.AnimationIterationCount[i%len(base.AnimationIterationCount)]
			if !(a.iters >= 0) {
				a.iters = 1
			}
		}
		if len(base.AnimationDirection) > 0 {
			a.dir = base.AnimationDirection[i%len(base.AnimationDirection)]
		}
		if len(base.AnimationFillMode) > 0 {
			a.fill = base.AnimationFillMode[i%len(base.AnimationFillMode)]
		}
		a.tf = atTF(base.AnimationTimingFunction, i)
		a.comp = css.CompositeReplace
		if l := base.AnimationComposition; len(l) > 0 {
			a.comp = l[i%len(l)]
		}
		paused := false
		if len(base.AnimationPlayState) > 0 {
			paused = base.AnimationPlayState[i%len(base.AnimationPlayState)] == css.AnimationPlayStatePaused
		}
		if paused != a.paused || a.playPending {
			a.playPending, a.wantPaused = true, paused
		}
		next = append(next, a)
	}
	for j, o := range old {
		if !used[j] && o.ph == phaseActive && !o.pending {
			tl.emit(AnimationCancel, n, o.name, o.elapsedActive(tl.now))
		}
	}
	st.anims = next
}

// rawElapsed is the time since the animation was created, without pauses.
func (a *animation) rawElapsed(now time.Duration) float64 {
	if a.pending {
		return 0
	}
	return (now - a.start).Seconds() - a.offset
}

func (a *animation) elapsed(now time.Duration) float64 {
	if a.paused {
		return a.pausedAt
	}
	return a.rawElapsed(now)
}

func (a *animation) activeDuration() float64 {
	if a.iters == 0 || a.dur == 0 {
		return 0
	}
	if math.IsInf(a.iters, 1) {
		return math.Inf(1)
	}
	return a.dur * a.iters
}

// elapsedActive is the elapsed time in the active phase (event elapsedTime).
func (a *animation) elapsedActive(now time.Duration) float64 {
	return math.Min(math.Max(a.elapsed(now)-a.delay, 0), a.activeDuration())
}

// sampleAnimation fires the animation's events and writes its values into
// out. add records each animated longhand. A pending animation is sampled
// at its start without phase changes or events.
func (tl *Timeline) sampleAnimation(n *dom.Node, a *animation, base *css.ComputedStyle, parent func() *css.ComputedStyle, out *css.ComputedStyle, add func(string)) {
	local := a.elapsed(tl.now) - a.delay
	ad := a.activeDuration()
	ev := !a.pending
	var iter int
	var p float64
	apply := false
	switch {
	case local < 0:
		if a.fill == css.AnimationFillModeBackwards || a.fill == css.AnimationFillModeBoth {
			apply, iter, p = true, 0, 0
		}
		if !a.paused {
			tl.running = true
		}
	case local >= ad:
		if ev {
			if a.ph != phaseActive && a.ph != phaseDone {
				tl.emit(AnimationStart, n, a.name, math.Max(0, math.Min(-a.delay, ad)))
			}
			if a.ph != phaseDone {
				a.ph = phaseDone
				tl.emit(AnimationEnd, n, a.name, ad)
			}
		} else {
			tl.running = true // the end events come with the next Update
		}
		if a.fill == css.AnimationFillModeForwards || a.fill == css.AnimationFillModeBoth {
			apply = true
			if a.dur == 0 || a.iters == 0 {
				iter, p = int(math.Max(0, math.Ceil(a.iters)-1)), 1
				if a.iters == 0 {
					iter, p = 0, 0
				}
			} else {
				it := math.Ceil(a.iters) - 1
				iter = int(math.Max(0, math.Min(it, 1e9)))
				p = a.iters - float64(iter)
				if p == 0 {
					p = 1
				}
			}
		}
	default:
		f := math.Min(math.Floor(local/a.dur), 1e9)
		iter = int(f)
		p = local/a.dur - f
		if ev {
			if a.ph == phaseIdle {
				a.ph = phaseActive
				tl.emit(AnimationStart, n, a.name, math.Max(0, -a.delay))
				a.lastIter = iter
			}
			if a.ph == phaseDone {
				// restarted by a style change that moved it back (e.g. a
				// longer duration); treat as active again without new events
				a.ph = phaseActive
			}
			if iter > a.lastIter {
				a.lastIter = iter
				tl.emit(AnimationIteration, n, a.name, float64(iter)*a.dur)
			}
		}
		apply = true
		if !a.paused {
			tl.running = true
		}
	}
	if !apply {
		return
	}
	// directed progress
	rev := false
	switch a.dir {
	case css.AnimationDirectionReverse:
		rev = true
	case css.AnimationDirectionAlternate:
		rev = iter%2 == 1
	case css.AnimationDirectionAlternateReverse:
		rev = iter%2 == 0
	}
	if rev {
		p = 1 - p
	}
	tl.applyKeyframes(a, base, parent, p, out, add)
}

// applyKeyframes interpolates every property of a's keyframes at directed
// progress p into out.
func (tl *Timeline) applyKeyframes(a *animation, base *css.ComputedStyle, parent func() *css.ComputedStyle, p float64, out *css.ComputedStyle, add func(string)) {
	if a.rule == nil || tl.res == nil {
		return
	}
	if a.kfStyles == nil || a.kfBase != base && !a.kfReusable(tl.res.Engine, base, parent) {
		a.kfList = a.rule.Sorted()
		if len(a.kfList) > maxKeyframes {
			a.kfList = a.kfList[:maxKeyframes]
		}
		a.kfStyles = make([]*css.ComputedStyle, len(a.kfList))
		par := parent()
		for i, e := range a.kfList {
			a.kfStyles[i] = tl.res.Engine.ApplyKeyframe(base, par, e.Keyframe)
		}
		a.kfParent, a.kfIdx, a.kfURL = par, tl.res.Engine.IndexGeneration(), tl.res.Engine.BaseURL
	}
	a.kfBase = base
	type stop struct {
		off float64
		cs  *css.ComputedStyle
		kf  *css.Keyframe
	}
	// properties and their keyframes
	props := map[string][]stop{}
	var order []string
	for i, e := range a.kfList {
		for _, name := range e.Keyframe.Properties() {
			if strings.HasPrefix(name, "animation") || strings.HasPrefix(name, "transition") || strings.HasPrefix(name, "--") {
				continue
			}
			if ph := css.LogicalToPhysical(name, base.WritingMode, base.Direction); ph != "" {
				name = ph
			}
			if _, ok := props[name]; !ok {
				order = append(order, name)
			}
			props[name] = append(props[name], stop{e.Offset, a.kfStyles[i], e.Keyframe})
		}
	}
	for _, name := range order {
		stops := props[name]
		// implicit keyframes hold the underlying value: out, where the
		// lower animations of the stack already wrote theirs
		if stops[0].off > 0 {
			stops = append([]stop{{0, out, nil}}, stops...)
		}
		if stops[len(stops)-1].off < 1 {
			stops = append(stops, stop{1, out, nil})
		}
		// the segment containing p
		i := 0
		for i+1 < len(stops)-1 && p >= stops[i+1].off {
			i++
		}
		s0, s1 := stops[i], stops[i+1]
		if p >= 1 {
			// end of the animation: the last keyframe at offset 1
			s0, s1 = stops[len(stops)-2], stops[len(stops)-1]
		}
		var local float64
		if s1.off > s0.off {
			local = (p - s0.off) / (s1.off - s0.off)
		} else {
			local = 1
		}
		local = math.Min(1, math.Max(0, local))
		tf := a.tf
		if s0.kf != nil {
			if k, ok := s0.kf.TimingFunction(); ok {
				tf = k
			}
		}
		c0, c1 := a.composite(name, s0.cs, s0.kf, out), a.composite(name, s1.cs, s1.kf, out)
		css.InterpolateProperty(name, c0, c1, out, eased(tf, local))
		add(name)
	}
}

// kfReusable reports whether the keyframe styles computed for a.kfBase
// are those base would give: base and the parent style are equal to the
// ones they were computed from (a new base pointer is the rule on every
// frame: the element is restyled because its animated values moved) and
// neither the style sheets nor the media environment changed.
func (a *animation) kfReusable(e *css.Engine, base *css.ComputedStyle, parent func() *css.ComputedStyle) bool {
	if a.kfBase == nil || a.kfIdx != e.IndexGeneration() || a.kfURL != e.BaseURL || css.DiffStyles(a.kfBase, base) != 0 {
		return false
	}
	p := parent()
	return p == a.kfParent || p != nil && a.kfParent != nil && css.DiffStyles(a.kfParent, p) == 0
}

// composite returns the keyframe value cs of property name composited onto
// the underlying value per the keyframe's (or the animation's)
// animation-composition; cs itself for replace and implicit keyframes.
func (a *animation) composite(name string, cs *css.ComputedStyle, kf *css.Keyframe, under *css.ComputedStyle) *css.ComputedStyle {
	if kf == nil || cs == under {
		return cs
	}
	op := a.comp
	if k, ok := kf.Composition(); ok {
		op = k
	}
	if op == css.CompositeReplace {
		return cs
	}
	out := cs.CloneSharedRare()
	css.CompositeProperty(name, under, cs, out, op)
	return out
}
