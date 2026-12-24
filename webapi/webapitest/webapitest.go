// Package webapitest provides a fake webapi.Host for tests: a real DOM,
// style resolver and layout, a virtual clock, in-memory storage, console
// capture and a task queue that tests drain explicitly.
package webapitest

import (
	"context"
	"fmt"
	"image"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/anim"
	"browser/dom"
	"browser/gfx/text"
	"browser/html"
	"browser/js"
	"browser/layout"
	"browser/netload"
	"browser/resource"
	"browser/style"
	"browser/svg"
	"browser/webapi"
)

var (
	fontOnce sync.Once
	fontDB   *text.FontDB
)

// Fonts returns a shared font database.
func Fonts() *text.FontDB {
	fontOnce.Do(func() { fontDB = resource.Null{}.Fonts() })
	return fontDB
}

// ConsoleEntry is one console message.
type ConsoleEntry struct {
	Level, Text string
}

// Navigation records a Host.Navigate call.
type Navigation struct {
	URL     string
	Replace bool
}

// PushStateCall records a Host.PushState call.
type PushStateCall struct {
	State   any
	Title   string
	URL     string
	Replace bool
}

// Host is the fake host.
type Host struct {
	Doc    *dom.Document
	Res    *style.Resolver
	Ld     *netload.Loader
	Base   *url.URL
	Clock  time.Time
	VW, VH float64
	SX, SY float64
	DPR    float64

	mu      sync.Mutex
	tasks   []func()
	wake    chan struct{}
	pending int // tasks expected from goroutines (informational)

	Log         []ConsoleEntry
	Navigations []Navigation
	HistoryGos  []int
	PushStates  []PushStateCall
	Renders     int
	Layouts     int // layout passes run by Layout (cache misses)
	Dialogs     []string
	DialogFunc  func(kind, msg, def string) (string, bool)
	Images      map[*dom.Node]image.Image
	// CleanImages records image provenance (webapi.ImageProvenancer):
	// true for an image whose bytes passed a CORS check. Images without
	// an entry are judged by their src URL (same-origin or data:).
	CleanImages map[*dom.Node]bool
	Local       *MemStorage
	Session     *MemStorage
	// SMIL, when set, is returned by SVGTimeline (webapi.SVGTimelineHost)
	// with SMILNow as the clock; Env.SMILUpdate plays the engine's part.
	SMIL *svg.Timeline
	// Anim is the document's CSS/Web Animations timeline, created by the
	// first AnimationTimeline call (webapi.AnimationTimelineHost, anim.go);
	// Frame updates it.
	Anim       *anim.Timeline
	animEvents []anim.Event
	// Clipboard is the system clipboard (webapi.ClipboardHost);
	// Activation is the document's transient user activation
	// (webapi.UserActivationHost); ClipboardRead is the clipboard-read
	// permission state ("" = denied; webapi.ClipboardReadPermitter).
	Clipboard     string
	Activation    bool
	ClipboardRead string
	// EchoConsole prints console output to the test log.
	T testing.TB

	tree     *layout.Tree
	treeVer  uint64
	treeVW   float64
	treeVH   float64
	canvasFn func(*dom.Node) *image.RGBA
}

// Env bundles a host and its window.
type Env struct {
	*Host
	W *webapi.Window
	T testing.TB
}

// Options configures New.
type Options struct {
	URL     string // document URL (default http://example.test/)
	Loader  *netload.Loader
	Window  webapi.Options
	NoParse bool // the HTML is set as innerHTML of body instead of parsed as a document
	// Scripts: when true, scripts in the HTML are executed during parsing.
	Scripts bool
	// WrapHost, if set, returns the host given to the window in place of
	// the test host (to add optional host interfaces such as
	// webapi.FrameHost).
	WrapHost func(h *Host) webapi.Host
	// DOMBudget, if set, is the document's aggregate DOM budget (as the
	// engine gives every page one; dom/budget.go).
	DOMBudget *dom.Budget
}

