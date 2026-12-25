package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"browser/dom"
	"browser/engine"
	"browser/mcp"
)

func (c *Controller) registerTools() {
	c.registerNavTools()
	c.registerPageTools()
	c.registerInputTools()
	c.registerDevTools()
	c.registerBrowserTools()
	c.registerReaderTools() // tools_reader.go
	c.registerSaveTools()   // tools_save.go
}

// tabProp is the optional "tab" argument every page tool accepts.
const tabProp = `"tab": {"type": "string", "description": "Tab id (from browser_tabs); default: the session's current tab"}`

func schema(props string, required ...string) string {
	req := ""
	if len(required) > 0 {
		req = `, "required": ["` + strings.Join(required, `", "`) + `"]`
	}
	if props != "" {
		props += ", "
	}
	return `{"type": "object", "properties": {` + props + tabProp + `}` + req + `, "additionalProperties": false}`
}

func (c *Controller) registerNavTools() {
	c.add(&toolDef{
		name: "browser_navigate", title: "Navigate to a URL", scope: ScopeInteract, page: true, dialogOK: true,
		desc:   "Load a URL in the current tab and wait for it to finish loading (up to `timeout` seconds, default 20). Returns the final URL, HTTP status and title. A network, TLS or DNS failure is an error result; if the page is still loading at the timeout, the result says `loading: true` with the URL being loaded. http(s) and about:blank are allowed (data: in the isolated stdio browser, file: with -mcp-allow-file). An open JavaScript dialog is dismissed.",
		schema: schema(`"url": {"type": "string", "description": "Absolute http(s) URL"}, "timeout": {"type": "number", "description": "Seconds to wait for load (max 60)"}`, "url"),
		handler: func(ctx context.Context, t *call) (string, []mcp.Content, error) {
			var a struct {
				URL     string  `json:"url"`
				Timeout float64 `json:"timeout"`
			}
			if err := t.parse(&a); err != nil {
				return "", nil, err
			}
			u, err := c.checkNavURL(a.URL)
			if err != nil {
				return "", nil, err
			}
			if dlg := t.tab.Rec.Dialog(); dlg != nil { // leaving the page dismisses it
				t.tab.Rec.AnswerDialog(false, "")
			}
			since, start := t.tab.Rec.LastSeq(), time.Now()
			t.tab.Page.Navigate(u)
			return c.afterNav(ctx, t, seconds(a.Timeout, 20, 60), since, start)
		},
	})
	c.add(&toolDef{
		name: "browser_history", title: "Back, forward or reload", scope: ScopeInteract, page: true, dialogOK: true,
		desc:   "Go back or forward in the current tab's session history, or reload the page, then wait for load.",
		schema: schema(`"action": {"type": "string", "enum": ["back", "forward", "reload"]}, "timeout": {"type": "number", "description": "Seconds to wait for load (max 60)"}`, "action"),
		handler: func(ctx context.Context, t *call) (string, []mcp.Content, error) {
			var a struct {
				Action  string  `json:"action"`
				Timeout float64 `json:"timeout"`
			}
			if err := t.parse(&a); err != nil {
				return "", nil, err
			}
			if t.tab.Rec.Dialog() != nil {
				t.tab.Rec.AnswerDialog(false, "")
			}
			since, start := t.tab.Rec.LastSeq(), time.Now()
			switch a.Action {
			case "back":
				t.tab.Page.Back()
			case "forward":
				t.tab.Page.Forward()
			case "reload":
				if blocked := c.blockedURL(t.tab.URL); blocked != "" {
					return "", nil, userErr("%s", blocked)
				}
				if blocked := c.committedBlocked(ctx, t.tab); blocked != "" {
					return "", nil, userErr("%s", blocked)
				}
				t.tab.Page.Reload()
			default:
				return "", nil, userErr("action must be back, forward or reload")
			}
			return c.afterNav(ctx, t, seconds(a.Timeout, 20, 60), since, start)
		},
	})
	c.add(&toolDef{
		name: "browser_tabs", title: "List, open, select or close tabs", scope: ScopeInspect,
		desc:   "Manage tabs. action=list (default) shows the tabs this session can use; new opens a tab (optionally loading url) and makes it current; select makes tab `id` current; close closes tab `id` (default: current).",
		schema: `{"type": "object", "properties": {"action": {"type": "string", "enum": ["list", "new", "select", "close"]}, "id": {"type": "string", "description": "Tab id for select/close"}, "url": {"type": "string", "description": "URL for new"}}, "additionalProperties": false}`,
		scopeFor: func(args json.RawMessage) Scope {
			var a struct{ Action string }
			_ = json.Unmarshal(args, &a)
			if a.Action == "" || a.Action == "list" {
				return ScopeInspect
			}
			return ScopeInteract
		},
		alsoScope: ScopeInteract,
		handler:   c.tabsTool,
	})
	c.add(&toolDef{
		name: "browser_wait_for", title: "Wait for text, an element or network idle", scope: ScopeInspect, page: true, dialogOK: true,
		desc:    "Wait until a condition holds: `text` appears on the page, `text_gone` disappears, `selector` matches an element (state: attached (default), visible, hidden or detached), or the network is idle (`network_idle`: no request for 500 ms). With only `seconds`, just waits. Gives up after `timeout` seconds (default 10, max 60). Returns early if a JavaScript dialog opens.",
		schema:  schema(`"text": {"type": "string"}, "text_gone": {"type": "string"}, "selector": {"type": "string", "description": "CSS selector"}, "state": {"type": "string", "enum": ["attached", "visible", "hidden", "detached"]}, "network_idle": {"type": "boolean"}, "seconds": {"type": "number", "description": "Fixed wait (max 30)"}, "timeout": {"type": "number"}`),
		handler: c.waitTool,
	})
}

