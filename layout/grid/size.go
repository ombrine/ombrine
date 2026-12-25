package grid

import (
	"math"
	"sort"

	"browser/css"
	"browser/layout/fc"
)

type sizingKind uint8

const (
	kFixed sizingKind = iota
	kAuto
	kMinContent
	kMaxContent
	kFlex       // max only
	kFitContent // max only; maxV = argument
)

// track is one grid track during sizing.
type track struct {
	minK, maxK sizingKind
	minV, maxV float64
	flex       float64
	base       float64
	limit      float64 // growth limit (+Inf = infinite)
	growable   bool    // "infinitely growable" (§11.5.1)
	plan       float64 // planned increase
	touched    bool
	collapsed  bool // auto-fit track without items
}

var inf = math.Inf(1)

func breadth(l css.Length, pctBase float64) (sizingKind, float64) {
	switch l.Unit {
	case css.UnitFr:
		v := fc.Clamp(l.Value)
		if v < 0 {
			v = 0
		}
		return kFlex, v
	case css.UnitAuto:
		return kAuto, 0
	case css.UnitMinContent:
		return kMinContent, 0
	case css.UnitMaxContent:
		return kMaxContent, 0
	}
	if v, ok := fc.Length(l, pctBase); ok {
		return kFixed, math.Max(0, v)
	}
	return kAuto, 0
}

// makeTrack resolves a track sizing function. pctBase < 0 makes
// percentages behave as auto.
func makeTrack(ts css.TrackSize, pctBase float64) track {
	var t track
	switch ts.Kind {
	case css.TrackFitContent:
		t.minK = kAuto
		if v, ok := fc.Length(ts.Max, pctBase); ok {
			t.maxK, t.maxV = kFitContent, math.Max(0, v)
		} else {
			t.maxK = kMaxContent
		}
	default:
		t.minK, t.minV = breadth(ts.Min, pctBase)
		t.maxK, t.maxV = breadth(ts.Max, pctBase)
		if t.maxK == kFlex {
			t.flex = t.maxV
			t.maxV = 0
		}
		if t.minK == kFlex {
			t.minK, t.minV = kAuto, 0
		}
	}
	return t
}

func isIntrinsicMin(t *track) bool {
	return t.minK == kAuto || t.minK == kMinContent || t.minK == kMaxContent
}
func isIntrinsicMax(t *track) bool {
	return t.maxK == kAuto || t.maxK == kMinContent || t.maxK == kMaxContent || t.maxK == kFitContent
}
func isMaxContentMax(t *track) bool {
	return t.maxK == kAuto || t.maxK == kMaxContent || t.maxK == kFitContent
}

const (
	cLayout = iota
	cMinContent
	cMaxContent
)

// axItem is an item's view along the axis being sized. Sizes are outer
// (margin-box) sizes.
type axItem struct {
	s, e       int // track range
	minC, maxC float64
	minSpec    float64 // outer used min size when min-* is not auto; < 0 = auto
	autoOK     bool    // overflow allows a content-based minimum
	sugg       float64 // outer content size suggestion
	prefFixed  bool    // preferred size is a fixed length
	bpm        float64 // margins + border + padding

	flex       bool // spans a flexible track
	minimum    float64
	limMaxC    float64 // limited max-content contribution (§11.5)
	hasMaxCMin bool    // spans a track with max-content min sizing function
}

type sizer struct {
	tr          []track
	items       []axItem
	gap         float64
	constraint  int
	avail       float64 // < 0 = indefinite
	minAvail    float64
	maxAvail    float64
	nonCollapse int

	// scratch
	idx  []int
	inc  []float64
	caps []float64
	wts  []float64
}

func (s *sizer) gaps(a, b int) float64 {
	n := 0
	for i := a; i < b; i++ {
		if !s.tr[i].collapsed {
			n++
		}
	}
	if n <= 1 {
		return 0
	}
	return s.gap * float64(n-1)
}

func (s *sizer) totalGaps() float64 {
	if s.nonCollapse <= 1 {
		return 0
	}
	return s.gap * float64(s.nonCollapse-1)
}

func (s *sizer) sumBase() float64 {
	t := 0.0
	for i := range s.tr {
		t += s.tr[i].base
	}
	return t
}

