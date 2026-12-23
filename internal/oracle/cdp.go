//go:build linux

package oracle

import (
	"bufio"
	"context"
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

// FindChromium returns the Chromium executable: $CHROME, /bin/chromium, or
// chromium / chromium-browser / google-chrome on $PATH. "" if none.
func FindChromium() string {
	if c := os.Getenv("CHROME"); c != "" {
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
		return ""
	}
	if st, err := os.Stat("/bin/chromium"); err == nil && !st.IsDir() {
		return "/bin/chromium"
	}
	for _, n := range []string{"chromium", "chromium-browser", "google-chrome"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

// Chrome is a running headless Chromium driven over the DevTools protocol.
type Chrome struct {
	cmd     *exec.Cmd
	profile string
	ws      *wsConn
	Version string

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan cdpResponse
	tabs    map[string]*Tab // by session id, for events
	readErr error
	closed  bool
	done    chan struct{} // reader exited

	stderrMu sync.Mutex
	stderr   []string // last lines, for diagnostics

	stopOnce sync.Once
	onEvent  func(sessionID, method string, params json.RawMessage)
}

type cdpResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    string `json:"data"`
	} `json:"error"`
}

type cdpMessage struct {
	ID        int64           `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Data    string `json:"data"`
	} `json:"error"`
}

var devtoolsRe = regexp.MustCompile(`DevTools listening on (ws://\S+)`)

// LaunchChrome starts headless Chromium with a fresh profile directory
// created under tmpRoot and connects to its browser DevTools endpoint.
func LaunchChrome(exe, tmpRoot string) (*Chrome, error) {
	return LaunchChromeOpts(exe, tmpRoot, ChromeOptions{})
}

// ChromeOptions adjusts LaunchChromeOpts (other dev tools, such as
// internal/perfbench, reuse this client).
type ChromeOptions struct {
	// ExtraArgs are appended to the command line (before the start URL).
	ExtraArgs []string
	// OnEvent, if set, receives every DevTools event (sessionID is "" for
	// browser-level events) on the reader goroutine; it must not block.
	OnEvent func(sessionID, method string, params json.RawMessage)
}

// LaunchChromeOpts is LaunchChrome with options.
func LaunchChromeOpts(exe, tmpRoot string, opts ChromeOptions) (*Chrome, error) {
	if exe == "" {
		return nil, errors.New("chromium not found")
	}
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		return nil, err
	}
	profile, err := os.MkdirTemp(tmpRoot, "oracle-chromium-")
	if err != nil {
		return nil, err
	}
	args := []string{
		"--headless=new",
		"--remote-debugging-port=0",
		"--remote-debugging-address=127.0.0.1",
		"--user-data-dir=" + profile,
		// no --hide-scrollbars: NewTab hides them per tab
		// (Emulation.setScrollbarsHidden, which also removes their layout
		// space), so that Spec.Scrollbars cases can show them
		"--no-first-run",
		"--no-default-browser-check",
		"--disable-gpu",
		"--disable-extensions",
		"--disable-component-extensions-with-background-pages",
		"--disable-background-networking",
		"--disable-sync",
		"--disable-default-apps",
		"--disable-features=Translate,MediaRouter,OptimizationHints,AutofillServerCommunication",
		"--metrics-recording-only",
		"--no-proxy-server",
		"--mute-audio",
		"--disable-background-timer-throttling",
		"--disable-renderer-backgrounding",
		"--disable-backgrounding-occluded-windows",
		"--disable-ipc-flooding-protection",
		"--force-device-scale-factor=1",
		"--force-color-profile=srgb",
		"--font-render-hinting=none",
		"--disable-lcd-text",
		"--disable-smooth-scrolling",
		"--password-store=basic",
		"--use-mock-keychain",
	}
	args = append(append(args, opts.ExtraArgs...), "about:blank")
	cmd := exec.Command(exe, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	cmd.Stdout = io.Discard
	// The Debian wrapper reads extra flags from /etc/chromium.d; keep the
	// environment otherwise as is but never inherit a DISPLAY-dependent
	// GUI mode (headless needs none).
	cmd.Env = append(os.Environ(), "CHROME_LOG_FILE=/dev/null")
	errPipe, err := cmd.StderrPipe()
	if err != nil {
		removeProfile(profile)
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		removeProfile(profile)
		return nil, err
	}
	c := &Chrome{cmd: cmd, profile: profile, pending: map[int64]chan cdpResponse{}, tabs: map[string]*Tab{}, done: make(chan struct{}), onEvent: opts.OnEvent}
	registerLive(c)

	urlCh := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(errPipe)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		sent := false
		for sc.Scan() {
			line := sc.Text()
			if !sent {
				if m := devtoolsRe.FindStringSubmatch(line); m != nil {
					urlCh <- m[1]
					sent = true
					continue
				}
			}
			c.stderrMu.Lock()
			c.stderr = append(c.stderr, line)
			if len(c.stderr) > 50 {
				c.stderr = c.stderr[len(c.stderr)-50:]
			}
			c.stderrMu.Unlock()
		}
		if !sent {
			close(urlCh)
		}
	}()
	var wsURL string
	select {
	case u, ok := <-urlCh:
		if !ok {
			c.Close()
			return nil, fmt.Errorf("chromium exited before DevTools startup: %s", c.stderrTail())
		}
		wsURL = u
	case <-time.After(30 * time.Second):
		c.Close()
		return nil, fmt.Errorf("chromium DevTools startup timed out: %s", c.stderrTail())
	}
	ws, err := dialWS(wsURL, 10*time.Second)
	if err != nil {
		c.Close()
		return nil, err
	}
	c.ws = ws
	go c.readLoop()
	var ver struct {
		Product string `json:"product"`
	}
	if err := c.Call(context.Background(), "", "Browser.getVersion", nil, &ver); err != nil {
		c.Close()
		return nil, err
	}
	c.Version = ver.Product
	return c, nil
}

func (c *Chrome) stderrTail() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	n := len(c.stderr)
	if n > 8 {
		n = 8
	}
	return strings.Join(c.stderr[len(c.stderr)-n:], " | ")
}

func (c *Chrome) readLoop() {
	defer close(c.done)
	for {
		b, err := c.ws.ReadMessage()
		if err != nil {
			c.mu.Lock()
			c.readErr = err
			for id, ch := range c.pending {
				close(ch)
				delete(c.pending, id)
			}
			c.mu.Unlock()
			return
		}
		var m cdpMessage
		if json.Unmarshal(b, &m) != nil {
			continue
		}
		if m.ID == 0 {
			if c.onEvent != nil && m.Method != "" {
				c.onEvent(m.SessionID, m.Method, m.Params)
			}
			if m.SessionID != "" && m.Method != "" {
				c.mu.Lock()
				t := c.tabs[m.SessionID]
				c.mu.Unlock()
				if t != nil {
					t.event(m.Method, m.Params)
				}
			}
			continue
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- cdpResponse{Result: m.Result, Error: m.Error}
		}
	}
}

// Call sends a DevTools command (on a flattened session when sessionID is
// non-empty) and decodes its result into out (may be nil).
func (c *Chrome) Call(ctx context.Context, sessionID, method string, params any, out any) error {
	if params == nil {
		params = struct{}{}
	}
	c.mu.Lock()
	if c.closed || c.readErr != nil {
		err := c.readErr
		c.mu.Unlock()
		if err == nil {
			err = errors.New("closed")
		}
		return fmt.Errorf("devtools %s: %w", method, err)
	}
	c.nextID++
	id := c.nextID
	ch := make(chan cdpResponse, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	req := map[string]any{"id": id, "method": method, "params": params}
	if sessionID != "" {
		req["sessionId"] = sessionID
	}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if err := c.ws.WriteText(b); err != nil {
		return fmt.Errorf("devtools %s: %w", method, err)
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
	}
	select {
	case r, ok := <-ch:
		if !ok {
			return fmt.Errorf("devtools %s: connection lost (%v) %s", method, c.readErr, c.stderrTail())
		}
		if r.Error != nil {
			return fmt.Errorf("devtools %s: %s %s", method, r.Error.Message, r.Error.Data)
		}
		if out != nil && len(r.Result) > 0 {
			return json.Unmarshal(r.Result, out)
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("devtools %s: %w", method, ctx.Err())
	}
}

// Close shuts Chromium down: a polite Browser.close, then SIGTERM and
// SIGKILL to the whole process group, then a sweep for any process still
// using our profile directory, which is then removed. Idempotent.
func (c *Chrome) Close() {
	c.stopOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		exited := make(chan struct{})
		go func() {
			if c.cmd.Process != nil {
				c.cmd.Wait()
			}
			close(exited)
		}()
		if c.ws != nil {
			req, _ := json.Marshal(map[string]any{"id": int64(1) << 40, "method": "Browser.close", "params": struct{}{}})
			c.ws.WriteText(req)
		}
		pgid := 0
		if c.cmd.Process != nil {
			pgid = c.cmd.Process.Pid
		}
		select {
		case <-exited:
		case <-time.After(3 * time.Second):
			if pgid > 0 {
				syscall.Kill(-pgid, syscall.SIGTERM)
			}
			select {
			case <-exited:
			case <-time.After(3 * time.Second):
			}
		}
		// Children (zygotes, renderers) may outlive the main process
		// briefly; kill whatever remains in the group.
		if pgid > 0 {
			syscall.Kill(-pgid, syscall.SIGKILL)
		}
		select {
		case <-exited:
		case <-time.After(3 * time.Second):
		}
		if c.ws != nil {
			c.ws.c.Close()
		}
		killByProfile(c.profile)
		removeProfile(c.profile)
		unregisterLive(c)
	})
}

// killByProfile SIGKILLs any process of ours whose command line mentions
// the (unique) profile directory: a fallback for processes that left the
// process group.
func killByProfile(profile string) {
	if profile == "" {
		return
	}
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
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		if strings.Contains(string(b), "--user-data-dir="+profile) {
			syscall.Kill(pid, syscall.SIGKILL)
		}
	}
}

