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
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"browser/agent"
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
}

// Browser is a connected set of browser tools.
type Browser struct {
	opts    BrowserOptions
	Session *mcp.Session
	client  *mcp.Client
	cancel  context.CancelFunc
	done    chan struct{}
	closeMu sync.Mutex
	closers []io.Closer
}

// toolPolicy is how the assistant exposes one agent tool.
type toolPolicy struct {
	vision bool // needs a vision-capable model
}

// browserAllow lists the agent tools offered to the model. Developer
// tools (console, network, performance, style, emulation, PDF) are left
// to external agents.
var browserAllow = map[string]toolPolicy{
	"browser_snapshot": {}, "browser_text": {}, "browser_query": {}, "browser_screenshot": {vision: true},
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
	ctl := agent.NewController(agent.ControllerConfig{
		Host: opts.Host, Mode: agent.Attached, UploadDir: opts.UploadDir, OnAudit: opts.OnAudit,
	})
	sess := ctl.NewSession("assistant", label, opts.Scopes)
	cr, sw := io.Pipe() // server → client
	sr, cw := io.Pipe() // client → server
	ctx, cancel := context.WithCancel(context.Background())
	b := &Browser{opts: opts, Session: sess, cancel: cancel, done: make(chan struct{}), closers: []io.Closer{cr, sw, sr, cw}}
	go func() {
		defer close(b.done)
		_ = ctl.Server().ServeStdio(ctx, sr, sw, sess)
		sw.Close()
	}()
	b.client = mcp.NewStdioClient(cr, cw, mcp.Implementation{Name: "browser-go-assistant", Version: "1"})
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
	case "browser_snapshot", "browser_text", "browser_query", "browser_screenshot", "browser_wait_for", "browser_tabs":
		return s[agent.ScopeInspect]
	}
	return s[agent.ScopeInteract]
}

// run calls a tool and converts the result.
func (b *Browser) run(ctx context.Context, name string, args json.RawMessage) (ToolOutput, error) {
	r, err := b.call(ctx, name, args)
	if err != nil {
		return ToolOutput{}, err
	}
	out := ToolOutput{Parts: mcpParts(r.Content, nil), IsError: r.IsError}
	out.Summary = summarize(r)
	return out, nil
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
	return ToolOutput{Parts: []Part{{Kind: PartText, Text: msg}}, Summary: fmt.Sprintf("%d matches", len(hits))}, nil
}

func strconvQuote(s string) string {
	b, _ := json.Marshal(oneLineCut(s, 100))
	return string(b)
}

// PageContext returns the current tab's title, URL and text (wrapped as
// untrusted page content by the agent tools), for "Ask about this page".
func (b *Browser) PageContext(ctx context.Context, maxChars int) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	raw, _ := json.Marshal(map[string]any{"max_chars": maxChars})
	r, err := b.call(ctx, "browser_text", raw)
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
	submit          bool // a submit control or a download link (query)
	unknown         bool
}

var snapLineRe = regexp.MustCompile(`^\s*-\s+([A-Za-z]+)(?:\s+"((?:[^"\\]|\\.)*)")?`)
var urlAttrRe = regexp.MustCompile(`\[url=([^\]\s]*)\]`)
var refRe = regexp.MustCompile(`^e\d{1,9}$`)
var queryRefRe = regexp.MustCompile(`(?m)^\s*(e\d{1,9}) <`)

// submitSelector finds controls whose activation submits a form or
// starts a download.
const submitSelector = `form button:not([type=button]):not([type=reset]), form input[type=submit], form input[type=image], button[form]:not([type=button]):not([type=reset]), input[form][type=submit], a[download]`