func seconds(v, def, max float64) time.Duration {
	if v <= 0 {
		v = def
	}
	if v > max {
		v = max
	}
	return time.Duration(v * float64(time.Second))
}

// afterNav waits for the load and reports where the tab ended up: the
// final URL, HTTP status and title; an error result for network, TLS and
// DNS failures (the document request's error, cleaned up); and, at the
// timeout, loading: true with the URL still being fetched (never the
// previous page's URL and title as if they were the new page's).
func (c *Controller) afterNav(ctx context.Context, t *call, wait time.Duration, since int64, start time.Time) (string, []mcp.Content, error) {
	// give the navigation a moment to start before checking idleness
	select {
	case <-time.After(50 * time.Millisecond):
	case <-ctx.Done():
	}
	settle(ctx, t.tab, wait)
	info, err := pageInfo(ctx, t.tab)
	if err != nil {
		if t.tab.Rec.Dialog() != nil {
			return "Navigation started; the page opened a dialog.", nil, nil
		}
		return "", nil, err
	}
	if info.PendingURL != "" {
		if blocked := c.blockedURL(info.PendingURL); blocked != "" {
			return "", nil, userErr("The tab is loading a page agents cannot read: %s", blocked)
		}
		// the response has not arrived: the document is still the old one
		out := fmt.Sprintf("Still loading after %s (loading: true): no response yet from\n", wait.Round(100*time.Millisecond)) +
			wrapUntrusted(originOf(info.PendingURL), "URL: "+showURL(info.PendingURL)) +
			"\nUse browser_wait_for (e.g. network_idle) and then browser_snapshot, or navigate elsewhere."
		return out, nil, nil
	}
	if blocked := c.blockedURL(info.URL); blocked != "" || info.Internal {
		if blocked == "" {
			blocked = internalRefusal
		}
		return "", nil, userErr("The tab now shows a page agents cannot read: %s", blocked)
	}
	doc := mainDocEntry(t.tab.Rec, start)
	if doc != nil && doc.Err != "" && (info.ErrorPage || info.Status == 0) {
		return "", nil, userErr("Navigation failed: %s\n%s", cleanNetError(doc.Err, doc.Blocked), wrapUntrusted(originOf(doc.URL), "URL: "+showURL(doc.URL)))
	}
	if info.ErrorPage {
		return "", nil, userErr("Navigation failed: the browser shows an error page\n%s", wrapUntrusted(originOf(info.URL), "URL: "+showURL(info.URL)+"\nTitle: "+showTitle(info.Title)))
	}
	status := "Loaded."
	if info.Loading {
		status = fmt.Sprintf("Still loading after %s (loading: true; use browser_wait_for).", wait.Round(100*time.Millisecond))
	}
	head := "URL: " + showURL(info.URL)
	if info.Status > 0 {
		head += "\nStatus: " + strconv.Itoa(info.Status)
		if txt := http.StatusText(info.Status); txt != "" {
			head += " " + txt
		}
	}
	if info.Status >= 400 {
		status = fmt.Sprintf("Loaded an HTTP %d error page.", info.Status)
	}
	out := status + "\n" + wrapUntrusted(originOf(info.URL), head+"\nTitle: "+showTitle(info.Title))
	if !info.Scripting {
		out += "\nJavaScript is off for this page (a browser setting the agent cannot change): script-driven content is missing."
	}
	out += consoleSummary(t.tab.Rec, since)
	return out + "\nUse browser_snapshot to read the page.", nil, nil
}

