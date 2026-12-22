//go:build linux

package oracle

import (
	"context"
	"fmt"
	"image"
	"image/color"
	"strings"
)

// faultCases are fixtures that must be reported as script errors by BOTH
// engines: a later successful probe must not hide them.
var faultCases = []struct{ name, html string }{
	{"runtime", `<script>missingFixtureFunction();</script>`},
	{"syntax", `<script>var broken = ;</script>`},
	{"script-load", `<script src="missing-fixture-script.js"></script>`},
	{"rejection", `<script>Promise.reject(new Error("fixture rejection"));</script>`},
	{"thrown-non-error", `<script>throw "plain string";</script>`},
	{"domcontentloaded", `<script>document.addEventListener("DOMContentLoaded",function(){missingFixtureFunction();});</script>`},
	{"load-handler", `<script>window.addEventListener("load",function(){missingFixtureFunction();});</script>`},
	{"load-rejection", `<script>window.addEventListener("load",function(){Promise.reject(new Error("late"));});</script>`},
	{"timer", `<script>setTimeout(function(){missingFixtureFunction();},0);</script>`},
	{"after-noise", `<script>for(var i=0;i<300;i++)console.log("noise",i);missingFixtureFunction();</script>`},
	{"late-load", `<script>window.addEventListener("load",function(){setTimeout(function(){var s=document.createElement("script");s.src="/oracle/slow/late.js";document.body.appendChild(s);},0);});</script>`},
	{"frame-runtime", `<iframe src="fault-frame-child.html"></iframe>`},
	{"handler-rejection", `<script>window.addEventListener("load",async function(){await null;throw new Error("async load handler");});</script>`},
}

// channelFaults are only visible to an engine-level error channel (the
// in-page monitor is not injected into srcdoc documents): CDP
// Runtime.exceptionThrown, BiDi log.entryAdded, our console hook.
var channelFaults = []struct{ name, html string }{
	{"srcdoc-frame", `<iframe srcdoc="<script>missingSrcdocFunction();</script>"></iframe>`},
}

// errorChannel is implemented by reference engines with a protocol-level
// exception channel (RefPage.ProtocolErrors is not always nil).
type errorChannel interface{ HasErrorChannel() bool }

func hasErrorChannel(b RefBrowser) bool {
	ec, ok := b.(errorChannel)
	return ok && ec.HasErrorChannel()
}

// faultCase builds the fixture for one fault (with its helper pages).
func faultCase(name, html string) *Case {
	return &Case{Name: "selftest/fault-" + name, Category: "selftest",
		HTML: []byte(`<!doctype html><p id=x>ready</p>` + html),
		Spec: Spec{Probes: []Probe{{JS: `document.getElementById("x").textContent`}}}}
}

// faultHelpers are extra pages the fault fixtures load.
func addFaultHelpers(srv *Server) {
	srv.AddCase(&Case{Name: "selftest/fault-frame-child", Category: "selftest",
		HTML: []byte(`<!doctype html><p>child</p><script>missingFrameFunction();</script>`)})
}

