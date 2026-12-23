package chromium

// A minimal DevTools client: launch, flattened sessions, commands. It
// mirrors internal/oracle's (same headless switches) but does not import
// that package, which links the whole browser engine (and so every rtc
// package under construction) into this harness.

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

// FindChromium returns the Chromium executable: $CHROME, /usr/bin/chromium,
// /bin/chromium, or chromium / chromium-browser / google-chrome on $PATH.
// "" if none.
func FindChromium() string {
	if c := os.Getenv("CHROME"); c != "" {
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
		return ""
	}
	for _, p := range []string{"/usr/bin/chromium", "/bin/chromium"} {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	for _, n := range []string{"chromium", "chromium-browser", "google-chrome"} {
		if p, err := exec.LookPath(n); err == nil {
			return p
		}
	}
	return ""
}

// headlessArgs are the browser switches of internal/oracle's launcher
// that matter here (profile and debugging port are added by launch).
var headlessArgs = []string{
	"--headless=new",
	"--remote-debugging-port=0",
	"--remote-debugging-address=127.0.0.1",
	// golang.org/x/net/websocket always sends an Origin header, which
	// DevTools rejects unless allowed; no web page can have this origin.
	"--remote-allow-origins=" + cdpOrigin,
	"--no-first-run",
	"--no-default-browser-check",
	"--disable-gpu",
	"--disable-extensions",
	"--disable-component-extensions-with-background-pages",
	"--disable-background-networking",
	"--disable-sync",
	"--disable-default-apps",
	"--disable-features=" + oracleDisabledFeatures,
	"--metrics-recording-only",
	"--no-proxy-server",
	"--mute-audio",
	"--disable-background-timer-throttling",
	"--disable-renderer-backgrounding",
	"--disable-backgrounding-occluded-windows",
	"--disable-ipc-flooding-protection",
	"--password-store=basic",
	"--use-mock-keychain",
}

// argv is the full command line for profile dir with extra switches.
func argv(profile string, extra []string) []string {
	a := append([]string(nil), headlessArgs...)
	a = append(a, "--user-data-dir="+profile)
	a = append(a, extra...)
	return append(a, "about:blank")
}

type cdpError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    string `json:"data"`
}

type cdpMessage struct {
	ID        int64           `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     *cdpError       `json:"error"`
}

type cdpResult struct {
	result json.RawMessage
	err    *cdpError
}

type cdp struct {
	cmd     *exec.Cmd
	profile string
	ws      *websocket.Conn
	version string
	exited  chan struct{}

	mu      sync.Mutex
	nextID  int64
	pending map[int64]chan cdpResult
	readErr error
	closed  bool

	stderrMu sync.Mutex
	stderr   []string

	closeOnce sync.Once
}

// cdpOrigin is the Origin of our DevTools WebSocket.
const cdpOrigin = "http://rtctest-cdp.invalid"

var devtoolsRe = regexp.MustCompile(`DevTools listening on (ws://\S+)`)

// launch starts exe with a fresh profile under root and connects.
func launch(exe, root string, extra []string) (*cdp, error) {
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, err
	}
	profile, err := os.MkdirTemp(root, "rtc-chromium-")
	if err != nil {
		return nil, err
	}
	cmd := exec.Command(exe, argv(profile, extra)...)
	setProcAttr(cmd)
	cmd.Stdout = io.Discard
	cmd.Env = append(os.Environ(), "CHROME_LOG_FILE=/dev/null")
	errPipe, err := cmd.StderrPipe()
	if err == nil {
		err = cmd.Start()
	}
	if err != nil {
		os.Remove(profile) // still empty: nothing ran in it
		return nil, err
	}
	c := &cdp{cmd: cmd, profile: profile, pending: map[int64]chan cdpResult{}, exited: make(chan struct{})}
	go func() { cmd.Wait(); close(c.exited) }()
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
		io.Copy(io.Discard, errPipe)
	}()
	var wsURL string
	select {
	case u, ok := <-urlCh:
		if !ok {
			c.close()
			return nil, fmt.Errorf("chromium exited before DevTools startup: %s", c.stderrTail())
		}
		wsURL = u
	case <-time.After(30 * time.Second):
		c.close()
		return nil, fmt.Errorf("chromium DevTools startup timed out: %s", c.stderrTail())
	}
	ws, err := websocket.Dial(wsURL, "", cdpOrigin)
	if err != nil {
		c.close()
		return nil, fmt.Errorf("devtools dial: %w", err)
	}
	ws.MaxPayloadBytes = 64 << 20
	c.ws = ws
	go c.readLoop()
	var ver struct {
		Product string `json:"product"`
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := c.call(ctx, "", "Browser.getVersion", nil, &ver); err != nil {
		c.close()
		return nil, err
	}
	c.version = ver.Product
	return c, nil
}

func (c *cdp) stderrTail() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	n := min(len(c.stderr), 8)
	return strings.Join(c.stderr[len(c.stderr)-n:], " | ")
}

