//go:build linux

package oracle

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// tabEval adapts Tab.Eval to the string-returning eval used by pollTrue.
func tabEval(t *Tab) func(context.Context, string) (string, error) {
	return func(ctx context.Context, expr string) (string, error) {
		v, err := t.Eval(ctx, expr)
		if err != nil {
			return "", err
		}
		return string(v), nil
	}
}

// runChrome runs a case in Chromium (fresh tab, metrics set before
// navigation).
func runChrome(ctx context.Context, ch *Chrome, srv *Server, c *Case) (res sideResult) {
	w := c.Width()
	tctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	tab, err := ch.NewTab(tctx, w, DefaultHeight)
	if err != nil {
		res.Fatal = err
		return
	}
	defer tab.Close()
	if err := tab.Navigate(tctx, srv.URL(c)); err != nil {
		res.Fatal = err
		return
	}
	ev := tabEval(tab)
	if err := pollTrue(tctx, "load/settle", ev, settledCond, 20*time.Second); err != nil {
		res.Fatal = err
		res.Errors = chromeErrors(tctx, tab)
		return
	}
	if c.Spec.Wait != "" {
		if err := pollTrue(tctx, "wait condition", ev, c.Spec.Wait, 10*time.Second); err != nil {
			res.Fatal = err
			res.Errors = chromeErrors(tctx, tab)
			return
		}
	}
	vp, err := tab.Eval(tctx, "[innerWidth,innerHeight]")
	if err != nil || string(vp) != fmt.Sprintf("[%d,%d]", w, DefaultHeight) {
		res.Fatal = fmt.Errorf("chromium viewport is %s (%v), want [%d,%d]", vp, err, w, DefaultHeight)
		return
	}
	res.Probes = make([]probeResult, len(c.Spec.Probes))
	if needsShot(c) {
		png, err := tab.Screenshot(tctx)
		if err != nil {
			res.Fatal = err
			return
		}
		img, err := decodePNG(png)
		if err != nil {
			res.Fatal = fmt.Errorf("screenshot: %v", err)
			return
		}
		res.Shot = img
	}
	// Same order as our engine: geometry probes, then css/js.
	for _, goSide := range []bool{true, false} {
		var idx []int
		var jps []jsProbe
		for i := range c.Spec.Probes {
			p := &c.Spec.Probes[i]
			if p.goSide() != goSide {
				continue
			}
			switch p.Kind() {
			case "paint":
				res.Probes[i] = probeResult{Value: paintBBox(res.Shot, p.Paint)}
				continue
			case "pixels":
				res.Probes[i] = probeResult{Img: crop(res.Shot, p.Clip)}
				continue
			}
			idx = append(idx, i)
			jps = append(jps, toJSProbe(p))
		}
		if len(jps) == 0 {
			continue
		}
		raw, err := tab.Eval(tctx, runnerCall(jps))
		if err != nil {
			res.Fatal = fmt.Errorf("probe runner: %v", err)
			return
		}
		var inner string
		if err := json.Unmarshal(raw, &inner); err != nil {
			res.Fatal = fmt.Errorf("probe runner returned %.200s", raw)
			return
		}
		rs, err := decodeRunnerReport(inner, len(jps))
		if err != nil {
			res.Fatal = err
			return
		}
		for k, i := range idx {
			res.Probes[i] = rs[k]
		}
	}
	res.Errors = chromeErrors(tctx, tab)
	return
}

func chromeErrors(ctx context.Context, tab *Tab) []string {
	raw, err := tab.Eval(ctx, errorsExpr)
	if err != nil {
		return []string{"cannot read error monitor: " + err.Error()}
	}
	var errs []string
	if json.Unmarshal(raw, &errs) != nil {
		return []string{"bad error monitor report: " + string(raw)}
	}
	return errs
}
