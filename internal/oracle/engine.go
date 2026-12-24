//go:build linux

package oracle

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"math"
	"strings"
	"sync"
	"time"

	"browser/dom"
	"browser/engine"
	"browser/layout"
	"browser/netload"
	"browser/platform"
)

// sideResult is what one engine reports for a case.
type sideResult struct {
	Probes []probeResult
	Errors []string // script errors seen by the monitor (and console)
	Shot   *rgbaImage
	Fatal  error // the case could not be run at all
	// Unsupported: the engine's driver cannot perform one of the steps
	// (reported as n/a in second-opinion runs).
	Unsupported bool
}

var scrollbarOnce sync.Once

// HideScrollbars makes our engine reserve no scrollbar gutters, matching
// Chromium's --hide-scrollbars. It changes a package-level layout setting
// and is only for oracle runs.
func HideScrollbars() {
	scrollbarOnce.Do(func() {
		layout.ScrollbarSize = 0
		layout.ThinScrollbarSize = 0
	})
}

// enginePage wraps an engine.Page with a console channel for results.
type enginePage struct {
	p     *engine.Page
	token string

	mu       sync.Mutex
	lines    map[string]string // call id -> payload
	uncaught []string
	waiters  map[string]chan string
	seq      int
}

func newToken() string {
	var b [8]byte
	rand.Read(b[:])
	return "\x01oracle-" + hex.EncodeToString(b[:]) + ":"
}

func newEnginePage(width int, mods ...func(*engine.Config)) *enginePage {
	ep := &enginePage{token: newToken(), lines: map[string]string{}, waiters: map[string]chan string{}}
	cfg := engine.Config{
		Width: width, Height: DefaultHeight, DPR: 1,
		Loader:           netload.NewLoader(),
		ScriptingEnabled: true,
		ScriptTimeLimit:  5 * time.Second,
		OnConsole:        ep.console,
		OnDialog:         func(kind, msg, def string) (string, bool) { return def, true },
		OnOpenTab:        func(string) {},
	}
	for _, m := range mods {
		m(&cfg)
	}
	ep.p = engine.NewPage(cfg)
	return ep
}

func (ep *enginePage) console(level, msg string) {
	if rest, ok := strings.CutPrefix(msg, ep.token); ok {
		id, payload, _ := strings.Cut(rest, ":")
		ep.mu.Lock()
		if ch := ep.waiters[id]; ch != nil {
			delete(ep.waiters, id)
			ch <- payload
		} else {
			ep.lines[id] = payload
		}
		ep.mu.Unlock()
		return
	}
	if level == "error" && strings.HasPrefix(msg, "Uncaught") {
		ep.mu.Lock()
		if len(ep.uncaught) < 100 {
			ep.uncaught = append(ep.uncaught, msg)
		}
		ep.mu.Unlock()
	}
}

// eval runs expr (which must evaluate to a JSON-able value) in the page
// and returns its JSON text. Page.Eval reports nothing back, so the result
// travels through console.log tagged with a random token.
func (ep *enginePage) eval(ctx context.Context, expr string) (string, error) {
	ep.mu.Lock()
	ep.seq++
	id := fmt.Sprint(ep.seq)
	ch := make(chan string, 1)
	ep.waiters[id] = ch
	ep.mu.Unlock()
	// % is escaped so console format directives cannot fire; it can only
	// occur inside JSON strings, where \u0025 is equivalent.
	src := `(function(){var K=window.__oracleJSON||{stringify:JSON.stringify,String:String},r;` +
		`try{r='='+K.stringify((0,eval)(` + jsString("("+expr+"\n)") + `))}catch(e){r='!'+K.stringify(K.String(e&&e.message!==undefined?e.message:e))}` +
		`if(r==='=undefined')r='=null';console.log(` + jsString(ep.token+id+":") + `+r.split('%').join('\\u0025'))})()`
	ep.p.Eval(src)
	select {
	case s := <-ch:
		if strings.HasPrefix(s, "!") {
			var msg string
			json.Unmarshal([]byte(s[1:]), &msg)
			return "", fmt.Errorf("evaluation threw: %s", msg)
		}
		return strings.TrimPrefix(s, "="), nil
	case <-ctx.Done():
		ep.mu.Lock()
		delete(ep.waiters, id)
		ep.mu.Unlock()
		return "", fmt.Errorf("evaluation timed out (no report; script error or console truncated?)")
	}
}

