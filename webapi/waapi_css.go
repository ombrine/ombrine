package webapi

import (
	"math"
	"sort"
	"strings"
	"time"

	"browser/anim"
	"browser/css"
	"browser/dom"
)

// CSSAnimation and CSSTransition objects: Animation objects reflecting the
// CSS animations and transitions that the document's anim.Timeline runs.
// They are created on demand by getAnimations and keep their identity
// while the animation runs. Their timing is read from the timeline; the
// playback control methods do not affect CSS animations (see TODO.md).

type cssLink struct {
	key    any
	target *dom.Node
	info   anim.CSSAnimationInfo
	gone   bool
}

// animClock converts a timeline time (ms) to the anim.Timeline clock.
func (st *waState) animClock(t float64) time.Duration {
	d := (t - st.offset) * float64(time.Millisecond)
	if math.IsNaN(d) || d < 0 {
		return 0
	}
	if d > float64(math.MaxInt64/2) {
		d = float64(math.MaxInt64 / 2)
	}
	return time.Duration(d)
}

// cssTimeline returns the anim.Timeline (nil without the host extension)
// and makes sure the clock offset is known.
func (st *waState) cssTimeline() *anim.Timeline {
	_, tl, now := st.host()
	if tl == nil {
		return nil
	}
	if !st.haveOffset {
		st.offset = st.w.nowMS() - float64(now)/float64(time.Millisecond)
		st.haveOffset = true
	}
	return tl
}

// syncCSS brings the CSS animation objects of the elements selected by
// within (nil: all) up to date. Styles of those elements are computed
// first, so animations created by pending style changes exist.
func (st *waState) syncCSS(root *dom.Node, subtree bool) []*waAnimation {
	tl := st.cssTimeline()
	if tl == nil {
		return nil
	}
	r := st.w.host.Resolver()
	if r != nil && root != nil {
		if subtree {
			count := 0
			root.Walk(func(n *dom.Node) bool {
				if count > 200000 {
					return false
				}
				count++
				if n.Type == dom.ElementNode {
					r.Style(n)
				}
				return true
			})
		} else if root.Type == dom.ElementNode {
			r.Style(root)
		}
	}
	now := st.animClock(st.timeNow())
	var nodes []*dom.Node
	if root != nil && !subtree {
		nodes = []*dom.Node{root}
	} else {
		for _, n := range tl.CSSAnimatedElements() {
			if root == nil || root.Contains(n) {
				nodes = append(nodes, n)
			}
		}
	}
	seen := map[any]bool{}
	var out []*waAnimation
	for _, n := range nodes {
		if !n.IsConnected() {
			continue
		}
		for _, info := range tl.CSSAnimations(n, now) {
			a := st.css[info.Key]
			if a == nil {
				if len(st.css) >= waMaxTracked {
					continue
				}
				a = st.newCSSAnimation(n, info)
				st.css[info.Key] = a
			}
			a.css.info = info
			a.css.target = n
			a.effect.cssUpdate(info)
			seen[info.Key] = true
			out = append(out, a)
		}
	}
	for k, a := range st.css {
		if !seen[k] && (root == nil || root.Type == dom.DocumentNode || a.css.target == root || subtree && root.Contains(a.css.target)) {
			st.cssGone(a)
		}
	}
	for _, a := range out {
		a.cssSettle()
	}
	return out
}

func (st *waState) newCSSAnimation(n *dom.Node, info anim.CSSAnimationInfo) *waAnimation {
	cls := "CSSAnimation"
	if info.Transition {
		cls = "CSSTransition"
	}
	obj := st.w.rt.NewHostObject(st.w.classes[cls].JS, nil)
	a := st.newAnimation(obj)
	a.css = &cssLink{key: info.Key, target: n, info: info}
	a.timeline = st.defaultTimeline()
	e := st.newEffect(nil)
	e.css = a.css
	e.target = n
	a.effect, e.anim = e, a
	e.cssUpdate(info)
	return a
}

