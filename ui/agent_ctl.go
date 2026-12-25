package ui

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/agent"
	"browser/engine"
	"browser/internal/i18n"
	"browser/mcp"
	"browser/netload"
	"browser/profile"
)

// AI agent control (MCP), attached mode: the run's MCP server over HTTP
// on 127.0.0.1 (enabled on about:settings, agent_prefs.go), the headed
// stdio mode (Config.AgentStdio), the agent sessions and their audit
// log, and the per-tab recorders. The approval and elevation prompts and
// the "controlled by an AI agent" bar are in agent_ui.go; the
// agent.Host implementation over the windows' tabs in agent_host.go.
//
// One agentApp per run (shared by its windows), created by the first
// window. Its methods are goroutine-safe; they never wait for a window's
// UI goroutine while holding mu.

// AgentStdioOptions configures the headed stdio mode (`browser -mcp
// -headed`): the browser window is driven by the MCP client on In/Out,
// shows the agent indicator from the start, and quits when In reaches
// EOF.
type AgentStdioOptions struct {
	Scopes    agent.Scopes // granted at start; others are asked for (elevation prompt)
	UploadDir string       // "" = uploads off
	AllowFile bool         // file: URLs allowed
	OutputDir string       // PDFs and CPU profiles also written here
	OnAudit   func(agent.AuditEntry)
	In        io.Reader
	Out       io.Writer
	// Version is the server version reported to clients ("" = default).
	Version string
}

var errAgentNoProfile = errors.New("no profile")

// Timeouts of the agent control.
var (
	agentPromptTimeout = 2 * time.Minute        // unanswered prompt = deny
	agentPromptGuard   = 1 * time.Second        // input ignored after a prompt appears
	agentUIWait        = 5 * time.Second        // Host calls waiting for a window
	agentMaxPrompts    = 4                      // shown + queued prompts
	agentAuditKeep     = 200                    // entries kept for about:settings
	agentShutdownWait  = 500 * time.Millisecond // HTTP server close at exit
)

type agentApp struct {
	a     *app
	prof  *profile.Profile
	stdio *AgentStdioOptions
	host  *uiHost

	mu       sync.Mutex
	prefs    agentPrefs // configuration the HTTP server runs with
	running  bool       // HTTP server listening
	srv      *http.Server
	ln       net.Listener
	ctl      *agent.Controller
	handler  *mcp.HTTPHandler
	addr     string
	err      string // last start error (shown on about:settings)
	sessions map[string]*agentSession
	actions  int // tool calls since the indicator appeared
	audits   []agent.AuditEntry
	prompts  []*agentPrompt // [0] is shown
	lastWin  *Browser       // window with the last user input
	closing  map[*Browser]bool
	tabs     map[*tab]*agentTab
	nextTab  int
	live     bool // sessions live (as applied to the recorders)
	done     bool // the run ended

	stdioOn     bool
	stdioUser   bool // the user stopped the stdio session (Stop)
	stdioCancel context.CancelFunc
	stdioSess   *mcp.Session
	stdioLabel  string
}

// agentSession is a live agent session.
type agentSession struct {
	s         *mcp.Session
	label     string // cleaned, self-reported
	transport string
	since     time.Time
}

// agentTab is the agent state of a tab: a stable ID and its recorder.
type agentTab struct {
	id    string
	rec   *agent.Recorder
	page  *engine.Page // the tab's current page
	owned bool         // opened by an agent
	att   *engine.Page // page the recorder is attached to (nil: none)
}

var agentReg struct {
	mu     sync.Mutex
	byApp  map[*app]*agentApp
	byProf map[*profile.Profile]*agentApp
}

// lookupAgentApp returns the agent control of the run whose regular
// profile is prof (nil: none, e.g. a private window's profile).
func lookupAgentApp(prof *profile.Profile) *agentApp {
	if prof == nil {
		return nil
	}
	agentReg.mu.Lock()
	defer agentReg.mu.Unlock()
	return agentReg.byProf[prof]
}

