//go:build linux

package oracle

import (
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
)

// OpinionRow is one case of the second-opinion matrix: a case that fails
// (or is XFAIL) against the reference engine, re-run on the other
// engines. Each cell says whom that engine sides with on the probes that
// failed.
type OpinionRow struct {
	Name         string            `json:"name"`
	Status       string            `json:"status"`
	KnownFailure string            `json:"known_failure,omitempty"`
	Cells        map[string]string `json:"cells"` // engine → ours | <reference> | neither | mixed | n/a | error: ...
	Verdict      string            `json:"verdict"`
	Probes       []OpinionProbe    `json:"probes,omitempty"`
}

// OpinionProbe is one failing probe's normalized value on every engine.
type OpinionProbe struct {
	Desc   string         `json:"desc"`
	Values map[string]any `json:"values"` // engine name (and "ours") → value
}

// Cell values.
const (
	cellOurs    = "ours"
	cellNeither = "neither"
	cellMixed   = "mixed"
	cellNA      = "n/a"
)

// probesAgree compares probe i of two engines' results the way
// compareCase does (normalized JSON, case tolerance, pixel thresholds).
func probesAgree(c *Case, i int, a, b probeResult) bool {
	p := &c.Spec.Probes[i]
	if p.Kind() == "pixels" {
		if a.Img == nil || b.Img == nil {
			return false
		}
		th := DefaultThreshold
		if c.Spec.Threshold != nil {
			th = *c.Spec.Threshold
		}
		return comparePixels(a.Img, b.Img, th).OK
	}
	x, y := normalize(p, a, c.round()), normalize(p, b, c.round())
	if jsonEqual(x, y) {
		return true
	}
	return c.Spec.Tolerance > 0 && a.Err == "" && b.Err == "" && (p.Kind() == "layout" || p.Kind() == "paint") && nearlyEqual(x, y, c.Spec.Tolerance)
}

func displayValue(c *Case, i int, r probeResult) any {
	p := &c.Spec.Probes[i]
	if p.Kind() == "pixels" {
		if r.Img == nil {
			return "no image"
		}
		return "screenshot"
	}
	return normalize(p, r, c.round())
}

// secondOpinion re-runs every failing/XFAIL case on the other engines and
// builds the agreement matrix.
func secondOpinion(ctx context.Context, cases []*Case, refRes, engineRes []sideResult, rep *Report, refName string, others []RefBrowser, srv *Server, log io.Writer) []*OpinionRow {
	var idx []int
	for i, cr := range rep.Cases {
		if cr.Status == StatusFail || cr.Status == StatusXFail {
			idx = append(idx, i)
		}
	}
	if len(idx) == 0 {
		return nil
	}
	fmt.Fprintf(log, "oracle: second opinion on %d cases\n", len(idx))
	res := map[string][]sideResult{}
	for _, o := range others {
		out := make([]sideResult, len(idx))
		parallel(len(idx), o.Parallel(), func(k int) {
			out[k] = runRef(ctx, o, srv, cases[idx[k]])
		})
		res[o.Name()] = out
	}
	var rows []*OpinionRow
	for k, i := range idx {
		c, cr := cases[i], rep.Cases[i]
		ref, ours := refRes[i], engineRes[i]
		row := &OpinionRow{Name: c.Name, Status: cr.Status, KnownFailure: c.Spec.KnownFailure, Cells: map[string]string{}}
		var failing []int
		for _, po := range cr.Probes {
			if !po.OK {
				failing = append(failing, po.Index)
			}
		}
		for _, pi := range failing {
			op := OpinionProbe{Desc: c.Spec.Probes[pi].Desc(), Values: map[string]any{}}
			if ref.Probes != nil {
				op.Values[refName] = displayValue(c, pi, ref.Probes[pi])
			}
			if ours.Probes != nil {
				op.Values["ours"] = displayValue(c, pi, ours.Probes[pi])
			}
			for _, o := range others {
				if r := res[o.Name()][k]; r.Fatal == nil && r.Probes != nil {
					op.Values[o.Name()] = displayValue(c, pi, r.Probes[pi])
				}
			}
			row.Probes = append(row.Probes, op)
		}
		for _, o := range others {
			row.Cells[o.Name()] = opinionCell(c, refName, failing, ref, ours, res[o.Name()][k])
		}
		for name, v := range rep.Others {
			if strings.HasPrefix(v, "unavailable") {
				row.Cells[name] = cellNA
			}
		}
		row.Verdict = opinionVerdict(refName, row.Cells)
		rows = append(rows, row)
	}
	return rows
}

// opinionCell says whom engine result e sides with.
func opinionCell(c *Case, refName string, failing []int, ref, ours, e sideResult) string {
	if e.Unsupported {
		return cellNA
	}
	if e.Fatal != nil {
		return "error: " + firstLine(e.Fatal.Error())
	}
	if len(e.Errors) > 0 && !c.Spec.AllowErrors {
		if len(ours.Errors) > 0 && len(failing) == 0 {
			return cellOurs // the failure is our script errors; it has them too
		}
		return "error: script errors: " + firstLine(e.Errors[0])
	}
	if len(failing) == 0 {
		// the failure was our script errors or a fatal: e ran cleanly
		return refName
	}
	if ours.Probes == nil || ref.Probes == nil {
		return cellNeither
	}
	nOurs, nRef := 0, 0
	for _, i := range failing {
		ao := probesAgree(c, i, e.Probes[i], ours.Probes[i])
		ar := probesAgree(c, i, e.Probes[i], ref.Probes[i])
		switch {
		case ao && !ar:
			nOurs++
		case ar && !ao:
			nRef++
		case ao && ar:
			// both match (a failure from the marker cross-check): no vote
		}
	}
	switch {
	case nOurs == len(failing):
		return cellOurs
	case nRef == len(failing):
		return refName
	case nOurs == 0 && nRef == 0:
		return cellNeither
	}
	return cellMixed
}

