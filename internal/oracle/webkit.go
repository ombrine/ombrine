//go:build linux

package oracle

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec" // allowed here only: see the package doc
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// WebKitGTK reference engine: MiniBrowser driven by WebKitWebDriver over
// classic W3C WebDriver (HTTP + JSON, loopback only).
//
// MiniBrowser has no headless mode, so every session gets its own Xvfb
// display (also keeping window focus and pointer state of parallel
// sessions apart). WebKitWebDriver serves one session at a time, so a
// session is a (Xvfb, WebKitWebDriver, MiniBrowser) triple; a small pool
// of them is reused across pages: between pages the session's storage is
// cleared, held input is released and it returns to about:blank.
//
// Every process started here carries ORACLE_WEBKIT_TOKEN=<random> in its
// environment (inherited by MiniBrowser and the WebKit helper processes);
// Close kills the process groups and then sweeps /proc for the token.

// wkMiniBrowserPaths are tried in order for the browser binary.
var wkMiniBrowserPaths = []string{
	"/usr/lib/x86_64-linux-gnu/webkit2gtk-4.1/MiniBrowser",
	"/usr/lib/aarch64-linux-gnu/webkit2gtk-4.1/MiniBrowser",
	"/usr/libexec/webkit2gtk-4.1/MiniBrowser",
	"/usr/lib/x86_64-linux-gnu/webkitgtk-6.0/MiniBrowser",
}

const wkXvfbPath = "/usr/bin/Xvfb"

// webkitSessions is the pool size (each session is an X server, a driver,
// a browser UI process, a web process and a network process).
const webkitSessions = 3

// FindWebKitDriver returns the WebKitWebDriver executable: $WEBKIT_DRIVER,
// /bin/WebKitWebDriver, or WebKitWebDriver on $PATH. "" if none.
func FindWebKitDriver() string {
	if c := os.Getenv("WEBKIT_DRIVER"); c != "" {
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
		return ""
	}
	if st, err := os.Stat("/bin/WebKitWebDriver"); err == nil && !st.IsDir() {
		return "/bin/WebKitWebDriver"
	}
	if p, err := exec.LookPath("WebKitWebDriver"); err == nil {
		return p
	}
	return ""
}