func agentAppFor(a *app) *agentApp {
	agentReg.mu.Lock()
	defer agentReg.mu.Unlock()
	if aa := agentReg.byApp[a]; aa != nil {
		return aa
	}
	if agentReg.byApp == nil {
		agentReg.byApp = map[*app]*agentApp{}
		agentReg.byProf = map[*profile.Profile]*agentApp{}
	}
	aa := &agentApp{a: a, prof: a.prof, sessions: map[string]*agentSession{}, closing: map[*Browser]bool{}, tabs: map[*tab]*agentTab{}}
	aa.host = &uiHost{aa: aa}
	agentReg.byApp[a] = aa
	if a.prof != nil {
		agentReg.byProf[a.prof] = aa
	}
	return aa
}

func (aa *agentApp) unregister() {
	agentReg.mu.Lock()
	defer agentReg.mu.Unlock()
	if agentReg.byApp[aa.a] == aa {
		delete(agentReg.byApp, aa.a)
	}
	if aa.prof != nil && agentReg.byProf[aa.prof] == aa {
		delete(agentReg.byProf, aa.prof)
	}
}

// ---------------------------------------------------------------------------
// Window hooks (browser.go, windows.go)

// agentWin is a window's agent state (Browser.ag, UI goroutine).
type agentWin struct {
	aa     *agentApp
	v      agentView    // state shown (agentSync)
	prompt *agentPrompt // prompt shown in this window
	hover  string       // bar button under the pointer
	press  string       // bar button pressed
	pill   bool         // compact fullscreen indicator painted last frame
}

// agentView is what a window shows of the agent state.
type agentView struct {
	live    bool
	label   string
	actions int
}

// initAgent attaches the window to the run's agent control; the first
// window starts it (headed stdio mode, or the HTTP server when enabled
// on about:settings). Called by run before the first tab opens.
func (b *Browser) initAgent() {
	if b.app == nil {
		return
	}
	aa := agentAppFor(b.app)
	b.ag.aa = aa
	if b.cfg.app == nil { // first window: wrap the regular run loader, never a private window's
		agentWrapLoader(b.app.loader)
		aa.start(b.cfg.AgentStdio)
	}
	b.agentSync()
}

// closeAgent detaches a closing window (run's exit path): its prompt is
// denied and its tabs' recorders detached. The first window, which
// returns from run last, stops the agent control.
func (b *Browser) closeAgent() {
	aa := b.ag.aa
	if aa == nil {
		return
	}
	aa.mu.Lock()
	aa.closing[b] = true
	if aa.lastWin == b {
		aa.lastWin = nil
	}
	var deny []*agentPrompt
	for _, p := range aa.prompts {
		if p.win == b {
			deny = append(deny, p)
		}
	}
	for _, t := range b.tabs {
		if at := aa.tabs[t]; at != nil {
			at.rec.Detach()
			delete(aa.tabs, t)
		}
	}
	aa.mu.Unlock()
	for _, p := range deny {
		aa.answer(p, agentAnswer{})
	}
}

// agentRunDone stops the agent control when the run ends (after every
// window closed).
func (b *Browser) agentRunDone() {
	aa := b.ag.aa
	if aa == nil {
		return
	}
	// the window is gone (windowDone): its closing mark would keep it,
	// its tabs and their pages alive for the rest of the run
	aa.mu.Lock()
	delete(aa.closing, b)
	aa.mu.Unlock()
	if b.cfg.app == nil {
		aa.shutdown()
	}
}

// agentConfigure instruments a tab's new page: the recorder's tracer
// (frame and long-task timings) while agent control is on. Pages created
// while it is off get none (no cost for users who never enable it).
func (b *Browser) agentConfigure(t *tab, cfg *engine.Config) {
	aa := b.ag.aa
	if aa == nil || b.isTabPrivate(t) || !aa.instrumented() {
		return
	}
	at := aa.tabFor(t)
	cfg.Tracer = at.rec.Tracer()
}

// agentPageCreated records a tab's new page (also after a discard) and
// attaches the recorder while an agent session is live.
func (b *Browser) agentPageCreated(t *tab, p *engine.Page) {
	aa := b.ag.aa
	if aa == nil || b.isTabPrivate(t) {
		return
	}
	aa.setPage(t, p)
}

// agentTabClosed forgets a closed tab.
func (b *Browser) agentTabClosed(t *tab) {
	if aa := b.ag.aa; aa != nil {
		aa.forgetTab(t)
	}
}

// agentWrapLoader installs the agent package's network observer on the
// run's loader (network inspection and offline emulation; the loader's
// Blocker, the content blocker, is left alone).
func agentWrapLoader(l *netload.Loader) {
	if l == nil || l.Observer != nil {
		return
	}
	agent.WrapLoader(l)
}

