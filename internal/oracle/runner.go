//go:build linux

package oracle

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// Status of a case.
const (
	StatusPass  = "pass"
	StatusFail  = "fail"
	StatusXFail = "xfail"
	StatusXPass = "xpass"
	StatusError = "error" // harness or reference problem (not an engine verdict)
	StatusSkip  = "skip"  // the reference engine's driver cannot perform a step
)

// Options configures a run.
type Options struct {
	Corpus        string         // corpus directory (testdata/oracle)
	Filter        *regexp.Regexp // case name filter (nil = all)
	Engine        string         // reference engine: chromium (default), firefox, webkit
	SecondOpinion bool           // re-run failing/XFAIL cases on the other two engines
	Chrome        string         // Chromium executable ("" = FindChromium)
	Firefox       string         // Firefox executable ("" = FindFirefox)
	WebKit        string         // WebKitWebDriver executable ("" = FindWebKitDriver)
	TmpRoot       string         // where browser profiles go
	Workers       int            // our engine's parallelism (default GOMAXPROCS)
	ChromeWorkers int            // concurrent reference pages (default: the engine's Parallel)
	Artifacts     string         // directory for pixel diff PNGs ("" = none)
	SelfTest      bool           // run the harness self-test first
	ViewportCheck bool           // run the alternating viewport checks first
	Log           io.Writer      // progress output (nil = discard)
}

// ProbeOutcome is one probe's comparison.
type ProbeOutcome struct {
	Index    int        `json:"index"`
	Kind     string     `json:"kind"`
	Desc     string     `json:"desc"`
	Expected any        `json:"expected"`
	Actual   any        `json:"actual"`
	OK       bool       `json:"ok"`
	Pixels   *PixelDiff `json:"pixels,omitempty"`
	Marker   string     `json:"marker_problem,omitempty"` // marker cross-check failure (ours)
	RefNote  string     `json:"reference_problem,omitempty"`
}

// CaseResult is one case's verdict.
type CaseResult struct {
	Name         string         `json:"name"`
	Category     string         `json:"category"`
	Title        string         `json:"title,omitempty"`
	Status       string         `json:"status"`
	KnownFailure string         `json:"known_failure,omitempty"`
	Problem      string         `json:"problem,omitempty"` // why it failed / errored, in short
	Probes       []ProbeOutcome `json:"probes,omitempty"`
	RefErrors    []string       `json:"reference_errors,omitempty"`
	EngineErrors []string       `json:"engine_errors,omitempty"`
	Millis       int64          `json:"ms"`
}

// CategorySummary counts statuses for one category.
type CategorySummary struct {
	Pass, Fail, XFail, XPass, Error, Skip, Total int
}

// Report is the machine-readable result of a run.
type Report struct {
	Engine     string                      `json:"engine"`    // reference engine name
	Reference  string                      `json:"reference"` // reference engine version
	Others     map[string]string           `json:"second_opinion_engines,omitempty"`
	Started    time.Time                   `json:"started"`
	Seconds    float64                     `json:"seconds"`
	SelfTest   []string                    `json:"self_test,omitempty"`
	Cases      []*CaseResult               `json:"cases"`
	Categories map[string]*CategorySummary `json:"categories"`
	Totals     CategorySummary             `json:"totals"`
	// SecondOpinion is the agreement matrix (with -second-opinion).
	SecondOpinion []*OpinionRow `json:"second_opinion,omitempty"`
}

// OK reports whether the run is green (no fail, xpass or error).
func (r *Report) OK() bool { return r.Totals.Fail == 0 && r.Totals.XPass == 0 && r.Totals.Error == 0 }