func wkFindMiniBrowser() string {
	if c := os.Getenv("WEBKIT_MINIBROWSER"); c != "" {
		return c
	}
	for _, p := range wkMiniBrowserPaths {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// WebKit is the running WebKitGTK reference engine.
type WebKit struct {
	driver  string
	browser string
	root    string // private directory under tmpRoot
	token   string
	version string

	mu       sync.Mutex
	sessions []*wkSession
	closed   bool
	pool     chan *wkSession

	stopOnce sync.Once
}

// LaunchWebKit starts a pool of WebKitGTK sessions (each on its own Xvfb
// display) through WebKitWebDriver.
func LaunchWebKit(exe, tmpRoot string) (RefBrowser, error) {
	if exe == "" {
		return nil, errors.New("WebKitWebDriver not found (set $WEBKIT_DRIVER or -webkit)")
	}
	mb := wkFindMiniBrowser()
	if mb == "" {
		return nil, errors.New("webkit: MiniBrowser not found (set $WEBKIT_MINIBROWSER)")
	}
	if st, err := os.Stat(wkXvfbPath); err != nil || st.IsDir() {
		return nil, fmt.Errorf("webkit: %s not found (MiniBrowser needs an X display)", wkXvfbPath)
	}
	if err := os.MkdirAll(tmpRoot, 0o700); err != nil {
		return nil, err
	}
	root, err := os.MkdirTemp(tmpRoot, "oracle-webkit-")
	if err != nil {
		return nil, err
	}
	var tb [8]byte
	rand.Read(tb[:])
	wk := &WebKit{driver: exe, browser: mb, root: root, token: hex.EncodeToString(tb[:]),
		pool: make(chan *wkSession, webkitSessions)}
	registerLive(wk)
	type result struct {
		s   *wkSession
		err error
	}
	ch := make(chan result, webkitSessions)
	for i := 0; i < webkitSessions; i++ {
		go func(i int) {
			s, err := wk.startSession(i)
			ch <- result{s, err}
		}(i)
	}
	var firstErr error
	for i := 0; i < webkitSessions; i++ {
		r := <-ch
		if r.err != nil {
			if firstErr == nil {
				firstErr = r.err
			}
			continue
		}
		wk.mu.Lock()
		wk.sessions = append(wk.sessions, r.s)
		wk.mu.Unlock()
		if wk.version == "" {
			wk.version = r.s.version
		}
	}
	wk.mu.Lock()
	n := len(wk.sessions)
	for _, s := range wk.sessions {
		wk.pool <- s
	}
	wk.mu.Unlock()
	if n == 0 {
		wk.Close()
		return nil, firstErr
	}
	return wk, nil
}

func (wk *WebKit) Name() string { return EngineWebKit }
func (wk *WebKit) Version() string {
	return "WebKitGTK/" + wk.version + " (MiniBrowser)"
}
func (wk *WebKit) Parallel() int {
	wk.mu.Lock()
	defer wk.mu.Unlock()
	if n := len(wk.sessions); n > 0 {
		return n
	}
	return 1
}

// Close ends every session and kills every process started for them.
// Idempotent.
func (wk *WebKit) Close() {
	wk.stopOnce.Do(func() {
		wk.mu.Lock()
		wk.closed = true
		ss := append([]*wkSession(nil), wk.sessions...)
		wk.mu.Unlock()
		var wg sync.WaitGroup
		for _, s := range ss {
			wg.Add(1)
			go func(s *wkSession) { defer wg.Done(); s.stop() }(s)
		}
		wg.Wait()
		webkitKillByToken("ORACLE_WEBKIT_TOKEN=" + wk.token)
		removeProfile(wk.root)
		unregisterLive(wk)
	})
}

// NewPage takes a session from the pool and sizes its viewport.
func (wk *WebKit) NewPage(ctx context.Context, width, height int) (RefPage, error) {
	var s *wkSession
	select {
	case s = <-wk.pool:
	case <-ctx.Done():
		return nil, fmt.Errorf("webkit: no free session: %w", ctx.Err())
	}
	if s.broken {
		ns, err := wk.restart(s)
		if err != nil {
			wk.pool <- s // keep the slot; the next user retries
			return nil, err
		}
		s = ns
	}
	p := &wkPage{wk: wk, s: s}
	if err := s.setViewport(ctx, width, height); err != nil {
		s.broken = true
		p.Close()
		return nil, err
	}
	if err := s.focusWindow(ctx); err != nil {
		s.broken = true
		p.Close()
		return nil, err
	}
	return p, nil
}

// restart replaces a broken session.
func (wk *WebKit) restart(old *wkSession) (*wkSession, error) {
	old.stop()
	ns, err := wk.startSession(old.index)
	wk.mu.Lock()
	defer wk.mu.Unlock()
	if wk.closed {
		if ns != nil {
			ns.stop()
		}
		return nil, errors.New("webkit: closed")
	}
	if err != nil {
		return nil, err
	}
	for i, s := range wk.sessions {
		if s == old {
			wk.sessions[i] = ns
		}
	}
	return ns, nil
}

// ---------------------------------------------------------------------------
// Sessions

type wkSession struct {
	index   int
	dir     string
	xvfb    *exec.Cmd
	display string
	drv     *exec.Cmd
	drvErr  *wkTailBuf
	base    string // http://127.0.0.1:port
	sid     string
	version string
	client  *http.Client

	handle     string // window handle
	broken     bool
	curW, curH int // viewport size last set
	chromeW    int // window minus viewport
	chromeH    int
	stopOnce   sync.Once
}

// wkTailBuf keeps the last lines written (diagnostics).
type wkTailBuf struct {
	mu    sync.Mutex
	lines []string
}

func (t *wkTailBuf) add(l string) {
	t.mu.Lock()
	t.lines = append(t.lines, l)
	if len(t.lines) > 20 {
		t.lines = t.lines[len(t.lines)-20:]
	}
	t.mu.Unlock()
}

func (t *wkTailBuf) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := len(t.lines)
	if n > 6 {
		n = 6
	}
	return strings.Join(t.lines[len(t.lines)-n:], " | ")
}

func (wk *WebKit) env(dir, display string) []string {
	var env []string
	for _, e := range os.Environ() {
		k, _, _ := strings.Cut(e, "=")
		switch k {
		case "DISPLAY", "WAYLAND_DISPLAY", "HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_CONFIG_HOME",
			"XDG_RUNTIME_DIR", "DBUS_SESSION_BUS_ADDRESS", "GTK_THEME", "GDK_SCALE", "GDK_DPI_SCALE",
			"GDK_BACKEND", "GTK_OVERLAY_SCROLLING", "NO_AT_BRIDGE", "GTK_MODULES", "XAUTHORITY":
			continue
		}
		env = append(env, e)
	}
	return append(env,
		"ORACLE_WEBKIT_TOKEN="+wk.token,
		"DISPLAY="+display,
		"HOME="+filepath.Join(dir, "home"),
		"XDG_CACHE_HOME="+filepath.Join(dir, "cache"),
		"XDG_DATA_HOME="+filepath.Join(dir, "data"),
		"XDG_CONFIG_HOME="+filepath.Join(dir, "config"),
		"XDG_RUNTIME_DIR="+filepath.Join(dir, "run"),
		"DBUS_SESSION_BUS_ADDRESS=disabled:",
		"NO_AT_BRIDGE=1",
		"GTK_THEME=Adwaita",
		"GDK_BACKEND=x11",
		"GDK_SCALE=1",
		"GDK_DPI_SCALE=1",
		"GTK_OVERLAY_SCROLLING=1",
		"LIBGL_ALWAYS_SOFTWARE=1",
	)
}

// startSession starts Xvfb, the driver and a browser session.
func (wk *WebKit) startSession(index int) (*wkSession, error) {
	dir := filepath.Join(wk.root, fmt.Sprintf("s%d-%d", index, time.Now().UnixNano()))
	for _, d := range []string{"home", "cache", "data", "config", "run"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o700); err != nil {
			return nil, err
		}
	}
	s := &wkSession{index: index, dir: dir, drvErr: &wkTailBuf{}, chromeH: 38,
		client: &http.Client{Timeout: 90 * time.Second, Transport: &http.Transport{
			Proxy: nil, MaxIdleConnsPerHost: 2, IdleConnTimeout: 30 * time.Second,
			DialContext: (&net.Dialer{Timeout: 5 * time.Second}).DialContext,
		}}}
	if err := wk.startXvfb(s); err != nil {
		s.stop()
		return nil, err
	}
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		if err = wk.startDriver(s); err == nil {
			break
		}
	}
	if err != nil {
		s.stop()
		return nil, err
	}
	if err := wk.newSession(s); err != nil {
		s.stop()
		return nil, err
	}
	return s, nil
}