// ---------------------------------------------------------------------------
// Lifecycle

// start starts the agent control of the run: headed stdio, or the HTTP
// server when enabled in the profile.
func (aa *agentApp) start(stdio *AgentStdioOptions) {
	if stdio != nil {
		aa.startStdio(stdio)
		return
	}
	if aa.prof == nil {
		return
	}
	ps := aa.prof.Prefs()
	p := readAgentPrefs(ps)
	if p.Enabled {
		aa.applyPrefs(ensureAgentToken(ps, p))
	}
}

// instrumented reports whether new pages get a recorder tracer.
func (aa *agentApp) instrumented() bool {
	aa.mu.Lock()
	defer aa.mu.Unlock()
	return aa.stdio != nil || aa.prefs.Enabled
}

// applyPrefs (re)configures the HTTP server: started, stopped, or
// restarted when the port, token or upload folder changed (connected
// agents are then disconnected). Goroutine-safe; may block briefly.
func (aa *agentApp) applyPrefs(p agentPrefs) {
	aa.mu.Lock()
	if aa.done || aa.stdio != nil {
		aa.mu.Unlock()
		return
	}
	same := aa.prefs == p
	if same && (aa.running || !p.Enabled) {
		aa.mu.Unlock()
		return
	}
	aa.prefs, aa.err = p, ""
	aa.mu.Unlock()
	aa.stopHTTP()
	if p.Enabled {
		aa.startHTTP(p)
	}
	aa.liveChanged()
}

func (aa *agentApp) startHTTP(p agentPrefs) {
	ln, err := mcp.ListenLoopback(p.port())
	if err != nil {
		msg := i18n.T("agent_ctl.start_failed", "Could not start the MCP server on port {port}: {error}", "port", strconv.Itoa(p.port()), "error", err.Error())
		if isAddrInUse(err) {
			msg = i18n.T("agent_ctl.port_in_use", "Port {port} is already in use. Choose another port.", "port", strconv.Itoa(p.port()))
		}
		aa.mu.Lock()
		aa.err, aa.running = msg, false
		aa.mu.Unlock()
		return
	}
	ctl := agent.NewController(agent.ControllerConfig{
		Host: aa.host, Mode: agent.Attached, UploadDir: p.UploadDir,
		Elevate: aa.elevate, OnAudit: aa.onAudit,
	})
	h := ctl.Server().NewHTTPHandler(mcp.HTTPOptions{
		Token: p.Token,
		Approve: func(ctx context.Context, ci mcp.ClientInfo) (*mcp.Session, error) {
			return aa.approve(ctx, ctl, p, ci)
		},
	})
	srv := &http.Server{
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       60 * time.Second, // request bodies; responses may stream (SSE): no WriteTimeout
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    64 << 10,
	}
	aa.mu.Lock()
	aa.srv, aa.ln, aa.ctl, aa.handler, aa.running, aa.err = srv, ln, ctl, h, true, ""
	aa.addr = ln.Addr().String()
	aa.mu.Unlock()
	go func() { _ = srv.Serve(ln) }()
}

// stopHTTP closes the HTTP server and ends its sessions.
func (aa *agentApp) stopHTTP() {
	aa.mu.Lock()
	srv, h, ln := aa.srv, aa.handler, aa.ln
	aa.srv, aa.ln, aa.handler, aa.ctl, aa.running, aa.addr = nil, nil, nil, nil, false, ""
	var ended []*mcp.Session
	for id, s := range aa.sessions {
		if s.transport == "http" {
			ended = append(ended, s.s)
			delete(aa.sessions, id)
		}
	}
	var deny []*agentPrompt
	deny = append(deny, aa.prompts...)
	aa.mu.Unlock()
	for _, p := range deny {
		if p.transport == "http" {
			aa.answer(p, agentAnswer{})
		}
	}
	if h != nil {
		h.CloseAll()
	}
	for _, s := range ended {
		s.Close()
	}
	if srv != nil {
		ctx, cancel := context.WithTimeout(context.Background(), agentShutdownWait)
		_ = srv.Shutdown(ctx)
		cancel()
		_ = srv.Close() // SSE streams still open
	}
	if ln != nil {
		_ = ln.Close() // Serve may not have taken it over yet
	}
}

