package main

import (
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
)

// maxDiffDepth bounds the recursion of the comparison (probe answers are
// a few levels deep).
const maxDiffDepth = 32

// diffFiles compares probe file b against reference a and prints one line
// per difference:
//
//   - path: x y      members (strings of a list) only in a (missing in b)
//   - path: x y      members only in b (extra)
//   - path           answer only in a; + path: answer only in b
//     ~ path: a=... b=...   differing answers
//
// It returns the number of differences.
func diffFiles(pa, pb string, w io.Writer) (int, error) {
	a, err := readProbe(pa)
	if err != nil {
		return 0, err
	}
	b, err := readProbe(pb)
	if err != nil {
		return 0, err
	}
	fmt.Fprintf(w, "a: %s (%s)\nb: %s (%s)\n", pa, a.Browser, pb, b.Browser)
	d := &differ{w: w}
	d.compare("answers", toAny(a.Answers), toAny(b.Answers), 0)
	fmt.Fprintf(w, "%d differences\n", d.n)
	return d.n, nil
}

func toAny(m map[string]any) any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

type differ struct {
	w io.Writer
	n int
}

func (d *differ) line(format string, args ...any) {
	d.n++
	fmt.Fprintf(d.w, format+"\n", args...)
}

func brief(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	s := string(b)
	if len(s) > 160 {
		s = s[:157] + "..."
	}
	return s
}

func stringList(v []any) ([]string, bool) {
	out := make([]string, 0, len(v))
	for _, e := range v {
		s, ok := e.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

func (d *differ) compare(path string, a, b any, depth int) {
	if depth > maxDiffDepth {
		if !reflect.DeepEqual(a, b) {
			d.line("~ %s: (too deep) a=%s b=%s", path, brief(a), brief(b))
		}
		return
	}
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok {
			break
		}
		keys := make([]string, 0, len(av)+len(bv))
		for k := range av {
			keys = append(keys, k)
		}
		for k := range bv {
			if _, ok := av[k]; !ok {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			x, inA := av[k]
			y, inB := bv[k]
			p := path + "." + k
			switch {
			case !inB:
				d.line("- %s (only in a: %s)", p, brief(x))
			case !inA:
				d.line("+ %s (only in b: %s)", p, brief(y))
			default:
				d.compare(p, x, y, depth+1)
			}
		}
		return
	case []any:
		bv, ok := b.([]any)
		if !ok {
			break
		}
		as, okA := stringList(av)
		bs, okB := stringList(bv)
		if okA && okB && len(as)+len(bs) > 0 && !looksOrdered(path) {
			missing, extra := setDiff(as, bs)
			if len(missing) > 0 {
				d.line("- %s: %s", path, strings.Join(missing, " "))
			}
			if len(extra) > 0 {
				d.line("+ %s: %s", path, strings.Join(extra, " "))
			}
			return
		}
		if len(av) != len(bv) {
			d.line("~ %s: %d entries in a, %d in b: a=%s b=%s", path, len(av), len(bv), brief(av), brief(bv))
			return
		}
		for i := range av {
			d.compare(fmt.Sprintf("%s[%d]", path, i), av[i], bv[i], depth+1)
		}
		return
	}
	if !reflect.DeepEqual(a, b) {
		d.line("~ %s: a=%s b=%s", path, brief(a), brief(b))
	}
}

// looksOrdered reports lists whose order matters (SDP lines, m-lines):
// those are compared entry by entry.
func looksOrdered(path string) bool {
	return strings.Contains(path, "sdp") || strings.HasSuffix(path, "Mlines")
}

// setDiff returns the members of a not in b and of b not in a, sorted.
func setDiff(a, b []string) (missing, extra []string) {
	inA := make(map[string]bool, len(a))
	inB := make(map[string]bool, len(b))
	for _, s := range a {
		inA[s] = true
	}
	for _, s := range b {
		inB[s] = true
	}
	for s := range inA {
		if !inB[s] {
			missing = append(missing, s)
		}
	}
	for s := range inB {
		if !inA[s] {
			extra = append(extra, s)
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	return missing, extra
}
