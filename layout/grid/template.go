package grid

import (
	"math"
	"sort"

	"browser/css"
	"browser/layout/fc"
)

// maxLine bounds grid line coordinates: every line is clamped to
// [-maxLine, maxLine] relative to the first explicit line, so an axis has
// at most 2*maxLine tracks (browsers clamp lines similarly).
const maxLine = 10000

// maxExplicit bounds the number of explicit tracks per axis.
const maxExplicit = 10000

var autoTrack = css.TrackSize{Kind: css.TrackBreadth, Min: css.LengthAuto, Max: css.LengthAuto}

// axisTemplate is the explicit grid along one axis after repeat() expansion.
type axisTemplate struct {
	sizes     []css.TrackSize  // tracks sized by grid-template-rows/columns
	nExplicit int              // explicit tracks (>= len(sizes) when areas add tracks)
	names     map[string][]int // line name -> sorted explicit line indices (0-based)
	lines     [][]string       // names of each explicit line from the track list, in order
	auto      []css.TrackSize  // grid-auto-rows/columns
	repStart  int              // auto-repeated track range [repStart, repEnd)
	repEnd    int
	autoFit   bool
	areas     map[string][2]int // named areas' [start, end] lines (subgrids inherit them clamped)
	lim       int               // line clamp (limit); 0 = maxLine
}

// limit is the line clamp of the axis: lines are clamped to
// [-limit, limit] and there are at most limit explicit tracks. It is
// maxLine unless the grid did not fit in its fc.TrackMeter.
func (t *axisTemplate) limit() int {
	if t.lim > 0 {
		return min(t.lim, maxLine)
	}
	return maxLine
}

// sizeAt returns the sizing function of the track at line coordinate coord
// (0 = first explicit track; negative = implicit tracks before the grid).
func (t *axisTemplate) sizeAt(coord int) css.TrackSize {
	if coord >= 0 && coord < len(t.sizes) {
		return t.sizes[coord]
	}
	n := len(t.auto)
	if n == 0 {
		return autoTrack
	}
	if coord >= len(t.sizes) {
		return t.auto[(coord-len(t.sizes))%n]
	}
	return t.auto[((coord%n)+n)%n]
}

// templateSpace describes the space available along an axis for computing
// auto-repeat counts. avail < 0 = indefinite; maxAvail = +Inf when none.
type templateSpace struct {
	avail, minAvail, maxAvail float64
	pctBase                   float64 // percentage base for track sizes (-1 = indefinite)
	gap                       float64
	lim                       int // line clamp (axisTemplate.lim)
}

// buildTemplate expands a track list into explicit tracks and line names.
// areaTracks/areaLines describe grid-template-areas along this axis
// (areaLines maps an area name to its [start, end) explicit lines).
func buildTemplate(list css.GridTrackList, auto []css.TrackSize, areaTracks int, areaLines map[string][2]int, sp templateSpace) *axisTemplate {
	t := &axisTemplate{names: map[string][]int{}, auto: auto, repStart: -1, repEnd: -1, lim: sp.lim}
	maxExplicit := t.limit()
	if len(t.auto) > maxExplicit {
		t.auto = t.auto[:maxExplicit]
	}
	add := func(line int, ns []string) {
		if len(ns) > 0 && line <= maxExplicit {
			for len(t.lines) <= line {
				t.lines = append(t.lines, nil)
			}
			if t.lines[line] == nil {
				t.lines[line] = ns[:len(ns):len(ns)] // shared with the style; an append copies
			} else {
				t.lines[line] = append(t.lines[line], ns...)
			}
		}
		for _, n := range ns {
			if n == "" {
				continue
			}
			l := t.names[n]
			if len(l) > 0 && l[len(l)-1] == line {
				continue
			}
			t.names[n] = append(l, line)
		}
	}
	if !list.None && !list.Subgrid && !list.Masonry {
		autoIdx := -1
		for i, e := range list.Entries {
			if (e.Repeat == css.RepeatAutoFill || e.Repeat == css.RepeatAutoFit) && len(e.Tracks) > 0 {
				autoIdx = i
				break
			}
		}
		reps := 1
		if autoIdx >= 0 {
			reps = autoRepeatCount(list, autoIdx, sp)
		}
		full := false
		for i, e := range list.Entries {
			if full {
				break
			}
			if len(e.Tracks) == 0 {
				add(len(t.sizes), namesAt(e, 0))
				continue
			}
			count := 1
			switch e.Repeat {
			case css.RepeatCount:
				count = e.Count
				if count < 1 {
					count = 1
				}
			case css.RepeatAutoFill, css.RepeatAutoFit:
				if i == autoIdx {
					count = reps
					t.repStart = len(t.sizes)
					t.autoFit = e.Repeat == css.RepeatAutoFit
				}
			}
			for r := 0; r < count && !full; r++ {
				for j, ts := range e.Tracks {
					if len(t.sizes) >= maxExplicit {
						full = true
						break
					}
					add(len(t.sizes), namesAt(e, j))
					t.sizes = append(t.sizes, ts)
				}
				if !full {
					add(len(t.sizes), namesAt(e, len(e.Tracks)))
				}
			}
			if i == autoIdx {
				t.repEnd = len(t.sizes)
			}
		}
		add(len(t.sizes), list.TrailingNames)
	}
	t.nExplicit = len(t.sizes)
	if areaTracks > t.nExplicit {
		t.nExplicit = min(areaTracks, maxExplicit)
	}
	explicitLines := append([][]string(nil), t.lines...)
	defer func() { t.lines = explicitLines }() // area names are not listed
	if len(areaLines) > 0 {
		t.areas = areaLines
		for name, se := range areaLines {
			add(se[0], []string{name + "-start"})
			add(se[1], []string{name + "-end"})
		}
		for n, l := range t.names {
			if !sort.IntsAreSorted(l) {
				sort.Ints(l)
				out := l[:0]
				for i, v := range l {
					if i == 0 || v != l[i-1] {
						out = append(out, v)
					}
				}
				t.names[n] = out
			}
		}
	}
	return t
}