// LiveProcesses counts processes still using one of the given profile
// directories (tests assert zero after Close).
func LiveProcesses(profile string) int {
	ents, _ := os.ReadDir("/proc")
	n := 0
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "cmdline"))
		if err != nil {
			continue
		}
		if strings.Contains(string(b), "--user-data-dir="+profile) {
			// zombies have an empty cmdline, so this is a live process
			n++
		}
	}
	return n
}

// Profile is the temporary profile directory of this instance.
func (c *Chrome) Profile() string { return c.profile }

// Pid is the process id of the browser process (0 if not running).
func (c *Chrome) Pid() int {
	if c.cmd == nil || c.cmd.Process == nil {
		return 0
	}
	return c.cmd.Process.Pid
}

// Tab is one page target with a flattened session.
type Tab struct {
	c       *Chrome
	target  string
	session string

	emu        sync.Mutex
	exceptions []cdpException // Runtime.exceptionThrown, minus revoked ones
}

type cdpException struct {
	id   int64
	text string
}

// NewTab opens a fresh about:blank tab and sets the device metrics and
// emulated media before anything is navigated.
func (c *Chrome) NewTab(ctx context.Context, width, height int) (*Tab, error) {
	var tr struct {
		TargetID string `json:"targetId"`
	}
	if err := c.Call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank", "newWindow": true, "background": false}, &tr); err != nil {
		return nil, err
	}
	t := &Tab{c: c, target: tr.TargetID}
	var ar struct {
		SessionID string `json:"sessionId"`
	}
	if err := c.Call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tr.TargetID, "flatten": true}, &ar); err != nil {
		t.Close()
		return nil, err
	}
	t.session = ar.SessionID
	c.mu.Lock()
	c.tabs[t.session] = t
	c.mu.Unlock()
	steps := []struct {
		m string
		p any
	}{
		{"Page.enable", nil},
		{"Runtime.enable", nil},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": width, "height": height, "deviceScaleFactor": 1, "mobile": false}},
		{"Emulation.setEmulatedMedia", map[string]any{"media": "", "features": []map[string]string{
			{"name": "prefers-color-scheme", "value": "light"},
			{"name": "prefers-reduced-motion", "value": "no-preference"},
		}}},
		{"Emulation.setScrollbarsHidden", map[string]any{"hidden": true}},
		// Parallel tabs are not all focused/visible: emulate focus so
		// focus/blur events fire as in a foreground tab (our engine's page
		// always has focus).
		{"Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}},
	}
	for _, s := range steps {
		if err := t.call(ctx, s.m, s.p, nil); err != nil {
			t.Close()
			return nil, err
		}
	}
	return t, nil
}