// lookup inspects element ref on the tab: its role and name (a snapshot
// of its subtree) and whether it submits a form or downloads.
func (b *Browser) lookup(ctx context.Context, ref, tab string) target {
	if !refRe.MatchString(ref) {
		return target{unknown: true}
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	t := target{unknown: true}
	args := map[string]any{"ref": ref, "max_nodes": 1, "all": true}
	if tab != "" {
		args["tab"] = tab
	}
	raw, _ := json.Marshal(args)
	if r, err := b.call(ctx, "browser_snapshot", raw); err == nil && !r.IsError {
		for _, l := range strings.Split(r.Text(), "\n") {
			if !strings.Contains(l, "[ref="+ref+"]") {
				continue
			}
			if m := snapLineRe.FindStringSubmatch(l); m != nil {
				t.role, t.name, t.unknown = m[1], strings.ReplaceAll(m[2], `\"`, `"`), false
				if u := urlAttrRe.FindStringSubmatch(l); u != nil {
					t.url = u[1]
				}
				break
			}
		}
	}
	qa := map[string]any{"selector": submitSelector, "max": 200}
	if tab != "" {
		qa["tab"] = tab
	}
	raw, _ = json.Marshal(qa)
	if r, err := b.call(ctx, "browser_query", raw); err == nil && !r.IsError {
		refs := queryRefRe.FindAllStringSubmatch(r.Text(), -1)
		for _, m := range refs {
			if m[1] == ref {
				t.submit = true
			}
		}
		if len(refs) >= 200 && !t.submit && (t.role == "button" || t.unknown) {
			t.submit = true // too many candidates to tell: assume it submits
		}
	} else if t.role == "button" {
		t.submit = true
	}
	return t
}

func (t target) label(fallback string) string {
	switch {
	case t.unknown:
		return "element " + fallback
	case t.name != "":
		return "“" + oneLineCut(t.name, 80) + "” (" + t.role + ")"
	default:
		return t.role + " " + fallback
	}
}

// describe classifies a browser tool call (see Risk).
func (b *Browser) describe(ctx context.Context, name string, args json.RawMessage) Action {
	var a struct {
		Ref    string `json:"ref"`
		Tab    string `json:"tab"`
		URL    string `json:"url"`
		Text   string `json:"text"`
		Submit bool   `json:"submit"`
		Key    string `json:"key"`
		Action string `json:"action"`
		Fields []struct {
			Ref string `json:"ref"`
		} `json:"fields"`
		Paths  []string `json:"paths"`
		Values []string `json:"values"`
		Accept *bool    `json:"accept"`
		ID     string   `json:"id"`
		Expr   string   `json:"expression"`
		Func   string   `json:"function"`
	}
	_ = json.Unmarshal(args, &a)
	act := Action{Risk: RiskAct}
	if a.Tab != "" {
		act.Detail = "tab " + oneLineCut(a.Tab, 20)
	}
	switch name {
	case "browser_snapshot", "browser_text", "browser_query", "browser_screenshot", "browser_wait_for",
		"browser_history_search", "browser_bookmarks_search", "browser_downloads":
		act.Risk = RiskRead
		act.Title = readTitle(name)
	case "browser_hover", "browser_scroll":
		act.Risk = RiskRead
		act.Title = map[string]string{"browser_hover": "Hover", "browser_scroll": "Scroll the page"}[name]
	case "browser_tabs":
		switch a.Action {
		case "", "list":
			act.Risk, act.Title = RiskRead, "List tabs"
		case "new":
			act.Title = "Open a new tab"
			if a.URL != "" {
				act.Title += " with " + oneLineCut(a.URL, 120)
			}
		case "select":
			act.Title = "Switch to tab " + oneLineCut(a.ID, 20)
		case "close":
			act.Title = "Close tab " + oneLineCut(a.ID, 20)
		default:
			act.Title = "Tabs: " + oneLineCut(a.Action, 20)
		}
	case "browser_navigate":
		act.Title = "Open " + oneLineCut(a.URL, 160)
		if looksLikeDownload(a.URL) {
			act.Risk, act.Reason = RiskAlways, "download"
		}
	case "browser_history":
		act.Title = map[string]string{"back": "Go back", "forward": "Go forward", "reload": "Reload the page"}[a.Action]
		if act.Title == "" {
			act.Title = "History: " + oneLineCut(a.Action, 20)
		}
		if a.Action == "reload" {
			act.Reason = "" // a reload may resubmit a form: still asks when "ask before acting" is on
		}
	case "browser_click", "browser_drag":
		t := b.lookup(ctx, a.Ref, a.Tab)
		act.Title = "Click " + t.label(a.Ref)
		if name == "browser_drag" {
			act.Title = "Drag " + t.label(a.Ref)
		}
		switch {
		case t.url != "" && looksLikeDownload(t.url):
			act.Risk, act.Reason = RiskAlways, "download"
		case t.submit:
			act.Risk, act.Reason = RiskAlways, "form submission"
		case consequentialRe.MatchString(t.name):
			act.Risk, act.Reason = RiskAlways, consequentialReason(t.name)
		}
	case "browser_type":
		act.Title = fmt.Sprintf("Type %d characters", utf8.RuneCountInString(a.Text))
		// the user sees what will be typed before allowing it
		if d := "“" + oneLineCut(a.Text, 80) + "”"; act.Detail != "" {
			act.Detail = d + "; " + act.Detail
		} else {
			act.Detail = d
		}
		if a.Ref != "" {
			act.Title += " into " + b.lookup(ctx, a.Ref, a.Tab).label(a.Ref)
		}
		if a.Submit {
			act.Risk, act.Reason = RiskAlways, "form submission"
			act.Title += " and press Enter"
		}
	case "browser_fill_form":
		act.Title = fmt.Sprintf("Fill %d form fields", len(a.Fields))
	case "browser_select_option":
		act.Title = "Choose " + oneLineCut(strings.Join(a.Values, ", "), 80) + " in " + b.lookup(ctx, a.Ref, a.Tab).label(a.Ref)
	case "browser_press_key":
		act.Title = "Press " + oneLineCut(a.Key, 30)
		k := strings.ToLower(a.Key)
		if k == "enter" || k == "numpadenter" || k == "return" || strings.HasSuffix(k, "+enter") {
			act.Risk, act.Reason = RiskAlways, "form submission"
		}
	case "browser_handle_dialog":
		act.Title = "Dismiss the page's dialog"
		if a.Accept != nil && *a.Accept {
			act.Title = "Accept the page's dialog"
		}
	case "browser_upload_file":
		act.Title = fmt.Sprintf("Upload %d file(s): %s", len(a.Paths), oneLineCut(strings.Join(a.Paths, ", "), 160))
		act.Risk, act.Reason = RiskAlways, "file upload"
	case "browser_evaluate":
		src := a.Expr
		if src == "" {
			src = a.Func
		}
		act.Title = "Run JavaScript: " + oneLineCut(src, 120)
		act.Risk, act.Reason = RiskAlways, "script in the page"
	case "browser_cookies", "browser_storage":
		if a.Action == "" || a.Action == "list" || a.Action == "get" {
			act.Risk, act.Title = RiskRead, "Read "+strings.TrimPrefix(name, "browser_")
		} else {
			act.Title = "Change " + strings.TrimPrefix(name, "browser_")
		}
	default:
		act.Title = name
	}
	return act
}

func readTitle(name string) string {
	switch name {
	case "browser_snapshot":
		return "Read the page structure"
	case "browser_text":
		return "Read the page text"
	case "browser_query":
		return "Find elements"
	case "browser_screenshot":
		return "Take a screenshot"
	case "browser_wait_for":
		return "Wait for the page"
	case "browser_history_search":
		return "Search history"
	case "browser_bookmarks_search":
		return "Search bookmarks"
	case "browser_downloads":
		return "List downloads"
	}
	return name
}

func consequentialReason(name string) string {
	l := strings.ToLower(name)
	switch {
	case strings.Contains(l, "download") || strings.Contains(l, "install") || strings.Contains(l, "charger"):
		return "download"
	case strings.Contains(l, "upload"):
		return "file upload"
	case strings.Contains(l, "delete") || strings.Contains(l, "remove") || strings.Contains(l, "supprimer") || strings.Contains(l, "eliminar"):
		return "deletion"
	case strings.Contains(l, "send") || strings.Contains(l, "envoyer") || strings.Contains(l, "senden") || strings.Contains(l, "enviar") || strings.Contains(l, "submit"):
		return "sending"
	}
	return "purchase or payment"
}
