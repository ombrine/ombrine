//go:build linux

package soak

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"
	"time"
	"unicode"

	"browser/platform"
	"browser/ui"
)

// driver sends a person's input to the browser's headless windows: the
// keyboard shortcuts, address bar, mouse and wheel of the GUI, so that
// every action goes through ui and engine as in a real session. It finds
// click targets by evaluating JavaScript in the page (the input itself
// is never synthesized in the page).
type driver struct {
	ctx context.Context
	h   *ui.DevHandle
	ev  *eventLog
	lat *latency

	tr *tabTracker

	mu     sync.Mutex
	wins   []*window // every window opened, in order
	winMap []*window // DevTab.Window -> window, from the last snapshot
}

var errNoTab = errors.New("soak: no active tab")

const (
	platformAlt       = platform.ModAlt
	platformCtrlShift = platform.ModCtrl | platform.ModShift
)

// newPlatformWindow is DevHooks.NewWindow (and the first window).
func (d *driver) newPlatformWindow(_ string, w, h int) (platform.Window, error) {
	win := newWindow(w, h)
	d.mu.Lock()
	d.wins = append(d.wins, win)
	d.mu.Unlock()
	return win, nil
}

// win returns the window with index i in the last snapshot.
func (d *driver) win(i int) *window {
	d.mu.Lock()
	defer d.mu.Unlock()
	if i < 0 || i >= len(d.winMap) {
		return nil
	}
	return d.winMap[i]
}

func (d *driver) snapshot() ui.DevSnapshot {
	ctx, cancel := context.WithTimeout(d.ctx, 10*time.Second)
	defer cancel()
	s := d.h.Snapshot(ctx)
	m := make([]*window, len(s.Wins))
	for i, pw := range s.Wins {
		m[i], _ = pw.(*window)
	}
	d.mu.Lock()
	d.winMap = m
	d.mu.Unlock()
	if d.tr != nil {
		d.tr.update(s)
	}
	return s
}

// active returns the active tab of window wi.
func (d *driver) active(wi int) (ui.DevTab, bool) {
	for _, t := range d.snapshot().Tabs {
		if t.Window == wi && t.Active {
			return t, true
		}
	}
	return ui.DevTab{}, false
}

func (d *driver) inject(wi int, e platform.Event) {
	if w := d.win(wi); w != nil {
		w.Inject(e)
	}
}

// key presses and releases a key in window wi.
func (d *driver) key(wi int, key, code string, mods platform.Mods) {
	text := ""
	if r := []rune(key); len(r) == 1 && mods&(platform.ModCtrl|platform.ModAlt) == 0 && unicode.IsPrint(r[0]) {
		text = key
	}
	d.inject(wi, platform.KeyEvent{Key: key, Code: code, Text: text, Mods: mods, Down: true})
	d.inject(wi, platform.KeyEvent{Key: key, Code: code, Mods: mods, Down: false})
}

func (d *driver) ctrl(wi int, key string) {
	d.key(wi, key, "Key"+strings.ToUpper(key), platform.ModCtrl)
}

// quit presses Ctrl+Q in the first window. A run stopped early (a signal,
// a usage limit) has cancelled d.ctx, and a snapshot taken with it lists
// no windows, so the key would go nowhere and the browser would never be
// asked to quit: refresh the window list with a live context first.
// (Call it once the session and the sampler have stopped.)
func (d *driver) quit() {
	d.ctx = context.Background()
	d.snapshot()
	d.ctrl(0, "q")
}

