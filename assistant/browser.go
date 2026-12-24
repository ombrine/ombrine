package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"browser/agent"
	"browser/engine"
	"browser/internal/brand"
	"browser/mcp"
)

// The browser tools: the agent package's MCP tools (the same ones
// external agents get, with the same scope checks, internal-page
// refusals, untrusted-content wrapping, limits and audit log), served by
// an agent.Controller in this process and called through an in-memory
// pipe (no socket, no process). Each assistant run gets its own session
// with the scopes the user granted in about:settings.

// BrowserOptions configures the browser tools of one run.
type BrowserOptions struct {
	Host      agent.Host
	Scopes    agent.Scopes
	UploadDir string // "" = uploads off
	Label     string // session label (audit log, agent bar)
	Vision    bool   // offer screenshots to the model
	OnAudit   func(agent.AuditEntry)
	// OnHelperAudit receives the audit entries of the browser's own
	// helper calls (naming a click target for a confirmation, reading
	// the page for the page actions), which are not the model's actions
	// (the agent bar does not count them). nil: OnAudit.
	OnHelperAudit func(agent.AuditEntry)
}

// Browser is a connected set of browser tools.
type Browser struct {
	opts     BrowserOptions
	Session  *mcp.Session
	client   *mcp.Client
	cancel   context.CancelFunc
	done     chan struct{}
	closeMu  sync.Mutex
	closers  []io.Closer
	helperMu sync.Mutex
	helpers  map[string]int // helper calls in progress by tool (helperCall)
	gateMu   sync.Mutex
	gate     *effectGate // the running model call's approval (run)
}

// toolPolicy is how the assistant exposes one agent tool.
type toolPolicy struct {
	vision bool // needs a vision-capable model
}

// browserAllow lists the agent tools offered to the model. Developer
// tools (console, network, performance, style, emulation, PDF) are left
// to external agents.
var browserAllow = map[string]toolPolicy{
	"browser_snapshot": {}, "browser_text": {}, "browser_read_article": {}, "browser_query": {}, "browser_screenshot": {vision: true},
	"browser_wait_for": {}, "browser_tabs": {}, "browser_navigate": {}, "browser_history": {},
	"browser_click": {}, "browser_hover": {}, "browser_type": {}, "browser_fill_form": {},
	"browser_select_option": {}, "browser_press_key": {}, "browser_scroll": {}, "browser_drag": {},
	"browser_handle_dialog": {}, "browser_upload_file": {}, "browser_evaluate": {},
	"browser_cookies": {}, "browser_storage": {},
	"browser_history_search": {}, "browser_bookmarks_search": {}, "browser_downloads": {},
}

// OpenBrowser starts the in-process tool server for one run.
func OpenBrowser(opts BrowserOptions) (*Browser, error) {
	if opts.Host == nil {
		return nil, errors.New("assistant: no browser host")
	}
	label := opts.Label
	if label == "" {
		label = "AI assistant"
	}
	var b *Browser
	onAudit := func(e agent.AuditEntry) {
		// audit entries arrive on the request goroutine, while the
		// client's call (and so the helper count) is still pending
		if b != nil && b.isHelper(e.Tool) && opts.OnHelperAudit != nil {
			opts.OnHelperAudit(e)
		} else if opts.OnAudit != nil {
			opts.OnAudit(e)
		}
	}
	ctl := agent.NewController(agent.ControllerConfig{
		Host: opts.Host, Mode: agent.Attached, UploadDir: opts.UploadDir, OnAudit: onAudit,
		Guard: func(_ context.Context, _ *mcp.Session, _, tab string, e engine.AgentEffect) bool {
			return b.guard(tab, e)
		},
	})
	sess := ctl.NewSession("assistant", label, opts.Scopes)
	cr, sw := io.Pipe() // server → client
	sr, cw := io.Pipe() // client → server
	ctx, cancel := context.WithCancel(context.Background())
	b = &Browser{opts: opts, Session: sess, cancel: cancel, done: make(chan struct{}), closers: []io.Closer{cr, sw, sr, cw}}
	go func() {
		defer close(b.done)
		_ = ctl.Server().ServeStdio(ctx, sr, sw, sess)
		sw.Close()
	}()
	b.client = mcp.NewStdioClient(cr, cw, mcp.Implementation{Name: brand.ID + "-assistant", Version: "1"})
	return b, nil
}

// Close ends the session and the server.
func (b *Browser) Close() {
	b.Session.Close()
	b.cancel()
	b.closeMu.Lock()
	for _, c := range b.closers {
		_ = c.Close()
	}
	b.closers = nil
	b.closeMu.Unlock()
	select {
	case <-b.done:
	case <-time.After(2 * time.Second):
	}
}

// call runs one agent tool.
func (b *Browser) call(ctx context.Context, name string, args json.RawMessage) (*mcp.CallToolResult, error) {
	var a any = json.RawMessage("{}")
	if len(args) > 0 {
		a = args
	}
	return b.client.CallTool(ctx, name, a, nil)
}

// helperCall runs an agent tool for the browser's own needs (not a
// model action: its audit entry goes to OnHelperAudit).
func (b *Browser) helperCall(ctx context.Context, name string, args json.RawMessage) (*mcp.CallToolResult, error) {
	b.helperMu.Lock()
	if b.helpers == nil {
		b.helpers = map[string]int{}
	}
	b.helpers[name]++
	b.helperMu.Unlock()
	defer func() {
		b.helperMu.Lock()
		if b.helpers[name]--; b.helpers[name] <= 0 {
			delete(b.helpers, name)
		}
		b.helperMu.Unlock()
	}()
	return b.call(ctx, name, args)
}