// emulator is a reference page that can emulate a case's display
// settings (Spec.ColorScheme, Spec.Scrollbars) before navigating.
type emulator interface {
	Emulate(ctx context.Context, dark, scrollbars bool) error
}

// Emulate sets prefers-color-scheme and the scrollbar visibility of a
// fresh tab (NewTab defaults: light, hidden).
func (t *Tab) Emulate(ctx context.Context, dark, scrollbars bool) error {
	scheme := "light"
	if dark {
		scheme = "dark"
	}
	if err := t.call(ctx, "Emulation.setEmulatedMedia", map[string]any{"media": "", "features": []map[string]string{
		{"name": "prefers-color-scheme", "value": scheme},
		{"name": "prefers-reduced-motion", "value": "no-preference"},
	}}, nil); err != nil {
		return err
	}
	return t.call(ctx, "Emulation.setScrollbarsHidden", map[string]any{"hidden": !scrollbars}, nil)
}

func (t *Tab) call(ctx context.Context, method string, params, out any) error {
	return t.c.Call(ctx, t.session, method, params, out)
}

// Call sends a DevTools command on the tab's session.
func (t *Tab) Call(ctx context.Context, method string, params, out any) error {
	return t.call(ctx, method, params, out)
}

// SessionID is the tab's flattened DevTools session id.
func (t *Tab) SessionID() string { return t.session }