// typeText types s key by key with pace between keys; with sel != nil
// the time from each key to the next presented frame is recorded there.
func (d *driver) typeText(wi int, s string, pace time.Duration, sel func(*latSet) *[]time.Duration) {
	w := d.win(wi)
	for _, r := range s {
		k := string(r)
		code := ""
		if r >= 'a' && r <= 'z' {
			code = "Key" + strings.ToUpper(k)
		}
		t0 := time.Now()
		d.key(wi, k, code, 0)
		if sel != nil && w != nil {
			if t, ok := w.waitPresent(t0, image.Rectangle{}, 500*time.Millisecond); ok {
				d.lat.add(sel, t.Sub(t0))
			} else {
				d.lat.miss()
			}
		}
		sleep(d.ctx, pace)
	}
}

func (d *driver) click(wi, x, y int) {
	d.inject(wi, platform.MouseEvent{X: x, Y: y, Kind: platform.MouseMove})
	sleep(d.ctx, 30*time.Millisecond)
	d.inject(wi, platform.MouseEvent{X: x, Y: y, Button: 0, Buttons: platform.ButtonsLeft, Kind: platform.MouseDown})
	sleep(d.ctx, 40*time.Millisecond)
	d.inject(wi, platform.MouseEvent{X: x, Y: y, Button: 0, Buttons: 0, Kind: platform.MouseUp})
}

// pageRect is the page area of tab t in its window.
func (d *driver) pageRect(t ui.DevTab) image.Rectangle {
	w := d.win(t.Window)
	if w == nil {
		return image.Rectangle{}
	}
	ww, wh := w.Size()
	return image.Rect(t.PageOrigin.X, t.PageOrigin.Y, ww, wh)
}

// scroll sends n wheel events of 100 px over the page of window wi's
// active tab (pace 40 ms), recording input-to-frame latency and frame
// intervals; probe books them under the latency probe.
func (d *driver) scroll(wi, n int, up, probe bool) error {
	t, ok := d.active(wi)
	if !ok {
		return errNoTab
	}
	w := d.win(wi)
	area := d.pageRect(t)
	x, y := area.Min.X+area.Dx()/2, area.Min.Y+area.Dy()/2
	dy := 100.0
	if up {
		dy = -100
	}
	w.record()
	for i := 0; i < n && d.ctx.Err() == nil; i++ {
		t0 := time.Now()
		d.inject(wi, platform.WheelEvent{X: x, Y: y, DY: dy, DeltaMode: platform.DeltaPixel})
		if ft, ok := w.waitPresent(t0, area, 500*time.Millisecond); ok {
			if probe {
				d.lat.add(selProbeWheel, ft.Sub(t0))
			} else {
				d.lat.add(selWheel, ft.Sub(t0))
			}
		} else {
			d.lat.miss()
		}
		sleep(d.ctx, 40*time.Millisecond-time.Since(t0))
	}
	sleep(d.ctx, 200*time.Millisecond)
	fr := w.stopRecord()
	for i := 1; i < len(fr); i++ {
		if probe {
			d.lat.add(selProbeFrame, fr[i].Sub(fr[i-1]))
		} else {
			d.lat.add(selFrame, fr[i].Sub(fr[i-1]))
		}
	}
	return nil
}

// waitLoad waits until window wi's active tab has stopped loading (at
// most timeout), then lets it settle.
func (d *driver) waitLoad(wi int, timeout time.Duration) error {
	sleep(d.ctx, 300*time.Millisecond) // the navigation starts
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) && d.ctx.Err() == nil {
		if t, ok := d.active(wi); ok && !t.Loading {
			sleep(d.ctx, time.Second)
			return nil
		}
		sleep(d.ctx, 250*time.Millisecond)
	}
	return fmt.Errorf("still loading after %v", timeout)
}

// navigate loads u in window wi's active tab through the address bar.
func (d *driver) navigate(wi int, u string) error {
	d.ctrl(wi, "l")
	sleep(d.ctx, 50*time.Millisecond)
	d.ctrl(wi, "a")
	d.typeText(wi, u, 4*time.Millisecond, nil)
	d.key(wi, "Enter", "Enter", 0)
	return d.waitLoad(wi, 45*time.Second)
}