// New parses src as an HTML document and creates a window for it. Inline
// and external scripts in src run during parsing when opts.Scripts is set.
func New(t testing.TB, src string, opts ...Options) *Env {
	var o Options
	if len(opts) > 0 {
		o = opts[0]
	}
	if o.URL == "" {
		o.URL = "http://example.test/"
	}
	u, err := url.Parse(o.URL)
	if err != nil {
		t.Fatalf("bad URL: %v", err)
	}
	h := &Host{
		Base:    u,
		Clock:   time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC),
		VW:      800,
		VH:      600,
		DPR:     1,
		wake:    make(chan struct{}, 1),
		Images:  map[*dom.Node]image.Image{},
		Local:   NewMemStorage(),
		Session: NewMemStorage(),
		T:       t,
		Ld:      o.Loader,
	}
	if h.Ld == nil {
		h.Ld = netload.NewLoader()
		// documents have public-looking URLs (example.test) while test
		// servers run on loopback: disable local network protection
		h.Ld.AllowPrivateNetwork = true
	}
	doc := dom.NewDocument()
	doc.URL = u.String()
	doc.ContentType = "text/html"
	doc.ScriptingEnabled = true
	if o.DOMBudget != nil {
		doc.SetBudget(o.DOMBudget)
	}
	h.Doc = doc
	h.Res = style.NewResolver(doc)
	env := &Env{Host: h, T: t}
	if o.Window.TimeLimit == 0 {
		o.Window.TimeLimit = 5 * time.Second * raceSlowdown
	}
	if o.Window.Debug == false {
		o.Window.Debug = true
	}
	// Parse with a parser so document.write works during parsing.
	p := html.NewParser(html.ParseOptions{
		URL:              u.String(),
		Document:         doc,
		ScriptingEnabled: true,
		OnScript: func(el *dom.Node) {
			if !o.Scripts || env.W == nil {
				return
			}
			env.runParserScript(el)
		},
	})
	var wh webapi.Host = h
	if o.WrapHost != nil {
		wh = o.WrapHost(h)
	}
	env.W = webapi.NewWindow(wh, o.Window)
	h.SetCanvasSource(env.W.CanvasBitmap)
	env.W.SetParser(p)
	doc.ReadyState = "loading"
	p.Write(src)
	p.Close()
	env.W.SetParser(nil)
	doc.SetReadyState("interactive")
	env.W.FireLifecycle("DOMContentLoaded")
	doc.SetReadyState("complete")
	env.W.FireLifecycle("load")
	env.W.PerformMicrotaskCheckpoint()
	return env
}

func (e *Env) runParserScript(el *dom.Node) {
	t, _ := el.GetAttribute("type")
	t = strings.ToLower(strings.TrimSpace(t))
	if t != "" && t != "text/javascript" && t != "module" && t != "application/javascript" {
		return
	}
	el.SetScriptAlreadyStarted(true)
	if src, ok := el.GetAttribute("src"); ok {
		u, err := netload.Resolve(e.Doc.BaseURL(), src)
		if err != nil {
			return
		}
		resp, err := e.Ld.Fetch(context.Background(), netload.Request{URL: u, Dest: netload.DestScript})
		if err != nil || !resp.OK() {
			e.W.FireEvent(el, "error", false, false)
			return
		}
		body, _ := resp.Text()
		if t == "module" {
			e.W.ExecuteModule(el, body, u.String())
		} else {
			e.W.ExecuteScript(el, body, u.String())
		}
		e.W.FireEvent(el, "load", false, false)
		return
	}
	if t == "module" {
		e.W.ExecuteModule(el, el.ChildTextContent(), e.Doc.URL)
		return
	}
	e.W.ExecuteScript(el, el.ChildTextContent(), e.Doc.URL)
}

// ---------------------------------------------------------------------------
// webapi.Host