// cssUpdate sets the effect's timing and keyframes from info.
func (e *waEffect) cssUpdate(info anim.CSSAnimationInfo) {
	t := defaultTiming()
	t.durationAuto = false
	t.duration = info.Duration * 1000
	t.delay = info.Delay * 1000
	t.iterations = info.Iterations
	t.direction = info.Direction
	t.fill = info.Fill
	if info.Transition {
		t.easing, t.easingText = info.Easing, info.Easing.String()
	}
	if math.IsNaN(t.duration) || t.duration < 0 {
		t.duration = 0
	}
	e.timing = t
	if e.cssRule == info.Rule && e.keyframes != nil && (!info.Transition || e.cssFrom == info.From && e.cssTo == info.To) {
		return
	}
	e.cssRule, e.cssFrom, e.cssTo = info.Rule, info.From, info.To
	e.gen++
	if info.Transition {
		idl := cssToIDL(info.Name)
		e.keyframes = []waKeyframe{
			{offset: some(0), computed: 0, easing: css.EaseLinear, easingText: "linear", composite: "auto", props: []waProp{{idl, info.Name, info.From}}},
			{offset: some(1), computed: 1, easing: css.EaseLinear, easingText: "linear", composite: "auto", props: []waProp{{idl, info.Name, info.To}}},
		}
		return
	}
	e.keyframes = nil
	if info.Rule == nil {
		return
	}
	entries := info.Rule.Sorted()
	if len(entries) > waMaxKeyframes {
		entries = entries[:waMaxKeyframes]
	}
	// implicit 0% / 100% keyframes take the base values of the animated
	// properties
	var implicit []waProp
	seenProp := map[string]bool{}
	for _, ent := range entries {
		for _, d := range ent.Keyframe.Decls {
			if !d.Important && anim.ScriptAnimatable(d.Name) && !seenProp[d.Name] && !strings.HasPrefix(d.Name, "--") {
				seenProp[d.Name] = true
				v := ""
				if info.Base != nil {
					v = info.Base.GetPropertyValue(d.Name)
				}
				implicit = append(implicit, waProp{idl: cssToIDL(d.Name), css: d.Name, value: v})
			}
		}
	}
	sort.SliceStable(implicit, func(i, j int) bool { return implicit[i].idl < implicit[j].idl })
	if len(implicit) > 0 && (len(entries) == 0 || entries[0].Offset != 0) {
		e.keyframes = append(e.keyframes, waKeyframe{offset: some(0), computed: 0, easing: info.Easing, easingText: info.Easing.String(), composite: "auto", props: implicit})
	}
	for _, ent := range entries {
		tf, ok := ent.Keyframe.TimingFunction()
		if !ok {
			tf = info.Easing
		}
		k := waKeyframe{offset: some(ent.Offset), computed: ent.Offset, easing: tf, easingText: tf.String(), composite: "auto"}
		for _, d := range ent.Keyframe.Decls {
			if d.Important || !anim.ScriptAnimatable(d.Name) {
				continue
			}
			k.props = append(k.props, waProp{idl: cssToIDL(d.Name), css: d.Name, value: d.ValueText()})
		}
		sort.SliceStable(k.props, func(i, j int) bool { return k.props[i].idl < k.props[j].idl })
		e.keyframes = append(e.keyframes, k)
	}
	if len(implicit) > 0 && (len(entries) == 0 || entries[len(entries)-1].Offset != 1) {
		e.keyframes = append(e.keyframes, waKeyframe{offset: some(1), computed: 1, easing: info.Easing, easingText: info.Easing.String(), composite: "auto", props: implicit})
	}
}

// cssSettle resolves the finished promise of a finished CSS animation.
func (a *waAnimation) cssSettle() {
	if a.playState() == "finished" && a.fin == finPending {
		a.fin = finResolved
		a.finResolve(a.value())
	}
}

