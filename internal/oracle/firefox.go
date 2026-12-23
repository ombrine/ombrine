//go:build linux

package oracle

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec" // allowed here only: see the package doc
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// FindFirefox returns the Firefox executable: $FIREFOX, /bin/firefox, or
// firefox / firefox-esr on $PATH. "" if none.
func FindFirefox() string {
	if c := os.Getenv("FIREFOX"); c != "" {
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
		return ""
	}
	if st, err := os.Stat("/bin/firefox"); err == nil && !st.IsDir() {
		return "/bin/firefox"
	}
	for _, n := range []string{"firefox", "firefox-esr"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

// firefoxPrefs normalize Firefox to the oracle's environment: overlay
// scrollbars (no layout gutter), DPR 1, light colour scheme, no smooth
// scrolling, no motion preference, and nothing that talks to the network
// or opens first-run pages. Fonts are left alone (cases pin DejaVu).
var firefoxPrefs = map[string]any{
	"ui.useOverlayScrollbars":                                    1,
	"widget.gtk.overlay-scrollbars.enabled":                      true,
	"layout.testing.overlay-scrollbars.always-visible":           false,
	"layout.css.devPixelsPerPx":                                  "1.0",
	"ui.systemUsesDarkTheme":                                     0,
	"layout.css.prefers-color-scheme.content-override":           1,
	"browser.theme.content-theme":                                1,
	"browser.theme.toolbar-theme":                                1,
	"ui.prefersReducedMotion":                                    0,
	"general.smoothScroll":                                       false,
	"apz.gtk.kinetic_scroll.enabled":                             false,
	"mousewheel.system_scroll_override.enabled":                  false,
	"mousewheel.default.delta_multiplier_y":                      100,
	"mousewheel.default.delta_multiplier_x":                      100,
	"dom.input_events.security.minNumTicks":                      0,
	"dom.input_events.security.minTimeElapsedInMS":               0,
	"dom.disable_open_during_load":                               false,
	"dom.max_script_run_time":                                    0,
	"dom.ipc.processCount":                                       4,
	"browser.shell.checkDefaultBrowser":                          false,
	"browser.startup.homepage_override.mstone":                   "ignore",
	"startup.homepage_welcome_url":                               "",
	"startup.homepage_welcome_url.additional":                    "",
	"browser.aboutwelcome.enabled":                               false,
	"browser.startup.page":                                       0,
	"browser.newtabpage.enabled":                                 false,
	"browser.sessionstore.resume_from_crash":                     false,
	"browser.tabs.warnOnClose":                                   false,
	"datareporting.policy.dataSubmissionEnabled":                 false,
	"datareporting.healthreport.uploadEnabled":                   false,
	"toolkit.telemetry.enabled":                                  false,
	"toolkit.telemetry.unified":                                  false,
	"toolkit.telemetry.server":                                   "",
	"app.update.auto":                                            false,
	"app.update.enabled":                                         false,
	"app.normandy.enabled":                                       false,
	"app.shield.optoutstudies.enabled":                           false,
	"extensions.update.enabled":                                  false,
	"extensions.getAddons.cache.enabled":                         false,
	"services.settings.server":                                   "data:,#remote-settings-disabled",
	"messaging-system.rsexperimentloader.enabled":                false,
	"network.connectivity-service.enabled":                       false,
	"network.captive-portal-service.enabled":                     false,
	"network.dns.disablePrefetch":                                true,
	"network.prefetch-next":                                      false,
	"network.proxy.type":                                         0,
	"browser.safebrowsing.malware.enabled":                       false,
	"browser.safebrowsing.phishing.enabled":                      false,
	"browser.safebrowsing.downloads.enabled":                     false,
	"browser.safebrowsing.blockedURIs.enabled":                   false,
	"browser.region.network.url":                                 "",
	"browser.search.update":                                      false,
	"geo.provider.network.url":                                   "",
	"media.autoplay.default":                                     0,
	"privacy.trackingprotection.enabled":                         false,
	"browser.contentblocking.category":                           "standard",
	"signon.rememberSignons":                                     false,
	"browser.translations.enable":                                false,
	"browser.ml.enable":                                          false,
	"gfx.font_rendering.opentype_svg.enabled":                    true,
	"layout.spellcheckDefault":                                   0,
	"browser.download.manager.addToRecentDocs":                   false,
	"remote.prefs.recommended":                                   true,
	"remote.active-protocols":                                    1, // BiDi only
	"browser.dom.window.dump.enabled":                            false,
	"devtools.console.stdout.content":                            false,
	"browser.tabs.unloadOnLowMemory":                             false,
	"dom.timeout.enable_budget_timer_throttling":                 false,
	"dom.min_background_timeout_value":                           4,
	"dom.min_background_timeout_value_without_budget_throttling": 4,
	"widget.windows.window_occlusion_tracking.enabled":           false,
}

func writeFirefoxPrefs(profile string) error {
	var b strings.Builder
	keys := make([]string, 0, len(firefoxPrefs))
	for k := range firefoxPrefs {
		keys = append(keys, k)
	}
	for _, k := range keys {
		v, _ := json.Marshal(firefoxPrefs[k])
		fmt.Fprintf(&b, "user_pref(%q, %s);\n", k, v)
	}
	return os.WriteFile(filepath.Join(profile, "user.js"), []byte(b.String()), 0o600)
}

// Firefox is a running headless Firefox driven over WebDriver BiDi.
type Firefox struct {
	cmd     *exec.Cmd
	profile string
	token   string // unique env var value marking our processes
	ws      *wsConn
	version string

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan bidiResponse
	pages   map[string]*ffPage // top-level context → page
	parent  map[string]string  // child context → parent context
	readErr error
	closed  bool
	done    chan struct{}

	stderrMu sync.Mutex
	stderr   []string

	stopOnce sync.Once
}

type bidiResponse struct {
	Result  json.RawMessage
	Error   string
	Message string
}

type bidiMessage struct {
	Type    string          `json:"type"` // success, error, event
	ID      int64           `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   string          `json:"error"`
	Message string          `json:"message"`
}

// ffExceptionRe recognizes log entries of uncaught exceptions and
// unhandled rejections ("ReferenceError: ...", "uncaught exception: ...",
// "NotAllowedError: ..."). Firefox also logs resource and security
// warnings (font downloads, nosniff blocks, CSP) as javascript errors;
// those are not script errors.
var ffExceptionRe = regexp.MustCompile(`^(uncaught exception: |[\w$]*(Error|Exception)(: |$))`)

var bidiListenRe = regexp.MustCompile(`WebDriver BiDi listening on (ws://\S+)`)

const ffTokenVar = "BROWSER_ORACLE_FIREFOX"

// LaunchFirefox starts headless Firefox with a fresh profile under tmpRoot
// and opens a WebDriver BiDi session.
func LaunchFirefox(exe, tmpRoot string) (RefBrowser, error) {
	if exe == "" {
		return nil, errors.New("firefox not found")
	}
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		return nil, err
	}
	profile, err := os.MkdirTemp(tmpRoot, "oracle-firefox-")
	if err != nil {
		return nil, err
	}
	if err := writeFirefoxPrefs(profile); err != nil {
		removeProfile(profile)
		return nil, err
	}
	var tb [8]byte
	rand.Read(tb[:])
	token := hex.EncodeToString(tb[:])
	cmd := exec.Command(exe, "--headless", "--remote-debugging-port=0", "--profile", profile, "--no-remote", "--new-instance", "about:blank")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Stdout = io.Discard
	cmd.Env = append(os.Environ(),
		ffTokenVar+"="+token,
		"MOZ_CRASHREPORTER_DISABLE=1",
		"MOZ_HEADLESS=1",
		"MOZ_DISABLE_AUTO_SAFE_MODE=1",
		"MOZ_REMOTE_SETTINGS_DEVTOOLS=",
		"XRE_NO_WINDOWS_CRASH_DIALOG=1",
	)
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		removeProfile(profile)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		removeProfile(profile)
		return nil, err
	}
	f := &Firefox{cmd: cmd, profile: profile, token: token, pending: map[int64]chan bidiResponse{},
		pages: map[string]*ffPage{}, parent: map[string]string{}, done: make(chan struct{})}
	registerLive(f)

	urlCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(errPipe)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		sent := false
		for sc.Scan() {
			line := sc.Text()
			if !sent {
				if m := bidiListenRe.FindStringSubmatch(line); m != nil {
					urlCh <- m[1]
					sent = true
					continue
				}
			}
			f.stderrMu.Lock()
			f.stderr = append(f.stderr, line)
			if len(f.stderr) > 50 {
				f.stderr = f.stderr[len(f.stderr)-50:]
			}
			f.stderrMu.Unlock()
		}
		if !sent {
			close(urlCh)
		}
	}()
	var base string
	select {
	case u, ok := <-urlCh:
		if !ok {
			f.Close()
			return nil, fmt.Errorf("firefox exited before WebDriver BiDi startup: %s", f.stderrTail())
		}
		base = u
	case <-time.After(45 * time.Second):
		f.Close()
		return nil, fmt.Errorf("firefox WebDriver BiDi startup timed out: %s", f.stderrTail())
	}
	ws, err := dialWS(strings.TrimSuffix(base, "/")+"/session", 10*time.Second)
	if err != nil {
		f.Close()
		return nil, err
	}
	f.ws = ws
	go f.readLoop()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	var sess struct {
		Capabilities struct {
			BrowserName    string `json:"browserName"`
			BrowserVersion string `json:"browserVersion"`
		} `json:"capabilities"`
	}
	if err := f.call(ctx, "session.new", map[string]any{"capabilities": map[string]any{"alwaysMatch": map[string]any{
		"acceptInsecureCerts":     false,
		"unhandledPromptBehavior": map[string]any{"default": "accept"},
	}}}, &sess); err != nil {
		f.Close()
		return nil, err
	}
	f.version = "Firefox/" + sess.Capabilities.BrowserVersion
	if err := f.call(ctx, "session.subscribe", map[string]any{"events": []string{"log.entryAdded", "browsingContext.contextCreated", "browsingContext.contextDestroyed"}}, nil); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func (f *Firefox) stderrTail() string {
	f.stderrMu.Lock()
	defer f.stderrMu.Unlock()
	n := len(f.stderr)
	if n > 8 {
		n = 8
	}
	return strings.Join(f.stderr[len(f.stderr)-n:], " | ")
}

// Name implements RefBrowser.
func (f *Firefox) Name() string { return EngineFirefox }

// Version implements RefBrowser.
func (f *Firefox) Version() string { return f.version }

// Parallel implements RefBrowser. Each page is its own top-level window.
// Static cases run four at a time; interact cases need real window focus
// (focus/focusin events, :focus-visible), which windows opened or
// activated concurrently would steal, so they run alone (SharedFocus).
func (f *Firefox) Parallel() int { return 4 }

// SharedFocus: windows compete for focus (see refengine.go focusLock).
func (f *Firefox) SharedFocus() bool { return true }

// HasErrorChannel: log.entryAdded reports uncaught exceptions of every
// realm, srcdoc frames included.
func (f *Firefox) HasErrorChannel() bool { return true }

func (f *Firefox) readLoop() {
	defer close(f.done)
	for {
		b, err := f.ws.ReadMessage()
		if err != nil {
			f.mu.Lock()
			f.readErr = err
			for id, ch := range f.pending {
				close(ch)
				delete(f.pending, id)
			}
			f.mu.Unlock()
			return
		}
		var m bidiMessage
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		if m.Type == "event" {
			f.event(m.Method, m.Params)
			continue
		}
		if m.ID == 0 {
			continue
		}
		f.mu.Lock()
		ch := f.pending[m.ID]
		delete(f.pending, m.ID)
		f.mu.Unlock()
		if ch != nil {
			r := bidiResponse{Result: m.Result}
			if m.Type == "error" {
				r.Error, r.Message = m.Error, m.Message
				if r.Error == "" {
					r.Error = "error"
				}
			}
			ch <- r
		}
	}
}

// topContext returns the top-level context of ctx (lock held).
func (f *Firefox) topContext(c string) string {
	for i := 0; i < 64; i++ {
		p, ok := f.parent[c]
		if !ok || p == "" {
			return c
		}
		c = p
	}
	return c
}

func (f *Firefox) event(method string, params json.RawMessage) {
	switch method {
	case "browsingContext.contextCreated":
		var p struct {
			Context string  `json:"context"`
			Parent  *string `json:"parent"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		if p.Parent != nil && *p.Parent != "" {
			f.mu.Lock()
			if len(f.parent) < 100000 {
				f.parent[p.Context] = *p.Parent
			}
			f.mu.Unlock()
		}
	case "browsingContext.contextDestroyed":
		var p struct {
			Context string `json:"context"`
		}
		if json.Unmarshal(params, &p) != nil {
			return
		}
		f.mu.Lock()
		delete(f.parent, p.Context)
		f.mu.Unlock()
	case "log.entryAdded":
		var p struct {
			Type   string `json:"type"`
			Level  string `json:"level"`
			Text   string `json:"text"`
			Source struct {
				Context string `json:"context"`
			} `json:"source"`
		}
		if json.Unmarshal(params, &p) != nil || p.Type != "javascript" || p.Level != "error" || !ffExceptionRe.MatchString(p.Text) {
			return
		}
		f.mu.Lock()
		pg := f.pages[f.topContext(p.Source.Context)]
		f.mu.Unlock()
		if pg != nil {
			pg.addError(p.Text)
		}
	}
}

// call sends a BiDi command and decodes its result into out (may be nil).
func (f *Firefox) call(ctx context.Context, method string, params any, out any) error {
	if params == nil {
		params = struct{}{}
	}
	f.mu.Lock()
	if f.closed || f.readErr != nil {
		err := f.readErr
		f.mu.Unlock()
		if err == nil {
			err = errors.New("closed")
		}
		return fmt.Errorf("bidi %s: %w", method, err)
	}
	f.nextID++
	id := f.nextID
	ch := make(chan bidiResponse, 1)
	f.pending[id] = ch
	f.mu.Unlock()
	b, err := json.Marshal(map[string]any{"id": id, "method": method, "params": params})
	if err != nil {
		return err
	}
	if err := f.ws.WriteText(b); err != nil {
		return fmt.Errorf("bidi %s: %w", method, err)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return fmt.Errorf("bidi %s: connection lost (%v) %s", method, f.readErr, f.stderrTail())
		}
		if r.Error != "" {
			return fmt.Errorf("bidi %s: %s: %s", method, r.Error, r.Message)
		}
		if out != nil && len(r.Result) > 0 {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	case <-ctx.Done():
		f.mu.Lock()
		delete(f.pending, id)
		f.mu.Unlock()
		return fmt.Errorf("bidi %s: %w", method, ctx.Err())
	}
}

// Close shuts Firefox down: browser.close, then SIGTERM and SIGKILL to the
// process group, then a sweep for any process carrying our token in its
// environment (content processes come from a fork server and do not
// mention the profile on their command line). Idempotent.
func (f *Firefox) Close() {
	f.stopOnce.Do(func() {
		f.mu.Lock()
		f.closed = true
		f.mu.Unlock()
		exited := make(chan struct{})
		go func() {
			if f.cmd.Process != nil {
				f.cmd.Wait()
			}
			close(exited)
		}()
		if f.ws != nil {
			req, _ := json.Marshal(map[string]any{"id": int64(1) << 40, "method": "browser.close", "params": struct{}{}})
			f.ws.WriteText(req)
		}
		pgid := 0
		if f.cmd.Process != nil {
			pgid = f.cmd.Process.Pid
		}
		select {
		case <-exited:
		case <-time.After(5 * time.Second):
			if pgid > 0 {
				syscall.Kill(-pgid, syscall.SIGTERM)
			}
			select {
			case <-exited:
			case <-time.After(3 * time.Second):
			}
		}
		if pgid > 0 {
			syscall.Kill(-pgid, syscall.SIGKILL)
		}
		select {
		case <-exited:
		case <-time.After(3 * time.Second):
		}
		if f.ws != nil {
			f.ws.c.Close()
		}
		killByEnvToken(ffTokenVar + "=" + f.token)
		killByProfile(f.profile)
		removeProfile(f.profile)
		unregisterLive(f)
	})
}

// killByEnvToken SIGKILLs every process of ours whose environment holds
// the exact NAME=value entry.
func killByEnvToken(entry string) {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return
	}
	me := os.Getpid()
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid == me {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "environ"))
		if err != nil {
			continue
		}
		for _, kv := range strings.Split(string(b), "\x00") {
			if kv == entry {
				syscall.Kill(pid, syscall.SIGKILL)
				break
			}
		}
	}
}

// ffLiveProcesses counts processes still carrying the token (tests).
func ffLiveProcesses(f *Firefox) int {
	entry := ffTokenVar + "=" + f.token
	ents, _ := os.ReadDir("/proc")
	n := 0
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "environ"))
		if err != nil || len(b) == 0 {
			continue // zombies have an empty environ
		}
		for _, kv := range strings.Split(string(b), "\x00") {
			if kv == entry {
				n++
				break
			}
		}
	}
	return n
}

// ffPage is one top-level browsing context (its own window).
type ffPage struct {
	f   *Firefox
	ctx string

	emu  sync.Mutex
	errs []string
}

func (p *ffPage) addError(s string) {
	p.emu.Lock()
	if len(p.errs) < 100 {
		p.errs = append(p.errs, s)
	}
	p.emu.Unlock()
}

// NewPage implements RefBrowser: a new window with the viewport and DPR
// overridden before anything is navigated.
func (f *Firefox) NewPage(ctx context.Context, width, height int) (RefPage, error) {
	var r struct {
		Context string `json:"context"`
	}
	if err := f.call(ctx, "browsingContext.create", map[string]any{"type": "window"}, &r); err != nil {
		return nil, err
	}
	p := &ffPage{f: f, ctx: r.Context}
	f.mu.Lock()
	f.pages[p.ctx] = p
	f.mu.Unlock()
	if err := f.call(ctx, "browsingContext.setViewport", map[string]any{
		"context": p.ctx, "viewport": map[string]any{"width": width, "height": height}, "devicePixelRatio": 1,
	}, nil); err != nil {
		p.Close()
		return nil, err
	}
	return p, nil
}

// Navigate implements RefPage.
func (p *ffPage) Navigate(ctx context.Context, url string) error {
	p.emu.Lock()
	p.errs = nil
	p.emu.Unlock()
	return p.f.call(ctx, "browsingContext.navigate", map[string]any{"context": p.ctx, "url": url, "wait": "complete"}, nil)
}

// Eval implements RefPage. BiDi serializes results as RemoteValues, so the
// page stringifies the value itself (with the monitor's saved JSON when
// present) and the string is the JSON result.
func (p *ffPage) Eval(ctx context.Context, expr string) (json.RawMessage, error) {
	src := `(function(K){var v=(` + expr + "\n" + `);function s(x){var r=K.stringify(x);return r===undefined?'null':r;}` +
		`if(v!==null&&(typeof v==='object'||typeof v==='function')&&typeof v.then==='function')return v.then(s);return s(v);})` +
		`(window.__oracleJSON||JSON)`
	var r struct {
		Type   string `json:"type"` // success, exception
		Result struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	if err := p.f.call(ctx, "script.evaluate", map[string]any{
		"expression": src, "target": map[string]any{"context": p.ctx}, "awaitPromise": true, "resultOwnership": "none",
	}, &r); err != nil {
		return nil, err
	}
	if r.Type == "exception" {
		return nil, fmt.Errorf("evaluation threw: %s", r.ExceptionDetails.Text)
	}
	if r.Result.Type != "string" {
		return nil, fmt.Errorf("evaluation returned %s, not a JSON string", r.Result.Type)
	}
	var s string
	if err := json.Unmarshal(r.Result.Value, &s); err != nil {
		return nil, err
	}
	return json.RawMessage(s), nil
}

// Screenshot implements RefPage.
func (p *ffPage) Screenshot(ctx context.Context) ([]byte, error) {
	var r struct {
		Data string `json:"data"`
	}
	if err := p.f.call(ctx, "browsingContext.captureScreenshot", map[string]any{"context": p.ctx, "origin": "viewport"}, &r); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(r.Data)
}

// Activate implements RefPage.
func (p *ffPage) Activate(ctx context.Context) error {
	return p.f.call(ctx, "browsingContext.activate", map[string]any{"context": p.ctx}, nil)
}

// SupportsStep implements RefPage: WebDriver has no IME-less insertion.
func (p *ffPage) SupportsStep(do string) bool { return do != "insert" }

// Dispatch implements RefPage with input.performActions.
func (p *ffPage) Dispatch(ctx context.Context, acts []inputAction) error {
	srcs, err := webdriverActions(acts)
	if err != nil {
		return err
	}
	if len(srcs) == 0 {
		return nil
	}
	return p.f.call(ctx, "input.performActions", map[string]any{"context": p.ctx, "actions": srcs}, nil)
}

// ProtocolErrors implements RefPage.
func (p *ffPage) ProtocolErrors() []string {
	p.emu.Lock()
	defer p.emu.Unlock()
	return append([]string(nil), p.errs...)
}

// Close implements RefPage.
func (p *ffPage) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.f.call(ctx, "browsingContext.close", map[string]any{"context": p.ctx}, nil)
	p.f.mu.Lock()
	delete(p.f.pages, p.ctx)
	p.f.mu.Unlock()
}
