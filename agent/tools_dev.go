package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/url"
	"runtime"
	"sort"
	"strings"
	"time"

	"browser/dom"
	"browser/engine"
	"browser/mcp"
	"browser/netload"
)

func (c *Controller) registerDevTools() {
	c.add(&toolDef{
		name: "browser_console", title: "Console messages and JS errors", scope: ScopeInspect, page: true, readOnly: true, dialogOK: true,
		desc:    "Console messages of the tab, with uncaught JavaScript errors and their stack traces. level: all (default), info, warn, error, or errors (uncaught exceptions only). `since` returns only messages after that sequence number; `clear` empties the log after reading.",
		schema:  schema(`"level": {"type": "string", "enum": ["all", "info", "warn", "error", "errors"]}, "since": {"type": "integer"}, "max": {"type": "integer", "description": "Newest N (default 100, max 1000)"}, "clear": {"type": "boolean"}`),
		handler: c.consoleTool,
	})
	c.add(&toolDef{
		name: "browser_network", title: "Network requests", scope: ScopeInspect, page: true, readOnly: true, dialogOK: true,
		desc:    "Requests the tab made (newest last): method, status, type, size, duration, URL. Filter with `filter` (URL substring), `type` (document, script, style, image, font, fetch, other) or `failed`. With `id`, details of one request: headers, timing, redirects, and with `body` the response body (text types, up to 256 KiB kept for the newest 100 requests).",
		schema:  schema(`"id": {"type": "integer"}, "filter": {"type": "string"}, "type": {"type": "string"}, "failed": {"type": "boolean"}, "max": {"type": "integer", "description": "Default 100, max 1000"}, "body": {"type": "boolean"}, "max_chars": {"type": "integer"}, "clear": {"type": "boolean"}`),
		handler: c.networkTool,
	})
	c.add(&toolDef{
		name: "browser_evaluate", title: "Evaluate JavaScript", scope: ScopeEval, page: true,
		desc:   "Run JavaScript in the page's main frame. Give an `expression` (e.g. `document.title`), or a `function` such as `(el) => el.getBoundingClientRect()` called with element `ref`. Promises are awaited (up to `timeout` seconds, default 10, max 60). The result is returned as JSON (cut at 256 KiB). Requires the eval permission.",
		schema: schema(`"expression": {"type": "string"}, "function": {"type": "string"}, ` + refProp + `, "timeout": {"type": "number"}`),
		redact: func(args json.RawMessage) string {
			var a struct{ Expression, Function, Ref string }
			_ = json.Unmarshal(args, &a)
			src := a.Expression
			if src == "" {
				src = a.Function
			}
			s := "src=" + oneLine(src, 200)
			if a.Ref != "" {
				s += " ref=" + oneLine(a.Ref, 20)
			}
			return s
		},
		handler: c.evalTool,
	})
	c.add(&toolDef{
		name: "browser_performance", title: "Performance", scope: ScopeInspect, page: true, readOnly: true, dialogOK: true,
		desc:    "Performance data. action=summary (default): navigation timing, frame time statistics, long tasks, memory. frames: recent rendering steps. long_tasks: event-loop tasks of 50 ms or more. cpu_profile: profile the whole browser engine for `seconds` (1-30, default 5; interact with the page meanwhile from another call) and return the top functions plus a pprof file resource.",
		schema:  schema(`"action": {"type": "string", "enum": ["summary", "frames", "long_tasks", "cpu_profile"]}, "seconds": {"type": "number"}`),
		handler: c.perfTool,
	})
	c.add(&toolDef{
		name: "browser_cookies", title: "Cookies", scope: ScopeStorage, page: true, dialogOK: true,
		desc:     "List cookies for the current page (or `url`); set or delete one (needs the storage.write permission). Set takes name, value and optional domain, path, secure, http_only, same_site (lax, strict, none), expires (Unix seconds; omitted = session cookie).",
		schema:   schema(`"action": {"type": "string", "enum": ["list", "set", "delete"]}, "url": {"type": "string"}, "name": {"type": "string"}, "value": {"type": "string"}, "domain": {"type": "string"}, "path": {"type": "string"}, "secure": {"type": "boolean"}, "http_only": {"type": "boolean"}, "same_site": {"type": "string", "enum": ["lax", "strict", "none"]}, "expires": {"type": "number"}`),
		scopeFor: writeScope, alsoScope: ScopeStorageWrite,
		handler: c.cookiesTool,
		redact: func(args json.RawMessage) string {
			var a struct{ Action, URL, Name, Value string }
			_ = json.Unmarshal(args, &a)
			return fmt.Sprintf("action=%s url=%s name=%s value=<%d bytes>", oneLine(a.Action, 10), oneLine(a.URL, 100), oneLine(a.Name, 60), len(a.Value))
		},
	})
	c.add(&toolDef{
		name: "browser_storage", title: "localStorage / sessionStorage", scope: ScopeStorage, page: true, dialogOK: true,
		desc:     "Read or change the current page origin's Web Storage. action get (all keys, or `key`), set, remove, clear; area local (default) or session. Changes need the storage.write permission.",
		schema:   schema(`"action": {"type": "string", "enum": ["get", "set", "remove", "clear"]}, "area": {"type": "string", "enum": ["local", "session"]}, "key": {"type": "string"}, "value": {"type": "string"}`),
		scopeFor: writeScope, alsoScope: ScopeStorageWrite,
		handler: c.storageTool,
	})
	c.add(&toolDef{
		name: "browser_emulate", title: "Emulation", scope: ScopeInteract, page: true,
		desc:    "Change the tab's environment: viewport `width`/`height` (CSS px; the headless browser only), `dpr` (device pixel ratio / zoom, 0.25-5), `color_scheme` (light, dark), `reduced_motion`, `offline` (requests fail), `user_agent` (headless only; reloads the tab).",
		schema:  schema(`"width": {"type": "integer"}, "height": {"type": "integer"}, "dpr": {"type": "number"}, "color_scheme": {"type": "string", "enum": ["light", "dark"]}, "reduced_motion": {"type": "boolean"}, "offline": {"type": "boolean"}, "user_agent": {"type": "string"}`),
		handler: c.emulateTool,
	})
}

