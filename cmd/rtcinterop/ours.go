package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"os/exec"
	"strings"
	"sync"
	"time"

	"browser/internal/rtctest/chromium"
)

// pagePeer is one call.html page of the matrix: a Chromium tab
// (*chromium.Peer) or our browser (oursPeer).
type pagePeer interface {
	Eval(ctx context.Context, js string) (json.RawMessage, error)
	EvalJSON(ctx context.Context, js string) (json.RawMessage, error)
	Report(ctx context.Context) (chromium.Report, error)
	WaitFor(ctx context.Context, cond string, timeout time.Duration) error
	Screenshot(ctx context.Context, x, y, w, h float64) (image.Image, error)
	Close()
}

// pageHost opens call.html pages.
type pageHost interface {
	OpenPeer(ctx context.Context, pageURL string) (pagePeer, error)
}

type chromiumHost struct{ b *chromium.Browser }

func (h chromiumHost) OpenPeer(ctx context.Context, pageURL string) (pagePeer, error) {
	p, err := h.b.OpenPeer(ctx, pageURL)
	if err != nil {
		return nil, err
	}
	return p, nil
}

// oursHost runs our browser (the -browser binary) as a matrix peer: one
// process per page, driven over MCP on stdio (-mcp -mcp-eval) with a
// temporary profile. call.html's fake=1 sources (a canvas captureStream
// and a WebAudio oscillator) feed it, as they feed Chromium.
type oursHost struct{ exe string }

// Bounds on what our browser may send back.
const (
	oursMaxLine   = 32 << 20 // one MCP message (screenshots are base64 PNG)
	oursMaxStderr = 64 << 10 // stderr tail kept for error messages
)

func (h oursHost) OpenPeer(ctx context.Context, pageURL string) (pagePeer, error) {
	cmd := exec.Command(h.exe, "-webrtc", "-use-fake-ui-for-media-stream", "-autoplay-policy=no-user-gesture-required",
		"-mcp", "-mcp-eval", "-mcp-quiet", "-w", "1280", "-h", "800")
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	p := &oursPeer{cmd: cmd, in: stdin, lines: make(chan []byte, 16), done: make(chan struct{})}
	cmd.Stderr = &p.stderr
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("ours: start %s: %w", h.exe, err)
	}
	go p.read(stdout)
	if _, err := p.call(ctx, "initialize", map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "rtcinterop", "version": "1"}}); err != nil {
		p.Close()
		return nil, err
	}
	if err := p.notify("notifications/initialized"); err != nil {
		p.Close()
		return nil, err
	}
	if _, _, err := p.tool(ctx, "browser_navigate", map[string]any{"url": pageURL, "timeout": 30}); err != nil {
		p.Close()
		return nil, fmt.Errorf("ours: navigate %s: %w", pageURL, err)
	}
	return p, nil
}

// tailBuffer keeps the last oursMaxStderr bytes written to it.
type tailBuffer struct {
	mu sync.Mutex
	b  []byte
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if len(t.b) > oursMaxStderr {
		t.b = append(t.b[:0], t.b[len(t.b)-oursMaxStderr:]...)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.b)
}

type oursPeer struct {
	cmd    *exec.Cmd
	in     io.WriteCloser
	lines  chan []byte
	done   chan struct{} // closed when stdout ends
	stderr tailBuffer

	mu     sync.Mutex // one request at a time
	id     int
	closed bool
}

func (p *oursPeer) read(r io.Reader) {
	defer close(p.done)
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), oursMaxLine)
	for sc.Scan() {
		select {
		case p.lines <- append([]byte(nil), sc.Bytes()...):
		case <-time.After(time.Minute): // nobody reads: the peer is closing
			return
		}
	}
}

func (p *oursPeer) exited() error {
	tail := strings.TrimSpace(p.stderr.String())
	if len(tail) > 2000 {
		tail = tail[len(tail)-2000:]
	}
	return fmt.Errorf("ours: browser exited (stderr: %s)", tail)
}

func (p *oursPeer) notify(method string) error {
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method})
	_, err := p.in.Write(append(b, '\n'))
	return err
}

// call sends one JSON-RPC request and waits for its response, skipping
// notifications and stale responses.
func (p *oursPeer) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return nil, errors.New("ours: peer closed")
	}
	p.id++
	id := p.id
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	if err != nil {
		return nil, err
	}
	if _, err := p.in.Write(append(b, '\n')); err != nil {
		return nil, p.exited()
	}
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-p.done:
			// Drain what was read before stdout ended.
			select {
			case line := <-p.lines:
				if res, ok, err := matchResponse(line, id); ok {
					return res, err
				}
				continue
			default:
			}
			return nil, p.exited()
		case line := <-p.lines:
			if res, ok, err := matchResponse(line, id); ok {
				return res, err
			}
		}
	}
}

