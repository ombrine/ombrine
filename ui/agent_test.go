package ui

import (
	"context"
	"image/png"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"browser/agent"
	"browser/engine"
	"browser/mcp"
	"browser/platform"
	"browser/profile"
)

// AI agent control tests: about:settings section, server lifecycle,
// approval and elevation prompts, the indicator bar and Stop, the Host
// implementation over the GUI tabs.

// agentShot saves the window image when BROWSERGO_AGENT_SHOTS names a
// directory (screenshots for reviews).
func agentShot(t *testing.T, h *tabsHarness, name string) {
	dir := os.Getenv("BROWSERGO_AGENT_SHOTS")
	if dir == "" {
		return
	}
	h.on(func() { h.b.dirtyCh = true })
	time.Sleep(250 * time.Millisecond) // the next frame is presented
	f, err := os.Create(filepath.Join(dir, name+".png"))
	if err != nil {
		t.Log(err)
		return
	}
	defer f.Close()
	_ = png.Encode(f, h.win.Image())
}

// shortAgentTimes makes prompts quick to test and restores the defaults.
func shortAgentTimes(t *testing.T, guard, timeout time.Duration) {
	g, to := agentPromptGuard, agentPromptTimeout
	agentPromptGuard, agentPromptTimeout = guard, timeout
	t.Cleanup(func() { agentPromptGuard, agentPromptTimeout = g, to })
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	return p
}

