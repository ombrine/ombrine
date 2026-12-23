package chromium

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// MaxReportBytes caps one report or Eval result decoded by this package.
const MaxReportBytes = 8 << 20

// oracleDisabledFeatures is the --disable-features list of the headless
// defaults (the same as internal/oracle's). Chromium honours only one
// --disable-features switch (the last), so DisableMDNS repeats these.
const oracleDisabledFeatures = "Translate,MediaRouter,OptimizationHints,AutofillServerCommunication"

// Options configure Launch. The zero value is a headless Chromium with
// fake camera and microphone and auto-accepted permission prompts.
type Options struct {
	// Exe is the Chromium executable; "" uses FindChromium.
	Exe string
	// TmpRoot is where the temporary profile directory is created; ""
	// uses $TMPDIR/browsergo-rtc-chromium.
	TmpRoot string
	// FakeVideo / FakeAudio: files played by the fake devices
	// (--use-file-for-fake-video-capture: .y4m or .mjpeg;
	// --use-file-for-fake-audio-capture: .wav). Empty: Chromium's
	// built-in pattern and beep.
	FakeVideo, FakeAudio string
	// DisableMDNS exposes host candidates as IP addresses instead of
	// .local names (--disable-features=WebRtcHideLocalIpsWithMdns). Needed
	// when a page sends without getUserMedia (fake=1) and the host has no
	// working multicast DNS.
	DisableMDNS bool
	// IPHandlingPolicy sets --force-webrtc-ip-handling-policy (default,
	// default_public_and_private_interfaces,
	// default_public_interface_only, disable_non_proxied_udp); "" omits it.
	IPHandlingPolicy string
	// RTPDump enables clear RTP dumps in the log
	// (--force-fieldtrials=WebRTC-Debugging-RtpDump/Enabled/).
	RTPDump bool
	// NoLoopback omits --allow-loopback-in-peer-connection.
	NoLoopback bool
	// ExtraArgs are appended last.
	ExtraArgs []string
}

// Args returns the switches Launch adds to the headless defaults (those
// of internal/oracle's launcher).
func (o Options) Args() []string {
	args := []string{
		"--use-fake-device-for-media-stream",
		"--use-fake-ui-for-media-stream",
		"--autoplay-policy=no-user-gesture-required",
	}
	if !o.NoLoopback {
		args = append(args, "--allow-loopback-in-peer-connection")
	}
	if o.FakeVideo != "" {
		args = append(args, "--use-file-for-fake-video-capture="+o.FakeVideo)
	}
	if o.FakeAudio != "" {
		args = append(args, "--use-file-for-fake-audio-capture="+o.FakeAudio)
	}
	if o.DisableMDNS {
		args = append(args, "--disable-features="+oracleDisabledFeatures+",WebRtcHideLocalIpsWithMdns")
	}
	if o.IPHandlingPolicy != "" {
		args = append(args, "--force-webrtc-ip-handling-policy="+o.IPHandlingPolicy)
	}
	if o.RTPDump {
		args = append(args, "--force-fieldtrials=WebRTC-Debugging-RtpDump/Enabled/")
	}
	return append(args, o.ExtraArgs...)
}

// Browser is one running Chromium.
type Browser struct {
	c *cdp
}

// Launch starts Chromium with o.
func Launch(o Options) (*Browser, error) {
	exe := o.Exe
	if exe == "" {
		exe = FindChromium()
	}
	if exe == "" {
		return nil, errors.New("chromium: executable not found (set $CHROME)")
	}
	for _, f := range []string{o.FakeVideo, o.FakeAudio} {
		if f != "" {
			if _, err := os.Stat(f); err != nil {
				return nil, fmt.Errorf("chromium: fake capture file: %w", err)
			}
		}
	}
	root := o.TmpRoot
	if root == "" {
		root = filepath.Join(os.TempDir(), "browsergo-rtc-chromium")
	}
	c, err := launch(exe, root, o.Args())
	if err != nil {
		return nil, fmt.Errorf("chromium: %w", err)
	}
	return &Browser{c: c}, nil
}

// Version is Chromium's product string, e.g. "HeadlessChrome/156.0.7631.0".
func (b *Browser) Version() string { return b.c.version }

// Close stops Chromium and removes its temporary profile.
func (b *Browser) Close() { b.c.close() }

// Peer is one page (tab) of a Browser.
type Peer struct {
	b       *Browser
	target  string
	session string
	URL     string
}

// OpenPeer opens a new window (1280x800) and navigates it to pageURL.
func (b *Browser) OpenPeer(ctx context.Context, pageURL string) (*Peer, error) {
	var tr struct {
		TargetID string `json:"targetId"`
	}
	if err := b.c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank", "newWindow": true, "width": 1280, "height": 800}, &tr); err != nil {
		return nil, fmt.Errorf("chromium: new tab: %w", err)
	}
	p := &Peer{b: b, target: tr.TargetID, URL: pageURL}
	var ar struct {
		SessionID string `json:"sessionId"`
	}
	if err := b.c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tr.TargetID, "flatten": true}, &ar); err != nil {
		p.Close()
		return nil, fmt.Errorf("chromium: attach: %w", err)
	}
	p.session = ar.SessionID
	for _, s := range []struct {
		m string
		p any
	}{
		{"Page.enable", nil},
		{"Emulation.setDeviceMetricsOverride", map[string]any{"width": 1280, "height": 800, "deviceScaleFactor": 1, "mobile": false}},
		// Both peers' pages stay "focused" so nothing is throttled.
		{"Emulation.setFocusEmulationEnabled", map[string]any{"enabled": true}},
	} {
		if err := p.call(ctx, s.m, s.p, nil); err != nil {
			p.Close()
			return nil, fmt.Errorf("chromium: %s: %w", s.m, err)
		}
	}
	var nav struct {
		ErrorText string `json:"errorText"`
	}
	if err := p.call(ctx, "Page.navigate", map[string]any{"url": pageURL}, &nav); err != nil || nav.ErrorText != "" {
		p.Close()
		if err == nil {
			err = errors.New(nav.ErrorText)
		}
		return nil, fmt.Errorf("chromium: navigate %s: %w", pageURL, err)
	}
	return p, nil
}