func (wk *WebKit) startXvfb(s *wkSession) error {
	r, w, err := os.Pipe()
	if err != nil {
		return err
	}
	defer r.Close()
	cmd := exec.Command(wkXvfbPath, "-displayfd", "3", "-screen", "0", fmt.Sprintf("%dx%dx24", wkScreenW, wkScreenH), "-nolisten", "tcp", "-noreset")
	cmd.ExtraFiles = []*os.File{w}
	cmd.Env = wk.env(s.dir, "")
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if err := cmd.Start(); err != nil {
		w.Close()
		return fmt.Errorf("webkit: start Xvfb: %v", err)
	}
	w.Close()
	s.xvfb = cmd
	got := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(r).ReadString('\n')
		got <- strings.TrimSpace(line)
	}()
	select {
	case d := <-got:
		if _, err := strconv.Atoi(d); err != nil {
			return fmt.Errorf("webkit: Xvfb did not report a display (%q)", d)
		}
		s.display = ":" + d
	case <-time.After(15 * time.Second):
		return errors.New("webkit: Xvfb startup timed out")
	}
	return nil
}

func wkFreePort() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	return port, nil
}

func (wk *WebKit) startDriver(s *wkSession) error {
	port, err := wkFreePort()
	if err != nil {
		return err
	}
	cmd := exec.Command(wk.driver, "--port="+strconv.Itoa(port), "--host=127.0.0.1")
	cmd.Env = wk.env(s.dir, s.display)
	cmd.Dir = s.dir
	cmd.Stdout = io.Discard
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	ep, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("webkit: start driver: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(ep)
		sc.Buffer(make([]byte, 64<<10), 1<<20)
		for sc.Scan() {
			s.drvErr.add(sc.Text())
		}
		cmd.Wait()
		close(exited)
	}()
	s.drv = cmd
	s.base = "http://127.0.0.1:" + strconv.Itoa(port)
	deadline := time.Now().Add(15 * time.Second)
	for time.Now().Before(deadline) {
		select {
		case <-exited:
			s.drv = nil
			return fmt.Errorf("webkit: driver exited: %s", s.drvErr)
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		var st struct {
			Ready bool `json:"ready"`
		}
		err := s.do(ctx, "GET", s.base+"/status", nil, &st)
		cancel()
		if err == nil {
			return nil
		}
		time.Sleep(50 * time.Millisecond)
	}
	wkKillGroup(cmd)
	s.drv = nil
	return fmt.Errorf("webkit: driver did not come up: %s", s.drvErr)
}

func (wk *WebKit) newSession(s *wkSession) error {
	caps := map[string]any{
		"capabilities": map[string]any{
			"alwaysMatch": map[string]any{
				"pageLoadStrategy": "normal",
				"timeouts":         map[string]any{"script": 30000, "pageLoad": 20000, "implicit": 0},
				"webkitgtk:browserOptions": map[string]any{
					"binary": wk.browser,
					"args": []string{"--automation",
						"--enable-smooth-scrolling=false",
						"--enable-write-console-messages-to-stdout=false",
						"--enable-page-cache=false",
						"--enable-dns-prefetching=false",
						"--enable-hyperlink-auditing=false",
						"--autoplay-policy=deny",
					},
				},
			},
		},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	var r struct {
		SessionID    string `json:"sessionId"`
		Capabilities struct {
			BrowserVersion string `json:"browserVersion"`
		} `json:"capabilities"`
	}
	if err := s.do(ctx, "POST", s.base+"/session", caps, &r); err != nil {
		return fmt.Errorf("webkit: new session: %v (%s)", err, s.drvErr)
	}
	s.sid = r.SessionID
	s.version = r.Capabilities.BrowserVersion
	return nil
}

// stop ends the session and kills its processes.
func (s *wkSession) stop() {
	s.stopOnce.Do(func() {
		if s.sid != "" && s.drv != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			s.do(ctx, "DELETE", s.base+"/session/"+s.sid, nil, nil)
			cancel()
		}
		if s.drv != nil {
			wkKillGroup(s.drv)
		}
		if s.xvfb != nil {
			wkKillGroup(s.xvfb)
		}
		if t, ok := s.client.Transport.(*http.Transport); ok {
			t.CloseIdleConnections()
		}
	})
}

// wkKillGroup stops a process group: SIGTERM, then SIGKILL.
func wkKillGroup(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	pgid := cmd.Process.Pid
	syscall.Kill(-pgid, syscall.SIGTERM)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if syscall.Kill(-pgid, 0) != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	syscall.Kill(-pgid, syscall.SIGKILL)
	// reap (the driver's waiter goroutine may also do it; ignore errors)
	go cmd.Wait()
}

// webkitKillByToken SIGKILLs every process of ours whose environment
// contains token (fallback for processes that left their process group).
func webkitKillByToken(token string) {
	me := os.Getpid()
	for round := 0; round < 3; round++ {
		found := false
		ents, err := os.ReadDir("/proc")
		if err != nil {
			return
		}
		for _, e := range ents {
			pid, err := strconv.Atoi(e.Name())
			if err != nil || pid == me {
				continue
			}
			b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "environ"))
			if err != nil {
				continue
			}
			for _, kv := range bytes.Split(b, []byte{0}) {
				if string(kv) == token {
					syscall.Kill(pid, syscall.SIGKILL)
					found = true
					break
				}
			}
		}
		if !found {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// liveWebKitProcesses counts processes carrying the token (tests).
func liveWebKitProcesses(token string) int {
	n := 0
	ents, _ := os.ReadDir("/proc")
	for _, e := range ents {
		if _, err := strconv.Atoi(e.Name()); err != nil {
			continue
		}
		b, err := os.ReadFile(filepath.Join("/proc", e.Name(), "environ"))
		if err != nil {
			continue
		}
		if bytes.Contains(b, []byte("ORACLE_WEBKIT_TOKEN="+token+"\x00")) {
			n++
		}
	}
	return n
}

// wkError is a WebDriver error response.
type wkError struct {
	Status  int
	Code    string
	Message string
}

func (e *wkError) Error() string {
	return fmt.Sprintf("webdriver %s: %s", e.Code, firstLine(e.Message))
}

// wkMaxResponse bounds a response body (screenshots are the largest).
const wkMaxResponse = 64 << 20

// do performs one HTTP request and decodes the "value" member into out.
func (s *wkSession) do(ctx context.Context, method, url string, body any, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	} else if method == "POST" {
		rd = strings.NewReader("{}")
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return err
	}
	if rd != nil {
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
	}
	resp, err := s.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, wkMaxResponse+1))
	if err != nil {
		return err
	}
	if len(b) > wkMaxResponse {
		return errors.New("webdriver: response too large")
	}
	var env struct {
		Value json.RawMessage `json:"value"`
	}
	if err := json.Unmarshal(b, &env); err != nil {
		return fmt.Errorf("webdriver: bad response (HTTP %d): %.200s", resp.StatusCode, b)
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error   string `json:"error"`
			Message string `json:"message"`
		}
		json.Unmarshal(env.Value, &e)
		return &wkError{Status: resp.StatusCode, Code: e.Error, Message: e.Message}
	}
	if out != nil && len(env.Value) > 0 {
		return json.Unmarshal(env.Value, out)
	}
	return nil
}