// writeScope: list/get need storage, changes storage.write.
func writeScope(args json.RawMessage) Scope {
	var a struct{ Action string }
	_ = json.Unmarshal(args, &a)
	switch a.Action {
	case "", "list", "get":
		return ScopeStorage
	}
	return ScopeStorageWrite
}

func (c *Controller) consoleTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Level string `json:"level"`
		Since int64  `json:"since"`
		Max   int    `json:"max"`
		Clear bool   `json:"clear"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	if a.Max <= 0 {
		a.Max = 100
	}
	a.Max = min(a.Max, maxConsoleEntries)
	entries := t.tab.Rec.Console(a.Since, a.Level, a.Max)
	last := t.tab.Rec.LastSeq()
	if a.Clear {
		t.tab.Rec.ClearConsole()
	}
	head := fmt.Sprintf("%d console message(s) (newest sequence number %d; pass since=%d to get only newer ones)", len(entries), last, last)
	if len(entries) == 0 {
		return head + ".", nil, nil
	}
	var b strings.Builder
	nav := entries[0].Nav
	for _, e := range entries {
		if e.Nav != nav {
			b.WriteString("--- page navigated ---\n")
			nav = e.Nav
		}
		kind := e.Level
		if e.Error {
			kind = "uncaught error"
		}
		fmt.Fprintf(&b, "[%d] %s %s: %s\n", e.Seq, e.Time.Format("15:04:05.000"), kind, clipString(e.Text, 8192))
	}
	return head + ":\n" + wrapUntrusted("", b.String()), nil, nil
}

func (c *Controller) networkTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		ID       int64  `json:"id"`
		Filter   string `json:"filter"`
		Type     string `json:"type"`
		Failed   bool   `json:"failed"`
		Max      int    `json:"max"`
		Body     bool   `json:"body"`
		MaxChars int    `json:"max_chars"`
		Clear    bool   `json:"clear"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	if a.ID > 0 {
		return c.networkDetail(t, a.ID, a.Body, a.MaxChars)
	}
	if a.Max <= 0 {
		a.Max = 100
	}
	a.Max = min(a.Max, maxNetEntries)
	all := t.tab.Rec.Network()
	if a.Clear {
		t.tab.Rec.ClearNetwork()
	}
	var sel []*NetEntry
	for _, e := range all {
		if c.blockedURL(e.URL) != "" {
			continue
		}
		if a.Filter != "" && !strings.Contains(strings.ToLower(e.URL), strings.ToLower(a.Filter)) {
			continue
		}
		if a.Type != "" && e.Dest != a.Type {
			continue
		}
		if a.Failed && e.Err == "" && e.Status < 400 {
			continue
		}
		sel = append(sel, e)
	}
	total := len(sel)
	if len(sel) > a.Max {
		sel = sel[len(sel)-a.Max:]
	}
	head := fmt.Sprintf("%d request(s)", total)
	if total > len(sel) {
		head += fmt.Sprintf(", showing the newest %d", len(sel))
	}
	if len(sel) == 0 {
		return head + ". (Requests are recorded from the moment the tab is observed.)", nil, nil
	}
	var b strings.Builder
	b.WriteString("id method status type size time url\n")
	for _, e := range sel {
		status := "…"
		switch {
		case e.Err != "":
			status = "ERR(" + oneLine(e.Err, 60) + ")"
		case e.Done:
			status = fmt.Sprint(e.Status)
			if e.FromCache {
				status += "(cache)"
			}
		}
		dur := "pending"
		if e.Done {
			dur = e.Duration.Round(time.Millisecond).String()
		}
		fmt.Fprintf(&b, "#%d %s %s %s %s %s %s\n", e.ID, e.Method, status, e.Dest, sizeStr(e.Size), dur, oneLine(e.URL, 300))
	}
	return head + " (browser_network id=N for details):\n" + wrapUntrusted("", b.String()), nil, nil
}