// Run loads the corpus, runs every case on both engines and compares.
func Run(ctx context.Context, opts Options) (rep *Report, err error) {
	log := opts.Log
	if log == nil {
		log = io.Discard
	}
	cases, err := LoadCorpus(opts.Corpus)
	if err != nil {
		return nil, err
	}
	if opts.Filter != nil {
		var keep []*Case
		for _, c := range cases {
			if opts.Filter.MatchString(c.Name) {
				keep = append(keep, c)
			}
		}
		cases = keep
	}
	if len(cases) == 0 && !opts.SelfTest {
		return nil, fmt.Errorf("no cases selected")
	}
	srv := NewServer(opts.Corpus)
	defer srv.Close()
	for _, c := range cases {
		srv.AddCase(c)
	}
	lo := LaunchOptions{Chrome: opts.Chrome, Firefox: opts.Firefox, WebKit: opts.WebKit, TmpRoot: opts.TmpRoot}
	primary := opts.Engine
	if primary == "" {
		primary = EngineChromium
	}
	ref, err := LaunchRef(primary, lo)
	if err != nil {
		return nil, err
	}
	defer ref.Close()
	defer func() {
		if r := recover(); r != nil {
			KillAll()
			panic(r)
		}
	}()
	rep = &Report{Engine: ref.Name(), Reference: ref.Version(), Started: time.Now(), Categories: map[string]*CategorySummary{}}
	fmt.Fprintf(log, "oracle: %s, %d cases\n", ref.Version(), len(cases))

	// Second-opinion engines are started up front so the harness checks
	// cover them too.
	var others []RefBrowser
	if opts.SecondOpinion {
		rep.Others = map[string]string{}
		for _, name := range []string{EngineChromium, EngineFirefox, EngineWebKit} {
			if name == ref.Name() {
				continue
			}
			o, err := LaunchRef(name, lo)
			if err != nil {
				fmt.Fprintf(log, "oracle: second opinion: %s unavailable: %v\n", name, err)
				rep.Others[name] = "unavailable: " + err.Error()
				continue
			}
			defer o.Close()
			others = append(others, o)
			rep.Others[name] = o.Version()
			fmt.Fprintf(log, "oracle: second opinion: %s\n", o.Version())
		}
	}

	if opts.ViewportCheck {
		if err := viewportChecks(ctx, ref, srv, true); err != nil {
			return nil, err
		}
		names := []string{ref.Name()}
		for _, o := range others {
			if err := viewportChecks(ctx, o, srv, false); err != nil {
				return nil, err
			}
			names = append(names, o.Name())
		}
		fmt.Fprintf(log, "oracle: viewport checks passed (800, 480, 1000, 600, 800 on %s and our engine)\n", strings.Join(names, ", "))
	}
	if opts.SelfTest {
		lines, err := SelfTest(ctx, ref, srv)
		rep.SelfTest = lines
		if err != nil {
			return rep, fmt.Errorf("self-test failed: %w", err)
		}
		for _, o := range others {
			ls, err := faultChecks(ctx, o.Name(), func(c *Case) sideResult { return runRef(ctx, o, srv, c) }, srv, hasErrorChannel(o))
			rep.SelfTest = append(rep.SelfTest, ls...)
			if err != nil {
				return rep, fmt.Errorf("self-test failed: %w", err)
			}
			ls, err = interactCheck(ctx, o.Name(), func(c *Case) sideResult { return runRef(ctx, o, srv, c) }, srv)
			rep.SelfTest = append(rep.SelfTest, ls...)
			if err != nil {
				return rep, fmt.Errorf("self-test failed: %w", err)
			}
		}
		fmt.Fprintf(log, "oracle: self-test passed (%d checks)\n", len(rep.SelfTest))
	}

	refRes := make([]sideResult, len(cases))
	engineRes := make([]sideResult, len(cases))
	durs := make([]time.Duration, len(cases))
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		parallel(len(cases), defInt(opts.ChromeWorkers, ref.Parallel()), func(i int) {
			refRes[i] = runRef(ctx, ref, srv, cases[i])
		})
	}()
	go func() {
		defer wg.Done()
		parallel(len(cases), defInt(opts.Workers, runtime.GOMAXPROCS(0)), func(i int) {
			t0 := time.Now()
			engineRes[i] = runEngine(ctx, srv, cases[i])
			durs[i] = time.Since(t0)
		})
	}()
	wg.Wait()

	for i, c := range cases {
		cr := compareCase(c, ref.Name(), refRes[i], engineRes[i], opts.Artifacts)
		cr.Millis = durs[i].Milliseconds()
		rep.Cases = append(rep.Cases, cr)
	}
	rep.tally()
	if opts.SecondOpinion {
		rep.SecondOpinion = secondOpinion(ctx, cases, refRes, engineRes, rep, ref.Name(), others, srv, log)
	}
	rep.Seconds = time.Since(rep.Started).Seconds()
	return rep, nil
}