// cmd sends a session command (path relative to /session/{id}).
func (s *wkSession) cmd(ctx context.Context, method, path string, body any, out any) error {
	err := s.do(ctx, method, s.base+"/session/"+s.sid+path, body, out)
	if err != nil {
		var we *wkError
		if !errors.As(err, &we) {
			s.broken = true // transport failure or hang: start afresh next time
		} else if we.Code == "invalid session id" || we.Code == "no such window" || we.Code == "session not created" {
			s.broken = true // the browser went away
		}
	}
	return err
}

// Xvfb screen size; its pointer starts (and stays: WebDriver input is
// synthesized inside WebKit) at the centre.
const (
	wkScreenW = 1600
	wkScreenH = 1200
)

// wkWindowX places a window of outer width ow so it covers the X pointer.
// Xvfb runs no window manager and its focus mode is PointerRoot, so the
// window under the pointer is the one with keyboard focus: without this,
// document.hasFocus() is false and focus/blur behave as in a background
// tab (Chromium emulates a focused tab and our engine's page is focused).
func wkWindowX(ow int) int {
	x := wkScreenW/2 - ow/2
	if x < 0 {
		x = 0
	}
	return x
}

// focusWindow makes the session's window the current WebDriver window
// (keyboard focus itself comes from wkWindowX).
func (s *wkSession) focusWindow(ctx context.Context) error {
	if s.handle == "" {
		if err := s.cmd(ctx, "GET", "/window", nil, &s.handle); err != nil {
			return fmt.Errorf("webkit: get window handle: %v", err)
		}
	}
	if err := s.cmd(ctx, "POST", "/window", map[string]any{"handle": s.handle}, nil); err != nil {
		return fmt.Errorf("webkit: switch to window: %v", err)
	}
	return nil
}