// startStdio serves the MCP client on opts.In/Out (headed stdio mode).
func (aa *agentApp) startStdio(opts *AgentStdioOptions) {
	in, out := opts.In, opts.Out
	if in == nil || out == nil {
		return
	}
	ctl := agent.NewController(agent.ControllerConfig{
		Host: aa.host, Mode: agent.Isolated, UploadDir: opts.UploadDir, AllowFile: opts.AllowFile,
		OutputDir: opts.OutputDir, Elevate: aa.elevate, Version: opts.Version,
		OnAudit: func(e agent.AuditEntry) {
			if opts.OnAudit != nil {
				opts.OnAudit(e)
			}
			aa.onAudit(e)
		},
	})
	scopes := opts.Scopes
	if scopes == nil {
		scopes = agent.DefaultIsolatedScopes()
	}
	sess := ctl.NewSession("stdio", "stdio client", scopes) // i18n:ignore: session label (audit log)
	ctx, cancel := context.WithCancel(context.Background())
	aa.mu.Lock()
	aa.stdio = opts
	aa.ctl = ctl
	aa.stdioOn, aa.stdioCancel, aa.stdioSess = true, cancel, sess
	aa.stdioLabel = "stdio client" // i18n:ignore
	aa.mu.Unlock()
	aa.liveChanged()
	go func() {
		_ = ctl.Server().ServeStdio(ctx, in, out, sess)
		aa.mu.Lock()
		user := aa.stdioUser || aa.done
		aa.stdioOn, aa.stdioCancel = false, nil
		aa.mu.Unlock()
		cancel()
		aa.liveChanged()
		if !user {
			aa.a.quitAll() // EOF on stdin: the agent is gone, the browser quits
		}
	}()
}

// stopStdio ends the stdio session (Stop); the browser keeps running.
func (aa *agentApp) stopStdio() {
	aa.mu.Lock()
	cancel, sess := aa.stdioCancel, aa.stdioSess
	on, label := aa.stdioOn, aa.stdioLabel
	if aa.stdioOn {
		aa.stdioUser = true
	}
	aa.mu.Unlock()
	if on {
		aa.closePrompts(func(p *agentPrompt) bool { return p.transport == "stdio" })
		if sess != nil && !aa.isDone() {
			aa.sessionEvent(sess.ID, label, "", "stopped by the user") // i18n:ignore: audit log outcome
		}
	}
	if sess != nil {
		sess.Close()
	}
	if cancel != nil {
		cancel()
	}
}

// shutdown stops everything at the end of the run.
func (aa *agentApp) shutdown() {
	aa.mu.Lock()
	if aa.done {
		aa.mu.Unlock()
		return
	}
	aa.done = true
	prompts := append([]*agentPrompt(nil), aa.prompts...)
	aa.mu.Unlock()
	for _, p := range prompts {
		aa.answer(p, agentAnswer{})
	}
	aa.stopStdio()
	aa.stopHTTP()
	aa.mu.Lock()
	for _, s := range aa.sessions {
		s.s.Close()
	}
	aa.sessions = map[string]*agentSession{}
	for t, at := range aa.tabs {
		at.rec.Detach()
		delete(aa.tabs, t)
	}
	aa.mu.Unlock()
	aa.unregister()
}

// stopAll ends every agent session (the bar's Stop button, "Disconnect
// all"). The HTTP server keeps listening for new (approved) sessions.
func (aa *agentApp) stopAll() {
	aa.mu.Lock()
	h := aa.handler
	var ss []*mcp.Session
	for id, s := range aa.sessions {
		ss = append(ss, s.s)
		delete(aa.sessions, id)
	}
	aa.mu.Unlock()
	// the prompts still open go too: an approval or a permission the
	// user answers after Stop must not start or widen anything
	aa.closePrompts(func(*agentPrompt) bool { return true })
	if h != nil {
		h.CloseAll()
	}
	for _, s := range ss {
		aa.sessionEvent(s.ID, s.Label, "", "stopped by the user") // i18n:ignore: audit log outcome
		s.Close()
	}
	aa.stopStdio()
	aa.liveChanged()
}

// isDone reports whether the run ended (shutdown).
func (aa *agentApp) isDone() bool {
	aa.mu.Lock()
	defer aa.mu.Unlock()
	return aa.done
}

