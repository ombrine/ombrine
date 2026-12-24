//go:build linux

package membench

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func mb(v int64) string { return fmt.Sprintf("%.1f", float64(v)/(1<<20)) }

// anon is a sample's private footprint without the heap profiler's
// buckets (the benchmark samples allocations far more often than the
// browser does; the buckets are not memory the browser would use).
func anon(s *Sample) int64 {
	if s.Go != nil {
		return s.Anon - s.Go.Profiling
	}
	return s.Anon
}

func pss(s *Sample) int64 {
	if s.Go != nil {
		return s.PSS - s.Go.Profiling
	}
	return s.PSS
}

func ratio(a, b int64) string {
	if b <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.2f", float64(a)/float64(b))
}

// Report reads every result-*.json of dir and writes report.md there:
// per scenario, what the tabs cost over the blank-tab baseline in each
// browser, and the live heap by owner.
func Report(dir string) (string, error) {
	files, _ := filepath.Glob(filepath.Join(dir, "result-*.json"))
	sort.Strings(files)
	ours := map[string]*Result{}
	chrome := map[string]*Result{}
	var names []string
	for _, f := range files {
		r, err := loadResult(f)
		if err != nil {
			return "", fmt.Errorf("%s: %v", f, err)
		}
		key := r.Scenario
		if r.Tag != "" {
			key += "-" + r.Tag
		}
		if r.Browser == "chrome" {
			chrome[r.Scenario] = r
			continue
		}
		ours[key] = r
		names = append(names, key)
	}
	var w strings.Builder
	fmt.Fprintf(&w, "# Memory benchmark\n\nAll figures in MB, over the same browser with one blank tab (delta), for the whole scenario (divide by tabs for a per-tab figure).\n"+
		"anon: private footprint (RssAnon + swap) summed over the browser's processes (ours: without the benchmark's heap-profile buckets). settled: after load, a short scroll and a pause, no forced collection. gc: after a forced collection.\n\n")
	fmt.Fprintf(&w, "| scenario | tabs | ours anon settled | ours anon gc | ours live heap gc | ours PSS settled | chrome anon settled | chrome anon gc | chrome PSS settled | ratio anon settled | ratio anon gc | ratio PSS |\n|---|---|---|---|---|---|---|---|---|---|---|---|\n")
	for _, n := range names {
		o := ours[n]
		ob, os_, og := o.Sample("baseline"), o.Sample("settled"), o.Sample("gc")
		if ob == nil || os_ == nil || og == nil {
			continue
		}
		row := fmt.Sprintf("| %s | %d | %s | %s | %s | %s |", n, o.Tabs, mb(anon(os_)-anon(ob)), mb(anon(og)-anon(ob)), mb(og.Go.HeapLive-ob.Go.HeapLive), mb(pss(os_)-pss(ob)))
		if c := chrome[o.Scenario]; c != nil && c.Sample("baseline") != nil && c.Sample("settled") != nil && c.Sample("gc") != nil {
			cb, cs, cg := c.Sample("baseline"), c.Sample("settled"), c.Sample("gc")
			row += fmt.Sprintf(" %s | %s | %s | %s | %s | %s |", mb(cs.Anon-cb.Anon), mb(cg.Anon-cb.Anon), mb(cs.PSS-cb.PSS),
				ratio(anon(os_)-anon(ob), cs.Anon-cb.Anon), ratio(anon(og)-anon(ob), cg.Anon-cb.Anon), ratio(pss(os_)-pss(ob), cs.PSS-cb.PSS))
		} else {
			row += " - | - | - | - | - | - |"
		}
		fmt.Fprintln(&w, row)
	}
	fmt.Fprintf(&w, "\nAbsolute (not delta): blank-tab baseline.\n\n| browser | anon | PSS | RSS | live heap |\n|---|---|---|---|---|\n")
	for _, n := range names {
		if b := ours[n].Sample("baseline"); b != nil {
			fmt.Fprintf(&w, "| ours (%s) | %s | %s | %s | %s |\n", n, mb(b.Anon), mb(b.PSS), mb(b.RSS), mb(b.Go.HeapLive))
			break
		}
	}
	for _, c := range chrome {
		if b := c.Sample("baseline"); b != nil {
			fmt.Fprintf(&w, "| chrome %s (%d processes) | %s | %s | %s | - |\n", c.Version, len(b.Procs), mb(b.Anon), mb(b.PSS), mb(b.RSS))
			break
		}
	}

	fmt.Fprintf(&w, "\n## Live heap by owner (ours, after gc, delta over baseline, MB)\n\n| scenario |")
	for _, o := range Owners {
		fmt.Fprintf(&w, " %s |", o)
	}
	fmt.Fprintf(&w, " total | stacks | runtime meta | heap unused (fragmentation) |\n|---|")
	for range Owners {
		fmt.Fprintf(&w, "---|")
	}
	fmt.Fprintf(&w, "---|---|---|---|\n")
	for _, n := range names {
		o := ours[n]
		ob, og := o.Sample("baseline"), o.Sample("gc")
		if ob == nil || og == nil || og.Heap == nil || ob.Heap == nil {
			continue
		}
		fmt.Fprintf(&w, "| %s |", n)
		for _, ow := range Owners {
			fmt.Fprintf(&w, " %s |", mb(og.Heap.Owners[ow]-ob.Heap.Owners[ow]))
		}
		fmt.Fprintf(&w, " %s | %s | %s | %s |\n", mb(og.Heap.Total-ob.Heap.Total), mb(og.Go.Stacks-ob.Go.Stacks), mb(og.Go.Metadata-ob.Go.Metadata),
			mb(og.Go.HeapUnused-ob.Go.HeapUnused))
	}
	for _, n := range names {
		o := ours[n]
		ob, og := o.Sample("baseline"), o.Sample("gc")
		if ob == nil || og == nil || og.Heap == nil || ob.Heap == nil {
			continue
		}
		base := map[string]int64{}
		for _, s := range ob.Heap.Sites {
			base[s.Owner+"\x00"+s.Func] = s.Bytes
		}
		type d struct {
			Site
			delta int64
		}
		var ds []d
		for _, s := range og.Heap.Sites {
			ds = append(ds, d{s, s.Bytes - base[s.Owner+"\x00"+s.Func]})
		}
		sort.Slice(ds, func(i, j int) bool { return ds[i].delta > ds[j].delta })
		fmt.Fprintf(&w, "\n### %s: top owners' functions (delta MB, live objects)\n\n| MB | objects | owner | function |\n|---|---|---|---|\n", n)
		for i, x := range ds {
			if i >= 45 || x.delta < 256<<10 {
				break
			}
			fmt.Fprintf(&w, "| %s | %d | %s | %s |\n", mb(x.delta), x.Objects, x.Owner, strings.TrimPrefix(x.Func, "browser/"))
		}
		if len(og.Heap.Unknown) > 0 {
			fmt.Fprintf(&w, "\nunattributed (other), top: ")
			for i, x := range og.Heap.Unknown {
				if i >= 8 {
					break
				}
				fmt.Fprintf(&w, "%s %s MB; ", x.Func, mb(x.Bytes))
			}
			fmt.Fprintln(&w)
		}
		if len(og.Gauges) > 0 {
			var gs []string
			for k, v := range og.Gauges {
				if v >= 512<<10 {
					gs = append(gs, fmt.Sprintf("%s %s MB", k, mb(v)))
				}
			}
			sort.Strings(gs)
			fmt.Fprintf(&w, "\ncache gauges: %s\n", strings.Join(gs, "; "))
		}
	}
	out := w.String()
	return out, os.WriteFile(filepath.Join(dir, "report.md"), []byte(out), 0o644)
}