// innerSize returns [innerWidth, innerHeight].
func (s *wkSession) innerSize(ctx context.Context) (int, int, error) {
	var v []int
	if err := s.cmd(ctx, "POST", "/execute/sync", map[string]any{"script": "return [innerWidth, innerHeight]", "args": []any{}}, &v); err != nil {
		return 0, 0, err
	}
	if len(v) != 2 {
		return 0, 0, fmt.Errorf("webkit: bad viewport size %v", v)
	}
	return v[0], v[1], nil
}

// setViewport sizes the window so the viewport is exactly w×h CSS px.
// WebDriver only sets the outer window rect, so the browser chrome is
// measured and the request corrected until the viewport matches.
func (s *wkSession) setViewport(ctx context.Context, w, h int) error {
	if s.curW == w && s.curH == h {
		return nil
	}
	var lastW, lastH int
	for attempt := 0; attempt < 6; attempt++ {
		var rect struct {
			Width  int `json:"width"`
			Height int `json:"height"`
		}
		if err := s.cmd(ctx, "POST", "/window/rect", map[string]any{"x": wkWindowX(w + s.chromeW), "y": 0, "width": w + s.chromeW, "height": h + s.chromeH}, &rect); err != nil {
			return fmt.Errorf("webkit: set window rect: %v", err)
		}
		// the resize reaches the web process asynchronously: poll until
		// the expected size shows or the size is stable
		var iw, ih, pw, ph int
		var err error
		for k := 0; k < 50; k++ {
			iw, ih, err = s.innerSize(ctx)
			if err != nil {
				return err
			}
			if rect.Width-iw == s.chromeW && rect.Height-ih == s.chromeH {
				break
			}
			if k >= 5 && iw == pw && ih == ph {
				break
			}
			pw, ph = iw, ih
			time.Sleep(20 * time.Millisecond)
		}
		if iw == w && ih == h {
			s.curW, s.curH = w, h
			return nil
		}
		lastW, lastH = iw, ih
		if rect.Width > 0 && rect.Height > 0 {
			s.chromeW, s.chromeH = rect.Width-iw, rect.Height-ih
		}
	}
	s.curW, s.curH = 0, 0
	return fmt.Errorf("webkit: cannot get a %dx%d viewport (got %dx%d, window chrome %dx%d)", w, h, lastW, lastH, s.chromeW, s.chromeH)
}