func defInt(v, d int) int {
	if v > 0 {
		return v
	}
	return d
}

// parallel runs fn(0..n-1) on k workers.
func parallel(n, k int, fn func(int)) {
	if k < 1 {
		k = 1
	}
	ch := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < k; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				fn(i)
			}
		}()
	}
	for i := 0; i < n; i++ {
		ch <- i
	}
	close(ch)
	wg.Wait()
}

func (r *Report) tally() {
	r.Categories = map[string]*CategorySummary{}
	r.Totals = CategorySummary{}
	for _, c := range r.Cases {
		s := r.Categories[c.Category]
		if s == nil {
			s = &CategorySummary{}
			r.Categories[c.Category] = s
		}
		for _, t := range []*CategorySummary{s, &r.Totals} {
			t.Total++
			switch c.Status {
			case StatusPass:
				t.Pass++
			case StatusFail:
				t.Fail++
			case StatusXFail:
				t.XFail++
			case StatusXPass:
				t.XPass++
			case StatusSkip:
				t.Skip++
			default:
				t.Error++
			}
		}
	}
}

// compareCase scores one case.
func compareCase(c *Case, refName string, ref, ours sideResult, artifacts string) *CaseResult {
	cr := &CaseResult{Name: c.Name, Category: c.Category, Title: c.Spec.Title, KnownFailure: c.Spec.KnownFailure,
		RefErrors: ref.Errors, EngineErrors: ours.Errors}
	if ref.Unsupported {
		cr.Status, cr.Problem = StatusSkip, refName+": "+ref.Fatal.Error()
		return cr
	}
	// Reference problems: the case itself is broken.
	if ref.Fatal != nil {
		cr.Status, cr.Problem = StatusError, refName+": "+ref.Fatal.Error()
		return cr
	}
	if len(ref.Errors) > 0 && !c.Spec.AllowErrors {
		cr.Status, cr.Problem = StatusError, refName+" reported script errors (fix the case or set allow_errors)"
		return cr
	}
	step := c.round()
	engineFailed := false
	var problems []string
	if ours.Fatal != nil {
		engineFailed = true
		problems = append(problems, "engine: "+ours.Fatal.Error())
	} else if len(ours.Errors) > 0 && !c.Spec.AllowErrors {
		engineFailed = true
		problems = append(problems, "engine script errors: "+strings.Join(ours.Errors, "; "))
	}
	th := DefaultThreshold
	if c.Spec.Threshold != nil {
		th = *c.Spec.Threshold
	}
	refBroken := false
	for i := range c.Spec.Probes {
		p := &c.Spec.Probes[i]
		po := ProbeOutcome{Index: i, Kind: p.Kind(), Desc: p.Desc()}
		rr := ref.Probes[i]
		if rr.Err != "" {
			po.RefNote = refName + " probe error: " + rr.Err
			refBroken = true
		}
		var or probeResult
		if ours.Probes != nil {
			or = ours.Probes[i]
		} else {
			or = probeResult{Err: "not run"}
		}
		if p.Kind() == "pixels" {
			if rr.Img == nil || or.Img == nil {
				po.Actual = map[string]any{"error": "no image"}
			} else {
				d := comparePixels(rr.Img, or.Img, th)
				po.Pixels = &d
				po.OK = d.OK
				po.Expected = fmt.Sprintf("%dx%d screenshot", d.SizeA[0], d.SizeA[1])
				po.Actual = d.String()
				if !d.OK && artifacts != "" {
					base := filepath.Join(artifacts, strings.ReplaceAll(c.Name, "/", "__")+fmt.Sprintf("-p%d", i))
					os.MkdirAll(artifacts, 0o755)
					writePNG(base+"-"+refName+".png", rr.Img)
					writePNG(base+"-ours.png", or.Img)
					writePNG(base+"-diff.png", diffImage(rr.Img, or.Img))
				}
			}
		} else {
			po.Expected = normalize(p, rr, step)
			po.Actual = normalize(p, or, step)
			po.OK = or.Err == "" && rr.Err == "" && jsonEqual(po.Expected, po.Actual)
			if !po.OK && c.Spec.Tolerance > 0 && or.Err == "" && rr.Err == "" && (p.Kind() == "layout" || p.Kind() == "paint") {
				po.OK = nearlyEqual(po.Expected, po.Actual, c.Spec.Tolerance)
			}
		}
		if p.Marker != "" {
			if msg := markerCheck(ref.Shot, rr.Value, p.Marker, c.Width()); msg != "" {
				po.RefNote = strings.TrimPrefix(po.RefNote+"; ", "; ") + refName + " marker: " + msg
				refBroken = true
			}
			if ours.Shot != nil {
				if msg := markerCheck(ours.Shot, or.Value, p.Marker, c.Width()); msg != "" {
					po.Marker = msg
					po.OK = false
				}
			}
		}
		if !po.OK && !refBroken {
			problems = append(problems, po.Desc)
		}
		cr.Probes = append(cr.Probes, po)
	}
	if refBroken {
		cr.Status, cr.Problem = StatusError, "reference probe failed in "+refName+" (fix the case)"
		return cr
	}
	failed := engineFailed
	for _, po := range cr.Probes {
		if !po.OK {
			failed = true
		}
	}
	switch {
	case failed && c.Spec.KnownFailure != "":
		cr.Status = StatusXFail
	case failed:
		cr.Status = StatusFail
	case c.Spec.KnownFailure != "":
		cr.Status = StatusXPass
		problems = append(problems, "matches "+refName+" now: remove known_failure")
	default:
		cr.Status = StatusPass
	}
	cr.Problem = strings.Join(problems, "; ")
	return cr
}