// run executes the track sizing algorithm (§11.4-11.8).
func (s *sizer) run(stretch bool) {
	s.nonCollapse = 0
	for i := range s.tr {
		t := &s.tr[i]
		if t.collapsed {
			t.minK, t.maxK, t.minV, t.maxV, t.flex = kFixed, kFixed, 0, 0, 0
		} else {
			s.nonCollapse++
		}
		t.base = 0
		if t.minK == kFixed {
			t.base = t.minV
		}
		t.limit = inf
		if t.maxK == kFixed {
			t.limit = t.maxV
		}
		if t.limit < t.base {
			t.limit = t.base
		}
	}
	s.prepItems()
	s.resolveIntrinsic()
	s.maximize()
	s.expandFlex()
	if stretch {
		s.stretchAuto()
	}
	for i := range s.tr {
		s.tr[i].base = fc.Clamp(math.Max(0, s.tr[i].base))
	}
}

func (s *sizer) prepItems() {
	for k := range s.items {
		a := &s.items[k]
		a.flex = false
		a.hasMaxCMin = false
		autoMin, allFixed := false, true
		fixedSum := 0.0
		for i := a.s; i < a.e; i++ {
			t := &s.tr[i]
			if t.maxK == kFlex {
				a.flex = true
			}
			if t.minK == kAuto {
				autoMin = true
			}
			if t.minK == kMaxContent {
				a.hasMaxCMin = true
			}
			switch t.maxK {
			case kFixed:
				fixedSum += t.maxV
			default:
				allFixed = false
			}
		}
		g := s.gaps(a.s, a.e)
		switch {
		case a.prefFixed:
			a.minimum = a.minC
		case a.minSpec >= 0:
			a.minimum = a.minSpec
		case a.autoOK && autoMin && !(a.e-a.s > 1 && a.flex):
			v := a.sugg
			if allFixed {
				v = math.Min(v, fixedSum+g)
			}
			a.minimum = math.Max(v, a.bpm)
		default:
			a.minimum = a.bpm
		}
		if allFixed && !a.hasMaxCMin {
			a.limMaxC = math.Max(a.minimum, math.Min(a.maxC, fixedSum+g))
		} else {
			a.limMaxC = a.maxC
		}
	}
}

// contribMinimum is the contribution used for auto minimums. Under a
// min-/max-content constraint the spec asks for the limited min-content
// contribution, but Blink and Gecko use the minimum contribution there too:
// an item that spans a flexible track and another track (whose automatic
// minimum is zero), a scroll container or an item with min-width: 0 adds
// nothing to the container's min-content size. Following the spec would
// let a wide carousel inside `grid-template-columns: 1fr auto` blow up
// every auto track around it.
func (s *sizer) contribMinimum(a *axItem) float64 {
	return a.minimum
}