// ---------------------------------------------------------------------------
// Pages

type wkPage struct {
	wk        *WebKit
	s         *wkSession
	closeOnce sync.Once
}

// Navigate loads url and waits for the load event (bounded by the
// session's page-load timeout; a timeout is not an error: the harness'
// settle polling decides).
func (p *wkPage) Navigate(ctx context.Context, url string) error {
	err := p.s.cmd(ctx, "POST", "/url", map[string]any{"url": url}, nil)
	var we *wkError
	if errors.As(err, &we) && we.Code == "timeout" {
		return nil
	}
	return err
}

// wkEvalWrapper evaluates arguments[0] as an expression in global scope and
// returns its JSON text (through the monitor's saved JSON.stringify when
// present, so fixtures cannot corrupt it); thenables are awaited.
const wkEvalWrapper = `var K=window.__oracleJSON||{stringify:JSON.stringify};` +
	`var r=(0,eval)('('+arguments[0]+'\n)');` +
	`function enc(v){var s=K.stringify(v);return s===undefined?'null':s;}` +
	`if(r!==null&&(typeof r==='object'||typeof r==='function')&&typeof r.then==='function')return r.then(enc);` +
	`return enc(r);`

// Eval evaluates expr and returns its value as JSON.
func (p *wkPage) Eval(ctx context.Context, expr string) (json.RawMessage, error) {
	var s *string
	err := p.s.cmd(ctx, "POST", "/execute/sync", map[string]any{"script": wkEvalWrapper, "args": []any{expr}}, &s)
	if err != nil {
		var we *wkError
		if errors.As(err, &we) && we.Code == "javascript error" {
			return nil, fmt.Errorf("evaluation threw: %s", we.Message)
		}
		return nil, err
	}
	if s == nil {
		return json.RawMessage("null"), nil
	}
	if !json.Valid([]byte(*s)) {
		return nil, fmt.Errorf("webkit: evaluation returned invalid JSON %.100q", *s)
	}
	return json.RawMessage(*s), nil
}