// isHelper reports a helper call of tool in progress (a model call of
// another tool at the same time is not one).
func (b *Browser) isHelper(tool string) bool {
	b.helperMu.Lock()
	defer b.helperMu.Unlock()
	return b.helpers[tool] > 0
}

// AddTools adds the browser tools the session's scopes allow to ts.
func (b *Browser) AddTools(ctx context.Context, ts *ToolSet) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	infos, err := b.client.ListTools(ctx)
	if err != nil {
		return fmt.Errorf("assistant: browser tools: %w", err)
	}
	for _, ti := range infos {
		pol, ok := browserAllow[ti.Name]
		if !ok || (pol.vision && !b.opts.Vision) || !b.scopeAllows(ti.Name) {
			continue
		}
		name := ti.Name
		desc := ti.Description
		if name == "browser_tabs" {
			desc += " Tab ids are like t3; pass `tab` to other tools to act on a specific tab."
		}
		ts.Add(&Tool{
			Spec:     ToolSpec{Name: name, Description: desc, Schema: ti.InputSchema},
			Source:   "browser",
			Describe: func(ctx context.Context, args json.RawMessage) Action { return b.describe(ctx, name, args) },
			Run: func(ctx context.Context, args json.RawMessage) (ToolOutput, error) {
				return b.run(ctx, name, args)
			},
		})
	}
	if !b.opts.Scopes[agent.ScopeInspect] {
		return nil // page_find reads snapshots
	}
	ts.Add(&Tool{
		Spec: ToolSpec{Name: "page_find", Description: "Find elements on the current page whose accessible name, text or value contains `query` (case-insensitive). Returns the matching lines of the accessibility snapshot with their refs, for the interaction tools.",
			Schema: json.RawMessage(`{"type":"object","properties":{"query":{"type":"string","description":"Text to look for"},"tab":{"type":"string","description":"Tab id (default: the current tab)"}},"required":["query"],"additionalProperties":false}`)},
		Source: "browser",
		Run:    b.find,
	})
	return nil
}

// scopeAllows hides tools whose scope the session lacks (the controller
// would refuse them anyway; not offering them keeps the model on task).
func (b *Browser) scopeAllows(name string) bool {
	s := b.opts.Scopes
	switch name {
	case "browser_evaluate":
		return s[agent.ScopeEval]
	case "browser_cookies", "browser_storage":
		return s[agent.ScopeStorage]
	case "browser_upload_file":
		return s[agent.ScopeUpload] && b.opts.UploadDir != ""
	case "browser_history_search", "browser_bookmarks_search", "browser_downloads":
		return s[agent.ScopeBrowserData]
	case "browser_snapshot", "browser_text", "browser_read_article", "browser_query", "browser_screenshot", "browser_wait_for", "browser_tabs":
		return s[agent.ScopeInspect]
	}
	return s[agent.ScopeInteract]
}

// run calls a tool and converts the result. The approval the loop put
// in ctx (effectGate) decides what the page may start meanwhile.
func (b *Browser) run(ctx context.Context, name string, args json.RawMessage) (ToolOutput, error) {
	if g := effectGateFrom(ctx); g != nil {
		b.gateMu.Lock()
		b.gate = g
		b.gateMu.Unlock()
		defer func() {
			b.gateMu.Lock()
			b.gate = nil
			b.gateMu.Unlock()
		}()
	}
	r, err := b.call(ctx, name, args)
	if err != nil {
		return ToolOutput{}, err
	}
	out := ToolOutput{Parts: mcpParts(r.Content, nil), IsError: r.IsError}
	out.Summary = summarize(r)
	image := false
	for _, p := range out.Parts {
		image = image || p.Kind == PartImage
	}
	if !out.IsError || image {
		out.Prov = b.provenance(name, args, image)
	}
	return out, nil
}

// provenance is the browser's record of what a call read: the origin
// of the tab it ran on (args' tab or the session's current tab, as the
// browser knows it, not as the output says), or several origins for
// the tab list and browsing data. image: the output holds a screenshot.
func (b *Browser) provenance(name string, args json.RawMessage, image bool) *Provenance {
	switch name {
	case "browser_tabs", "browser_history_search", "browser_bookmarks_search", "browser_downloads":
		return &Provenance{Origins: []string{""}, Opaque: image}
	}
	o := ""
	if t, ok := b.callTab(args); ok {
		o = tabOrigin(t.URL)
	}
	return &Provenance{Origins: []string{o}, Opaque: image}
}

// tabOrigin is the origin of an http(s) address ("" otherwise: unknown).
func tabOrigin(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	return originOfURL(u)
}

// callTab is the tab a call with args runs on: its tab argument, else
// the session's current tab.
func (b *Browser) callTab(args json.RawMessage) (agent.Tab, bool) {
	var a struct {
		Tab string `json:"tab"`
	}
	_ = json.Unmarshal(args, &a)
	id := a.Tab
	if id == "" {
		id = agent.SessionTab(b.Session)
	}
	if id == "" {
		for _, t := range b.opts.Host.Tabs() {
			if t.Active {
				return t, true
			}
		}
		return agent.Tab{}, false
	}
	return b.tabByID(id)
}

func (b *Browser) tabByID(id string) (agent.Tab, bool) {
	for _, t := range b.opts.Host.Tabs() {
		if t.ID == id {
			return t, true
		}
	}
	return agent.Tab{}, false
}