func agentPage(t *testing.T) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Agent ` + r.URL.Path + `</title><body style="background:#cde">page ` + r.URL.Path))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestAgentSettingsSection(t *testing.T) {
	prof := profile.OpenInMemory()
	defer prof.Close()
	h := startTabs(t, Config{Profile: prof}, false)
	h.agentApp()
	aa := lookupAgentApp(prof)
	if aa == nil {
		t.Fatal("no agent control registered for the profile")
	}
	c := &engine.SettingsContext{Profile: prof, Prefs: prof.Prefs()}
	html := string(renderAgentSettings(c))
	p := readAgentPrefs(prof.Prefs())
	if !validAgentToken(p.Token) {
		t.Fatalf("token not generated: %q", p.Token)
	}
	for _, want := range []string{"Allow AI agents to control this browser", p.Token, "claude mcp add --transport http ombrine http://127.0.0.1:9233/mcp", "Off.", "No agent is connected"} {
		if !strings.Contains(html, want) {
			t.Errorf("settings section lacks %q", want)
		}
	}
	if p.Enabled {
		t.Fatal("agent control must be off by default")
	}
	port := freePort(t)
	act := func(kv ...string) string {
		f := url.Values{}
		for i := 0; i+1 < len(kv); i += 2 {
			f.Set(kv[i], kv[i+1])
		}
		return agentSettingsAction(c, f)
	}
	if msg := act("op", "port", "port", "80"); !strings.Contains(msg, "must be a number") {
		t.Errorf("port 80 accepted: %q", msg)
	}
	act("op", "port", "port", strconv.Itoa(port))
	if msg := act("op", "toggle", "on", "on"); msg != "AI agent control is on." {
		t.Fatalf("enable: %q", msg)
	}
	if st := aa.status(); !strings.Contains(st.text, "Listening on 127.0.0.1:"+strconv.Itoa(port)) {
		t.Fatalf("status after enable: %+v", st)
	}
	// the endpoint answers (401 without token)
	resp, err := http.Post("http://127.0.0.1:"+strconv.Itoa(port)+"/mcp", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("POST without token: %d", resp.StatusCode)
	}
	old := readAgentPrefs(prof.Prefs()).Token
	act("op", "regen")
	if nt := readAgentPrefs(prof.Prefs()).Token; nt == old || !validAgentToken(nt) {
		t.Errorf("token not regenerated")
	}
	if msg := act("op", "uploads", "uploaddir", "relative/dir"); !strings.Contains(msg, "absolute") {
		t.Errorf("relative upload dir: %q", msg)
	}
	dir := t.TempDir()
	act("op", "uploads", "uploaddir", dir)
	if got := readAgentPrefs(prof.Prefs()).UploadDir; got != dir {
		t.Errorf("upload dir %q", got)
	}
	if msg := act("op", "toggle"); msg != "AI agent control is off." {
		t.Errorf("disable: %q", msg)
	}
	if st := aa.status(); st.text != "Off." {
		t.Errorf("status after disable: %+v", st)
	}
	// port in use: the error is shown on the section
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	busy := ln.Addr().(*net.TCPAddr).Port
	act("op", "port", "port", strconv.Itoa(busy))
	msg := act("op", "toggle", "on", "on")
	if !strings.Contains(msg, "already in use") {
		t.Errorf("busy port: %q", msg)
	}
	if html := string(renderAgentSettings(c)); !strings.Contains(html, "already in use") {
		t.Errorf("busy port error not on the page")
	}
	act("op", "toggle")
	// the section is part of about:settings
	var tb *tab
	h.on(func() { tb = h.b.cur(); h.b.userAction(tb).Navigate("about:settings") })
	h.waitFor("settings page", func() bool { return strings.HasPrefix(tb.url, "about:settings") && !tb.loading })
	found := false
	doc(t, tb, func(d *engine.Doc) { found = byID(d, "agent-control") != nil })
	if !found {
		t.Error("about:settings has no agent-control section")
	}
	if os.Getenv("BROWSERGO_AGENT_SHOTS") != "" {
		act("op", "port", "port", strconv.Itoa(port))
		act("op", "toggle", "on", "on")
		h.on(func() { h.b.userAction(tb).Navigate("about:blank") })
		time.Sleep(300 * time.Millisecond)
		h.on(func() { h.b.userAction(tb).Navigate("about:settings#agent-control") })
		time.Sleep(time.Second)
		agentShot(t, h, "agent-settings")
		act("op", "toggle")
	}
}

// startPrompt asks p in the background and returns the answer channel.
func startPrompt(aa *agentApp, p *agentPrompt) chan agentAnswer {
	ch := make(chan agentAnswer, 1)
	go func() { ch <- aa.ask(context.Background(), p) }()
	return ch
}

func waitAnswer(t *testing.T, ch chan agentAnswer) agentAnswer {
	t.Helper()
	select {
	case a := <-ch:
		return a
	case <-time.After(uiWait):
		t.Fatal("prompt not answered")
	}
	return agentAnswer{}
}

// agentApp returns the run's agent control (set up before the UI loop
// runs: read it on the UI goroutine).
func (h *tabsHarness) agentApp() *agentApp {
	var aa *agentApp
	h.on(func() { aa = h.b.ag.aa })
	if aa == nil {
		h.t.Fatal("no agent control")
	}
	return aa
}

func (h *tabsHarness) shownPrompt() *agentPrompt {
	h.t.Helper()
	var p *agentPrompt
	h.waitFor("agent prompt", func() bool { p = h.b.ag.prompt; return p != nil })
	return p
}

func (h *tabsHarness) clickCtrl(p *agentPrompt, i int) {
	h.t.Helper()
	var x, y int
	h.on(func() {
		r := h.b.promptLayout(p).ctrls[i]
		x, y = int((r.Min.X+r.W()/2)*h.b.scale), int((r.Min.Y+r.H()/2)*h.b.scale)
	})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
}

func TestAgentApprovalPrompt(t *testing.T) {
	shortAgentTimes(t, 300*time.Millisecond, time.Minute)
	h := startTabs(t, Config{}, false)
	aa := h.agentApp()

	// Allow with one elevated scope, by mouse
	p := newApprovePrompt("Claude\u202e Code\x1b[31m", "1.0", "127.0.0.1:5555", "")
	p.client = cleanAgentText(p.client, 60)
	if strings.ContainsAny(p.client, "\u202e\x1b") {
		t.Fatalf("label not cleaned: %q", p.client)
	}
	ch := startPrompt(aa, p)
	h.shownPrompt()
	agentShot(t, h, "agent-approval")
	// clicks during the input guard are ignored (handled on the UI
	// goroutine while the guard is held open: an injected click could be
	// handled after the guard ended on a loaded machine)
	h.on(func() {
		h.b.ag.prompt.shownAt = time.Now().Add(time.Hour)
		r := h.b.promptLayout(p).ctrls[p.allowIdx()]
		x, y := int((r.Min.X+r.W()/2)*h.b.scale), int((r.Min.Y+r.H()/2)*h.b.scale)
		h.b.handle(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
		h.b.handle(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
		h.b.handle(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	})
	time.Sleep(100 * time.Millisecond)
	select {
	case a := <-ch:
		t.Fatalf("answered during the input guard: %+v", a)
	default:
	}
	// the guard is over: Evaluate JavaScript, then Allow
	h.on(func() { h.b.ag.prompt.shownAt = time.Now().Add(-agentPromptGuard) })
	h.clickCtrl(p, 0)
	h.clickCtrl(p, p.allowIdx())
	a := waitAnswer(t, ch)
	if !a.allow || !a.scopes[agent.ScopeEval] || !a.scopes[agent.ScopeInspect] || !a.scopes[agent.ScopeInteract] || a.scopes[agent.ScopeAllTabs] {
		t.Fatalf("allow answer %+v", a)
	}
	h.waitFor("prompt gone", func() bool { return h.b.ag.prompt == nil })

	// Enter on the default focus (Deny) denies; Escape denies
	for _, k := range []string{"Enter", "Escape"} {
		p = newApprovePrompt("agent", "", "", "/tmp")
		ch = startPrompt(aa, p)
		h.shownPrompt()
		time.Sleep(agentPromptGuard + 50*time.Millisecond)
		h.key(k, "", 0)
		if a := waitAnswer(t, ch); a.allow {
			t.Fatalf("%s allowed", k)
		}
	}

	// keyboard: Tab to Allow, Enter
	p = newElevatePrompt("agent", agent.ScopeEval, "Evaluate JavaScript", "")
	ch = startPrompt(aa, p)
	h.shownPrompt()
	agentShot(t, h, "agent-elevation")
	time.Sleep(agentPromptGuard + 50*time.Millisecond)
	h.key("Tab", "", 0)
	h.key("Enter", "", 0)
	if a := waitAnswer(t, ch); !a.allow {
		t.Fatal("elevation not allowed by Tab, Enter")
	}

	// page input never reaches the page while a prompt is shown, and an
	// unanswered prompt is denied after the timeout
	agentPromptTimeout = 400 * time.Millisecond
	p = newApprovePrompt("slow", "", "", "")
	ch = startPrompt(aa, p)
	h.shownPrompt()
	if a := waitAnswer(t, ch); a.allow {
		t.Fatal("timeout allowed")
	}
	h.waitFor("prompt gone after timeout", func() bool { return h.b.ag.prompt == nil })

	// ctx cancellation (client gone) removes the prompt
	agentPromptTimeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	ch = make(chan agentAnswer, 1)
	go func() { ch <- aa.ask(ctx, newApprovePrompt("gone", "", "", "")) }()
	h.shownPrompt()
	cancel()
	if a := waitAnswer(t, ch); a.allow {
		t.Fatal("cancelled prompt allowed")
	}
	h.waitFor("prompt gone after cancel", func() bool { return h.b.ag.prompt == nil })
}

func TestAgentIndicatorAndStop(t *testing.T) {
	h := startTabs(t, Config{}, false)
	aa := h.agentApp()
	var ch0 int
	h.on(func() { ch0 = h.b.ch })
	ctl := agent.NewController(agent.ControllerConfig{Host: aa.host, Mode: agent.Attached, OnAudit: aa.onAudit})
	s := ctl.NewSession("http", "Test\u200f Agent", agent.Scopes{agent.ScopeInspect: true, agent.ScopeInteract: true})
	aa.addSession(s, cleanAgentText(s.Label, 60), "http")
	h.waitFor("bar shown", func() bool { return h.b.ag.v.live && h.b.ch == ch0+int(agentBarH*h.b.scale) })
	var text string
	h.on(func() { text = h.b.agentBarText() })
	if text != "This browser is controlled by an AI agent (Test Agent) · 0 actions" {
		t.Errorf("bar text %q", text)
	}
	// the page area shrank: the page's viewport is below the bar
	var pw, ph, winH int
	h.on(func() { pw, ph = h.b.pageSize(); winH = h.b.h })
	if ph != winH-ch0-int(agentBarH) || pw != 800 {
		t.Errorf("page size %dx%d with the bar (window h %d, chrome %d)", pw, ph, winH, ch0)
	}
	// an agent-owned tab
	srv := agentPage(t)
	tab, err := aa.host.NewTab(context.Background(), srv.URL+"/owned")
	if err != nil {
		t.Fatal(err)
	}
	if !tab.AgentOwned || tab.ID == "" || tab.Page == nil || tab.Rec == nil {
		t.Fatalf("NewTab: %+v", tab)
	}
	h.waitFor("owned tab loaded", func() bool { c := h.b.cur(); return c != nil && strings.HasPrefix(c.title, "Agent /owned") })
	time.Sleep(100 * time.Millisecond)
	agentShot(t, h, "agent-indicator")
	// the bar's buttons are in the chrome's accessibility tree
	var axStop, axAct bool
	h.on(func() {
		nodes, _ := h.b.buildChrome()
		for _, n := range nodes {
			axStop = axStop || n.ID == axAgentStop && n.Name == "Stop the AI agent"
			axAct = axAct || n.ID == axAgentActivity
		}
	})
	if !axStop || !axAct {
		t.Error("agent bar buttons missing from the accessibility tree")
	}
	// fullscreen hides the chrome, not the indicator
	h.on(func() { h.b.applyFullscreen(true) })
	h.waitFor("fullscreen pill", func() bool { return h.b.fullscreen && h.b.ag.pill })
	time.Sleep(100 * time.Millisecond)
	if c := h.win.Image().RGBAAt(20, 20); c.R != 106 || c.G != 27 || c.B != 154 {
		t.Errorf("fullscreen indicator pixel %v", c)
	}
	agentShot(t, h, "agent-fullscreen")
	h.on(func() { h.b.applyFullscreen(false) })
	h.waitFor("chrome back", func() bool { return h.b.ch == ch0+int(agentBarH*h.b.scale) })
	// Stop in the bar ends the session
	var x, y int
	h.on(func() {
		_, stop := h.b.agentBarButtons(h.b.painter(nil))
		x, y = int((stop.Min.X+stop.W()/2)*h.b.scale), int((stop.Min.Y+stop.H()/2)*h.b.scale)
	})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseDown, Button: platform.ButtonLeft, Buttons: platform.ButtonsLeft})
	h.win.Inject(platform.MouseEvent{X: x, Y: y, Kind: platform.MouseUp, Button: platform.ButtonLeft})
	select {
	case <-s.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("Stop did not end the session")
	}
	h.waitFor("bar hidden", func() bool { return !h.b.ag.v.live && h.b.ch == ch0 })
	if aa.ownedTab(h.b.cur()) {
		t.Error("owned marker shown without a live session")
	}
}

func TestAgentHostTabs(t *testing.T) {
	h := startTabs(t, Config{}, false)
	aa := h.agentApp()
	srv := agentPage(t)
	tabs := aa.host.Tabs()
	if len(tabs) != 1 || !tabs[0].Active || tabs[0].AgentOwned {
		t.Fatalf("initial tabs %+v", tabs)
	}
	first := tabs[0].ID
	if again := aa.host.Tabs(); again[0].ID != first {
		t.Fatal("tab ID not stable")
	}
	nt, err := aa.host.NewTab(context.Background(), srv.URL+"/a")
	if err != nil {
		t.Fatal(err)
	}
	h.waitFor("new tab loaded", func() bool { return len(h.b.tabs) == 2 && strings.HasPrefix(h.b.tabs[1].title, "Agent /a") })
	tabs = aa.host.Tabs()
	if len(tabs) != 2 || tabs[1].ID != nt.ID || !tabs[1].Active || tabs[0].Active || !tabs[1].AgentOwned {
		t.Fatalf("tabs after NewTab %+v", tabs)
	}
	if !strings.HasSuffix(tabs[1].URL, "/a") || tabs[1].Title != "Agent /a" {
		t.Errorf("tab info %q %q", tabs[1].URL, tabs[1].Title)
	}
	if err := aa.host.SelectTab(first); err != nil {
		t.Fatal(err)
	}
	h.waitFor("first tab active", func() bool { return h.b.active == 0 })
	if err := aa.host.SelectTab("t999"); err == nil {
		t.Error("unknown tab selected")
	}
	if err := aa.host.CloseTab(nt.ID); err != nil {
		t.Fatal(err)
	}
	h.waitFor("tab closed", func() bool { return len(h.b.tabs) == 1 })
	if err := aa.host.CloseTab(first); err == nil {
		t.Error("the last tab was closed")
	}
	if aa.host.SetViewport(first, 100, 100) == nil || aa.host.SetUserAgent(first, "x") == nil {
		t.Error("viewport/user agent changes must be refused in the GUI")
	}
	if aa.host.Profile() == nil {
		t.Error("no profile")
	}
}

// TestAgentHTTPEndToEnd drives the real HTTP server: approval prompt,
// tools, the bar, Stop, and a denied client.
func TestAgentHTTPEndToEnd(t *testing.T) {
	shortAgentTimes(t, 200*time.Millisecond, time.Minute)
	prof := profile.OpenInMemory()
	defer prof.Close()
	h := startTabs(t, Config{Profile: prof}, false)
	aa := h.agentApp()
	port := freePort(t)
	p := ensureAgentToken(prof.Prefs(), readAgentPrefs(prof.Prefs()))
	p.Enabled, p.Port = true, port
	if err := writeAgentPrefs(prof.Prefs(), p); err != nil {
		t.Fatal(err)
	}
	aa.applyPrefs(p)
	if st := aa.status(); st.err != "" {
		t.Fatal(st.err)
	}
	srv := agentPage(t)
	cl := mcp.NewHTTPClient(agentEndpoint(port), p.Token, mcp.Implementation{Name: "e2e-agent", Version: "0.1"})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// a wrong token never reaches the user
	bad := mcp.NewHTTPClient(agentEndpoint(port), strings.Repeat("0", 64), mcp.Implementation{Name: "bad", Version: "1"})
	if _, err := bad.ListTools(ctx); err == nil {
		t.Fatal("wrong token accepted")
	}
	type res struct {
		r   *mcp.CallToolResult
		err error
	}
	done := make(chan res, 1)
	go func() {
		r, err := cl.CallTool(ctx, "browser_tabs", map[string]any{"action": "new", "url": srv.URL + "/e2e"}, nil)
		done <- res{r, err}
	}()
	pr := h.shownPrompt()
	if pr.client != "e2e-agent" || pr.version != "0.1" || !strings.HasPrefix(pr.remote, "127.0.0.1:") {
		t.Errorf("prompt shows %q %q %q", pr.client, pr.version, pr.remote)
	}
	time.Sleep(agentPromptGuard + 50*time.Millisecond)
	h.key("Tab", "", 0) // Deny -> Allow
	h.key("Enter", "", 0)
	var r res
	select {
	case r = <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("tool call did not finish")
	}
	if r.err != nil || r.r.IsError {
		t.Fatalf("browser_tabs new: %v %+v", r.err, r.r)
	}
	h.waitFor("agent tab", func() bool {
		c := h.b.cur()
		return h.b.ag.v.live && c != nil && strings.HasPrefix(c.title, "Agent /e2e") && aa.ownedTab(c)
	})
	h.waitFor("action counted", func() bool { return h.b.ag.v.actions >= 1 })
	st := aa.status()
	if len(st.sessions) != 1 || st.sessions[0].label != "e2e-agent" || st.sessions[0].scopes != "inspect,interact" {
		t.Errorf("sessions %+v", st.sessions)
	}
	if a := aa.audit(10); len(a) == 0 || a[len(a)-1].Tool != "browser_tabs" {
		t.Errorf("audit %+v", a)
	}
	// an ungranted scope asks (elevation) and is refused with Escape
	go func() {
		r, err := cl.CallTool(ctx, "browser_evaluate", map[string]any{"expression": "1+1"}, nil)
		done <- res{r, err}
	}()
	pr = h.shownPrompt()
	if pr.kind != promptElevate || pr.scope != agent.ScopeEval {
		t.Errorf("elevation prompt %+v", pr)
	}
	time.Sleep(agentPromptGuard + 50*time.Millisecond)
	h.key("Escape", "", 0)
	r = <-done
	if r.err == nil && !r.r.IsError {
		t.Errorf("eval ran without the scope: %+v", r.r)
	}
	// Stop ends the session and revokes its grant: the client is refused
	// without a new prompt; reconnecting as a new client needs a new
	// approval (denied)
	aa.stopAll()
	h.waitFor("bar hidden", func() bool { return !h.b.ag.v.live })
	// the session's approval and its Stop are in the audit log
	var approved, stopped bool
	for _, e := range aa.audit(agentAuditKeep) {
		if e.Tool == "(session)" {
			approved = approved || e.Outcome == "approved by the user"
			stopped = stopped || e.Outcome == "stopped by the user"
		}
	}
	if !approved || !stopped {
		t.Errorf("session events in the audit log: approved %v, stopped %v", approved, stopped)
	}
	if _, err := cl.CallTool(ctx, "browser_tabs", map[string]any{"action": "list"}, nil); err == nil || !strings.Contains(err.Error(), "ended this agent session") {
		t.Errorf("call with a stopped grant: %v", err)
	}
	cl.SetGrant("")
	go func() {
		r, err := cl.CallTool(ctx, "browser_tabs", map[string]any{"action": "list"}, nil)
		done <- res{r, err}
	}()
	h.shownPrompt()
	time.Sleep(agentPromptGuard + 50*time.Millisecond)
	h.key("Escape", "", 0)
	r = <-done
	if r.err == nil {
		t.Errorf("call after Stop and Deny succeeded: %+v", r.r)
	}
	// disabling stops the server
	p.Enabled = false
	aa.applyPrefs(p)
	if _, err := http.Get("http://127.0.0.1:" + strconv.Itoa(port) + "/mcp"); err == nil {
		t.Error("server still listening after disable")
	}
}

// TestAgentHeadedStdio runs the headed stdio mode: indicator from the
// start, tools over the pipes, EOF on stdin quits the browser.
func TestAgentHeadedStdio(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	h := startTabs(t, Config{AgentStdio: &AgentStdioOptions{Scopes: agent.DefaultIsolatedScopes(), In: inR, Out: outW}}, false)
	h.waitFor("indicator", func() bool { return h.b.ag.v.live })
	cl := mcp.NewStdioClient(outR, inW, mcp.Implementation{Name: "stdio-agent", Version: "2"})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	srv := agentPage(t)
	r, err := cl.CallTool(ctx, "browser_navigate", map[string]any{"url": srv.URL + "/stdio"}, nil)
	if err != nil || r.IsError {
		t.Fatalf("navigate: %v %+v", err, r)
	}
	h.waitFor("navigated", func() bool { c := h.b.cur(); return c != nil && strings.HasPrefix(c.title, "Agent /stdio") })
	h.waitFor("actions", func() bool { return h.b.ag.v.label != "" && h.b.ag.v.actions >= 1 })
	inW.Close() // EOF: the browser quits
	select {
	case err := <-h.done:
		h.done <- err // for the harness's cleanup
	case <-time.After(15 * time.Second):
		t.Fatal("browser did not quit on stdin EOF")
	}
	outR.Close()
}

// TestAgentHeadedStdioStop: Stop ends agent control, the browser keeps
// running.
func TestAgentHeadedStdioStop(t *testing.T) {
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	defer inW.Close()
	defer outR.Close()
	h := startTabs(t, Config{AgentStdio: &AgentStdioOptions{In: inR, Out: outW}}, false)
	h.waitFor("indicator", func() bool { return h.b.ag.v.live })
	h.on(func() { h.b.agentBarAction("agentstop") })
	h.waitFor("indicator gone", func() bool { return !h.b.ag.v.live })
	time.Sleep(200 * time.Millisecond)
	select {
	case <-h.done:
		t.Fatal("Stop quit the browser")
	default:
	}
	if st := h.agentApp().status(); !strings.Contains(st.text, "ended") {
		t.Errorf("status %q", st.text)
	}
}

// TestAgentSettingsLive: the section's Live signature changes when an
// agent connects, so an open about:settings lists it without a reload,
// and the upload folder placeholder is a path of this OS.
func TestAgentSettingsLive(t *testing.T) {
	prof := profile.OpenInMemory()
	defer prof.Close()
	h := startTabs(t, Config{Profile: prof}, false)
	aa := h.agentApp()
	if lookupAgentApp(prof) != aa {
		t.Fatal("agent control not registered for the profile")
	}
	before := agentSettingsLive(prof)
	if agentSettingsLive(prof) != before {
		t.Fatal("signature not stable")
	}
	ctl := agent.NewController(agent.ControllerConfig{Host: aa.host, Mode: agent.Attached, OnAudit: aa.onAudit})
	s := ctl.NewSession("http", "live-agent", agent.Scopes{agent.ScopeInspect: true})
	aa.addSession(s, "live-agent", "http")
	if agentSettingsLive(prof) == before {
		t.Fatal("signature unchanged after an agent connected")
	}
	html := string(renderAgentSettings(&engine.SettingsContext{Profile: prof, Prefs: prof.Prefs()}))
	if !strings.Contains(html, "live-agent") || strings.Contains(html, "No agent is connected") {
		t.Error("connected agent not listed")
	}
	if !strings.Contains(html, `placeholder="`+uploadDirExample()+`"`) {
		t.Error("upload folder placeholder missing")
	}
	if runtime.GOOS == "windows" && !strings.HasPrefix(uploadDirExample(), `C:\`) {
		t.Errorf("windows placeholder %q", uploadDirExample())
	}
	s.Close()
}

// Disconnecting a session denies its prompts still open, not others'.
func TestAgentClosePromptsOfSession(t *testing.T) {
	aa := &agentApp{}
	a := &agentPrompt{kind: promptElevate, sess: "A", reply: make(chan agentAnswer, 1)}
	b := &agentPrompt{kind: promptElevate, sess: "B", reply: make(chan agentAnswer, 1)}
	aa.prompts = []*agentPrompt{a, b}
	aa.closePrompts(func(p *agentPrompt) bool { return p.sess == "A" })
	select {
	case ans := <-a.reply:
		if ans.allow {
			t.Error("closed prompt allowed")
		}
	default:
		t.Error("session A's prompt left open")
	}
	select {
	case <-b.reply:
		t.Error("session B's prompt answered")
	default:
	}
}