// Navigate loads url in the tab.
func (t *Tab) Navigate(ctx context.Context, url string) error {
	var r struct {
		ErrorText string `json:"errorText"`
	}
	t.emu.Lock()
	t.exceptions = nil
	t.emu.Unlock()
	if err := t.call(ctx, "Page.navigate", map[string]any{"url": url}, &r); err != nil {
		return err
	}
	if r.ErrorText != "" {
		return fmt.Errorf("navigation failed: %s", r.ErrorText)
	}
	return nil
}

// Eval evaluates a JS expression and returns its JSON-able value.
// Exceptions are returned as errors.
func (t *Tab) Eval(ctx context.Context, expr string) (json.RawMessage, error) {
	var r struct {
		Result struct {
			Type  string          `json:"type"`
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text      string `json:"text"`
			Exception *struct {
				Description string `json:"description"`
			} `json:"exception"`
		} `json:"exceptionDetails"`
	}
	if err := t.call(ctx, "Runtime.evaluate", map[string]any{
		"expression": expr, "returnByValue": true, "awaitPromise": true,
	}, &r); err != nil {
		return nil, err
	}
	if d := r.ExceptionDetails; d != nil {
		msg := d.Text
		if d.Exception != nil && d.Exception.Description != "" {
			msg = d.Exception.Description
		}
		return nil, fmt.Errorf("evaluation threw: %s", msg)
	}
	if r.Result.Type == "undefined" {
		return json.RawMessage("null"), nil
	}
	return r.Result.Value, nil
}

// Screenshot captures the viewport as PNG bytes.
func (t *Tab) Screenshot(ctx context.Context) ([]byte, error) {
	var r struct {
		Data []byte `json:"data"` // base64 decoded by encoding/json
	}
	if err := t.call(ctx, "Page.captureScreenshot", map[string]any{"format": "png", "fromSurface": true}, &r); err != nil {
		return nil, err
	}
	return r.Data, nil
}

// Close closes the tab.
func (t *Tab) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	t.c.mu.Lock()
	delete(t.c.tabs, t.session)
	t.c.mu.Unlock()
	t.c.Call(ctx, "", "Target.closeTarget", map[string]any{"targetId": t.target}, nil)
}