func matchResponse(line []byte, id int) (json.RawMessage, bool, error) {
	var m struct {
		ID     *int            `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(line, &m) != nil || m.ID == nil || *m.ID != id {
		return nil, false, nil
	}
	if m.Error != nil {
		return nil, true, fmt.Errorf("ours: %s (%d)", m.Error.Message, m.Error.Code)
	}
	return m.Result, true, nil
}

// tool calls an MCP tool and returns its text and images.
func (p *oursPeer) tool(ctx context.Context, name string, args any) (string, [][]byte, error) {
	raw, err := p.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args})
	if err != nil {
		return "", nil, err
	}
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Data string `json:"data"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", nil, fmt.Errorf("ours: %s: %w", name, err)
	}
	var text strings.Builder
	var imgs [][]byte
	for _, c := range res.Content {
		switch c.Type {
		case "text":
			text.WriteString(c.Text)
		case "image":
			if b, err := base64.StdEncoding.DecodeString(c.Data); err == nil {
				imgs = append(imgs, b)
			}
		}
	}
	if res.IsError {
		return "", nil, fmt.Errorf("ours: %s: %s", name, strings.TrimSpace(text.String()))
	}
	return text.String(), imgs, nil
}

// untrustedPayload extracts the page-controlled payload from the
// <untrusted-page-content id=...> block of a tool result.
func untrustedPayload(s string) (string, bool) {
	const open = "<untrusted-page-content"
	i := strings.Index(s, open)
	if i < 0 {
		return "", false
	}
	j := strings.Index(s[i:], ">\n")
	if j < 0 {
		return "", false
	}
	body := s[i+j+2:]
	k := strings.LastIndex(body, "</untrusted-page-content")
	if k < 0 {
		return "", false
	}
	return strings.TrimSpace(body[:k]), true
}

// Eval evaluates js in the page (promises awaited) and returns the
// result as JSON.
func (p *oursPeer) Eval(ctx context.Context, js string) (json.RawMessage, error) {
	text, _, err := p.tool(ctx, "browser_evaluate", map[string]any{"expression": js, "timeout": 30})
	if err != nil {
		return nil, err
	}
	v, ok := untrustedPayload(text)
	if !ok {
		return nil, fmt.Errorf("ours: unexpected evaluate result %q", short(text))
	}
	if v == "" || v == "undefined" {
		return json.RawMessage("null"), nil
	}
	if !json.Valid([]byte(v)) {
		return nil, fmt.Errorf("ours: evaluate result is not JSON: %q", short(v))
	}
	return json.RawMessage(v), nil
}

// EvalJSON is Eval: the MCP tool already returns JSON.
func (p *oursPeer) EvalJSON(ctx context.Context, js string) (json.RawMessage, error) {
	return p.Eval(ctx, js)
}

func (p *oursPeer) Report(ctx context.Context) (chromium.Report, error) {
	raw, err := p.Eval(ctx, "window.__rtcReport ? window.__rtcReport() : {ready: false}")
	if err != nil {
		return chromium.Report{}, err
	}
	return chromium.ParseReport(raw)
}

// WaitFor polls the JS boolean expression cond every 100 ms until it is
// truthy, the timeout passes or ctx ends (as chromium.Peer.WaitFor).
func (p *oursPeer) WaitFor(ctx context.Context, cond string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	expr := "(() => { try { return !!(" + cond + "); } catch (e) { return 'threw: ' + e; } })()"
	var last string
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		v, err := p.Eval(ctx, expr)
		switch {
		case err != nil:
			last = err.Error()
		case bytes.Equal(v, []byte("true")):
			return nil
		default:
			last = string(v)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("ours: waiting for %s: %w (last: %s)", short(cond), ctx.Err(), short(last))
		case <-tick.C:
		}
	}
}

// Screenshot captures the viewport and crops the CSS-pixel rectangle.
func (p *oursPeer) Screenshot(ctx context.Context, x, y, w, h float64) (image.Image, error) {
	raw, err := p.Eval(ctx, "window.innerWidth")
	if err != nil {
		return nil, err
	}
	var iw float64
	if json.Unmarshal(raw, &iw) != nil || iw <= 0 {
		return nil, fmt.Errorf("ours: innerWidth %s", raw)
	}
	_, imgs, err := p.tool(ctx, "browser_screenshot", map[string]any{"format": "png", "max_side": 4096})
	if err != nil {
		return nil, err
	}
	if len(imgs) == 0 {
		return nil, errors.New("ours: screenshot without an image")
	}
	img, err := png.Decode(bytes.NewReader(imgs[0]))
	if err != nil {
		return nil, fmt.Errorf("ours: screenshot: %w", err)
	}
	s := float64(img.Bounds().Dx()) / iw
	r := image.Rect(int(x*s), int(y*s), int((x+w)*s), int((y+h)*s)).Add(img.Bounds().Min).Intersect(img.Bounds())
	if r.Empty() {
		return nil, errors.New("ours: screenshot rectangle outside the viewport")
	}
	sub, ok := img.(interface {
		SubImage(image.Rectangle) image.Image
	})
	if !ok {
		return nil, errors.New("ours: screenshot image cannot be cropped")
	}
	return sub.SubImage(r), nil
}

// Close ends the MCP session and the process (killed after 5 s).
func (p *oursPeer) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	p.mu.Unlock()
	p.in.Close()
	exited := make(chan struct{})
	go func() { p.cmd.Wait(); close(exited) }()
	select {
	case <-exited:
	case <-time.After(5 * time.Second):
		p.cmd.Process.Kill()
		<-exited
	}
}

func short(s string) string {
	if len(s) > 300 {
		return s[:300] + "..."
	}
	return s
}