// newTab opens a tab in window wi (Ctrl+T) and loads u there.
func (d *driver) newTab(wi int, u string) error {
	d.ctrl(wi, "t")
	sleep(d.ctx, 150*time.Millisecond)
	d.typeText(wi, u, 4*time.Millisecond, nil)
	d.key(wi, "Enter", "Enter", 0)
	return d.waitLoad(wi, 45*time.Second)
}

// target finds the first visible element matching one of sels in the
// active tab of window wi (scrolled into view) and returns its centre
// in window coordinates; skip > 0 takes the skip-th match instead.
func (d *driver) target(wi int, sels []string, skip int) (image.Point, bool) {
	t, ok := d.active(wi)
	if !ok || t.Page == nil {
		return image.Point{}, false
	}
	js, _ := json.Marshal(sels)
	src := fmt.Sprintf(`(function(){var sels=%s,skip=%d;for(var i=0;i<sels.length;i++){var els=document.querySelectorAll(sels[i]);`+
		`for(var j=0;j<els.length&&j<400;j++){var e=els[j],r=e.getBoundingClientRect();if(r.width<3||r.height<3)continue;`+
		`var cs=getComputedStyle(e);if(cs.visibility=='hidden'||cs.display=='none')continue;if(skip-->0)continue;`+
		`if(r.top<0||r.bottom>innerHeight){e.scrollIntoView({block:'center'});r=e.getBoundingClientRect();}`+
		`return [Math.round(r.left+Math.min(r.width/2,40)),Math.round(r.top+r.height/2)];}}return null})()`, js, skip)
	ctx, cancel := context.WithTimeout(d.ctx, 5*time.Second)
	defer cancel()
	out, err := t.Page.AgentEval(ctx, src, nil, 256)
	if err != nil {
		d.ev.log("target", "sel", sels[0], "err", err.Error())
		return image.Point{}, false
	}
	var xy []int
	if json.Unmarshal([]byte(out), &xy) != nil || len(xy) != 2 {
		d.ev.log("target", "sel", sels[0], "url", t.URL, "result", out)
		return image.Point{}, false
	}
	p := t.PageOrigin.Add(image.Pt(xy[0], xy[1]))
	if !p.In(d.pageRect(t)) {
		return image.Point{}, false
	}
	sleep(d.ctx, 150*time.Millisecond) // the scroll into view paints
	return p, true
}

func sleep(ctx context.Context, d time.Duration) {
	if d <= 0 {
		return
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// latSet is the input-to-frame latencies and frame intervals of a
// sampling period.
type latSet struct {
	Wheel, Key, Frame                []time.Duration
	ProbeWheel, ProbeKey, ProbeFrame []time.Duration
	Misses                           int // inputs with no frame within 500 ms
}

// latency collects a latSet between samples (the sampler drains it).
type latency struct {
	mu sync.Mutex
	s  latSet
}

// add appends v to the series picked by sel.
func (l *latency) add(sel func(*latSet) *[]time.Duration, v time.Duration) {
	l.mu.Lock()
	if p := sel(&l.s); len(*p) < 1<<16 {
		*p = append(*p, v)
	}
	l.mu.Unlock()
}

func (l *latency) miss() {
	l.mu.Lock()
	l.s.Misses++
	l.mu.Unlock()
}

// drain returns and clears the collected values.
func (l *latency) drain() latSet {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := l.s
	l.s = latSet{}
	return out
}

func selWheel(s *latSet) *[]time.Duration      { return &s.Wheel }
func selKey(s *latSet) *[]time.Duration        { return &s.Key }
func selFrame(s *latSet) *[]time.Duration      { return &s.Frame }
func selProbeWheel(s *latSet) *[]time.Duration { return &s.ProbeWheel }
func selProbeKey(s *latSet) *[]time.Duration   { return &s.ProbeKey }
func selProbeFrame(s *latSet) *[]time.Duration { return &s.ProbeFrame }