func jsString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func evalTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(ctx, d)
}

// pollTrue polls a JS condition until it is true.
func pollTrue(ctx context.Context, what string, eval func(context.Context, string) (string, error), cond string, limit time.Duration) error {
	deadline := time.Now().Add(limit)
	var last error
	for time.Now().Before(deadline) {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		c, cancel := evalTimeout(ctx, 5*time.Second)
		s, err := eval(c, "!!("+cond+")")
		cancel()
		if err == nil && s == "true" {
			return nil
		}
		last = err
		time.Sleep(15 * time.Millisecond)
	}
	if last != nil {
		return fmt.Errorf("%s: %v", what, last)
	}
	return fmt.Errorf("%s: timed out", what)
}

// settledCond: loaded, two tasks after the load event, and no external
// script still loading (bounded: a script that never fires load or error,
// such as one inserted through innerHTML, stops counting after 2 s).
const settledCond = `document.readyState==='complete'&&window.__oracleSettled===true&&(window.__oraclePending()===0||Date.now()-window.__oracleSettledAt>2000)`

// scriptsDoneCond is polled before the monitor is read at the end.
const scriptsDoneCond = `!window.__oraclePending||window.__oraclePending()===0`

const errorsExpr = `window.__oracleErrors?window.__oracleErrors.slice(0,50):['oracle monitor missing (injected script did not run)']`