func sizeStr(n int64) string {
	switch {
	case n >= 1<<20:
		return fmt.Sprintf("%.1fMB", float64(n)/(1<<20))
	case n >= 1<<10:
		return fmt.Sprintf("%.1fKB", float64(n)/(1<<10))
	}
	return fmt.Sprintf("%dB", n)
}

// sensitive headers are shown only to sessions holding the storage scope.
var sensitiveHeaders = map[string]bool{"Cookie": true, "Set-Cookie": true, "Authorization": true, "Proxy-Authorization": true}

func (c *Controller) networkDetail(t *call, id int64, body bool, maxChars int) (string, []mcp.Content, error) {
	e, data, ok := t.tab.Rec.NetEntry(id)
	if !ok {
		return "", nil, userErr("no request #%d (it may have been dropped: only the newest %d are kept)", id, maxNetEntries)
	}
	if blocked := c.blockedURL(e.URL); blocked != "" {
		return "", nil, userErr("%s", blocked)
	}
	t.st.mu.Lock()
	canSee := t.st.scopes[ScopeStorage]
	t.st.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "Request #%d\n%s %s\ntype: %s\n", e.ID, e.Method, e.URL, e.Dest)
	if e.Initiator != "" {
		fmt.Fprintf(&b, "initiator: %s\n", e.Initiator)
	}
	fmt.Fprintf(&b, "started: %s\n", e.Start.Format("15:04:05.000"))
	if e.Done {
		fmt.Fprintf(&b, "duration: %s\n", e.Duration.Round(time.Millisecond))
	} else {
		b.WriteString("state: pending\n")
	}
	if e.Err != "" {
		fmt.Fprintf(&b, "error: %s\n", e.Err)
	}
	if e.Status != 0 {
		fmt.Fprintf(&b, "status: %d %s\nprotocol: %s\nmime: %s\nbody size: %d bytes (as received when headers arrived)\nfrom cache: %v\n",
			e.Status, e.StatusText, e.Proto, e.MIME, e.Size, e.FromCache)
	}
	if len(e.Redirects) > 0 {
		b.WriteString("redirect chain:\n")
		for _, r := range e.Redirects {
			b.WriteString("  " + r + "\n")
		}
	}
	writeHeaders := func(title string, h http.Header) {
		if len(h) == 0 {
			return
		}
		b.WriteString(title + ":\n")
		keys := make([]string, 0, len(h))
		for k := range h {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			for _, v := range h[k] {
				if sensitiveHeaders[http.CanonicalHeaderKey(k)] && !canSee {
					v = "(hidden: needs the storage permission)"
				}
				fmt.Fprintf(&b, "  %s: %s\n", k, oneLine(v, 1000))
			}
		}
	}
	writeHeaders("request headers set by the page (the browser adds cookies, user agent and client hints)", e.ReqHeaders)
	writeHeaders("response headers", e.RespHeaders)
	if body {
		if maxChars <= 0 {
			maxChars = maxBodyBytes
		}
		maxChars = min(maxChars, maxBodyBytes)
		switch {
		case data == nil && e.Done:
			b.WriteString("body: not kept (binary type, larger than 256 KiB, or one of the older requests)\n")
		case data == nil:
			b.WriteString("body: not available yet\n")
		default:
			s := string(data)
			if len([]rune(s)) > maxChars {
				s = string([]rune(s)[:maxChars]) + "\n… (cut)"
			}
			if e.streaming { // netobs.go ObserveStream
				b.WriteString("body so far (still arriving):\n")
			} else {
				b.WriteString("body:\n")
			}
			b.WriteString(s + "\n")
		}
	}
	return "Network request details:\n" + wrapUntrusted(originOf(e.URL), b.String()), nil, nil
}