// closePrompts denies the open (shown or queued) prompts match selects.
func (aa *agentApp) closePrompts(match func(*agentPrompt) bool) {
	aa.mu.Lock()
	var deny []*agentPrompt
	for _, p := range aa.prompts {
		if match(p) {
			deny = append(deny, p)
		}
	}
	aa.mu.Unlock()
	for _, p := range deny {
		aa.answer(p, agentAnswer{}) // ask removes it and shows the next one
	}
}

// sessionEvent writes a session's lifecycle event (approved, denied,
// stopped) to the audit log next to its tool calls, like the
// controller's own entries (agent.AuditEntry; the stdio mode's log
// too).
func (aa *agentApp) sessionEvent(id, client, scopes, outcome string) {
	if len(id) > 8 {
		id = id[:8] // the controller's short session id
	}
	if id == "" {
		id = "-"
	}
	e := agent.AuditEntry{Time: time.Now(), Session: id, Client: cleanAgentText(client, 60), Tool: "(session)", Args: scopes, Outcome: outcome}
	aa.mu.Lock()
	stdio := aa.stdio
	aa.mu.Unlock()
	if stdio != nil && stdio.OnAudit != nil {
		stdio.OnAudit(e)
	}
	aa.recordAudit(e, false)
}

// disconnect ends one session (about:settings).
func (aa *agentApp) disconnect(id string) bool {
	aa.mu.Lock()
	s := aa.sessions[id]
	h := aa.handler
	delete(aa.sessions, id)
	stdio := aa.stdioOn && aa.stdioSess != nil && aa.stdioSess.ID == id
	aa.mu.Unlock()
	if stdio {
		aa.stopStdio()
		return true
	}
	if s == nil {
		return false
	}
	aa.closePrompts(func(p *agentPrompt) bool { return p.sess == id })
	aa.sessionEvent(id, s.label, "", "disconnected by the user") // i18n:ignore: audit log outcome
	if h != nil && s.transport == "http" {
		h.Close(id)
	}
	s.s.Close()
	aa.liveChanged()
	return true
}

// ---------------------------------------------------------------------------
// Sessions

// approve asks the user to allow a new HTTP client (mcp HTTPOptions.Approve).
func (aa *agentApp) approve(ctx context.Context, ctl *agent.Controller, p agentPrefs, ci mcp.ClientInfo) (*mcp.Session, error) {
	label := cleanAgentText(ci.Client.Name, 60)
	if label == "" {
		label = "unnamed agent" // i18n:ignore: session label (audit log)
	}
	pr := newApprovePrompt(label, cleanAgentText(ci.Client.Version, 30), cleanAgentText(ci.RemoteAddr, 60), p.UploadDir)
	ans := aa.ask(ctx, pr)
	if !ans.allow {
		aa.sessionEvent("", label, "", "connection not approved by the user") // i18n:ignore: audit log outcome
		return nil, errors.New("not approved by the user")
	}
	aa.mu.Lock()
	cur := aa.ctl
	aa.mu.Unlock()
	if cur != ctl { // the server was restarted meanwhile
		return nil, errors.New("the browser's agent server was restarted")
	}
	s := ctl.NewSession("http", label, ans.scopes)
	aa.addSession(s, label, "http")
	aa.sessionEvent(s.ID, label, agent.SessionScopes(s).String(), "approved by the user") // i18n:ignore: audit log outcome
	return s, nil
}

// elevate asks the user for an ungranted scope (ControllerConfig.Elevate).
func (aa *agentApp) elevate(ctx context.Context, s *mcp.Session, scope agent.Scope, why string) bool {
	label := i18n.T("agent_ctl.an_agent", "An AI agent")
	transport := "stdio"
	if s != nil {
		if l := cleanAgentText(s.Label, 60); l != "" {
			label = l
		}
		transport = s.Transport
	}
	aa.mu.Lock()
	dir := aa.prefs.UploadDir
	if aa.stdio != nil {
		dir = aa.stdio.UploadDir
	}
	aa.mu.Unlock()
	pr := newElevatePrompt(label, scope, cleanAgentText(why, 200), dir)
	pr.transport = transport
	if s != nil {
		pr.sess = s.ID
	}
	return aa.ask(ctx, pr).allow
}