// nearlyEqual is jsonEqual with numbers allowed to differ by tol.
func nearlyEqual(a, b any, tol float64) bool {
	switch x := a.(type) {
	case float64:
		y, ok := b.(float64)
		return ok && math.Abs(x-y) <= tol+1e-9
	case []any:
		y, ok := b.([]any)
		if !ok || len(x) != len(y) {
			return false
		}
		for i := range x {
			if !nearlyEqual(x[i], y[i], tol) {
				return false
			}
		}
		return true
	}
	return jsonEqual(a, b)
}

// markerCheck verifies that the pixels painted in the marker colour cover
// the reported rect (clipped to the viewport) within 1px per edge.
func markerCheck(shot *rgbaImage, rect any, marker string, width int) string {
	if shot == nil {
		return "no screenshot"
	}
	a, ok := rect.([]any)
	if !ok || len(a) != 4 {
		return ""
	}
	x0, _ := a[0].(float64)
	y0, _ := a[1].(float64)
	w, _ := a[2].(float64)
	h, _ := a[3].(float64)
	x1, y1 := math.Min(x0+w, float64(width)), math.Min(y0+h, DefaultHeight)
	x0, y0 = math.Max(0, x0), math.Max(0, y0)
	pb := paintBBox(shot, marker)
	if x1-x0 < 1 || y1-y0 < 1 {
		if pb != nil {
			return fmt.Sprintf("marker painted at %v but rect is empty in the viewport", pb)
		}
		return ""
	}
	b, ok := pb.([]any)
	if !ok {
		return fmt.Sprintf("marker %s not painted; rect %v", marker, roundAll(a))
	}
	px0, py0 := b[0].(float64), b[1].(float64)
	px1, py1 := px0+b[2].(float64), py0+b[3].(float64)
	if math.Abs(px0-x0) > 1 || math.Abs(py0-y0) > 1 || math.Abs(px1-x1) > 1 || math.Abs(py1-y1) > 1 {
		return fmt.Sprintf("marker painted at %v, rect is %v", pb, roundAll(a))
	}
	return ""
}

func roundAll(a []any) []any {
	out := make([]any, len(a))
	for i, v := range a {
		if f, ok := v.(float64); ok {
			out[i] = roundTo(f, 0.01)
		} else {
			out[i] = v
		}
	}
	return out
}

// WriteJSON writes the machine-readable report.
func (r *Report) WriteJSON(path string) error {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

func short(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return fmt.Sprint(v)
	}
	s := string(b)
	if len(s) > 400 {
		s = s[:397] + "..."
	}
	return s
}