const maxEvalBytes = 256 << 10

func (c *Controller) evalTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Expression string  `json:"expression"`
		Function   string  `json:"function"`
		Ref        string  `json:"ref"`
		Timeout    float64 `json:"timeout"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	src := a.Expression
	if a.Function != "" {
		if src != "" {
			return "", nil, userErr("give either expression or function")
		}
		src = a.Function
	}
	if strings.TrimSpace(src) == "" {
		return "", nil, userErr("expression or function is required")
	}
	if len(src) > 1<<20 {
		return "", nil, userErr("source too long (max 1 MiB)")
	}
	var el *dom.Node
	var info engine.AgentInfo
	var rerr error
	err := do(ctx, t.tab.Page, func(d *engine.Doc) {
		info = d.AgentInfo()
		if a.Ref != "" {
			el, rerr = d.AgentResolve(a.Ref)
		}
	})
	if err != nil {
		return "", nil, err
	}
	if rerr != nil {
		return "", nil, userErr("%v", rerr)
	}
	if a.Ref != "" && a.Function == "" {
		return "", nil, userErr("with ref, give a function, e.g. \"(el) => el.textContent\"")
	}
	ectx, cancel := context.WithTimeout(ctx, seconds(a.Timeout, 10, 60))
	defer cancel()
	before := t.actionStart()
	res, err := t.tab.Page.AgentEval(ectx, src, el, maxEvalBytes)
	if err != nil {
		if ectx.Err() != nil && ctx.Err() == nil {
			return "", nil, userErr("evaluation timed out")
		}
		return "", nil, userErr("evaluation failed:\n%s", wrapUntrusted(originOf(info.URL), err.Error()))
	}
	out := "Result:\n" + wrapUntrusted(originOf(info.URL), res)
	out += consoleSummary(t.tab.Rec, before.seq)
	return out, nil, nil
}

func (c *Controller) perfTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Action  string  `json:"action"`
		Seconds float64 `json:"seconds"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	switch a.Action {
	case "", "summary":
		return c.perfSummary(ctx, t)
	case "frames":
		fr := t.tab.Rec.Frames()
		if len(fr) > 60 {
			fr = fr[len(fr)-60:]
		}
		var b strings.Builder
		fmt.Fprintf(&b, "%d recent rendering steps (style + layout + paint), newest last:\n", len(fr))
		for _, f := range fr {
			fmt.Fprintf(&b, "%s %s\n", f.Start.Format("15:04:05.000"), f.Dur.Round(10*time.Microsecond))
		}
		return b.String(), nil, nil
	case "long_tasks":
		lt := t.tab.Rec.LongTasks()
		var b strings.Builder
		fmt.Fprintf(&b, "%d event-loop task(s) of 50 ms or more, newest last:\n", len(lt))
		for _, x := range lt {
			fmt.Fprintf(&b, "%s %s (%s)\n", x.Start.Format("15:04:05.000"), x.Dur.Round(time.Millisecond), x.Name)
		}
		return b.String(), nil, nil
	case "cpu_profile":
		return c.cpuProfile(ctx, t, seconds(a.Seconds, 5, 30))
	}
	return "", nil, userErr("action must be summary, frames, long_tasks or cpu_profile")
}