func (aa *agentApp) addSession(s *mcp.Session, label, transport string) {
	aa.mu.Lock()
	aa.sessions[s.ID] = &agentSession{s: s, label: label, transport: transport, since: time.Now()}
	aa.mu.Unlock()
	aa.liveChanged()
	go func() {
		<-s.Done()
		aa.mu.Lock()
		if cur := aa.sessions[s.ID]; cur != nil && cur.s == s {
			delete(aa.sessions, s.ID)
		}
		aa.mu.Unlock()
		aa.liveChanged()
	}()
}

// onAudit records an audit entry (ControllerConfig.OnAudit).
func (aa *agentApp) onAudit(e agent.AuditEntry) { aa.recordAudit(e, true) }

// recordAudit keeps e for about:settings; action: a tool call (counted
// by the agent bar), not a session event.
func (aa *agentApp) recordAudit(e agent.AuditEntry, action bool) {
	aa.mu.Lock()
	if len(aa.audits) >= agentAuditKeep {
		aa.audits = append(aa.audits[:0], aa.audits[len(aa.audits)-agentAuditKeep/2:]...)
	}
	aa.audits = append(aa.audits, e)
	if aa.live && action {
		aa.actions++
	}
	if aa.stdioOn && e.Client != "" {
		if l := cleanAgentText(e.Client, 60); l != "" {
			aa.stdioLabel = l
		}
	}
	aa.mu.Unlock()
	aa.refreshWindows(false)
}

// audit returns the newest n audit entries (oldest first).
func (aa *agentApp) audit(n int) []agent.AuditEntry {
	aa.mu.Lock()
	defer aa.mu.Unlock()
	all := aa.audits
	if len(all) > n {
		all = all[len(all)-n:]
	}
	return append([]agent.AuditEntry(nil), all...)
}

type agentSessionInfo struct {
	id, label, transport, scopes string
	since                        time.Time
}

type agentStatus struct {
	text, err      string
	stdio, stdioOn bool
	sessions       []agentSessionInfo
}

// status describes the agent control for about:settings.
func (aa *agentApp) status() agentStatus {
	aa.mu.Lock()
	defer aa.mu.Unlock()
	st := agentStatus{err: aa.err, stdio: aa.stdio != nil, stdioOn: aa.stdioOn}
	switch {
	case aa.stdio != nil:
		st.text = i18n.T("agent_ctl.status_stdio", "Controlled over stdio.")
		if !aa.stdioOn {
			st.text = i18n.T("agent_ctl.status_stdio_ended", "The stdio agent session ended.")
		}
	case aa.running:
		st.text = i18n.T("agent_ctl.status_listening", "Listening on {addr}.", "addr", aa.addr)
	case aa.prefs.Enabled && aa.err != "":
		st.text = i18n.T("agent_ctl.status_not_running", "Not running.")
	default:
		st.text = i18n.T("agent_ctl.status_off", "Off.")
	}
	for id, s := range aa.sessions {
		st.sessions = append(st.sessions, agentSessionInfo{id: id, label: s.label, transport: s.transport,
			scopes: agent.SessionScopes(s.s).String(), since: s.since})
	}
	if aa.stdioOn && aa.stdioSess != nil {
		st.sessions = append(st.sessions, agentSessionInfo{id: aa.stdioSess.ID, label: aa.stdioLabel, transport: "stdio",
			scopes: agent.SessionScopes(aa.stdioSess).String(), since: aa.stdioSess.Created})
	}
	sort.Slice(st.sessions, func(i, j int) bool { return st.sessions[i].since.Before(st.sessions[j].since) })
	return st
}

// liveLocked reports whether an agent session is live (aa.mu held).
func (aa *agentApp) liveLocked() bool { return len(aa.sessions) > 0 || aa.stdioOn }

// liveChanged applies a change of the live sessions: recorders are
// attached to every tab while a session is live (detached otherwise),
// and the windows update their indicator.
func (aa *agentApp) liveChanged() {
	aa.mu.Lock()
	live := aa.liveLocked() && !aa.done
	if live != aa.live {
		aa.live = live
		if live {
			aa.actions = 0
		}
		for _, at := range aa.tabs {
			aa.attachLocked(at)
		}
	}
	aa.mu.Unlock()
	aa.refreshWindows(true)
}