func (s *sizer) resolveIntrinsic() {
	n := len(s.tr)
	acc := make([]float64, n)
	for i := range acc {
		acc[i] = -1
	}
	var multi, flexItems []int
	for k := range s.items {
		a := &s.items[k]
		if a.e <= a.s {
			continue
		}
		if a.flex {
			flexItems = append(flexItems, k)
			continue
		}
		if a.e-a.s > 1 {
			multi = append(multi, k)
			continue
		}
		t := &s.tr[a.s]
		switch t.minK {
		case kMinContent:
			t.base = math.Max(t.base, a.minC)
		case kMaxContent:
			t.base = math.Max(t.base, a.maxC)
		case kAuto:
			t.base = math.Max(t.base, s.contribMinimum(a))
		}
		switch t.maxK {
		case kMinContent:
			acc[a.s] = math.Max(acc[a.s], a.minC)
		case kMaxContent, kAuto, kFitContent:
			acc[a.s] = math.Max(acc[a.s], a.maxC)
		}
	}
	for i := range s.tr {
		t := &s.tr[i]
		if acc[i] >= 0 {
			v := acc[i]
			if t.maxK == kFitContent {
				v = math.Min(v, t.maxV)
			}
			t.limit = v
		}
		if t.limit < t.base {
			t.limit = t.base
		}
	}

	sort.SliceStable(multi, func(x, y int) bool {
		a, b := &s.items[multi[x]], &s.items[multi[y]]
		return a.e-a.s < b.e-b.s
	})
	minOrMaxContentMin := func(t *track) bool { return t.minK == kMinContent || t.minK == kMaxContent }
	maxContentMin := func(t *track) bool { return t.minK == kMaxContent }
	if s.constraint == cMaxContent {
		maxContentMin = func(t *track) bool { return t.minK == kMaxContent || t.minK == kAuto }
	}
	minimum := func(a *axItem) float64 { return s.contribMinimum(a) }
	minContent := func(a *axItem) float64 { return a.minC }
	maxContent := func(a *axItem) float64 { return a.maxC }
	maxContentForMin := maxContent
	if s.constraint == cMaxContent {
		maxContentForMin = func(a *axItem) float64 { return a.limMaxC }
	}
	for start := 0; start < len(multi); {
		span := s.items[multi[start]].e - s.items[multi[start]].s
		end := start
		for end < len(multi) && s.items[multi[end]].e-s.items[multi[end]].s == span {
			end++
		}
		grp := multi[start:end]
		s.distribute(grp, isIntrinsicMin, minimum, false, false, isIntrinsicMax)
		s.distribute(grp, minOrMaxContentMin, minContent, false, false, isIntrinsicMax)
		s.distribute(grp, maxContentMin, maxContentForMin, false, false, isMaxContentMax)
		for i := range s.tr {
			if s.tr[i].limit < s.tr[i].base {
				s.tr[i].limit = s.tr[i].base
			}
			s.tr[i].growable = false
		}
		s.distribute(grp, isIntrinsicMax, minContent, true, false, nil)
		s.distribute(grp, isMaxContentMax, maxContent, true, false, nil)
		for i := range s.tr {
			s.tr[i].growable = false
		}
		start = end
	}
	if len(flexItems) > 0 {
		s.distribute(flexItems, isIntrinsicMin, minimum, false, true, isIntrinsicMax)
		s.distribute(flexItems, minOrMaxContentMin, minContent, false, true, isIntrinsicMax)
		// auto minimums are not treated as max-content minimums here under
		// a max-content constraint: expandFlex sizes the flexible tracks
		// from the items' max-content contributions (Blink, Gecko)
		s.distribute(flexItems, func(t *track) bool { return t.minK == kMaxContent }, maxContent, false, true, isMaxContentMax)
	}
	for i := range s.tr {
		t := &s.tr[i]
		if math.IsInf(t.limit, 1) {
			t.limit = t.base
		}
		if t.limit < t.base {
			t.limit = t.base
		}
		t.growable = false
	}
}