func (h *Host) Document() *dom.Document      { return h.Doc }
func (h *Host) Resolver() *style.Resolver    { return h.Res }
func (h *Host) Loader() *netload.Loader      { return h.Ld }
func (h *Host) Fonts() *text.FontDB          { return Fonts() }
func (h *Host) BaseURL() *url.URL            { return h.Doc.BaseURL() }
func (h *Host) Viewport() (float64, float64) { return h.VW, h.VH }
func (h *Host) Scroll() (float64, float64)   { return h.SX, h.SY }
func (h *Host) Now() time.Time               { return h.Clock }
func (h *Host) RequestRender()               { h.Renders++ }
func (h *Host) DevicePixelRatio() float64    { return h.DPR }

func (h *Host) Layout() *layout.Tree {
	if h.tree != nil && h.treeVer == h.Doc.Version && h.treeVW == h.VW && h.treeVH == h.VH {
		return h.tree
	}
	prov := provider{h}
	h.Layouts++
	h.tree = layout.Layout(h.Doc, h.Res, prov, layout.Viewport{W: h.VW, H: h.VH, DPR: h.DPR})
	h.treeVer, h.treeVW, h.treeVH = h.Doc.Version, h.VW, h.VH
	return h.tree
}

type provider struct{ h *Host }

func (p provider) Image(n *dom.Node, u string) (image.Image, bool) {
	if n != nil {
		if img, ok := p.h.Images[n]; ok {
			return img, true
		}
	}
	return nil, false
}
func (p provider) SVGImage(string) (*dom.Document, bool) { return nil, false }
func (p provider) Canvas(n *dom.Node) *image.RGBA {
	if p.h.canvasFn != nil {
		return p.h.canvasFn(n)
	}
	return nil
}
func (p provider) Fonts() *text.FontDB { return Fonts() }

func (h *Host) ScrollTo(x, y float64) {
	if t := h.Layout(); t != nil {
		dw, dh := t.DocumentSize()
		if x > dw-h.VW {
			x = dw - h.VW
		}
		if y > dh-h.VH {
			y = dh - h.VH
		}
	}
	if x < 0 {
		x = 0
	}
	if y < 0 {
		y = 0
	}
	h.SX, h.SY = x, y
}

func (h *Host) Navigate(u string, replace bool) {
	h.Navigations = append(h.Navigations, Navigation{u, replace})
}

func (h *Host) HistoryGo(d int) { h.HistoryGos = append(h.HistoryGos, d) }

func (h *Host) PushState(state any, title, u string, replace bool) {
	h.PushStates = append(h.PushStates, PushStateCall{state, title, u, replace})
}

func (h *Host) PostTask(source string, fn func()) {
	h.mu.Lock()
	h.tasks = append(h.tasks, fn)
	h.mu.Unlock()
	select {
	case h.wake <- struct{}{}:
	default:
	}
}

func (h *Host) ImageFor(n *dom.Node) image.Image { return h.Images[n] }

func (h *Host) WriteClipboard(s string) error   { h.Clipboard = s; return nil }
func (h *Host) ReadClipboard() (string, error)  { return h.Clipboard, nil }
func (h *Host) HasTransientActivation() bool    { return h.Activation }
func (h *Host) ClipboardReadPermission() string { return h.ClipboardRead }

// ImageOriginClean implements webapi.ImageProvenancer from CleanImages.
func (h *Host) ImageOriginClean(n *dom.Node) (clean, known bool) {
	v, ok := h.CleanImages[n]
	return v, ok
}

func (h *Host) Storage(session bool) webapi.Storage {
	if session {
		return h.Session
	}
	return h.Local
}

func (h *Host) Dialog(kind, msg, def string) (string, bool) {
	h.Dialogs = append(h.Dialogs, kind+":"+msg)
	if h.DialogFunc != nil {
		return h.DialogFunc(kind, msg, def)
	}
	if kind == "prompt" {
		return def, true
	}
	return "", kind != "confirm"
}

