package agent

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"browser/engine"
)

// Recorder captures what an agent may want to inspect about one tab:
// console messages and JS errors, network requests, JavaScript dialogs
// and frame/task timings. Everything is kept in bounded rings. It
// implements engine.AgentObserver (Attach) and engine.Tracer (Tracer).
type Recorder struct {
	mu      sync.Mutex
	page    *engine.Page
	console ring[ConsoleEntry]
	net     ring[*NetEntry]
	netByID map[int64]*NetEntry
	seq     int64 // console sequence numbers
	netSeq  int64
	navs    int64 // top-level navigations seen
	lastURL string

	// dialogs
	driven  atomic.Bool // an agent drives this tab: it answers dialogs
	dialog  *PendingDialog
	dlgWake chan struct{} // closed and replaced when a dialog opens

	// timings (Tracer)
	frames    ring[Timing]
	longTasks ring[Timing]
	stack     []spanStart
	offline   atomic.Bool
}

// Bounds of the recorder's rings.
const (
	maxConsoleEntries = 1000
	maxNetEntries     = 1000
	maxBodyEntries    = 100       // newest requests whose bodies are kept
	maxBodyBytes      = 256 << 10 // per kept body
	maxHeaderBytes    = 16 << 10  // per header set
	maxReqBodyBytes   = 64 << 10  // per kept request body ("Copy as cURL")
	maxCurlURLBytes   = 64 << 10  // per kept whole URL beyond the 4096-byte clip
	maxFrames         = 300
	maxLongTasks      = 200
	longTaskThreshold = 50 * time.Millisecond
	dialogTimeout     = 2 * time.Minute
)

// ConsoleEntry is one console message or uncaught error.
type ConsoleEntry struct {
	Seq   int64
	Time  time.Time
	Level string // log, info, warn, error, debug
	Text  string
	Error bool  // an uncaught exception or unhandled rejection
	Nav   int64 // navigation counter when it was logged
}

// NetEntry is one fetch seen by the network observer.
type NetEntry struct {
	ID          int64
	Start       time.Time
	Duration    time.Duration // 0 while pending
	Done        bool
	Method      string
	URL         string
	Dest        string // document, script, style, image, font, empty (fetch/XHR), ...
	Initiator   string
	ReqHeaders  http.Header
	Status      int
	StatusText  string
	MIME        string
	Proto       string
	FromCache   bool
	Redirects   []string // URL chain when redirected (final last)
	RespHeaders http.Header
	Size        int64 // body bytes received by the time Fetch returned
	Streamed    bool  // body continued streaming after headers
	streaming   bool  // the streamed body is still arriving (netobs.go ObserveStream)
	bodyGrow    bool  // the streamed body is kept as it arrives
	Err         string
	Blocked     bool   // refused by the content blocker (netload.ErrBlockedByClient)
	body        []byte // kept for text-like bodies of the newest requests
	Nav         int64
	// What "Copy as cURL" of about:inspect needs (agent/inspect.go).
	ReqBodySize int64
	curl        *curlInfo // nil once older than maxBodyEntries
}

// curlInfo is what the recorder keeps of a request for "Copy as cURL"
// beyond the MCP fields: the request body, the whole URL, the Referer
// and how cookies were chosen (the loader adds Cookie, User-Agent and
// Referer after the observer saw the request; the cookie header itself
// is read from the jar at copy time, never kept here).
type curlInfo struct {
	body       []byte // the request body, nil if longer than maxReqBodyBytes
	fullURL    string // the URL when longer than the 4096-byte clip ("" if too long)
	urlClipped bool
	hdrClipped bool
	referer    string
	cookieSite string // site for cookies (top-level or initiator URL)
	topNav     bool
	noCookies  bool // credentials "omit", or "same-origin" across origins
}

// PendingDialog is a JavaScript dialog waiting for the agent.
type PendingDialog struct {
	Kind, Message, Default, Origin string
	Opened                         time.Time
	reply                          chan engine.DialogResult
}

// Timing is a frame or a long task.
type Timing struct {
	Name  string
	Start time.Time
	Dur   time.Duration
}

type spanStart struct {
	name  string
	start time.Time
}

// ring is a bounded FIFO.
type ring[T any] struct {
	buf   []T
	limit int
}

func (r *ring[T]) push(v T, limit int) (evicted T, did bool) {
	r.limit = limit
	if len(r.buf) >= limit {
		evicted, did = r.buf[0], true
		copy(r.buf, r.buf[1:])
		r.buf = r.buf[:len(r.buf)-1]
	}
	r.buf = append(r.buf, v)
	return
}

func (r *ring[T]) items() []T { return append([]T(nil), r.buf...) }
func (r *ring[T]) clear()     { r.buf = r.buf[:0] }

// NewRecorder returns an empty recorder.
func NewRecorder() *Recorder {
	return &Recorder{netByID: map[int64]*NetEntry{}, dlgWake: make(chan struct{})}
}