// distribute implements "distribute extra space" (§11.5.1) for a group of
// items. filter selects the affected tracks; beyond selects the tracks
// that receive space beyond their limits (nil = all affected tracks).
func (s *sizer) distribute(grp []int, filter func(*track) bool, contrib func(*axItem) float64, limits, flexMode bool, beyond func(*track) bool) {
	for i := range s.tr {
		s.tr[i].plan = 0
		s.tr[i].touched = false
	}
	aff := func(t *track) float64 {
		if limits && !math.IsInf(t.limit, 1) {
			return t.limit
		}
		return t.base
	}
	any := false
	for _, k := range grp {
		a := &s.items[k]
		sum := s.gaps(a.s, a.e)
		for i := a.s; i < a.e; i++ {
			sum += aff(&s.tr[i])
		}
		s.idx = s.idx[:0]
		for i := a.s; i < a.e; i++ {
			t := &s.tr[i]
			if filter(t) && (!flexMode || t.maxK == kFlex) {
				s.idx = append(s.idx, i)
			}
		}
		if len(s.idx) == 0 {
			continue
		}
		extra := contrib(a) - sum
		if !(extra > 1e-9) {
			if limits {
				// Even with zero extra space, an affected track with an
				// infinite growth limit is updated to base + 0 (§11.5.1).
				for _, i := range s.idx {
					if math.IsInf(s.tr[i].limit, 1) {
						s.tr[i].touched = true
						any = true
					}
				}
			}
			continue
		}
		m := len(s.idx)
		s.inc = resize(s.inc, m)
		s.caps = resize(s.caps, m)
		s.wts = resize(s.wts, m)
		sumFlex := 0.0
		for j, i := range s.idx {
			t := &s.tr[i]
			s.inc[j] = 0
			s.wts[j] = 1
			if flexMode {
				sumFlex += t.flex
			}
			var lim float64
			if limits {
				switch {
				case !math.IsInf(t.limit, 1) && !t.growable:
					lim = t.limit
				case t.maxK == kFitContent:
					lim = t.maxV
				default:
					lim = inf
				}
			} else {
				lim = t.limit
				if t.maxK == kFitContent {
					lim = math.Min(lim, t.maxV)
				}
			}
			s.caps[j] = math.Max(0, lim-aff(t))
		}
		if flexMode && sumFlex > 0 {
			for j, i := range s.idx {
				s.wts[j] = s.tr[i].flex
			}
		}
		extra = spread(s.inc, s.caps, s.wts, nil, extra)
		if extra > 1e-9 {
			// Distribute beyond limits.
			var sel []bool
			if beyond != nil {
				sel = make([]bool, m)
				cnt := 0
				for j, i := range s.idx {
					if beyond(&s.tr[i]) {
						sel[j] = true
						cnt++
					}
				}
				if cnt == 0 {
					sel = nil
				}
			}
			for j, i := range s.idx {
				t := &s.tr[i]
				if t.maxK == kFitContent {
					s.caps[j] = math.Max(0, t.maxV-aff(t)-s.inc[j])
				} else {
					s.caps[j] = inf
				}
			}
			spread(s.inc, s.caps, s.wts, sel, extra)
		}
		for j, i := range s.idx {
			t := &s.tr[i]
			t.touched = true
			if s.inc[j] > t.plan {
				t.plan = s.inc[j]
			}
		}
		any = true
	}
	if !any {
		return
	}
	for i := range s.tr {
		t := &s.tr[i]
		if !t.touched {
			continue
		}
		if limits {
			if math.IsInf(t.limit, 1) {
				t.limit = t.base + t.plan
				t.growable = true
			} else {
				t.limit += t.plan
			}
		} else {
			t.base += t.plan
		}
	}
}

func resize(b []float64, n int) []float64 {
	if cap(b) < n {
		return make([]float64, n)
	}
	return b[:n]
}

// spread distributes extra over the entries (restricted to sel when
// non-nil) proportionally to wts, never exceeding caps (water filling).
// Entries with zero weight only receive space once every positively
// weighted entry is capped; then the rest is shared equally. inc and caps
// are updated; the undistributed remainder is returned. O(m log m).
func spread(inc, caps, wts []float64, sel []bool, extra float64) float64 {
	m := len(inc)
	idx := make([]int, 0, m)
	pass := func(useW bool) {
		idx = idx[:0]
		weight := func(j int) float64 {
			if useW {
				return wts[j]
			}
			return 1
		}
		W := 0.0
		for j := 0; j < m; j++ {
			if (sel == nil || sel[j]) && caps[j] > 1e-9 && weight(j) > 0 {
				idx = append(idx, j)
				W += weight(j)
			}
		}
		sort.Slice(idx, func(x, y int) bool {
			return caps[idx[x]]/weight(idx[x]) < caps[idx[y]]/weight(idx[y])
		})
		for k, j := range idx {
			if !(extra > 1e-9) || !(W > 0) {
				return
			}
			if extra/W <= caps[j]/weight(j) {
				level := extra / W
				for _, l := range idx[k:] {
					d := level * weight(l)
					inc[l] += d
					caps[l] = math.Max(0, caps[l]-d)
				}
				extra = 0
				return
			}
			inc[j] += caps[j]
			extra -= caps[j]
			caps[j] = 0
			W -= weight(j)
		}
	}
	anyPos := false
	for j := 0; j < m; j++ {
		if (sel == nil || sel[j]) && wts[j] > 0 {
			anyPos = true
			break
		}
	}
	if anyPos {
		pass(true)
	}
	if extra > 1e-9 {
		pass(false)
	}
	return math.Max(0, extra)
}

// definiteFree returns the free space for maximize/stretch, or (0,false)
// when indefinite.
func (s *sizer) definiteFree(useMin bool) (float64, bool) {
	used := s.sumBase() + s.totalGaps()
	if s.avail >= 0 {
		return s.avail - used, true
	}
	if useMin && s.minAvail > 0 {
		return s.minAvail - used, true
	}
	return 0, false
}