func (h *Host) Console(level, s string) {
	h.Log = append(h.Log, ConsoleEntry{level, s})
	if h.T != nil && testing.Verbose() {
		h.T.Logf("console.%s: %s", level, s)
	}
}

// ConsoleText returns all console output, one "level: text" per line.
func (h *Host) ConsoleText() string {
	var b strings.Builder
	for _, e := range h.Log {
		fmt.Fprintf(&b, "%s: %s\n", e.Level, e.Text)
	}
	return b.String()
}

// Errors returns console error output.
func (h *Host) Errors() []string {
	var out []string
	for _, e := range h.Log {
		if e.Level == "error" {
			out = append(out, e.Text)
		}
	}
	return out
}

// SetCanvasSource lets the fake layout provider paint canvases.
func (h *Host) SetCanvasSource(f func(*dom.Node) *image.RGBA) { h.canvasFn = f }

// ---------------------------------------------------------------------------
// Driving the event loop

// RunTasks runs queued tasks until the queue is empty (tasks posted by
// running tasks also run). Returns the number of tasks run.
func (e *Env) RunTasks() int {
	n := 0
	for i := 0; i < 100000; i++ {
		e.mu.Lock()
		if len(e.tasks) == 0 {
			e.mu.Unlock()
			return n
		}
		fn := e.tasks[0]
		e.tasks[0] = nil // the backing array must not keep a run task alive
		e.tasks = e.tasks[1:]
		e.mu.Unlock()
		fn()
		n++
	}
	return n
}

// Advance moves the virtual clock forward by d, running due timers (in
// deadline order, with the clock set to each deadline) and tasks.
func (e *Env) Advance(d time.Duration) {
	end := e.Clock.Add(d)
	for i := 0; i < 1000000; i++ {
		e.RunTasks()
		next, ok := e.W.NextTimerDeadline()
		if !ok || next.After(end) {
			break
		}
		if next.After(e.Clock) {
			e.Clock = next
		}
		e.W.RunDueTimers(e.Clock)
	}
	e.Clock = end
	e.RunTasks()
}

// Frame runs one rendering update: Web Animations update (and their
// events), animation frame callbacks, the CSS/script animation timeline
// (when one exists, see AnimUpdate), then rendering observers.
func (e *Env) Frame() {
	e.RunTasks()
	now := e.W.NowMS()
	e.W.UpdateAnimations(now) // "update animations and send events"
	e.W.RunAnimationFrameCallbacks(now)
	e.W.CommitAnimations() // pending play/pause tasks
	e.AnimUpdate()
	e.W.UpdateRenderingObservers()
}

// Wait waits (in real time, up to timeout) until cond returns true,
// running posted tasks as they arrive. Use it for network tests.
func (e *Env) Wait(timeout time.Duration, cond func() bool) bool {
	deadline := time.Now().Add(timeout)
	for {
		e.RunTasks()
		if cond() {
			return true
		}
		left := time.Until(deadline)
		if left <= 0 {
			return false
		}
		select {
		case <-e.wake:
		case <-time.After(minDur(left, 20*time.Millisecond)):
		}
		// timers with zero/elapsed deadlines also run
		if next, ok := e.W.NextTimerDeadline(); ok && !next.After(e.Clock) {
			e.W.RunDueTimers(e.Clock)
		}
	}
}

// WaitJS waits until the JS expression is truthy.
func (e *Env) WaitJS(timeout time.Duration, expr string) bool {
	return e.Wait(timeout, func() bool {
		v, err := e.W.Eval(expr)
		return err == nil && e.W.Runtime().ToBoolean(v)
	})
}

func minDur(a, b time.Duration) time.Duration {
	if a < b {
		return a
	}
	return b
}

// ---------------------------------------------------------------------------
// Evaluating

// Eval evaluates src and returns the result value (fails the test on error).
func (e *Env) Eval(src string) js.Value {
	e.T.Helper()
	v, err := e.W.Eval(src)
	if err != nil {
		e.T.Fatalf("eval error: %v\nsource: %s", errText(err), src)
	}
	return v
}