// attachLocked attaches or detaches at's recorder per aa.live.
func (aa *agentApp) attachLocked(at *agentTab) {
	switch {
	case aa.live && at.page != nil && at.att != at.page:
		if at.att != nil {
			at.rec.Detach()
		}
		at.rec.Attach(at.page)
		at.att = at.page
		if at.owned {
			at.rec.SetDriven(true)
		}
	case !aa.live && at.att != nil:
		if !inspectKeeps(at.rec) { // the console (inspect.go) keeps observing
			at.rec.Detach()
		}
		at.rec.SetDriven(false)
		at.att = nil
	}
}

// view is the state window b shows.
func (aa *agentApp) view(b *Browser) (agentView, *agentPrompt) {
	aa.mu.Lock()
	defer aa.mu.Unlock()
	v := agentView{live: aa.live, actions: aa.actions}
	if v.live {
		var labels []string
		seen := map[string]bool{}
		ids := make([]string, 0, len(aa.sessions))
		for id := range aa.sessions {
			ids = append(ids, id)
		}
		sort.Slice(ids, func(i, j int) bool { return aa.sessions[ids[i]].since.Before(aa.sessions[ids[j]].since) })
		if aa.stdioOn {
			labels = append(labels, aa.stdioLabel)
			seen[aa.stdioLabel] = true
		}
		for _, id := range ids {
			if l := aa.sessions[id].label; !seen[l] {
				seen[l] = true
				labels = append(labels, l)
			}
		}
		switch len(labels) {
		case 0:
		case 1:
			v.label = labels[0]
		default:
			v.label = i18n.T("agent_ctl.label_more", "{agent} and {n, plural, one {# more} other {# more}}", "agent", labels[0], "n", len(labels)-1)
		}
	}
	var p *agentPrompt
	if len(aa.prompts) > 0 && aa.prompts[0].win == b {
		p = aa.prompts[0]
	}
	return v, p
}

// refreshWindows makes every window pick up the agent state; relayout
// when the live state may have changed (the bar changes the page size).
func (aa *agentApp) refreshWindows(relayout bool) {
	for _, w := range aa.a.windows() {
		w := w
		if relayout {
			w.postUser(w.agentSync)
		} else {
			w.post(w.agentSync)
		}
	}
}

// ---------------------------------------------------------------------------
// Tabs

// tabFor returns t's agent state, creating it (with a stable ID).
func (aa *agentApp) tabFor(t *tab) *agentTab {
	aa.mu.Lock()
	defer aa.mu.Unlock()
	return aa.tabForLocked(t)
}

func (aa *agentApp) tabForLocked(t *tab) *agentTab {
	if at := aa.tabs[t]; at != nil {
		return at
	}
	aa.nextTab++
	at := &agentTab{id: "t" + strconv.Itoa(aa.nextTab), rec: tabRecorder(t)} // shared with the console (inspect.go)
	aa.tabs[t] = at
	return at
}

// setPage records t's current page (UI goroutine of its window).
func (aa *agentApp) setPage(t *tab, p *engine.Page) {
	aa.mu.Lock()
	defer aa.mu.Unlock()
	at := aa.tabs[t]
	if at == nil {
		if !aa.live {
			return // created lazily (Host.Tabs, agentConfigure)
		}
		at = aa.tabForLocked(t)
	}
	at.page = p
	aa.attachLocked(at)
}

func (aa *agentApp) forgetTab(t *tab) {
	aa.mu.Lock()
	at := aa.tabs[t]
	delete(aa.tabs, t)
	aa.mu.Unlock()
	if at != nil {
		at.rec.Detach()
	}
}

// ownedTab reports whether an agent opened t (tab strip marker).
func (aa *agentApp) ownedTab(t *tab) bool {
	aa.mu.Lock()
	defer aa.mu.Unlock()
	at := aa.tabs[t]
	return at != nil && at.owned && aa.live
}

// noteInput records the window the user last used (prompts go there).
func (aa *agentApp) noteInput(b *Browser) {
	aa.mu.Lock()
	if !aa.closing[b] {
		aa.lastWin = b
	}
	aa.mu.Unlock()
}

// ---------------------------------------------------------------------------
// helpers

func isAddrInUse(err error) bool {
	var oe *net.OpError
	if errors.As(err, &oe) {
		return strings.Contains(strings.ToLower(oe.Err.Error()), "in use") ||
			strings.Contains(strings.ToLower(oe.Err.Error()), "only one usage")
	}
	return strings.Contains(strings.ToLower(err.Error()), "address already in use")
}