func (p *Peer) call(ctx context.Context, method string, params, out any) error {
	return p.b.c.call(ctx, p.session, method, params, out)
}

// Call sends a raw DevTools command on the page's session.
func (p *Peer) Call(ctx context.Context, method string, params, out any) error {
	return p.call(ctx, method, params, out)
}

// Close closes the tab.
func (p *Peer) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	p.b.c.call(ctx, "", "Target.closeTarget", map[string]any{"targetId": p.target}, nil)
}

// evalRaw runs Runtime.evaluate (awaiting promises, by value).
func (p *Peer) evalRaw(ctx context.Context, expr string) (json.RawMessage, error) {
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
	if err := p.call(ctx, "Runtime.evaluate", map[string]any{
		"expression": expr, "returnByValue": true, "awaitPromise": true,
	}, &r); err != nil {
		return nil, err
	}
	if d := r.ExceptionDetails; d != nil {
		msg := d.Text
		if d.Exception != nil && d.Exception.Description != "" {
			msg = d.Exception.Description
		}
		return nil, fmt.Errorf("evaluation threw: %s", short(msg))
	}
	if r.Result.Type == "undefined" || len(r.Result.Value) == 0 {
		return json.RawMessage("null"), nil
	}
	return r.Result.Value, nil
}

// Eval evaluates a JS expression (promises are awaited) and returns its
// JSON value. Values JSON cannot carry (NaN, -Infinity) come back as
// null; wrap the expression in JSON.stringify when that matters.
func (p *Peer) Eval(ctx context.Context, js string) (json.RawMessage, error) {
	v, err := p.evalRaw(ctx, js)
	if err != nil {
		return nil, err
	}
	if len(v) > MaxReportBytes {
		return nil, fmt.Errorf("chromium: eval result of %d bytes exceeds %d", len(v), MaxReportBytes)
	}
	return v, nil
}

// EvalJSON evaluates js in the page (awaiting a promise result),
// serialises the value with JSON.stringify there and returns the
// resulting document (null when js is undefined).
func (p *Peer) EvalJSON(ctx context.Context, js string) (json.RawMessage, error) {
	v, err := p.Eval(ctx, "Promise.resolve(("+js+")).then(v => JSON.stringify(v))")
	if err != nil {
		return nil, err
	}
	var s *string
	if err := json.Unmarshal(v, &s); err != nil {
		return nil, fmt.Errorf("chromium: stringify result: %w", err)
	}
	if s == nil {
		return json.RawMessage("null"), nil
	}
	if len(*s) > MaxReportBytes {
		return nil, fmt.Errorf("chromium: JSON of %d bytes exceeds %d", len(*s), MaxReportBytes)
	}
	return json.RawMessage(*s), nil
}

// Report evaluates window.__rtcReport() and parses it. A page without
// the function, or not ready yet, gives a Report with Ready false.
func (p *Peer) Report(ctx context.Context) (Report, error) {
	raw, err := p.EvalJSON(ctx, "window.__rtcReport ? window.__rtcReport() : {ready: false}")
	if err != nil {
		return Report{}, err
	}
	return ParseReport(raw)
}

// WaitFor polls the JS boolean expression cond every 100 ms (or slower
// while an evaluation is in flight) until it is truthy, the timeout
// passes or ctx ends. Exceptions in cond count as false; the last one is
// reported on timeout.
func (p *Peer) WaitFor(ctx context.Context, cond string, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	expr := "(() => { try { return !!(" + cond + "); } catch (e) { return 'threw: ' + e; } })()"
	var last string
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		v, err := p.evalRaw(ctx, expr)
		switch {
		case err != nil:
			last = err.Error()
		case bytes.Equal(v, []byte("true")):
			return nil
		default:
			last = string(v)
			if len(last) > 200 {
				last = last[:200]
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("chromium: waiting for %q: %w (last: %s)", short(cond), ctx.Err(), last)
		case <-tick.C:
		}
	}
}

func short(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}

// Screenshot captures the CSS-pixel rectangle (x, y, w, h) of the page;
// w or h <= 0 captures the viewport.
func (p *Peer) Screenshot(ctx context.Context, x, y, w, h float64) (image.Image, error) {
	params := map[string]any{"format": "png", "fromSurface": true}
	if w > 0 && h > 0 {
		params["clip"] = map[string]any{"x": x, "y": y, "width": w, "height": h, "scale": 1}
	}
	var r struct {
		Data []byte `json:"data"`
	}
	if err := p.call(ctx, "Page.captureScreenshot", params, &r); err != nil {
		return nil, err
	}
	if len(r.Data) > MaxReportBytes*4 {
		return nil, errors.New("chromium: screenshot too large")
	}
	return png.Decode(bytes.NewReader(r.Data))
}