func opinionVerdict(refName string, cells map[string]string) string {
	nOurs, nRef, n := 0, 0, 0
	for _, v := range cells {
		switch v {
		case cellOurs:
			nOurs++
			n++
		case refName:
			nRef++
			n++
		case cellNA:
		default:
			n++
		}
	}
	switch {
	case n == 0:
		return "no second opinion"
	case nOurs == n:
		return "others side with us: " + refName + " quirk or underspecified"
	case nRef == n:
		return "others side with " + refName + ": our bug"
	case nOurs > 0 && nRef > 0:
		return "split"
	case nRef > 0:
		return "leans " + refName + ": probably our bug"
	case nOurs > 0:
		return "leans ours"
	}
	return "inconclusive"
}

// WriteSecondOpinion prints the agreement matrix.
func (r *Report) WriteSecondOpinion(w io.Writer) {
	var names []string
	for n := range r.Others {
		names = append(names, n)
	}
	sort.Strings(names)
	fmt.Fprintf(w, "\nsecond opinion (%s vs ours; each column: whom that engine sides with on the failing probes)\n", r.refName())
	for _, n := range names {
		fmt.Fprintf(w, "  %s: %s\n", n, r.Others[n])
	}
	fmt.Fprintf(w, "%-44s %-6s", "case", "status")
	for _, n := range names {
		fmt.Fprintf(w, " %-10s", n)
	}
	fmt.Fprintln(w, " verdict")
	for _, row := range r.SecondOpinion {
		fmt.Fprintf(w, "%-44s %-6s", row.Name, strings.ToUpper(row.Status))
		for _, n := range names {
			cell := row.Cells[n]
			if strings.HasPrefix(cell, "error") {
				cell = "error"
			}
			fmt.Fprintf(w, " %-10s", cell)
		}
		fmt.Fprintln(w, " "+row.Verdict)
		for _, n := range names {
			if strings.HasPrefix(row.Cells[n], "error") {
				fmt.Fprintf(w, "      %s %s\n", n, row.Cells[n])
			}
		}
		for _, p := range row.Probes {
			fmt.Fprintf(w, "      %s\n", p.Desc)
			keys := []string{r.refName(), "ours"}
			keys = append(keys, names...)
			for _, k := range keys {
				if v, ok := p.Values[k]; ok {
					fmt.Fprintf(w, "        %-9s %s\n", k+":", short(v))
				}
			}
		}
	}
}

// interactControl is a small interaction page with fixed expectations:
// it proves an engine's input driver clicks, types, deletes, scrolls with
// the wheel and moves focus with Tab.
func interactControl() *Case {
	return &Case{Name: "selftest/interact-control", Category: "selftest",
		HTML: []byte(`<!doctype html><html><body style="margin:0;font:16px/20px DejaVu Sans">
<button id=b style="position:absolute;left:10px;top:10px;width:100px;height:30px">b</button>
<input id=t style="position:absolute;left:10px;top:60px;width:200px;height:24px">
<button id=after style="position:absolute;left:300px;top:60px;width:60px;height:24px">after</button>
<div id=s style="position:absolute;left:10px;top:120px;width:200px;height:100px;overflow:auto"><div style="height:1000px"></div></div>
<script>var clicks=0;document.getElementById("b").addEventListener("click",function(){clicks++;});</script>`),
		Spec: Spec{Kind: "interact",
			Steps: []Step{
				{Do: "click", Sel: "#b"},
				{Do: "click", Sel: "#t"},
				{Do: "type", Text: "Ab1"},
				{Do: "key", Key: "Backspace"},
				{Do: "wheel", Sel: "#s", DY: 100},
				{Do: "tab"},
			},
			Probes: []Probe{{JS: `[clicks, document.getElementById("t").value, document.getElementById("s").scrollTop > 0, document.activeElement.id]`}}}}
}

// interactCheck runs the interaction control page on one side.
func interactCheck(ctx context.Context, name string, run func(c *Case) sideResult, srv *Server) ([]string, error) {
	c := interactControl()
	srv.AddCase(c)
	r := run(c)
	if r.Fatal != nil {
		return nil, fmt.Errorf("%s: %s: %v", c.Name, name, r.Fatal)
	}
	if len(r.Errors) > 0 {
		return nil, fmt.Errorf("%s: %s: script errors %v", c.Name, name, r.Errors)
	}
	want := []any{1.0, "Ab", true, "after"}
	if !jsonEqual(r.Probes[0].Value, want) {
		return nil, fmt.Errorf("%s: %s: [clicks, value, scrolled, focus] = %s, want %s", c.Name, name, short(r.Probes[0].Value), short(want))
	}
	return []string{fmt.Sprintf("input driver of %s clicks, types, deletes, wheel-scrolls and tabs", name)}, nil
}