// Screenshot returns the viewport as PNG.
func (p *wkPage) Screenshot(ctx context.Context) ([]byte, error) {
	var b64 string
	if err := p.s.cmd(ctx, "GET", "/screenshot", nil, &b64); err != nil {
		return nil, err
	}
	return base64.StdEncoding.DecodeString(b64)
}

// Activate: every session has its own X display, so its window keeps
// focus.
func (p *wkPage) Activate(ctx context.Context) error { return nil }

// SupportsStep: WebDriver cannot insert text without key events.
func (p *wkPage) SupportsStep(do string) bool { return do != "insert" }

// Dispatch performs the actions with POST /actions. Held buttons and keys
// persist across calls (they are released when the page closes).
func (p *wkPage) Dispatch(ctx context.Context, acts []inputAction) error {
	src, err := webdriverActions(acts)
	if err != nil {
		return err
	}
	if len(src) == 0 {
		return nil
	}
	return p.s.cmd(ctx, "POST", "/actions", map[string]any{"actions": src}, nil)
}

// ProtocolErrors: classic WebDriver has no event channel.
func (p *wkPage) ProtocolErrors() []string { return nil }

// Close resets the session (storage cleared, input released, back to
// about:blank) and returns it to the pool.
func (p *wkPage) Close() {
	p.closeOnce.Do(func() {
		s := p.s
		if !s.broken {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			s.cmd(ctx, "POST", "/execute/sync", map[string]any{"script": "try{localStorage.clear();sessionStorage.clear();}catch(e){}", "args": []any{}}, nil)
			s.cmd(ctx, "DELETE", "/cookie", nil, nil)
			if err := s.cmd(ctx, "POST", "/url", map[string]any{"url": "about:blank"}, nil); err != nil {
				s.broken = true
			} else {
				// release held keys/buttons and park the pointer on the
				// blank page, so the next page starts without hover state
				s.cmd(ctx, "DELETE", "/actions", nil, nil)
				park := []map[string]any{{"type": "pointer", "id": "oracle-mouse", "parameters": map[string]any{"pointerType": "mouse"},
					"actions": []map[string]any{{"type": "pointerMove", "x": 0, "y": 0, "origin": "viewport", "duration": 0}}}}
				s.cmd(ctx, "POST", "/actions", map[string]any{"actions": park}, nil)
				s.cmd(ctx, "DELETE", "/actions", nil, nil)
			}
			if ctx.Err() != nil {
				s.broken = true
			}
			cancel()
		}
		p.wk.mu.Lock()
		closed := p.wk.closed
		p.wk.mu.Unlock()
		if !closed {
			p.wk.pool <- s
		}
	})
}