// SelfTest proves the harness detects failures: script errors (runtime,
// syntax, script load, late load, rejections, load-handler rejection, in
// a child frame) on both engines, a deliberately wrong expectation, XPASS,
// pixel differences, and that the injected monitor is invisible to DOM
// probes.
func SelfTest(ctx context.Context, b RefBrowser, srv *Server) ([]string, error) {
	var lines []string
	pass := func(format string, a ...any) { lines = append(lines, fmt.Sprintf(format, a...)) }
	addFaultHelpers(srv)
	for _, side := range []struct {
		name    string
		run     func(c *Case) sideResult
		channel bool
	}{
		{b.Name(), func(c *Case) sideResult { return runRef(ctx, b, srv, c) }, hasErrorChannel(b)},
		{"our engine", func(c *Case) sideResult { return runEngine(ctx, srv, c) }, true},
	} {
		ls, err := faultChecks(ctx, side.name, side.run, srv, side.channel)
		lines = append(lines, ls...)
		if err != nil {
			return lines, err
		}
		ls, err = interactCheck(ctx, side.name, side.run, srv)
		lines = append(lines, ls...)
		if err != nil {
			return lines, err
		}
	}
	for _, f := range faultCases {
		c := faultCase(f.name, f.html)
		// And the comparison must not call it a pass, whichever side
		// reported the error.
		cr := compareCase(c, b.Name(), sideResult{Probes: []probeResult{{Value: "ready"}}}, sideResult{Probes: []probeResult{{Value: "ready"}}, Errors: []string{"error: x"}}, "")
		if cr.Status != StatusFail {
			return lines, fmt.Errorf("%s: engine errors scored %s, want fail", c.Name, cr.Status)
		}
		cr = compareCase(c, b.Name(), sideResult{Probes: []probeResult{{Value: "ready"}}, Errors: []string{"error: x"}}, sideResult{Probes: []probeResult{{Value: "ready"}}}, "")
		if cr.Status != StatusError {
			return lines, fmt.Errorf("%s: reference errors scored %s, want error", c.Name, cr.Status)
		}
	}
	pass("script errors on either side fail the comparison even when every probe matches")

	// A clean control page: no errors, equal results, monitor invisible.
	ctl := &Case{Name: "selftest/control", Category: "selftest",
		HTML: []byte(`<!doctype html><html><head><style>body{margin:0}#b{margin:10px;width:100px;height:50px;background:#123456}</style></head>` +
			`<body><div id=b></div><p id=x>ready</p><script>console.log("error: ordinary text");console.error("not a script error");</script>`),
		Spec: Spec{Probes: []Probe{
			{Layout: "#b", Marker: "#123456"},
			{JS: `[document.scripts.length, document.head.children.length, document.body.children.length, typeof window.__oracleErrors, Object.keys(window).indexOf("__oracleErrors")]`},
			{CSS: "#b", Prop: "background-color"},
			{Paint: "#123456"},
			{Pixels: true, Clip: []float64{0, 0, 200, 70}},
		}}}
	srv.AddCase(ctl)
	cref := runRef(ctx, b, srv, ctl)
	cours := runEngine(ctx, srv, ctl)
	cr := compareCase(ctl, b.Name(), cref, cours, "")
	if cr.Status != StatusPass {
		return lines, fmt.Errorf("control case did not pass: %s %s (reference errors %v, engine errors %v, probes %s)",
			cr.Status, cr.Problem, cr.RefErrors, cr.EngineErrors, short(cr.Probes))
	}
	if !jsonEqual(cref.Probes[1].Value, []any{1.0, 1.0, 3.0, "object", -1.0}) {
		return lines, fmt.Errorf("monitor visible to the page: %v", cref.Probes[1].Value)
	}
	pass("control page: no errors on either engine, equal results, monitor script invisible")

	// Deliberately wrong expectations must fail.
	mutations := []struct {
		name  string
		probe int
		v     any
	}{
		{"rect off by 1px", 0, []any{11.0, 10.0, 100.0, 50.0}},
		{"js value changed", 1, []any{2.0, 1.0, 3.0, "object", -1.0}},
		{"css value changed", 2, "rgb(18, 52, 87)"},
		{"type changed", 1, "1,1,3,object,-1"},
	}
	for _, m := range mutations {
		bad := cloneSide(cref)
		bad.Probes[m.probe] = probeResult{Value: m.v}
		r := compareCase(ctl, b.Name(), bad, cours, "")
		if r.Status != StatusFail {
			return lines, fmt.Errorf("wrong expectation (%s) scored %s", m.name, r.Status)
		}
		ctl.Spec.KnownFailure = "selftest"
		r = compareCase(ctl, b.Name(), bad, cours, "")
		ctl.Spec.KnownFailure = ""
		if r.Status != StatusXFail {
			return lines, fmt.Errorf("known failure with wrong expectation (%s) scored %s", m.name, r.Status)
		}
		pass("wrong expectation (%s) fails, and is XFAIL when marked known", m.name)
	}
	ctl.Spec.KnownFailure = "selftest"
	r := compareCase(ctl, b.Name(), cref, cours, "")
	ctl.Spec.KnownFailure = ""
	if r.Status != StatusXPass {
		return lines, fmt.Errorf("passing known failure scored %s, want xpass", r.Status)
	}
	pass("a passing case marked known_failure is XPASS")

	// Pixel comparison: perturb 2% of the pixels strongly → fail; a
	// faint uniform shift → pass.
	img := cref.Probes[4].Img
	if img == nil {
		return lines, fmt.Errorf("no control screenshot")
	}
	strong := cloneImg(img)
	sb := strong.Bounds()
	n := sb.Dx() * sb.Dy() * 2 / 100
	for i := 0; i < n+1; i++ {
		strong.SetRGBA(i%sb.Dx(), i/sb.Dx(), color.RGBA{255 - strong.Pix[0], 0, 255, 255})
	}
	if d := comparePixels(img, strong, DefaultThreshold); d.OK {
		return lines, fmt.Errorf("pixel perturbation not detected: %s", d)
	}
	faint := cloneImg(img)
	for i := range faint.Pix {
		if i%4 != 3 && faint.Pix[i] < 255 {
			faint.Pix[i]++
		}
	}
	if d := comparePixels(img, faint, DefaultThreshold); !d.OK {
		return lines, fmt.Errorf("faint pixel shift rejected: %s", d)
	}
	pass("pixel comparison rejects a 2%% perturbation and tolerates a 1/255 shift")

	// Marker cross-check catches paint that disagrees with layout.
	if msg := markerCheck(img, []any{30.0, 10.0, 100.0, 50.0}, "#123456", 800); msg == "" {
		return lines, fmt.Errorf("marker cross-check missed a 20px displacement")
	}
	pass("marker cross-check rejects a rect that disagrees with the painted pixels")

	// Normalization sanity.
	if normCSS(" 16.66667px  ") != "16.67px" || normCSS("rgba(0, 0, 0, 0.5)") != "rgba(0, 0, 0, 0.5)" {
		return lines, fmt.Errorf("css normalization broken: %q", normCSS(" 16.66667px  "))
	}
	if !strings.Contains(short(normRect([]any{0.5, 1.49, 2.5, -0.4}, 1)), "[1,1,3,0]") {
		return lines, fmt.Errorf("rect rounding broken: %v", normRect([]any{0.5, 1.49, 2.5, -0.4}, 1))
	}
	pass("normalization: css numbers to 2 places, rects rounded half-up")
	return lines, nil
}

func cloneSide(s sideResult) sideResult {
	out := s
	out.Probes = append([]probeResult(nil), s.Probes...)
	return out
}

func cloneImg(img *image.RGBA) *image.RGBA {
	out := image.NewRGBA(img.Bounds())
	copy(out.Pix, img.Pix)
	return out
}