// guard is the controller's side-effect guard (agent ControllerConfig.
// Guard): the running model call's approval decides; outside a model
// call (helper reads, the page's own timers) nothing is asked.
func (b *Browser) guard(tab string, e engine.AgentEffect) bool {
	b.gateMu.Lock()
	g := b.gate
	b.gateMu.Unlock()
	if g == nil {
		return true
	}
	var gen uint64
	if t, ok := b.tabByID(tab); ok && t.Page != nil {
		gen = t.Page.AgentGeneration()
	}
	return g.allow(e, gen)
}

// ---------------------------------------------------------------------------
// Consent at the side-effect boundary

// effectGate is what the user allowed for one model call, checked by
// the browser right before the page starts a navigation, a form
// submission, a new tab or a download (engine agentapi_guard.go): what
// event handlers do after the input arrives cannot be read from the DOM
// beforehand.
//
//   - A form submission asks unless the call was allowed as a
//     consequential action (a confirmed submit, purchase, send...).
//   - A download asks unless the call was allowed as a download.
//   - After a confirmed click on a link, a navigation or new tab to
//     another address than the one shown asks (until the allowed
//     document loaded: what it does next is that site's own).
//   - A confirmed browser_evaluate allows everything (the user saw the
//     script).
//
// Each prompt shows the actual destination; at most 3 per call, then
// refused. YOLO mode arms no gate.
type effectGate struct {
	ctx       context.Context
	act       Action
	confirmed bool
	confirm   func(context.Context, Action) bool

	mu      sync.Mutex
	asked   int
	allowed map[string]bool
	navGen  uint64 // generation when the allowed navigation started
	navSeen bool
}

type effectGateKey struct{}

func withEffectGate(ctx context.Context, g *effectGate) context.Context {
	return context.WithValue(ctx, effectGateKey{}, g)
}

func effectGateFrom(ctx context.Context) *effectGate {
	g, _ := ctx.Value(effectGateKey{}).(*effectGate)
	return g
}

// allow decides effect e (page loop goroutine; may block on a prompt).
// gen is the tab's document generation.
func (g *effectGate) allow(e engine.AgentEffect, gen uint64) bool {
	if g.ctx.Err() != nil {
		return false
	}
	a := g.act
	if g.confirmed && a.Tool == "browser_evaluate" {
		return true
	}
	var title, warn Text
	var reason string
	switch e.Kind {
	case engine.AgentEffectSubmit:
		if g.confirmed && a.Risk == RiskAlways && a.Reason != "download" {
			return true
		}
		title, reason = txt("effect_submit"), "form submission"
		warn = txt("warn_submit")
	case engine.AgentEffectDownload:
		if g.confirmed && a.Reason == "download" {
			return true
		}
		title, reason = txt("effect_download"), "download"
		warn = txt("warn_download")
	case engine.AgentEffectNavigate, engine.AgentEffectNewTab:
		if !g.confirmed || a.URL == "" || a.Composed {
			return true // no address was promised
		}
		g.mu.Lock()
		if g.navSeen && gen > g.navGen {
			g.mu.Unlock()
			return true // the allowed page loaded: its own navigations
		}
		if sameDest(e.URL, a.URL) {
			if !g.navSeen {
				g.navSeen, g.navGen = true, gen
			}
			g.mu.Unlock()
			return true
		}
		g.mu.Unlock()
		title, reason = txt("effect_open"), "changed destination"
		if e.Kind == engine.AgentEffectNewTab {
			title = txt("effect_newtab")
		}
		warn = txt("warn_destination", tv("url", oneLineCut(a.URL, 300)))
	default:
		return true
	}
	key := string(e.Kind) + " " + e.URL
	g.mu.Lock()
	if g.allowed[key] {
		g.mu.Unlock()
		return true
	}
	if g.confirm == nil || g.asked >= 3 {
		g.mu.Unlock()
		return false
	}
	g.asked++
	g.mu.Unlock()
	p := Action{Tool: a.Tool, Source: a.Source, Detail: a.Detail, DetailText: a.DetailText,
		Reason: reason, Risk: RiskAlways, URL: e.URL}
	p.setTitle(txt("effect_title", ts("lead", title), tv("url", oneLineCut(e.URL, 160))))
	p.setLead(title)
	p.setWarning(warn)
	if e.Method == "POST" {
		p.addLine(txt("line_post"))
	}
	if !g.confirm(g.ctx, p) {
		return false
	}
	g.mu.Lock()
	if g.allowed == nil {
		g.allowed = map[string]bool{}
	}
	g.allowed[key] = true
	g.mu.Unlock()
	return true
}

// sameDest reports whether navigation target got is the address want a
// confirmation showed (fragments aside; a cut address by its prefix).
func sameDest(got, want string) bool {
	want = strings.TrimSpace(want)
	if cut, ok := strings.CutSuffix(want, "…"); ok {
		return cut != "" && strings.HasPrefix(got, cut)
	}
	gu, err1 := url.Parse(strings.TrimSpace(got))
	wu, err2 := url.Parse(want)
	if err1 != nil || err2 != nil {
		return false
	}
	path := func(u *url.URL) string {
		if p := u.EscapedPath(); p != "" {
			return p
		}
		return "/"
	}
	return strings.EqualFold(gu.Scheme, wu.Scheme) && strings.EqualFold(gu.Host, wu.Host) &&
		path(gu) == path(wu) && gu.RawQuery == wu.RawQuery
}