func (c *Controller) perfSummary(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var nt map[string]float64
	var info engine.AgentInfo
	if err := do(ctx, t.tab.Page, func(d *engine.Doc) { nt, info = d.AgentNavTiming(), d.AgentInfo() }); err != nil {
		return "", nil, err
	}
	var b strings.Builder
	b.WriteString("Navigation timing (ms since navigation start):\n")
	keys := make([]string, 0, len(nt))
	for k := range nt {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return nt[keys[i]] < nt[keys[j]] })
	for _, k := range keys {
		fmt.Fprintf(&b, "  %s: %.1f\n", k, nt[k])
	}
	fr := t.tab.Rec.Frames()
	if len(fr) > 0 {
		ds := make([]time.Duration, len(fr))
		var sum time.Duration
		for i, f := range fr {
			ds[i] = f.Dur
			sum += f.Dur
		}
		sort.Slice(ds, func(i, j int) bool { return ds[i] < ds[j] })
		p := func(q float64) time.Duration { return ds[min(len(ds)-1, int(q*float64(len(ds))))] }
		fmt.Fprintf(&b, "Rendering steps (last %d): mean %s, median %s, p95 %s, max %s\n", len(ds),
			(sum / time.Duration(len(ds))).Round(10*time.Microsecond), p(0.5).Round(10*time.Microsecond), p(0.95).Round(10*time.Microsecond), ds[len(ds)-1].Round(10*time.Microsecond))
	} else {
		b.WriteString("Rendering steps: none recorded\n")
	}
	lt := t.tab.Rec.LongTasks()
	var worst time.Duration
	for _, x := range lt {
		worst = max(worst, x.Dur)
	}
	fmt.Fprintf(&b, "Long tasks (>= 50 ms): %d, longest %s\n", len(lt), worst.Round(time.Millisecond))
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	fmt.Fprintf(&b, "Browser process: heap in use %s, %d goroutines, %d GCs\n", sizeStr(int64(ms.HeapInuse)), runtime.NumGoroutine(), ms.NumGC)
	fmt.Fprintf(&b, "Document: %.0fx%.0f CSS px, viewport %.0fx%.0f at zoom %.2f, loading=%v\n", info.DocW, info.DocH, info.ViewW, info.ViewH, info.Zoom, info.Loading)
	return b.String(), nil, nil
}