// mainDocEntry returns the newest top-level document request started at
// or after start (nil: none recorded).
func mainDocEntry(r *Recorder, start time.Time) *NetEntry {
	if start.IsZero() {
		return nil
	}
	start = start.Add(-5 * time.Millisecond)
	var found *NetEntry
	for _, e := range r.Network() {
		if e.Dest == "document" && !e.Start.Before(start) {
			found = e
		}
	}
	return found
}

// cleanNetError turns a fetch error ("netload: Get \"https://...\":
// x509: certificate has expired or is not yet valid: ...") into a short
// explanation for the agent.
func cleanNetError(msg string, blocked bool) string {
	l := strings.ToLower(msg)
	switch {
	case blocked:
		return "blocked by the browser's content blocker"
	case strings.Contains(l, "certificate has expired") || strings.Contains(l, "not yet valid"):
		return "TLS certificate error: the server's certificate has expired or is not yet valid"
	case strings.Contains(l, "unknown authority"):
		return "TLS certificate error: the certificate is signed by an unknown authority (self-signed or untrusted)"
	case strings.Contains(l, "certificate is valid for") || strings.Contains(l, "doesn't contain any ip san") || strings.Contains(l, "not valid for"):
		return "TLS certificate error: the certificate does not match the host name"
	case strings.Contains(l, "x509:") || strings.Contains(l, "certificate"):
		return "TLS certificate error"
	case strings.Contains(l, "tls:") || strings.Contains(l, "handshake"):
		return "TLS handshake failed (secure connection could not be established)"
	case strings.Contains(l, "no such host") || strings.Contains(l, "server misbehaving") || strings.Contains(l, "nxdomain"):
		return "DNS error: server not found (no such host)"
	case strings.Contains(l, "connection refused"):
		return "connection refused (nothing listens on that port)"
	case strings.Contains(l, "connection reset"):
		return "connection reset by the server"
	case strings.Contains(l, "deadline exceeded") || strings.Contains(l, "timeout") || strings.Contains(l, "timed out"):
		return "the connection timed out"
	case strings.Contains(l, "network is unreachable") || strings.Contains(l, "no route to host"):
		return "network unreachable"
	case strings.Contains(l, "err_internet_disconnected"):
		return "offline (offline emulation is on)"
	case strings.Contains(l, "too many redirects") || strings.Contains(l, "stopped after"):
		return "too many redirects"
	}
	// strip the Go plumbing: "netload: ", `Get "URL": `
	s := strings.TrimPrefix(msg, "netload: ")
	if i := strings.Index(s, "\": "); i >= 0 && i < 4200 {
		s = s[i+3:]
	}
	return oneLine(s, 200)
}