// summarize is the panel's one-line result.
func summarize(r *mcp.CallToolResult) string {
	if r.IsError {
		return "failed: " + oneLineCut(stripUntrusted(r.Text()), 140)
	}
	for _, c := range r.Content {
		if c.Type == "image" {
			return "screenshot taken"
		}
	}
	t := strings.TrimSpace(r.Text())
	if t == "" {
		return "done"
	}
	first, _, _ := strings.Cut(t, "\n")
	if strings.HasPrefix(first, "<untrusted-page-content") {
		return fmt.Sprintf("read %d characters", utf8.RuneCountInString(t))
	}
	return oneLineCut(stripUntrusted(first), 140)
}

// stripUntrusted drops the untrusted-content tags from a text shown in
// the panel (the payload is still page text: the panel shows it as plain
// text, never as markup).
func stripUntrusted(s string) string {
	return untrustedTagRe.ReplaceAllString(s, "")
}

var untrustedTagRe = regexp.MustCompile(`</?untrusted-page-content[^>]*>`)

// find implements page_find over a snapshot.
func (b *Browser) find(ctx context.Context, args json.RawMessage) (ToolOutput, error) {
	var a struct {
		Query string `json:"query"`
		Tab   string `json:"tab"`
	}
	if err := json.Unmarshal(args, &a); err != nil || strings.TrimSpace(a.Query) == "" {
		return ToolOutput{IsError: true, Parts: []Part{{Kind: PartText, Text: "page_find needs a non-empty `query` string"}}, Summary: "failed: no query"}, nil
	}
	sa := map[string]any{"max_nodes": 20000}
	if a.Tab != "" {
		sa["tab"] = a.Tab
	}
	raw, _ := json.Marshal(sa)
	r, err := b.call(ctx, "browser_snapshot", raw)
	if err != nil {
		return ToolOutput{}, err
	}
	if r.IsError {
		return ToolOutput{IsError: true, Parts: mcpParts(r.Content, nil), Summary: summarize(r)}, nil
	}
	q := strings.ToLower(strings.TrimSpace(a.Query))
	var hits []string
	text := r.Text()
	head, body := "", text
	// keep the untrusted block's tags around the matching lines
	if i := strings.Index(text, "\n"); i >= 0 && strings.HasPrefix(text, "<untrusted-page-content") {
		head, body = text[:i], text[i+1:]
	}
	tail := ""
	if j := strings.LastIndex(body, "</untrusted-page-content"); j >= 0 {
		body, tail = body[:j], body[j:]
	}
	// text lines carry no ref: the nearest element line above them is
	// shown with them (the element to act on)
	lastRef, shownRef := "", ""
	for _, l := range strings.Split(body, "\n") {
		hasRef := strings.Contains(l, "[ref=")
		if strings.Contains(strings.ToLower(l), q) {
			if !hasRef && lastRef != "" && lastRef != shownRef {
				hits = append(hits, strings.TrimSpace(lastRef))
				shownRef = lastRef
			}
			hits = append(hits, strings.TrimSpace(l))
			if hasRef {
				shownRef = l
			}
			if len(hits) >= 50 {
				break
			}
		}
		if hasRef {
			lastRef = l
		}
	}
	if len(hits) == 0 {
		return ToolOutput{Parts: []Part{{Kind: PartText, Text: "No element matches " + strconvQuote(a.Query) + " (try browser_snapshot or other words)."}}, Summary: "no match"}, nil
	}
	msg := fmt.Sprintf("%d matching elements:\n", len(hits))
	if head != "" {
		msg += head + "\n" + strings.Join(hits, "\n") + "\n" + tail
	} else {
		msg += strings.Join(hits, "\n")
	}
	return ToolOutput{Parts: []Part{{Kind: PartText, Text: msg}}, Summary: fmt.Sprintf("%d matches", len(hits)), Prov: b.provenance("page_find", args, false)}, nil
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(oneLineCut(s, 100))
	return string(b)
}

// PageContext returns the current tab's title, URL and text (wrapped as
// untrusted page content by the agent tools), for "Ask about this page".
// On a page with an article it is the article as the reader view
// extracts it (Markdown, without navigation, ads or comments: far fewer
// tokens); otherwise the page's rendered text.
func (b *Browser) PageContext(ctx context.Context, maxChars int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	raw, _ := json.Marshal(map[string]any{"max_chars": maxChars})
	if r, err := b.helperCall(ctx, "browser_read_article", raw); err == nil && !r.IsError {
		return r.Text(), nil
	}
	r, err := b.helperCall(ctx, "browser_text", raw)
	if err != nil {
		return "", err
	}
	if r.IsError {
		return "", errors.New(oneLineCut(stripUntrusted(r.Text()), 200))
	}
	return r.Text(), nil
}

// ---------------------------------------------------------------------------
// Confirmation policy of the browser tools

// consequential words in element names (purchases, payments, sending,
// deleting, accounts), a few languages.
var consequentialRe = regexp.MustCompile(`(?i)\b(buy|purchase|order|checkout|check out|pay|payment|place order|submit|send|confirm|subscribe|donate|delete|remove|transfer|book|reserve|download|install|upload|sign up|register|commander|acheter|payer|valider|envoyer|supprimer|t[ée]l[ée]charger|kaufen|bestellen|zahlen|bezahlen|senden|l[öo]schen|comprar|pagar|enviar|eliminar|reservar)\b`)