func (c *Controller) cookiesTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Action   string  `json:"action"`
		URL      string  `json:"url"`
		Name     string  `json:"name"`
		Value    string  `json:"value"`
		Domain   string  `json:"domain"`
		Path     string  `json:"path"`
		Secure   bool    `json:"secure"`
		HTTPOnly bool    `json:"http_only"`
		SameSite string  `json:"same_site"`
		Expires  float64 `json:"expires"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	prof := c.cfg.Host.Profile()
	if prof == nil || prof.Cookies() == nil {
		return "", nil, userErr("this browser has no cookie store")
	}
	jar := prof.Cookies()
	target := a.URL
	if target == "" {
		target = t.tab.URL
	}
	u, err := url.Parse(target)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", nil, userErr("cookies need an http(s) page or url (got %q)", oneLine(target, 100))
	}
	switch a.Action {
	case "", "list":
		// the cookies the jar would send to u as a top-level page: domain
		// and path match, Secure only to secure URLs, partitioned cookies
		// of u's own partition only
		host := strings.ToLower(u.Hostname())
		secure := u.Scheme == "https" || netload.IsPotentiallyTrustworthy(u)
		part := netload.CookiePartitionKey(u)
		reqPath := u.EscapedPath()
		var lines []string
		for _, ck := range jar.All() {
			if !domainMatch(host, ck.Domain, ck.HostOnly) || !cookiePathMatch(reqPath, ck.Path) ||
				(ck.Secure && !secure) || (ck.Partition != "" && ck.Partition != part) {
				continue
			}
			attrs := []string{"path=" + ck.Path}
			if ck.Partition != "" {
				attrs = append(attrs, "partitioned")
			}
			if ck.HostOnly {
				attrs = append(attrs, "host-only")
			} else {
				attrs = append(attrs, "domain="+ck.Domain)
			}
			if ck.Secure {
				attrs = append(attrs, "secure")
			}
			if ck.HttpOnly {
				attrs = append(attrs, "httponly")
			}
			attrs = append(attrs, "samesite="+sameSiteName(ck.SameSite))
			if !ck.Expires.IsZero() {
				attrs = append(attrs, "expires="+ck.Expires.UTC().Format(time.RFC3339))
			} else {
				attrs = append(attrs, "session")
			}
			lines = append(lines, fmt.Sprintf("%s=%s; %s", oneLine(ck.Name, 200), oneLine(ck.Value, 1000), strings.Join(attrs, "; ")))
			if len(lines) >= 500 {
				lines = append(lines, "… (more cookies omitted)")
				break
			}
		}
		head := fmt.Sprintf("%d cookie(s) for %s", len(lines), u.Hostname())
		if len(lines) == 0 {
			return head + ".", nil, nil
		}
		return head + ":\n" + wrapUntrusted(u.Scheme+"://"+u.Host, strings.Join(lines, "\n")), nil, nil
	case "set", "delete":
		if a.Name == "" || len(a.Name) > 4096 || len(a.Value) > 4096 {
			return "", nil, userErr("name is required (cookie name and value at most 4096 bytes)")
		}
		ck := &http.Cookie{Name: a.Name, Value: a.Value, Path: a.Path, Domain: a.Domain, Secure: a.Secure, HttpOnly: a.HTTPOnly}
		switch a.SameSite {
		case "strict":
			ck.SameSite = http.SameSiteStrictMode
		case "none":
			ck.SameSite = http.SameSiteNoneMode
		case "lax", "":
			ck.SameSite = http.SameSiteLaxMode
		}
		if a.Expires > 0 {
			ck.Expires = time.Unix(int64(a.Expires), 0)
		}
		if a.Action == "delete" {
			ck.Value, ck.MaxAge, ck.Expires = "", -1, time.Unix(1, 0)
		}
		if ck.Path == "" {
			ck.Path = "/"
		}
		jar.SetCookiesFromResponse(u, []*http.Cookie{ck}, netload.CookieContext{})
		verb := "Set"
		if a.Action == "delete" {
			verb = "Deleted"
		}
		return fmt.Sprintf("%s cookie %q for %s.", verb, oneLine(a.Name, 100), u.Hostname()), nil, nil
	}
	return "", nil, userErr("action must be list, set or delete")
}

func domainMatch(host, domain string, hostOnly bool) bool {
	domain = strings.ToLower(strings.TrimPrefix(domain, "."))
	if host == domain {
		return true
	}
	return !hostOnly && net.ParseIP(host) == nil && strings.HasSuffix(host, "."+domain)
}

// cookiePathMatch is RFC 6265 5.1.4 path-match (as the jar applies it).
func cookiePathMatch(reqPath, cp string) bool {
	if reqPath == "" {
		reqPath = "/"
	}
	if reqPath == cp {
		return true
	}
	if strings.HasPrefix(reqPath, cp) {
		return strings.HasSuffix(cp, "/") || reqPath[len(cp)] == '/'
	}
	return false
}

func sameSiteName(s http.SameSite) string {
	switch s {
	case http.SameSiteStrictMode:
		return "strict"
	case http.SameSiteNoneMode:
		return "none"
	}
	return "lax"
}

func (c *Controller) storageTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Action string  `json:"action"`
		Area   string  `json:"area"`
		Key    string  `json:"key"`
		Value  *string `json:"value"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	session := a.Area == "session"
	areaName := "localStorage"
	if session {
		areaName = "sessionStorage"
	}
	var items [][2]string
	var info engine.AgentInfo
	var serr error
	err := do(ctx, t.tab.Page, func(d *engine.Doc) {
		info = d.AgentInfo()
		switch a.Action {
		case "", "get":
			items, serr = d.AgentStorage(session)
		case "set":
			if a.Key == "" || a.Value == nil {
				serr = userErr("set needs key and value")
				return
			}
			serr = d.AgentSetStorage(session, a.Key, a.Value)
		case "remove":
			if a.Key == "" {
				serr = userErr("remove needs key")
				return
			}
			serr = d.AgentSetStorage(session, a.Key, nil)
		case "clear":
			serr = d.AgentSetStorage(session, "", nil)
		default:
			serr = userErr("action must be get, set, remove or clear")
		}
	})
	if err != nil {
		return "", nil, err
	}
	if serr != nil {
		return "", nil, userErr("%v", serr)
	}
	origin := originOf(info.URL)
	switch a.Action {
	case "", "get":
		var b strings.Builder
		n := 0
		for _, kv := range items {
			if a.Key != "" && kv[0] != a.Key {
				continue
			}
			n++
			fmt.Fprintf(&b, "%q: %q\n", clipString(kv[0], 1024), clipString(kv[1], 16<<10))
			if b.Len() > defaultMaxChars {
				b.WriteString("… (cut)\n")
				break
			}
		}
		head := fmt.Sprintf("%s of %s: %d item(s)", areaName, origin, n)
		if n == 0 {
			return head + ".", nil, nil
		}
		return head + ":\n" + wrapUntrusted(origin, b.String()), nil, nil
	case "set":
		return fmt.Sprintf("Set %s[%q] on %s.", areaName, oneLine(a.Key, 100), origin), nil, nil
	case "remove":
		return fmt.Sprintf("Removed %s[%q] on %s.", areaName, oneLine(a.Key, 100), origin), nil, nil
	}
	return fmt.Sprintf("Cleared %s of %s.", areaName, origin), nil, nil
}