// consoleSummary reports new console errors logged after seq since.
func consoleSummary(r *Recorder, since int64) string {
	errs := r.Console(since, "error", 0)
	if len(errs) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n%d new console error(s) (browser_console for details):", len(errs))
	var lines []string
	for i, e := range errs {
		if i >= 3 {
			break
		}
		lines = append(lines, oneLine(e.Text, 200))
	}
	b.WriteString("\n" + wrapUntrusted("", strings.Join(lines, "\n")))
	return b.String()
}

func (c *Controller) tabsTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Action string `json:"action"`
		ID     string `json:"id"`
		URL    string `json:"url"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	switch a.Action {
	case "", "list":
	case "new":
		u := "about:blank"
		if a.URL != "" {
			var err error
			if u, err = c.checkNavURL(a.URL); err != nil {
				return "", nil, err
			}
		}
		start := time.Now()
		tab, err := c.cfg.Host.NewTab(ctx, u)
		if err != nil {
			return "", nil, err
		}
		t.st.mu.Lock()
		t.st.owned[tab.ID] = true
		t.st.tab = tab.ID
		t.st.mu.Unlock()
		tab.Rec.SetDriven(true)
		t.tab = tab
		if u != "about:blank" {
			s, _, err := c.afterNav(ctx, t, 20*time.Second, 0, start)
			if err != nil {
				return "", nil, err
			}
			return "Opened tab " + tab.ID + ". " + s, nil, nil
		}
		return "Opened tab " + tab.ID + " (about:blank); it is now the current tab.", nil, nil
	case "select", "close":
		id := a.ID
		if id == "" && a.Action == "close" {
			tab, err := c.currentTab(ctx, t, "")
			if err != nil {
				return "", nil, err
			}
			id = tab.ID
		}
		var found *Tab
		for _, tab := range c.visibleTabs(t) {
			if tab.ID == id {
				tab := tab
				found = &tab
			}
		}
		if found == nil {
			return "", nil, userErr("no tab %q (use browser_tabs list)", id)
		}
		if a.Action == "select" {
			if err := c.cfg.Host.SelectTab(id); err != nil {
				return "", nil, err
			}
			t.setTab(id)
		} else {
			if c.cfg.Mode == Attached && !t.st.ownsTab(id) {
				return "", nil, userErr("agents may only close tabs they opened")
			}
			if err := c.cfg.Host.CloseTab(id); err != nil {
				return "", nil, err
			}
			if c.blockedURL(found.URL) != "" {
				t.extra = append(t.extra, "Closed tab "+id+" (an internal page).")
			} else {
				t.extra = append(t.extra, "Closed tab "+id+": "+wrapUntrusted(originOf(found.URL), oneLine(found.Title, 100)+" "+oneLine(found.URL, 300)))
			}
			t.st.mu.Lock()
			if t.st.tab == id {
				t.st.tab = ""
			}
			delete(t.st.owned, id)
			t.st.mu.Unlock()
		}
	default:
		return "", nil, userErr("action must be list, new, select or close")
	}
	tabs := c.visibleTabs(t)
	t.st.mu.Lock()
	cur := t.st.tab
	t.st.mu.Unlock()
	var lines []string
	for _, tab := range tabs {
		mark := " "
		if tab.ID == cur || (cur == "" && tab.Active) {
			mark = "*"
		}
		title, u := tab.Title, tab.URL
		if c.blockedURL(u) != "" {
			title, u = "(internal page)", "(hidden)"
		}
		lines = append(lines, fmt.Sprintf("%s %s  %s  %s", mark, tab.ID, oneLine(title, 100), oneLine(u, 300)))
	}
	head := fmt.Sprintf("%d tab(s); * = current tab of this session.", len(tabs))
	if len(lines) == 0 {
		return head, nil, nil
	}
	return head + "\n" + wrapUntrusted("", strings.Join(lines, "\n")), nil, nil
}

func (c *Controller) waitTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Text        string  `json:"text"`
		TextGone    string  `json:"text_gone"`
		Selector    string  `json:"selector"`
		State       string  `json:"state"`
		NetworkIdle bool    `json:"network_idle"`
		Seconds     float64 `json:"seconds"`
		Timeout     float64 `json:"timeout"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	if a.Seconds > 0 && a.Text == "" && a.TextGone == "" && a.Selector == "" && !a.NetworkIdle {
		d := seconds(a.Seconds, 1, 30)
		select {
		case <-time.After(d):
		case <-ctx.Done():
			return "", nil, ctx.Err()
		case <-t.tab.Rec.DialogOpened():
			return "A dialog opened while waiting.", nil, nil
		}
		return fmt.Sprintf("Waited %s.", d), nil, nil
	}
	if a.Text == "" && a.TextGone == "" && a.Selector == "" && !a.NetworkIdle {
		return "", nil, userErr("give text, text_gone, selector, network_idle or seconds")
	}
	if a.State == "" {
		a.State = "attached"
	}
	timeout := seconds(a.Timeout, 10, 60)
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	start := time.Now()
	dlg := t.tab.Rec.DialogOpened()
	for {
		ok, why, err := c.waitCheck(ctx, t, a.Text, a.TextGone, a.Selector, a.State, a.NetworkIdle)
		if err != nil {
			return "", nil, err
		}
		if ok {
			return fmt.Sprintf("Condition met after %s: %s.", time.Since(start).Round(10*time.Millisecond), why), nil, nil
		}
		select {
		case <-ctx.Done():
			return "", nil, userErr("timed out after %s waiting (%s)", timeout, why)
		case <-dlg:
			return "A JavaScript dialog opened while waiting.", nil, nil
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// waitCheck evaluates the wait conditions once.
func (c *Controller) waitCheck(ctx context.Context, t *call, text, gone, sel, state string, netIdle bool) (bool, string, error) {
	if blocked := c.committedBlocked(ctx, t.tab); blocked != "" {
		return false, "", userErr("%s", blocked)
	}
	var reasons []string
	all := true
	if text != "" || gone != "" || sel != "" {
		var body string
		var matched, visible bool
		var selErr error
		err := do(ctx, t.tab.Page, func(d *engine.Doc) {
			if text != "" || gone != "" {
				d.AgentPDFText() // a PDF viewer's text layers (built in the background)
				body = d.AgentText(nil, 4<<20)
			}
			if sel != "" {
				var nodes []*dom.Node
				nodes, selErr = d.AgentQuery(sel, 50)
				matched = len(nodes) > 0
				for _, n := range nodes {
					if d.AgentElement(n).Visible {
						visible = true
						break
					}
				}
			}
		})
		if err != nil {
			if t.tab.Rec.Dialog() != nil {
				return false, "a dialog is open", nil
			}
			return false, "", err
		}
		if selErr != nil {
			return false, "", userErr("bad selector: %v", selErr)
		}
		norm := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
		nb := norm(body)
		if text != "" {
			ok := strings.Contains(nb, norm(text))
			all = all && ok
			reasons = append(reasons, fmt.Sprintf("text present=%v", ok))
		}
		if gone != "" {
			ok := !strings.Contains(nb, norm(gone))
			all = all && ok
			reasons = append(reasons, fmt.Sprintf("text gone=%v", ok))
		}
		if sel != "" {
			var ok bool
			switch state {
			case "visible":
				ok = visible
			case "hidden":
				ok = !visible
			case "detached":
				ok = !matched
			default:
				ok = matched
			}
			all = all && ok
			reasons = append(reasons, fmt.Sprintf("selector %s=%v", state, ok))
		}
	}
	if netIdle {
		n, last := t.tab.Rec.Pending()
		ok := n == 0 && time.Since(last) >= 500*time.Millisecond
		all = all && ok
		reasons = append(reasons, fmt.Sprintf("network idle=%v (%d pending)", ok, n))
	}
	return all, strings.Join(reasons, ", "), nil
}