func (s *sizer) maximize() {
	if s.constraint == cMinContent {
		return
	}
	free := inf
	if s.constraint == cLayout {
		if f, ok := s.definiteFree(false); ok {
			free = f
		}
	}
	if !(free > 0) {
		return
	}
	if math.IsInf(free, 1) {
		for i := range s.tr {
			s.tr[i].base = math.Max(s.tr[i].base, s.tr[i].limit)
		}
		return
	}
	n := len(s.tr)
	inc := make([]float64, n)
	caps := make([]float64, n)
	wts := make([]float64, n)
	for i := range s.tr {
		caps[i] = math.Max(0, s.tr[i].limit-s.tr[i].base)
		wts[i] = 1
	}
	spread(inc, caps, wts, nil, free)
	for i := range s.tr {
		s.tr[i].base += inc[i]
	}
}

// findFr implements "find the size of an fr" (§11.7.1) over tracks [a,b).
// Removing violating tracks one at a time in decreasing base/flex order
// reaches the same fixed point as the spec's restart loop in O(n log n).
func (s *sizer) findFr(a, b int, space float64) float64 {
	left := space - s.gaps(a, b)
	flexSum := 0.0
	var fl []int
	for i := a; i < b; i++ {
		t := &s.tr[i]
		if t.maxK == kFlex {
			fl = append(fl, i)
			flexSum += t.flex
		} else {
			left -= t.base
		}
	}
	if len(fl) == 0 {
		return 0
	}
	ratio := func(i int) float64 {
		t := &s.tr[i]
		if t.flex > 0 {
			return t.base / t.flex
		}
		if t.base > 0 {
			return inf
		}
		return 0
	}
	sort.Slice(fl, func(x, y int) bool { return ratio(fl[x]) > ratio(fl[y]) })
	for _, i := range fl {
		t := &s.tr[i]
		hyp := left / math.Max(flexSum, 1)
		if hyp*t.flex < t.base {
			left -= t.base
			flexSum -= t.flex
			continue
		}
		return math.Max(0, hyp)
	}
	return math.Max(0, left/math.Max(flexSum, 1))
}

func (s *sizer) expandFlex() {
	hasFlex := false
	for i := range s.tr {
		if s.tr[i].maxK == kFlex {
			hasFlex = true
			break
		}
	}
	if !hasFlex || s.constraint == cMinContent {
		return
	}
	n := len(s.tr)
	fr := 0.0
	if s.constraint == cLayout && s.avail >= 0 {
		if s.avail-s.sumBase()-s.totalGaps() > 0 {
			fr = s.findFr(0, n, s.avail)
		}
	} else {
		for i := range s.tr {
			t := &s.tr[i]
			if t.maxK != kFlex {
				continue
			}
			if t.flex > 1 {
				fr = math.Max(fr, t.base/t.flex)
			} else {
				fr = math.Max(fr, t.base)
			}
		}
		for k := range s.items {
			a := &s.items[k]
			if a.flex {
				fr = math.Max(fr, s.findFr(a.s, a.e, a.maxC))
			}
		}
		if s.constraint == cLayout {
			total := s.totalGaps()
			for i := range s.tr {
				t := &s.tr[i]
				if t.maxK == kFlex {
					total += math.Max(t.base, fr*t.flex)
				} else {
					total += t.base
				}
			}
			if total < s.minAvail {
				fr = s.findFr(0, n, s.minAvail)
			} else if total > s.maxAvail {
				fr = s.findFr(0, n, s.maxAvail)
			}
		}
	}
	fr = fc.Clamp(fr)
	for i := range s.tr {
		t := &s.tr[i]
		if t.maxK == kFlex && fr*t.flex > t.base {
			t.base = fc.Clamp(fr * t.flex)
		}
	}
}

func (s *sizer) stretchAuto() {
	if s.constraint != cLayout {
		return
	}
	free, ok := s.definiteFree(true)
	if !ok || !(free > 0) {
		return
	}
	cnt := 0
	for i := range s.tr {
		if s.tr[i].maxK == kAuto && !s.tr[i].collapsed {
			cnt++
		}
	}
	if cnt == 0 {
		return
	}
	d := free / float64(cnt)
	for i := range s.tr {
		if s.tr[i].maxK == kAuto && !s.tr[i].collapsed {
			s.tr[i].base += d
		}
	}
}