// runEngine runs a case in our engine.
func runEngine(ctx context.Context, srv *Server, c *Case) (res sideResult) {
	defer func() {
		if r := recover(); r != nil {
			res.Fatal = fmt.Errorf("panic in oracle engine side: %v", r)
		}
	}()
	HideScrollbars()
	w := c.Width()
	ep := newEnginePage(w, func(cfg *engine.Config) {
		cfg.PrefersDark = c.Spec.ColorScheme == "dark"
		cfg.ClassicScrollbars = c.Spec.Scrollbars
	})
	defer ep.p.Close()
	ep.p.Navigate(srv.URL(c))
	lctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	// Idle (load fired, no fetches, quiet queue) is best effort: a page
	// with a perpetual timer never goes quiet, and the settle condition
	// below is what both engines must reach.
	ictx, ic := context.WithTimeout(lctx, 10*time.Second)
	ep.p.WaitIdle(ictx)
	ic()
	if err := pollTrue(lctx, "load/settle", ep.eval, settledCond, 15*time.Second); err != nil {
		var st string
		dctx, dc := context.WithTimeout(ctx, 2*time.Second)
		ep.p.Do(dctx, func(d *engine.Doc) { st = d.DebugState() })
		dc()
		res.Fatal = fmt.Errorf("%v (%s)", err, st)
		res.Errors = ep.collectErrors(ctx)
		return
	}
	if c.Spec.Wait != "" {
		if err := pollTrue(lctx, "wait condition", ep.eval, c.Spec.Wait, 10*time.Second); err != nil {
			res.Fatal = err
			res.Errors = ep.collectErrors(ctx)
			return
		}
	}
	vctx, vc := evalTimeout(ctx, 5*time.Second)
	vp, err := ep.eval(vctx, "[innerWidth,innerHeight]")
	vc()
	if err != nil || vp != fmt.Sprintf("[%d,%d]", w, DefaultHeight) {
		res.Fatal = fmt.Errorf("viewport is %s (%v), want [%d,%d]", vp, err, w, DefaultHeight)
		return
	}
	if len(c.Spec.Steps) > 0 {
		sctx, sc := context.WithTimeout(ctx, 60*time.Second)
		// the GUI's window has keyboard focus while the user types
		ep.p.SendInput(platform.FocusEvent{Focused: true})
		err := runSteps(sctx, engineDriver{ep}, c.Spec.Steps)
		sc()
		if err != nil {
			res.Fatal = err
			res.Errors = ep.collectErrors(ctx)
			return
		}
	}
	res.Probes = make([]probeResult, len(c.Spec.Probes))
	if needsShot(c) {
		sctx, sc := context.WithTimeout(ctx, 15*time.Second)
		var img *image.RGBA
		var err error
		if c.Spec.ShotNow {
			img, err = ep.p.Snapshot(false) // the state the wait condition saw
		} else {
			img, err = ep.p.Screenshot(sctx)
		}
		sc()
		if err != nil {
			res.Fatal = fmt.Errorf("screenshot: %v", err)
			return
		}
		res.Shot = toRGBA(img)
	}
	// Go-side probes: layout tree and screenshot.
	dctx, dc := context.WithTimeout(ctx, 15*time.Second)
	ok := ep.p.Do(dctx, func(d *engine.Doc) {
		t := d.Layout()
		doc := d.Document()
		sx, sy := d.Scroll()
		for i := range c.Spec.Probes {
			p := &c.Spec.Probes[i]
			if !p.goSide() {
				continue
			}
			res.Probes[i] = engineGoProbe(t, doc, sx, sy, p, res.Shot)
		}
	})
	dc()
	if !ok {
		res.Fatal = errors.New("layout probes timed out")
		return
	}
	// JS-side probes (css, js) through the same runner Chromium uses.
	var idx []int
	var jps []jsProbe
	for i := range c.Spec.Probes {
		if !c.Spec.Probes[i].goSide() {
			idx = append(idx, i)
			jps = append(jps, toJSProbe(&c.Spec.Probes[i]))
		}
	}
	if len(jps) > 0 {
		jctx, jc := evalTimeout(ctx, 15*time.Second)
		s, err := ep.eval(jctx, runnerCall(jps))
		jc()
		if err != nil {
			res.Fatal = fmt.Errorf("probe runner: %v", err)
			res.Errors = ep.collectErrors(ctx)
			return
		}
		var inner string
		if err := json.Unmarshal([]byte(s), &inner); err != nil {
			res.Fatal = fmt.Errorf("probe runner returned %.200s", s)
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
	res.Errors = ep.collectErrors(ctx)
	return
}

func (ep *enginePage) collectErrors(ctx context.Context) []string {
	pctx, pc := evalTimeout(ctx, 10*time.Second)
	pollTrue(pctx, "pending scripts", ep.eval, scriptsDoneCond, 10*time.Second)
	pc()
	ectx, ec := evalTimeout(ctx, 5*time.Second)
	s, err := ep.eval(ectx, errorsExpr)
	ec()
	var errs []string
	if err != nil {
		errs = append(errs, "cannot read error monitor: "+err.Error())
	} else if json.Unmarshal([]byte(s), &errs) != nil {
		errs = append(errs, "bad error monitor report: "+s)
	}
	ep.mu.Lock()
	unc := append([]string(nil), ep.uncaught...)
	ep.mu.Unlock()
	if len(errs) == 0 {
		// The monitor saw nothing but the console did: still an error.
		for _, u := range unc {
			errs = append(errs, "console: "+u)
		}
	}
	return errs
}

func needsShot(c *Case) bool {
	for i := range c.Spec.Probes {
		p := &c.Spec.Probes[i]
		if p.Kind() == "paint" || p.Kind() == "pixels" || p.Marker != "" {
			return true
		}
	}
	return false
}

func engineGoProbe(t *layout.Tree, doc *dom.Document, sx, sy float64, p *Probe, shot *rgbaImage) (r probeResult) {
	defer func() {
		if x := recover(); x != nil {
			r = probeResult{Err: fmt.Sprintf("panic: %v", x)}
		}
	}()
	if doc == nil || t == nil {
		return probeResult{Err: "no document/layout"}
	}
	rectOf := func(n *dom.Node) any {
		bb, ok := t.BorderBox(n)
		if !ok {
			return nil
		}
		return []any{bb.X(), bb.Y(), bb.W(), bb.H()}
	}
	switch p.Kind() {
	case "layout":
		if p.All {
			ns, err := doc.QuerySelectorAll(p.Layout)
			if err != nil {
				return probeResult{Err: err.Error()}
			}
			out := []any{}
			for _, n := range ns {
				out = append(out, rectOf(n))
			}
			return probeResult{Value: out}
		}
		n, err := doc.QuerySelector(p.Layout)
		if err != nil {
			return probeResult{Err: err.Error()}
		}
		if n == nil {
			return probeResult{Err: "no element matches " + p.Layout}
		}
		return probeResult{Value: rectOf(n)}
	case "hit":
		n, _ := t.HitTest(p.Hit[0]+sx, p.Hit[1]+sy)
		return probeResult{Value: nodeDesc(n)}
	case "link":
		n := t.LinkAt(p.Link[0]+sx, p.Link[1]+sy)
		if n == nil {
			return probeResult{Value: nil}
		}
		if v, ok := n.GetAttribute("href"); ok {
			return probeResult{Value: v}
		}
		if v, ok := n.GetAttributeNS(dom.NamespaceXLink, "href"); ok {
			return probeResult{Value: v}
		}
		return probeResult{Value: nil}
	case "paint":
		if shot == nil {
			return probeResult{Err: "no screenshot"}
		}
		return probeResult{Value: paintBBox(shot, p.Paint)}
	case "pixels":
		if shot == nil {
			return probeResult{Err: "no screenshot"}
		}
		return probeResult{Img: crop(shot, p.Clip)}
	}
	return probeResult{Err: "not a Go-side probe"}
}

func nodeDesc(n *dom.Node) any {
	if n == nil || n.Type != dom.ElementNode {
		return nil
	}
	id, _ := n.GetAttribute("id")
	class, _ := n.GetAttribute("class")
	return describeNodeParts(n.LocalName, id, class)
}

// engineDriver performs input steps through Page.SendInput, the path the
// GUI uses for window-system events.
type engineDriver struct{ ep *enginePage }

func (d engineDriver) evalJSON(ctx context.Context, expr string) (string, error) {
	c, cancel := evalTimeout(ctx, 10*time.Second)
	defer cancel()
	return d.ep.eval(c, expr)
}

func (d engineDriver) supports(string) bool { return true }

func platformMods(m int) platform.Mods {
	var out platform.Mods
	if m&modShift != 0 {
		out |= platform.ModShift
	}
	if m&modCtrl != 0 {
		out |= platform.ModCtrl
	}
	if m&modAlt != 0 {
		out |= platform.ModAlt
	}
	if m&modMeta != 0 {
		out |= platform.ModMeta
	}
	return out
}

func (d engineDriver) dispatch(ctx context.Context, acts []inputAction) error {
	p := d.ep.p
	px := func(v float64) int { return int(math.Round(v)) } // DPR 1
	for _, a := range acts {
		mods := platformMods(a.Mods)
		switch a.Kind {
		case "move":
			p.SendInput(platform.MouseEvent{X: px(a.X), Y: px(a.Y), Buttons: a.Buttons, Mods: mods, Kind: platform.MouseMove})
		case "down":
			p.SendInput(platform.MouseEvent{X: px(a.X), Y: px(a.Y), Button: a.Button, Buttons: a.Buttons, Mods: mods, Kind: platform.MouseDown})
		case "up":
			p.SendInput(platform.MouseEvent{X: px(a.X), Y: px(a.Y), Button: a.Button, Buttons: a.Buttons, Mods: mods, Kind: platform.MouseUp})
		case "wheel":
			p.SendInput(platform.WheelEvent{X: px(a.X), Y: px(a.Y), DX: a.DX, DY: a.DY, DeltaMode: platform.DeltaPixel, Mods: mods})
		case "keydown", "keyup":
			k := a.Key
			text := k.Text
			if a.Kind == "keyup" || a.Mods&(modCtrl|modAlt|modMeta) != 0 || text == "\r" {
				text = "" // releases, shortcuts and Enter insert no text
			}
			p.SendInput(platform.KeyEvent{Key: k.Key, Code: k.Code, Text: text, Mods: mods, Down: a.Kind == "keydown"})
		case "insert":
			// an input method commit: a key event pair whose key and text
			// are the committed string (see platform's IME protocol)
			p.SendInput(platform.KeyEvent{Key: a.Text, Text: a.Text, Down: true})
			p.SendInput(platform.KeyEvent{Key: a.Text, Down: false})
		}
	}
	// barrier: input tasks run before ordinary tasks, so once this one
	// ran every event above has been handled
	if !p.Do(ctx, func(*engine.Doc) {}) {
		return errors.New("engine page closed or timed out handling input")
	}
	return nil
}