func namesAt(e css.GridTrackEntry, i int) []string {
	if i < 0 || i >= len(e.LineNames) {
		return nil
	}
	return e.LineNames[i]
}

// repeatSize is the size used for a track when computing auto-repeat
// counts: its max sizing function if definite (floored by its min sizing
// function if both are definite, CSS Grid §7.2.3.2), else its min sizing
// function if definite.
func repeatSize(ts css.TrackSize, base float64) (float64, bool) {
	if ts.Kind == css.TrackFitContent {
		if v, ok := fc.Length(ts.Max, base); ok {
			return math.Max(v, 0), true
		}
		return 0, false
	}
	maxV, maxOK := fc.Length(ts.Max, base)
	minV, minOK := 0.0, false
	if ts.Kind == css.TrackMinMax {
		minV, minOK = fc.Length(ts.Min, base)
	}
	if maxOK {
		v := math.Max(maxV, 0)
		if minOK && minV > v {
			v = minV
		}
		return v, true
	}
	if minOK {
		return math.Max(minV, 0), true
	}
	return 0, false
}

// autoRepeatCount implements §7.2.3.2.
func autoRepeatCount(list css.GridTrackList, autoIdx int, sp templateSpace) int {
	maxExplicit := maxLine
	if sp.lim > 0 {
		maxExplicit = min(sp.lim, maxLine)
	}
	fixed, nonRep := 0.0, 0
	for i, e := range list.Entries {
		if i == autoIdx {
			continue
		}
		cnt := 1
		if e.Repeat == css.RepeatCount && e.Count > 1 {
			cnt = min(e.Count, maxExplicit)
		}
		for _, ts := range e.Tracks {
			v, _ := repeatSize(ts, sp.pctBase)
			fixed += v * float64(cnt)
			nonRep += cnt
		}
	}
	e := list.Entries[autoIdx]
	unit := 0.0
	for _, ts := range e.Tracks {
		v, _ := repeatSize(ts, sp.pctBase)
		unit += v
	}
	k := len(e.Tracks)
	gap := sp.gap
	per := unit + gap*float64(k)
	maxReps := (maxExplicit - nonRep) / k
	if maxReps < 1 {
		maxReps = 1
	}
	if !(per > 0) || math.IsInf(per, 0) {
		return 1
	}
	rest := func(space float64) float64 {
		return space - fixed - gap*float64(nonRep) + gap
	}
	var r float64
	switch {
	case sp.avail >= 0:
		r = math.Floor(rest(sp.avail)/per + 1e-9)
	case sp.maxAvail >= 0 && !math.IsInf(sp.maxAvail, 1):
		r = math.Floor(rest(sp.maxAvail)/per + 1e-9)
	case sp.minAvail > 0:
		r = math.Ceil(rest(sp.minAvail)/per - 1e-9)
	default:
		return 1
	}
	if !(r >= 1) {
		return 1
	}
	if r > float64(maxReps) {
		return maxReps
	}
	return int(r)
}

// areaLinesFor extracts the [start,end) explicit lines of each named area
// along one axis, and the number of tracks the areas define.
func areaLinesFor(a css.GridTemplateAreas, cols bool, maxExplicit int) (int, map[string][2]int) {
	if a.None {
		return 0, nil
	}
	n := a.NumRows // null cells (".") count too
	if cols {
		n = a.NumCols
	}
	n = max(0, min(n, maxExplicit))
	m := make(map[string][2]int, len(a.Areas))
	for name, ar := range a.Areas {
		s, e := ar.RowStart-1, ar.RowEnd-1
		if cols {
			s, e = ar.ColStart-1, ar.ColEnd-1
		}
		s = max(0, min(s, maxExplicit))
		e = max(0, min(e, maxExplicit))
		m[name] = [2]int{s, e}
	}
	return n, m
}