// String evaluates src and converts the result with String().
func (e *Env) String(src string) string {
	e.T.Helper()
	v := e.Eval(src)
	if v.IsString() {
		return v.StringValue()
	}
	s, err := e.W.Runtime().ToString(v)
	if err != nil {
		e.T.Fatalf("toString: %v", err)
	}
	return s
}

// Expect evaluates src and compares String(result) with want.
func (e *Env) Expect(src, want string) {
	e.T.Helper()
	if got := e.String(src); got != want {
		e.T.Errorf("%s\n got: %q\nwant: %q", src, got, want)
	}
}

// Run executes a script as ExecuteScript would (errors are reported to
// the console, not returned).
func (e *Env) Run(src string) {
	e.W.ExecuteScript(nil, src, e.Doc.URL)
}

// EvalErr evaluates src and returns the error (nil if none).
func (e *Env) EvalErr(src string) error {
	_, err := e.W.Eval(src)
	return err
}

func errText(err error) string {
	if ex, ok := err.(*js.Exception); ok && ex.Stack != "" {
		return ex.Stack
	}
	return err.Error()
}

// ---------------------------------------------------------------------------
// MemStorage

// MemStorage is an in-memory webapi.Storage preserving insertion order.
type MemStorage struct {
	keys []string
	vals map[string]string
}

// NewMemStorage returns an empty storage area.
func NewMemStorage() *MemStorage { return &MemStorage{vals: map[string]string{}} }

func (m *MemStorage) Len() int { return len(m.keys) }
func (m *MemStorage) Key(i int) (string, bool) {
	if i < 0 || i >= len(m.keys) {
		return "", false
	}
	return m.keys[i], true
}
func (m *MemStorage) Get(k string) (string, bool) { v, ok := m.vals[k]; return v, ok }
func (m *MemStorage) Set(k, v string) error {
	if _, ok := m.vals[k]; !ok {
		m.keys = append(m.keys, k)
	}
	m.vals[k] = v
	return nil
}
func (m *MemStorage) Remove(k string) {
	if _, ok := m.vals[k]; !ok {
		return
	}
	delete(m.vals, k)
	for i, x := range m.keys {
		if x == k {
			m.keys = append(m.keys[:i], m.keys[i+1:]...)
			break
		}
	}
}
func (m *MemStorage) Clear() { m.keys = nil; m.vals = map[string]string{} }

// ---------------------------------------------------------------------------
// SMIL timeline (webapi.SVGTimelineHost)

// smilEpoch is clock time 0 of SMILNow (the default virtual clock start).
var smilEpoch = time.Date(2025, 1, 1, 0, 0, 0, 0, time.UTC)

// SMILNow is the SMIL clock: seconds of virtual time since 2025-01-01
// (the default start of Clock), so Advance moves it.
func (h *Host) SMILNow() float64 { return h.Clock.Sub(smilEpoch).Seconds() }

// SVGTimeline implements webapi.SVGTimelineHost (nil unless SMIL is set).
func (h *Host) SVGTimeline() (*svg.Timeline, float64) { return h.SMIL, h.SMILNow() }

// SMILUpdate does what the engine does per frame for a document with a
// SMIL timeline: tl.Update at SMILNow, then dispatch the TimeEvents from
// tl.TakeEvents. It reports whether the animated values changed.
func (e *Env) SMILUpdate() bool {
	if e.SMIL == nil {
		return false
	}
	changed := e.SMIL.Update(e.Doc, e.SMILNow())
	for _, ev := range e.SMIL.TakeEvents() {
		de := dom.NewEvent(ev.Type, false, false)
		de.Interface = "TimeEvent"
		de.Detail = &webapi.EventData{Detail: ev.Detail}
		e.W.DispatchEvent(ev.Target, de)
	}
	e.W.PerformMicrotaskCheckpoint()
	return changed
}