func (c *cdp) readLoop() {
	for {
		var b []byte
		err := websocket.Message.Receive(c.ws, &b)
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
		if json.Unmarshal(b, &m) != nil || m.ID == 0 {
			continue // events are not used
		}
		c.mu.Lock()
		ch := c.pending[m.ID]
		delete(c.pending, m.ID)
		c.mu.Unlock()
		if ch != nil {
			ch <- cdpResult{result: m.Result, err: m.Error}
		}
	}
}

// call sends a command (on a flattened session if session != "") and
// decodes its result into out (may be nil). Without a ctx deadline it
// gives up after 30 s.
func (c *cdp) call(ctx context.Context, session, method string, params, out any) error {
	if params == nil {
		params = struct{}{}
	}
	c.mu.Lock()
	if c.closed || c.readErr != nil || c.ws == nil {
		err := c.readErr
		c.mu.Unlock()
		if err == nil {
			err = errors.New("closed")
		}
		return fmt.Errorf("devtools %s: %w", method, err)
	}
	c.nextID++
	id := c.nextID
	ch := make(chan cdpResult, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	req := map[string]any{"id": id, "method": method, "params": params}
	if session != "" {
		req["sessionId"] = session
	}
	b, err := json.Marshal(req)
	if err != nil {
		return err
	}
	if err := websocket.Message.Send(c.ws, string(b)); err != nil {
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
			return fmt.Errorf("devtools %s: connection lost: %s", method, c.stderrTail())
		}
		if r.err != nil {
			return fmt.Errorf("devtools %s: %s %s", method, r.err.Message, r.err.Data)
		}
		if out != nil && len(r.result) > 0 {
			return json.Unmarshal(r.result, out)
		}
		return nil
	case <-ctx.Done():
		c.mu.Lock()
		delete(c.pending, id)
		c.mu.Unlock()
		return fmt.Errorf("devtools %s: %w", method, ctx.Err())
	}
}

// close asks Chromium to quit, then kills its process group, and removes
// the temporary profile it created. Idempotent.
func (c *cdp) close() {
	c.closeOnce.Do(func() {
		c.mu.Lock()
		c.closed = true
		c.mu.Unlock()
		if c.ws != nil {
			req, _ := json.Marshal(map[string]any{"id": int64(1) << 40, "method": "Browser.close", "params": struct{}{}})
			websocket.Message.Send(c.ws, string(req))
		}
		select {
		case <-c.exited:
		case <-time.After(3 * time.Second):
		}
		killTree(c.cmd)
		select {
		case <-c.exited:
		case <-time.After(3 * time.Second):
		}
		if c.ws != nil {
			c.ws.Close()
		}
		// The profile is a directory this process created with
		// MkdirTemp; nothing else lives there.
		if c.profile != "" && strings.Contains(c.profile, "rtc-chromium-") {
			os.RemoveAll(c.profile)
		}
	})
}