// Attach makes r observe p (console, navigations, dialogs) and registers
// p for network attribution (WrapLoader). Passing the page again is a
// no-op.
func (r *Recorder) Attach(p *engine.Page) {
	if p == nil {
		return
	}
	r.mu.Lock()
	r.page = p
	r.lastURL = "" // unknown until the next commit (committedURL asks the page)
	r.mu.Unlock()
	registerPage(p, r)
	p.SetAgentObserver(r)
}

// Detach stops observing (the tab closed).
func (r *Recorder) Detach() {
	r.mu.Lock()
	p := r.page
	r.page = nil
	r.lastURL = ""
	d := r.dialog
	r.dialog = nil
	r.mu.Unlock()
	if p != nil {
		p.SetAgentObserver(nil)
		unregisterPage(p)
	}
	if d != nil {
		select {
		case d.reply <- engine.DialogResult{}:
		default:
		}
	}
}

// SetDriven marks the tab as driven by an agent: its JavaScript dialogs
// wait for browser_handle_dialog instead of the normal UI.
func (r *Recorder) SetDriven(on bool) { r.driven.Store(on) }

// Driven reports SetDriven.
func (r *Recorder) Driven() bool { return r.driven.Load() }

// AgentConsole implements engine.AgentObserver.
func (r *Recorder) AgentConsole(level, msg string) {
	msg = clipString(msg, 16<<10)
	r.mu.Lock()
	r.seq++
	r.console.push(ConsoleEntry{Seq: r.seq, Time: time.Now(), Level: level, Text: msg,
		Error: level == "error" && strings.HasPrefix(msg, "Uncaught"), Nav: r.navs}, maxConsoleEntries)
	r.mu.Unlock()
}

// AgentNavigated implements engine.AgentObserver.
func (r *Recorder) AgentNavigated(url string, sameDocument bool) {
	r.mu.Lock()
	if !sameDocument {
		r.navs++
	}
	r.lastURL = url
	r.mu.Unlock()
}

// AgentDialog implements engine.AgentObserver: while an agent drives the
// tab, a dialog waits (up to dialogTimeout) for browser_handle_dialog.
func (r *Recorder) AgentDialog(req engine.DialogRequest) (engine.DialogResult, bool) {
	if !r.driven.Load() {
		return engine.DialogResult{}, false
	}
	d := &PendingDialog{Kind: req.Kind, Message: clipString(req.Message, 4096), Default: clipString(req.Default, 4096),
		Origin: req.Origin, Opened: time.Now(), reply: make(chan engine.DialogResult, 1)}
	r.mu.Lock()
	if r.dialog != nil { // one at a time (the loop is blocked anyway)
		r.mu.Unlock()
		return engine.DialogResult{}, true
	}
	r.dialog = d
	close(r.dlgWake)
	r.dlgWake = make(chan struct{})
	r.mu.Unlock()
	r.AgentConsole("info", "["+req.Kind+" dialog] "+d.Message)
	var res engine.DialogResult
	t := time.NewTimer(dialogTimeout)
	select {
	case res = <-d.reply:
	case <-req.Closed:
	case <-t.C:
		res = engine.DialogResult{OK: req.Kind == "alert"}
	}
	t.Stop()
	r.mu.Lock()
	if r.dialog == d {
		r.dialog = nil
	}
	r.mu.Unlock()
	return res, true
}

// Dialog returns the pending dialog, if any.
func (r *Recorder) Dialog() *PendingDialog {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dialog
}

// DialogOpened returns a channel closed when the next dialog opens.
func (r *Recorder) DialogOpened() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dlgWake
}

// AnswerDialog answers the pending dialog. ok=false when none is open.
func (r *Recorder) AnswerDialog(accept bool, text string) (*PendingDialog, bool) {
	r.mu.Lock()
	d := r.dialog
	r.dialog = nil
	r.mu.Unlock()
	if d == nil {
		return nil, false
	}
	select {
	case d.reply <- engine.DialogResult{OK: accept, Value: text}:
	default:
	}
	return d, true
}

// Console returns the console entries with Seq > since (at most max,
// newest kept), optionally only errors/warnings.
func (r *Recorder) Console(since int64, minLevel string, max int) []ConsoleEntry {
	r.mu.Lock()
	all := r.console.items()
	r.mu.Unlock()
	var out []ConsoleEntry
	for _, e := range all {
		if e.Seq > since && levelAtLeast(e, minLevel) {
			out = append(out, e)
		}
	}
	if max > 0 && len(out) > max {
		out = out[len(out)-max:]
	}
	return out
}

// ClearConsole drops the console entries.
func (r *Recorder) ClearConsole() {
	r.mu.Lock()
	r.console.clear()
	r.mu.Unlock()
}

// LastSeq is the newest console sequence number.
func (r *Recorder) LastSeq() int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seq
}

func levelAtLeast(e ConsoleEntry, min string) bool {
	rank := func(l string) int {
		switch l {
		case "error":
			return 3
		case "warn", "warning":
			return 2
		case "debug", "trace":
			return 0
		}
		return 1
	}
	switch min {
	case "", "all", "debug":
		return true
	case "errors":
		return e.Error
	}
	return rank(e.Level) >= rank(min)
}