// cssRefresh re-reads the animation's state from the timeline at the
// current timeline time (it is gone once the timeline no longer runs it).
func (a *waAnimation) cssRefresh() {
	l := a.css
	if l.gone {
		return
	}
	st := a.st
	tl := st.cssTimeline()
	if tl == nil || l.target == nil || !l.target.IsConnected() {
		st.cssGone(a)
		return
	}
	if r := st.w.host.Resolver(); r != nil {
		r.Style(l.target) // flush pending style changes (CSS animation getters do)
	}
	for _, info := range tl.CSSAnimations(l.target, st.animClock(st.timeNow())) {
		if info.Key == l.key {
			l.info = info
			return
		}
	}
	st.cssGone(a)
}

func (st *waState) cssGone(a *waAnimation) {
	a.css.gone = true
	if st.css[a.css.key] == a {
		delete(st.css, a.css.key)
	}
}

// cssCurrent is the current time of a CSS animation object.
func (a *waAnimation) cssCurrent() nullable {
	a.cssRefresh()
	l := a.css
	if l.gone {
		return unresolved
	}
	if l.info.Pending {
		return some(0)
	}
	return some(l.info.Elapsed * 1000)
}

func (a *waAnimation) cssStart() nullable {
	a.cssRefresh()
	l := a.css
	if l.gone || l.info.Pending || l.info.Paused {
		return unresolved
	}
	return some(float64(l.info.Start)/float64(time.Millisecond) + a.st.offset)
}

func (a *waAnimation) cssPlayState() string {
	a.cssRefresh()
	l := a.css
	if l.gone {
		return "idle"
	}
	if l.info.Paused {
		return "paused"
	}
	cur := a.cssCurrent()
	if cur.ok && cur.v >= a.effectEnd() && !l.info.Pending {
		return "finished"
	}
	return "running"
}

// sortByTree sorts animations by their targets' tree order, keeping the
// relative order of animations of the same target.
func sortByTree(l []*waAnimation, less func(a, b *waAnimation) bool) {
	sort.SliceStable(l, func(i, j int) bool {
		ni, nj := l[i].effect.target, l[j].effect.target
		if ni != nj && ni != nil && nj != nil {
			return ni.CompareDocumentPosition(nj)&dom.DocumentPositionFollowing != 0
		}
		return less(l[i], l[j])
	})
}

// getAnimations returns the relevant animations whose target is root
// (subtree: or a descendant; root a document: any), in composite order.
func (st *waState) getAnimations(root *dom.Node, subtree bool) []*waAnimation {
	var trans, anims, script []*waAnimation
	for _, a := range st.syncCSS(root, subtree) {
		if !a.relevant() {
			continue
		}
		if a.css.info.Transition {
			trans = append(trans, a)
		} else {
			anims = append(anims, a)
		}
	}
	match := func(n *dom.Node) bool {
		if n == nil || !n.IsConnected() && root.Type == dom.DocumentNode {
			return false
		}
		if subtree {
			return root.Contains(n)
		}
		return n == root
	}
	for _, a := range st.tracked {
		if a.effect != nil && match(a.effect.target) && a.relevant() {
			script = append(script, a)
		}
	}
	sortByTree(trans, func(a, b *waAnimation) bool {
		// transition generation (start time; pending ones are the newest),
		// then property name
		ia, ib := a.css.info, b.css.info
		if ia.Pending != ib.Pending {
			return ib.Pending
		}
		if !ia.Pending && ia.Start != ib.Start {
			return ia.Start < ib.Start
		}
		return cssToIDL(ia.Name) < cssToIDL(ib.Name)
	})
	sortByTree(anims, func(a, b *waAnimation) bool { return a.css.info.Index < b.css.info.Index })
	sort.SliceStable(script, func(i, j int) bool { return script[i].seq < script[j].seq })
	out := append(trans, anims...)
	return append(out, script...)
}