func (c *Controller) emulateTool(ctx context.Context, t *call) (string, []mcp.Content, error) {
	var a struct {
		Width         int     `json:"width"`
		Height        int     `json:"height"`
		DPR           float64 `json:"dpr"`
		ColorScheme   string  `json:"color_scheme"`
		ReducedMotion *bool   `json:"reduced_motion"`
		Offline       *bool   `json:"offline"`
		UserAgent     *string `json:"user_agent"`
	}
	if err := t.parse(&a); err != nil {
		return "", nil, err
	}
	var done []string
	p := t.tab.Page
	if a.Width > 0 || a.Height > 0 || a.DPR != 0 {
		info, err := pageInfo(ctx, t.tab)
		if err != nil {
			return "", nil, err
		}
		w, h := a.Width, a.Height
		if w <= 0 {
			w = int(info.ViewW)
		}
		if h <= 0 {
			h = int(info.ViewH)
		}
		if w < 100 || h < 100 || w > 8192 || h > 8192 {
			return "", nil, userErr("viewport must be between 100x100 and 8192x8192")
		}
		dpr := info.Zoom
		if a.DPR != 0 {
			if a.DPR < 0.25 || a.DPR > 5 {
				return "", nil, userErr("dpr must be between 0.25 and 5")
			}
			dpr = a.DPR
		}
		if dpr <= 0 {
			dpr = 1
		}
		// Cap total backing-store pixels (at most 32M pixels, ~128 MiB RGBA)
		// so a large viewport combined with a high DPR cannot exhaust memory.
		const maxEmulatePixels = 32_000_000
		if devW, devH := int64(math.Ceil(float64(w)*dpr)), int64(math.Ceil(float64(h)*dpr)); devW*devH > maxEmulatePixels {
			return "", nil, userErr("emulated backing buffer %dx%d (%dM pixels) exceeds limit", devW, devH, (devW*devH)/1_000_000)
		}
		if a.DPR != 0 {
			p.SetZoom(a.DPR)
			// the zoom is applied on the page's loop: wait for it so the
			// viewport below is sized with the new ratio
			for end := time.Now().Add(time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
				if i, err := pageInfo(ctx, t.tab); err != nil || math.Abs(i.Zoom-a.DPR) < 1e-6 {
					break
				}
			}
			done = append(done, fmt.Sprintf("dpr %.2f", a.DPR))
		}
		// keep the CSS viewport (a device pixel ratio change alone must
		// not shrink it); the GUI may refuse to resize its window
		if err := c.cfg.Host.SetViewport(t.tab.ID, w, h); err != nil {
			if a.Width > 0 || a.Height > 0 {
				return "", nil, err
			}
		} else {
			done = append(done, fmt.Sprintf("viewport %dx%d", w, h))
		}
	}
	switch a.ColorScheme {
	case "dark":
		p.SetPrefersDark(true)
		done = append(done, "prefers-color-scheme: dark")
	case "light":
		p.SetPrefersDark(false)
		done = append(done, "prefers-color-scheme: light")
	case "":
	default:
		return "", nil, userErr("color_scheme must be light or dark")
	}
	if a.ReducedMotion != nil {
		var mp engine.MediaPrefs
		_ = do(ctx, p, func(d *engine.Doc) { mp = d.MediaPrefs() })
		mp.ReducedMotion = *a.ReducedMotion
		p.SetMediaPrefs(mp)
		done = append(done, fmt.Sprintf("prefers-reduced-motion=%v", *a.ReducedMotion))
	}
	if a.Offline != nil {
		t.tab.Rec.SetOffline(*a.Offline)
		done = append(done, fmt.Sprintf("offline=%v (requests fail with ERR_BLOCKED_BY_CLIENT)", *a.Offline))
	}
	if a.UserAgent != nil {
		ua := strings.TrimSpace(*a.UserAgent)
		if len(ua) > 512 || strings.ContainsAny(ua, "\r\n") {
			return "", nil, userErr("invalid user agent")
		}
		if err := c.cfg.Host.SetUserAgent(t.tab.ID, ua); err != nil {
			return "", nil, err
		}
		done = append(done, "user agent changed (tab reloaded)")
	}
	if len(done) == 0 {
		return "", nil, userErr("nothing to change")
	}
	settle(ctx, t.tab, 2*time.Second)
	return "Emulation: " + strings.Join(done, ", ") + ".", nil, nil
}