// Network returns the network entries (oldest first).
func (r *Recorder) Network() []*NetEntry {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]*NetEntry, 0, len(r.net.buf))
	for _, e := range r.net.buf {
		c := *e
		out = append(out, &c)
	}
	return out
}

// NetEntry returns one entry by id (a copy) and its kept body.
func (r *Recorder) NetEntry(id int64) (*NetEntry, []byte, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	e := r.netByID[id]
	if e == nil {
		return nil, nil, false
	}
	c := *e
	return &c, e.body, true
}

// ClearNetwork drops the network entries.
func (r *Recorder) ClearNetwork() {
	r.mu.Lock()
	r.net.clear()
	r.netByID = map[int64]*NetEntry{}
	r.mu.Unlock()
}

// Pending reports the number of unfinished requests and the time the
// last request started or finished (network idle detection).
func (r *Recorder) Pending() (n int, lastActivity time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.net.buf {
		if !e.Done {
			n++
			if e.Start.After(lastActivity) {
				lastActivity = e.Start
			}
		} else if end := e.Start.Add(e.Duration); end.After(lastActivity) {
			lastActivity = end
		}
	}
	return n, lastActivity
}

func (r *Recorder) addNet(e *NetEntry) {
	r.mu.Lock()
	r.netSeq++
	e.ID = r.netSeq
	e.Nav = r.navs
	if old, did := r.net.push(e, maxNetEntries); did {
		delete(r.netByID, old.ID)
	}
	r.netByID[e.ID] = e
	r.mu.Unlock()
}

func (r *Recorder) finishNet(e *NetEntry, fill func(e *NetEntry)) {
	r.mu.Lock()
	fill(e)
	e.Done = true
	// keep bodies only for the newest maxBodyEntries requests
	if n := len(r.net.buf); n > maxBodyEntries {
		for _, old := range r.net.buf[:n-maxBodyEntries] {
			old.body = nil
			old.curl = nil
			old.bodyGrow = false
		}
	}
	r.mu.Unlock()
}

// streamNet adds a chunk of e's streamed body (Size, and the kept body
// within maxBodyBytes), or ends it (end != nil: io.EOF when complete).
func (r *Recorder) streamNet(e *NetEntry, chunk []byte, end error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if end != nil {
		e.streaming, e.bodyGrow = false, false
		e.Duration = time.Since(e.Start)
		if !errors.Is(end, io.EOF) {
			// not the whole body; io.ErrClosedPipe: the reader stopped
			e.body = nil
			if !errors.Is(end, io.ErrClosedPipe) && e.Err == "" {
				e.Err = clipString("body: "+end.Error(), 512)
			}
		}
		return
	}
	e.Size += int64(len(chunk))
	if e.bodyGrow {
		if len(e.body)+len(chunk) > maxBodyBytes {
			e.body, e.bodyGrow = nil, false
		} else {
			e.body = append(e.body, chunk...)
		}
	}
}

// SetOffline makes the tab's requests fail as if offline (WrapLoader's
// blocker).
func (r *Recorder) SetOffline(on bool) { r.offline.Store(on) }

// Offline reports SetOffline.
func (r *Recorder) Offline() bool { return r.offline.Load() }

// ---------------------------------------------------------------------------
// engine.Tracer: frame times ("render" spans) and long tasks ("task *").

type recTracer struct{ r *Recorder }

// Tracer returns an engine.Tracer feeding r's frame and long-task
// timings. Pass it as engine.Config.Tracer when creating the page.
func (r *Recorder) Tracer() engine.Tracer { return recTracer{r} }

func (recTracer) LoopStart() {}

func tracked(span string) bool { return span == "render" || strings.HasPrefix(span, "task ") }

func (t recTracer) Begin(span string) {
	if !tracked(span) {
		return
	}
	r := t.r
	r.mu.Lock()
	if len(r.stack) < 64 {
		r.stack = append(r.stack, spanStart{span, time.Now()})
	}
	r.mu.Unlock()
}

func (t recTracer) End(span string) {
	if !tracked(span) {
		return
	}
	r := t.r
	now := time.Now()
	r.mu.Lock()
	for i := len(r.stack) - 1; i >= 0; i-- {
		if r.stack[i].name != span {
			continue
		}
		s := r.stack[i]
		r.stack = append(r.stack[:i], r.stack[i+1:]...)
		d := now.Sub(s.start)
		if span == "render" {
			r.frames.push(Timing{Name: span, Start: s.start, Dur: d}, maxFrames)
		} else if d >= longTaskThreshold {
			r.longTasks.push(Timing{Name: strings.TrimPrefix(span, "task "), Start: s.start, Dur: d}, maxLongTasks)
		}
		break
	}
	r.mu.Unlock()
}

// Frames returns the recent rendering steps.
func (r *Recorder) Frames() []Timing {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.frames.items()
}

// LongTasks returns the recent event-loop tasks of 50 ms or more.
func (r *Recorder) LongTasks() []Timing {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.longTasks.items()
}

// clipString cuts s to at most n bytes on a rune boundary.
func clipString(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && s[cut]&0xC0 == 0x80 {
		cut--
	}
	return s[:cut] + "…"
}