// WriteText writes the human-readable report: one line per case that is
// not a plain pass, an expected-vs-actual diff per failing probe, and the
// per-category summary. verbose also details XFAILs.
func (r *Report) WriteText(w io.Writer, verbose bool) {
	for _, c := range r.Cases {
		if c.Status == StatusPass {
			continue
		}
		detail := c.Status != StatusXFail || verbose
		line := fmt.Sprintf("%-5s %s", strings.ToUpper(c.Status), c.Name)
		if c.Status == StatusXFail {
			line += " — " + c.KnownFailure
		}
		fmt.Fprintln(w, line)
		if !detail {
			continue
		}
		if c.Problem != "" && c.Status != StatusXFail {
			fmt.Fprintf(w, "      problem: %s\n", c.Problem)
		}
		for _, e := range c.RefErrors {
			fmt.Fprintf(w, "      %s error: %s\n", r.refName(), e)
		}
		for _, e := range c.EngineErrors {
			fmt.Fprintf(w, "      engine error:   %s\n", e)
		}
		for _, p := range c.Probes {
			if p.OK && p.RefNote == "" {
				continue
			}
			fmt.Fprintf(w, "      [%d] %s\n", p.Index, p.Desc)
			if p.RefNote != "" {
				fmt.Fprintf(w, "          reference: %s\n", p.RefNote)
			}
			fmt.Fprintf(w, "          %-9s %s\n", r.refName()+":", short(p.Expected))
			fmt.Fprintf(w, "          ours:     %s\n", short(p.Actual))
			if p.Marker != "" {
				fmt.Fprintf(w, "          marker:   %s\n", p.Marker)
			}
		}
	}
	r.WriteSummary(w)
	if len(r.SecondOpinion) > 0 {
		r.WriteSecondOpinion(w)
	}
}

func (r *Report) refName() string {
	if r.Engine == "" {
		return EngineChromium
	}
	return r.Engine
}

// WriteSummary prints the per-category table and totals.
func (r *Report) WriteSummary(w io.Writer) {
	cats := make([]string, 0, len(r.Categories))
	for k := range r.Categories {
		cats = append(cats, k)
	}
	sort.Strings(cats)
	fmt.Fprintf(w, "\n%-14s %5s %5s %5s %5s %5s %5s %5s\n", "category", "total", "pass", "fail", "xfail", "xpass", "error", "skip")
	for _, k := range cats {
		s := r.Categories[k]
		fmt.Fprintf(w, "%-14s %5d %5d %5d %5d %5d %5d %5d\n", k, s.Total, s.Pass, s.Fail, s.XFail, s.XPass, s.Error, s.Skip)
	}
	t := r.Totals
	fmt.Fprintf(w, "%-14s %5d %5d %5d %5d %5d %5d %5d\n", "TOTAL", t.Total, t.Pass, t.Fail, t.XFail, t.XPass, t.Error, t.Skip)
	verdict := "OK"
	if !r.OK() {
		verdict = "FAILED"
	}
	fmt.Fprintf(w, "oracle: %s in %.1fs (%s)\n", verdict, r.Seconds, r.Reference)
}

// UpdateKnown rewrites the specs: failing cases get known_failure (with the
// failing probes), XPASS cases lose it. Errors are left alone. It returns
// the names changed.
func UpdateKnown(cases []*Case, rep *Report) ([]string, error) {
	byName := map[string]*Case{}
	for _, c := range cases {
		byName[c.Name] = c
	}
	var changed []string
	for _, cr := range rep.Cases {
		c := byName[cr.Name]
		if c == nil {
			continue
		}
		switch cr.Status {
		case StatusFail:
			var bad []string
			for _, p := range cr.Probes {
				if !p.OK {
					bad = append(bad, p.Desc)
				}
			}
			reason := "auto: " + strings.Join(bad, "; ")
			if len(bad) == 0 {
				reason = "auto: " + cr.Problem
			}
			if len(reason) > 300 {
				reason = reason[:297] + "..."
			}
			c.Spec.KnownFailure = reason
		case StatusXPass:
			c.Spec.KnownFailure = ""
		default:
			continue
		}
		if err := c.WriteSpec(); err != nil {
			return changed, err
		}
		changed = append(changed, c.Name)
	}
	return changed, nil
}