var downloadExt = map[string]bool{".exe": true, ".msi": true, ".dmg": true, ".pkg": true, ".zip": true, ".apk": true,
	".deb": true, ".rpm": true, ".iso": true, ".7z": true, ".rar": true, ".gz": true, ".tgz": true, ".xz": true,
	".bz2": true, ".bat": true, ".cmd": true, ".ps1": true, ".sh": true, ".jar": true, ".appimage": true, ".app": true, ".scr": true}

// looksLikeDownload reports URLs whose path names an archive or program.
func looksLikeDownload(raw string) bool {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return false
	}
	return downloadExt[strings.ToLower(path.Ext(u.Path))]
}

// target describes the element a ref names on the page.
type target struct {
	role, name, url string
	typ             string // input type from the snapshot ([type=password])
	origin          string // the page's origin (its snapshot's untrusted block)
	submit          bool   // a submit control or a download link (query)
	unknown         bool
}

var snapLineRe = regexp.MustCompile(`^\s*-\s+([A-Za-z]+)(?:\s+"((?:[^"\\]|\\.)*)")?`)
var urlAttrRe = regexp.MustCompile(`\[url=([^\]\s]*)\]`)
var typeAttrRe = regexp.MustCompile(`\[type=([a-z-]{1,20})\]`)
var refRe = regexp.MustCompile(`^e\d{1,9}$`)
var queryRefRe = regexp.MustCompile(`(?m)^\s*(e\d{1,9}) <`)
var queryLineRe = regexp.MustCompile(`(?m)^\s*(e\d{1,9}) <[a-z0-9-]+((?: [a-z-]+="(?:[^"\\]|\\.)*")*)`)
var queryIDRe = regexp.MustCompile(` id="((?:[^"\\]|\\.)*)"`)
var queryForRe = regexp.MustCompile(` for="((?:[^"\\]|\\.)*)"`)

// canonRef returns ref in the form the snapshot and query tools print
// ("e12"), accepting what the engine accepts (engine AgentResolve:
// surrounding space, a sign or leading zeros), so that a ref the agent
// resolves is never one this file fails to recognize.
func canonRef(ref string) (string, bool) {
	ref = strings.TrimSpace(ref)
	if len(ref) < 2 || len(ref) > 12 || ref[0] != 'e' {
		return "", false
	}
	id, err := strconv.Atoi(ref[1:])
	if err != nil || id <= 0 {
		return "", false
	}
	return "e" + strconv.Itoa(id), true
}

// submitDescendants matches what activates a submit control or a
// download link when clicked: its content, and a label containing it.
var submitDescendants = func() string {
	var out []string
	for _, p := range strings.Split(submitSelector, ",") {
		p = strings.TrimSpace(p)
		last := p[strings.LastIndexByte(p, ' ')+1:] // the control itself (":has(form x)" would need the form inside the label)
		out = append(out, p+" *", "label:has("+last+")")
	}
	return strings.Join(out, ", ")
}()

// submitSelector finds controls whose activation submits a form or
// starts a download.
const submitSelector = `form button:not([type=button]):not([type=reset]), form input[type=submit], form input[type=image], button[form]:not([type=button]):not([type=reset]), input[form][type=submit], a[download]`

// lookup inspects element ref on the tab: its role and name (a snapshot
// of its subtree) and whether it submits a form or downloads.
func (b *Browser) lookup(ctx context.Context, ref, tab string) target {
	ref, ok := canonRef(ref)
	if !ok {
		return target{unknown: true}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	t := b.inspect(ctx, ref, tab)
	query := func(sel string) (lines [][]string, ok bool) {
		qa := map[string]any{"selector": sel, "max": 200}
		if tab != "" {
			qa["tab"] = tab
		}
		raw, _ := json.Marshal(qa)
		r, err := b.helperCall(ctx, "browser_query", raw)
		if err != nil || r.IsError {
			return nil, false
		}
		return queryLineRe.FindAllStringSubmatch(r.Text(), -1), true
	}
	has := func(lines [][]string) bool {
		for _, m := range lines {
			if m[1] == ref {
				return true
			}
		}
		return false
	}
	subs, ok := query(submitSelector)
	if !ok {
		t.submit = t.role == "button" || t.unknown
		return t
	}
	full := len(subs) >= 200 // too many candidates to tell
	if t.submit = has(subs); t.submit {
		return t
	}
	if full && (t.role == "button" || t.unknown) {
		t.submit = true // assume it submits
		return t
	}
	if t.role == "link" {
		return t // its own address is checked (download)
	}
	// the content of a submit button, or a label containing one
	if d, ok := query(submitDescendants); ok && has(d) {
		t.submit = true
		return t
	}
	// a label whose for= names a submit control
	if labels, ok := query("label[for]"); ok {
		ids := map[string]bool{}
		for _, m := range subs {
			if id := queryIDRe.FindStringSubmatch(m[2]); id != nil {
				if v, err := strconv.Unquote(`"` + id[1] + `"`); err == nil {
					ids[v] = true
				}
			}
		}
		for _, m := range labels {
			if m[1] != ref {
				continue
			}
			f := queryForRe.FindStringSubmatch(m[2])
			if f == nil {
				break
			}
			v, err := strconv.Unquote(`"` + f[1] + `"`)
			// a cut value (80 runes) or a cut list cannot be matched: assume it submits
			t.submit = err != nil || ids[v] || full || utf8.RuneCountInString(v) >= 80
			break
		}
	}
	return t
}

// inspect reads element ref's role, name, input type and link address
// (one snapshot line).
func (b *Browser) inspect(ctx context.Context, ref, tab string) target {
	t := target{unknown: true}
	ref, ok := canonRef(ref)
	if !ok {
		return t
	}
	args := map[string]any{"ref": ref, "max_nodes": 1, "all": true, "urls": true}
	if tab != "" {
		args["tab"] = tab
	}
	raw, _ := json.Marshal(args)
	if r, err := b.helperCall(ctx, "browser_snapshot", raw); err == nil && !r.IsError {
		if m := untrustedOpenRe.FindStringSubmatch(r.Text()); m != nil && m[1] == untrustedTag {
			t.origin = normOrigin(m[4])
		}
		for _, l := range strings.Split(r.Text(), "\n") {
			if !strings.Contains(l, "[ref="+ref+"]") {
				continue
			}
			if m := snapLineRe.FindStringSubmatch(l); m != nil {
				t.role, t.name, t.unknown = m[1], strings.ReplaceAll(m[2], `\"`, `"`), false
				if u := urlAttrRe.FindStringSubmatch(l); u != nil {
					t.url = u[1]
				}
				if ty := typeAttrRe.FindStringSubmatch(l); ty != nil {
					t.typ = ty[1]
				}
				break
			}
		}
	}
	return t
}

// secret reports a field whose value must not be shown (passwords,
// card codes, PINs).
func (t target) secret() bool {
	return t.typ == "password" || secretNameRe.MatchString(t.name)
}

var secretNameRe = regexp.MustCompile(`(?i)password|passwort|mot de passe|contrase[ñn]a|passcode|\bpin\b|\bcvv|\bcvc|security code`)

// shownValue is a value as the prompt shows it: passwords masked.
func shownValue(t target, v string) string { return shownText(t, v).English() }

// shownText is shownValue as a Text.
func shownText(t target, v string) Text {
	if t.secret() {
		n := utf8.RuneCountInString(v)
		if n == 1 {
			return txt("val_secret1")
		}
		return txt("val_secret", tn("n", n))
	}
	switch t.role {
	case "checkbox", "switch", "radio":
		switch strings.ToLower(strings.TrimSpace(v)) {
		case "true", "on", "yes", "1", "checked":
			return txt("val_on")
		case "false", "off", "no", "0", "", "unchecked":
			return txt("val_off")
		}
	}
	return txt("val_quoted", tv("value", oneLineCut(v, 200)))
}

// label names the element for a prompt ("“Place order” (button)").
func (t target) label(fallback string) Text {
	switch {
	case t.unknown:
		return txt("elem_unknown", tv("ref", fallback))
	case t.name != "":
		return txt("elem_named", tv("name", oneLineCut(t.name, 80)), ts("role", txt("role", tv("role", t.role))))
	default:
		return txt("elem_role", ts("role", txt("role", tv("role", t.role))), tv("ref", fallback))
	}
}

// describe classifies a browser tool call (see Risk).
func (b *Browser) describe(ctx context.Context, name string, args json.RawMessage) Action {
	var a struct {
		Ref    string `json:"ref"`
		From   string `json:"from_ref"`
		To     string `json:"to_ref"`
		Tab    string `json:"tab"`
		URL    string `json:"url"`
		Text   string `json:"text"`
		Submit bool   `json:"submit"`
		Key    string `json:"key"`
		Action string `json:"action"`
		Fields []struct {
			Ref   string `json:"ref"`
			Value string `json:"value"`
		} `json:"fields"`
		Paths  []string `json:"paths"`
		Values []string `json:"values"`
		Accept *bool    `json:"accept"`
		Prompt string   `json:"prompt_text"`
		ID     string   `json:"id"`
		Expr   string   `json:"expression"`
		Func   string   `json:"function"`
	}
	_ = json.Unmarshal(args, &a)
	act := Action{Risk: RiskAct}
	if a.Tab != "" {
		act.setDetail(txt("detail_tab", tv("id", oneLineCut(a.Tab, 20))))
	}
	switch name {
	case "browser_click", "browser_drag", "browser_hover", "browser_type", "browser_fill_form", "browser_select_option",
		"browser_press_key", "browser_upload_file":
		// refs name elements of one document: an approval covers that
		// document (a new one, even at the same address, asks again)
		if t, ok := b.callTab(args); ok && t.Page != nil {
			act.Bind = t.ID + "@" + strconv.FormatUint(t.Page.AgentGeneration(), 10)
		}
	}
	switch name {
	case "browser_snapshot", "browser_text", "browser_read_article", "browser_query", "browser_screenshot", "browser_wait_for",
		"browser_history_search", "browser_bookmarks_search", "browser_downloads":
		act.Risk = RiskRead
		act.setTitle(readTitle(name))
	case "browser_hover", "browser_scroll":
		// not a read: the page's scripts see the pointer and the scroll
		// position (and can send them anywhere)
		act.setTitle(txt(map[string]string{"browser_hover": "hover", "browser_scroll": "scroll"}[name]))
	case "browser_tabs":
		switch a.Action {
		case "", "list":
			act.Risk = RiskRead
			act.setTitle(txt("tabs_list"))
		case "new":
			act.setTitle(txt("tabs_new"))
			if a.URL != "" {
				act.setTitle(txt("tabs_new_url", tv("url", oneLineCut(a.URL, 120))))
				act.setLead(txt("tabs_new_lead"))
				act.URL, act.Composed = strings.TrimSpace(a.URL), true
				if looksLikeDownload(a.URL) {
					act.Risk, act.Reason = RiskAlways, "download"
				}
			}
		case "select":
			act.setTitle(txt("tabs_select", tv("id", oneLineCut(a.ID, 20))))
		case "close":
			act.setTitle(txt("tabs_close", tv("id", oneLineCut(a.ID, 20))))
		default:
			act.setTitle(txt("tabs_other", tv("action", oneLineCut(a.Action, 20))))
		}
	case "browser_navigate":
		act.setTitle(txt("open", tv("url", oneLineCut(a.URL, 160))))
		act.setLead(txt("open_lead"))
		act.URL, act.Composed = strings.TrimSpace(a.URL), true
		if looksLikeDownload(a.URL) {
			act.Risk, act.Reason = RiskAlways, "download"
		}
	case "browser_history":
		switch a.Action {
		case "back", "forward", "reload":
			act.setTitle(txt(a.Action))
		default:
			act.setTitle(txt("history_other", tv("action", oneLineCut(a.Action, 20))))
		}
		if a.Action == "reload" {
			act.Reason = "" // a reload may resubmit a form: still asks when "ask before acting" is on
		}
	case "browser_click", "browser_drag":
		ref := a.Ref
		if name == "browser_drag" {
			ref = a.From
		}
		t := b.lookup(ctx, ref, a.Tab)
		act.setTitle(txt("click", ts("target", t.label(ref))))
		if name == "browser_drag" {
			// pressing and releasing on one control clicks it: check both ends
			to := t
			if ct, _ := canonRef(a.To); ct != "" {
				if cf, _ := canonRef(a.From); cf != ct {
					to = b.lookup(ctx, a.To, a.Tab)
				}
			}
			act.setTitle(txt("drag", ts("from", t.label(ref)), ts("to", to.label(a.To))))
			if !t.submit && to.submit {
				t = to
			}
		}
		if t.url != "" && t.role == "link" {
			act.setLead(txt("goes_to", ts("title", act.TitleText)))
			act.URL = t.url
		}
		switch {
		case t.url != "" && looksLikeDownload(t.url):
			act.Risk, act.Reason = RiskAlways, "download"
		case t.submit:
			act.Risk, act.Reason = RiskAlways, "form submission"
		case t.role != "link" && consequentialRe.MatchString(t.name):
			// a link only opens a page: its words ("Register
			// manually") do not make it a purchase
			act.Risk, act.Reason = RiskAlways, consequentialReason(t.name)
		}
	case "browser_type":
		key, targs := "type", []TextArg{tn("n", utf8.RuneCountInString(a.Text))}
		act.Typed = a.Text
		t := target{unknown: true}
		if a.Ref != "" {
			t = b.inspect(ctx, a.Ref, a.Tab)
			key, targs = "type_into", append(targs, ts("target", t.label(a.Ref)))
		}
		act.Dest = t.origin
		// the user sees what will be typed before allowing it
		act.addLine(shownText(t, a.Text))
		switch {
		case a.Submit:
			act.Risk, act.Reason = RiskAlways, "form submission"
			key += "_enter"
		case strings.ContainsAny(a.Text, "\n\t"):
			// a line break presses Enter (submits), a tab moves to the next
			// control, where a space presses it
			act.Risk, act.Reason = RiskAlways, "form submission"
			key += "_keys"
		}
		act.setTitle(txt(key, targs...))
	case "browser_fill_form":
		act.setTitle(txt("fill", tn("n", len(a.Fields))))
		if len(a.Fields) == 1 {
			act.setTitle(txt("fill1"))
		}
		var typed []string
		for i, f := range a.Fields {
			if i >= maxShownFields {
				act.addLine(txt("line_more_fields", tn("n", len(a.Fields)-i)))
				break
			}
			t := b.inspect(ctx, f.Ref, a.Tab)
			if i == 0 {
				act.Dest = t.origin
			}
			name := txt("plain", tv("text", oneLineCut(t.name, 60)))
			if t.unknown || t.name == "" {
				name = txt("line_field_ref", tv("ref", oneLineCut(f.Ref, 12)))
			}
			act.addLine(txt("line_field", ts("name", name), ts("value", shownText(t, f.Value))))
		}
		for _, f := range a.Fields {
			typed = append(typed, f.Value)
		}
		act.Typed = strings.Join(typed, "\n")
	case "browser_select_option":
		t := b.inspect(ctx, a.Ref, a.Tab)
		act.setTitle(txt("choose", tv("values", oneLineCut(strings.Join(a.Values, ", "), 80)), ts("target", t.label(a.Ref))))
		act.Typed, act.Dest = strings.Join(a.Values, "\n"), t.origin
	case "browser_press_key":
		act.setTitle(txt("press", tv("key", oneLineCut(a.Key, 30))))
		switch pressedKey(a.Key) {
		case "enter":
			act.Risk, act.Reason = RiskAlways, "form submission"
		case "space":
			// a space presses the focused button
			if a.Ref == "" {
				act.Risk, act.Reason = RiskAlways, "form submission"
			} else if t := b.lookup(ctx, a.Ref, a.Tab); t.submit {
				act.Risk, act.Reason = RiskAlways, "form submission"
				act.setTitle(txt("press_on", tv("key", oneLineCut(a.Key, 30)), ts("target", t.label(a.Ref))))
			}
		}
	case "browser_handle_dialog":
		b.describeDialog(&act, args, a.Accept != nil && *a.Accept, a.Prompt)
	case "browser_upload_file":
		act.setTitle(txt("upload", tn("n", len(a.Paths)), tv("paths", oneLineCut(strings.Join(a.Paths, ", "), 160))))
		act.Risk, act.Reason = RiskAlways, "file upload"
	case "browser_evaluate":
		src := a.Expr
		if src == "" {
			src = a.Func
		}
		act.setTitle(txt("eval", tv("src", oneLineCut(src, 120))))
		act.Risk, act.Reason = RiskAlways, "script in the page"
	case "browser_cookies", "browser_storage":
		if a.Action == "" || a.Action == "list" || a.Action == "get" {
			act.Risk = RiskRead
			act.setTitle(txt("read_" + strings.TrimPrefix(name, "browser_")))
		} else {
			act.setTitle(txt("change_" + strings.TrimPrefix(name, "browser_")))
		}
	default:
		act.Title = name
	}
	return act
}

// describeDialog describes answering the open JavaScript dialog: its
// kind, origin and message (from the recorder, not the blocked page),
// and the exact answer typed into a prompt, which the data-flow gate
// checks like typed text. Accepting a confirm, prompt or "Leave site?"
// dialog always asks: what it agrees to is up to the page.
func (b *Browser) describeDialog(act *Action, args json.RawMessage, accept bool, answer string) {
	var dlg *agent.PendingDialog
	if t, ok := b.callTab(args); ok && t.Rec != nil {
		dlg = t.Rec.Dialog()
	}
	kind := txt("dlg")
	if dlg != nil {
		switch k := oneLineCut(dlg.Kind, 20); k {
		case "alert", "confirm", "prompt", "beforeunload":
			kind = txt("dlg_" + k)
		default:
			kind = txt("dlg_other", tv("kind", k))
		}
		act.Dest = normOrigin(dlg.Origin)
		act.Bind = dlg.Kind + "\x00" + dlg.Origin + "\x00" + dlg.Message + "\x00" + dlg.Opened.String()
	}
	act.setTitle(txt("dialog_dismiss", ts("kind", kind)))
	if accept {
		act.setTitle(txt("dialog_accept", ts("kind", kind)))
	}
	if dlg != nil {
		act.addLine(txt("line_dialog_from", ts("src", srcName(act.Dest)), tv("message", oneLineCut(dlg.Message, 300))))
	}
	if accept && (dlg == nil || dlg.Kind == "prompt") {
		act.Typed = answer
		if dlg != nil || answer != "" {
			act.addLine(txt("line_answer", ts("value", shownText(target{}, answer))))
		}
	}
	if accept && (dlg == nil || dlg.Kind != "alert") {
		act.Risk, act.Reason = RiskAlways, "answer to a page's "+kind.English()
	}
}

// pressedKey is the key of a browser_press_key combination as the agent
// parses it (agent/keys.go parseKeyCombo: space trimmed, any modifiers,
// aliases): "enter", "space" or the lowercased key.
func pressedKey(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if strings.HasSuffix(s, "++") || s == "+" {
		return "+"
	}
	if i := strings.LastIndexByte(s, '+'); i >= 0 {
		s = s[i+1:]
	}
	switch s {
	case "enter", "return", "numpadenter":
		return "enter"
	case "space", "spacebar", " ":
		return "space"
	}
	return s
}

func readTitle(name string) Text {
	switch name {
	case "browser_snapshot":
		return txt("read_snapshot")
	case "browser_text":
		return txt("read_text")
	case "browser_read_article":
		return txt("read_article")
	case "browser_query":
		return txt("read_query")
	case "browser_screenshot":
		return txt("read_screenshot")
	case "browser_wait_for":
		return txt("read_wait")
	case "browser_history_search":
		return txt("read_history")
	case "browser_bookmarks_search":
		return txt("read_bookmarks")
	case "browser_downloads":
		return txt("read_downloads")
	}
	return txt("plain", tv("text", name))
}

// maxShownFields bounds the fields a fill prompt names (one snapshot
// lookup each).
const maxShownFields = 40

func consequentialReason(name string) string {
	l := strings.ToLower(name)
	has := func(ws ...string) bool {
		for _, w := range ws {
			if strings.Contains(l, w) && regexp.MustCompile(`\b`+w+`\b`).MatchString(l) {
				return true
			}
		}
		return false
	}
	switch {
	case strings.Contains(l, "download") || strings.Contains(l, "install") || strings.Contains(l, "charger"):
		return "download"
	case strings.Contains(l, "upload"):
		return "file upload"
	case strings.Contains(l, "delete") || strings.Contains(l, "remove") || strings.Contains(l, "supprimer") || strings.Contains(l, "eliminar"):
		return "deletion"
	case has("buy", "purchase", "order", "checkout", "check out", "pay", "payment", "commander", "acheter", "payer", "kaufen", "bestellen", "zahlen", "bezahlen", "comprar", "pagar"):
		return "purchase or payment"
	case strings.Contains(l, "send") || strings.Contains(l, "envoyer") || strings.Contains(l, "senden") || strings.Contains(l, "enviar") || strings.Contains(l, "submit"):
		return "sending"
	case has("sign up", "register", "subscribe"):
		return "sign-up"
	case has("book", "reserve", "reservar"):
		return "booking"
	case has("donate"):
		return "donation"
	case has("transfer"):
		return "transfer"
	case has("confirm", "valider"):
		return "confirmation"
	}
	return "consequential action"
}
