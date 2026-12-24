//go:build linux

package soak

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"runtime/pprof"
	"sort"
	"sync"
	"time"

	"browser/ui"
)

// Profile is the shape of a session.
type Profile struct {
	Name     string
	Duration time.Duration // whole session, the close-all check excluded
	Tabs     int           // open tabs to reach and keep
	// Churn is the weight of closing a tab (then opening another or
	// reopening the closed one) among the steady-state actions.
	Churn float64
	// IdleEvery is the mean time between long idle periods (0: none),
	// each IdleMin..IdleMax long: tabs left open, nobody at the keyboard.
	IdleEvery, IdleMin, IdleMax time.Duration
	// MostlyIdle: once the tabs are open, idle most of the time (an
	// occasional tab switch).
	MostlyIdle bool
	ProbeEvery time.Duration // latency probe period
	// CloseAll is how long to watch memory after closing every tab but
	// one (the "close everything" check; 0: skip).
	CloseAll time.Duration
}

// Profiles are the named sessions (soak run -profile).
var Profiles = map[string]Profile{
	"smoke":   {Name: "smoke", Duration: 6 * time.Minute, Tabs: 6, Churn: 0.2, IdleEvery: 3 * time.Minute, IdleMin: 30 * time.Second, IdleMax: 45 * time.Second, ProbeEvery: 2 * time.Minute, CloseAll: 3 * time.Minute},
	"a":       {Name: "a", Duration: time.Hour, Tabs: 20, Churn: 0.12, IdleEvery: 30 * time.Minute, IdleMin: 10 * time.Minute, IdleMax: 12 * time.Minute, ProbeEvery: 10 * time.Minute, CloseAll: 12 * time.Minute},
	"b":       {Name: "b", Duration: 4 * time.Hour, Tabs: 50, Churn: 0.3, IdleEvery: time.Hour, IdleMin: 10 * time.Minute, IdleMax: 30 * time.Minute, ProbeEvery: 10 * time.Minute, CloseAll: 12 * time.Minute},
	"c":       {Name: "c", Duration: 100 * time.Minute, Tabs: 100, Churn: 0.05, MostlyIdle: true, ProbeEvery: 15 * time.Minute, CloseAll: 12 * time.Minute},
	"e":       {Name: "e", Duration: time.Hour, Tabs: 50, Churn: 0.3, IdleEvery: 30 * time.Minute, IdleMin: 5 * time.Minute, IdleMax: 8 * time.Minute, ProbeEvery: 10 * time.Minute, CloseAll: 12 * time.Minute},
	"compare": {Name: "compare", Duration: 0, Tabs: 20, MostlyIdle: true, CloseAll: 0},
}

// tabsPerWindow is where the session opens a new window (the ui allows
// 32 tabs per window).
const tabsPerWindow = 30

// session runs a Profile through the driver.
type session struct {
	// closeUse, if positive, keeps the tab left after close-all in use
	// during the watch: a page scrolled (every other time reloaded) at
	// this period, instead of an idle about:blank.
	closeUse time.Duration

	d     *driver
	p     Profile
	cat   *catalog
	r     *rand.Rand
	smp   *sampler
	start time.Time
	end   time.Time
	seed  uint64

	nextProbe, nextIdle time.Time
	probeTab            uint64 // ID of the probe tab (0: none yet)
	recent              []uint64
	closed              int // tabs closed and not reopened
	out                 string
	idleProfiles        int
}

// cpuProfile records a CPU profile for d into path.
func cpuProfile(ctx context.Context, path string, d time.Duration) {
	f, err := os.Create(path)
	if err != nil {
		return
	}
	defer f.Close()
	if pprof.StartCPUProfile(f) != nil {
		return
	}
	sleep(ctx, d)
	pprof.StopCPUProfile()
}

// eventLog appends JSON lines (actions and phases).
type eventLog struct {
	mu    sync.Mutex
	f     *os.File
	start time.Time
}

func (e *eventLog) log(kind string, kv ...any) {
	if e == nil {
		return
	}
	m := map[string]any{"t": time.Since(e.start).Seconds(), "kind": kind}
	for i := 0; i+1 < len(kv); i += 2 {
		m[fmt.Sprint(kv[i])] = kv[i+1]
	}
	b, _ := json.Marshal(m)
	e.mu.Lock()
	e.f.Write(append(b, '\n'))
	e.mu.Unlock()
}

func (s *session) timeUp() bool { return s.d.ctx.Err() != nil || time.Now().After(s.end) }

func (s *session) phase(p string) {
	s.smp.setPhase(p)
	s.d.ev.log("phase", "phase", p)
}

// run is the whole session.
func (s *session) run() {
	s.end = s.start.Add(s.p.Duration)
	s.nextProbe = time.Now().Add(min(s.p.ProbeEvery, 5*time.Minute))
	if s.p.IdleEvery > 0 {
		s.nextIdle = time.Now().Add(s.jitter(s.p.IdleEvery))
	}
	s.phase("fill")
	if s.p.Name == "compare" {
		// the same URLs in the same order as soak chrome
		for _, u := range compareURLs(s.cat, s.p.Tabs, s.seed) {
			if s.d.ctx.Err() != nil {
				return
			}
			wi := s.openURL(siteOf(u), u)
			s.d.scroll(wi, 10, false, false)
		}
		s.phase("compare-idle")
		sleep(s.d.ctx, 2*time.Minute)
		return
	}
	for s.d.ctx.Err() == nil && s.openTabs() < s.p.Tabs && !s.timeUp() {
		s.openNew()
	}
	s.phase("steady")
	for !s.timeUp() {
		now := time.Now()
		if s.p.ProbeEvery > 0 && now.After(s.nextProbe) {
			s.probe()
			s.nextProbe = time.Now().Add(s.p.ProbeEvery)
			continue
		}
		if s.p.IdleEvery > 0 && now.After(s.nextIdle) {
			s.idle(s.p.IdleMin + time.Duration(s.r.Int64N(int64(s.p.IdleMax-s.p.IdleMin)+1)))
			s.nextIdle = time.Now().Add(s.jitter(s.p.IdleEvery))
			continue
		}
		s.step()
	}
}

func (s *session) jitter(d time.Duration) time.Duration {
	return d/2 + time.Duration(s.r.Int64N(int64(d)+1))
}

func (s *session) openTabs() int { return len(s.d.snapshot().Tabs) }

// idle leaves the browser alone for d.
func (s *session) idle(d time.Duration) {
	prev := s.smp.getPhase()
	s.phase("idle")
	s.d.ev.log("idle", "secs", d.Seconds(), "tabs", s.openTabs())
	if d >= time.Minute && s.out != "" {
		// what the idle tabs spend CPU on: 30 s of CPU profile
		s.idleProfiles++
		cpuProfile(s.d.ctx, filepath.Join(s.out, fmt.Sprintf("cpu-idle-%d.pprof", s.idleProfiles)), 30*time.Second)
		d -= 30 * time.Second
	}
	sleep(s.d.ctx, d)
	s.phase(prev)
}

// step is one steady-state action.
func (s *session) step() {
	if s.p.MostlyIdle {
		sleep(s.d.ctx, time.Duration(2+s.r.IntN(4))*time.Minute)
		if s.timeUp() {
			return
		}
		s.visit(s.r.IntN(3) == 0)
		return
	}
	if n := s.openTabs(); n < s.p.Tabs {
		if s.closed > 0 && s.r.IntN(3) == 0 {
			s.reopen()
		} else {
			s.openNew()
		}
		return
	}
	x := s.r.Float64() * (1 + s.p.Churn)
	switch {
	case x < 0.35:
		s.visit(true)
	case x < 0.6:
		s.flowInActive()
	case x < 0.7:
		s.backForward()
	case x < 1:
		s.pause(time.Duration(5+s.r.IntN(55)) * time.Second)
	default:
		s.closeOne()
	}
}

// pickWindow returns the window for a new tab: the last one with room,
// else a new window (Ctrl+N).
func (s *session) pickWindow() int {
	snap := s.d.snapshot()
	count := make([]int, len(snap.Wins))
	for _, t := range snap.Tabs {
		count[t.Window]++
	}
	for wi := len(count) - 1; wi >= 0; wi-- {
		if snap.Wins[wi] != nil && count[wi] < tabsPerWindow {
			return wi
		}
	}
	// a new window opens with a tab of its own
	before := len(snap.Wins)
	s.d.ctrl(0, "n")
	for i := 0; i < 40; i++ {
		sleep(s.d.ctx, 250*time.Millisecond)
		if n := len(s.d.snapshot().Wins); n > before {
			s.d.ev.log("window", "windows", n)
			return n - 1
		}
	}
	return len(count) - 1
}

// openNew opens a tab with a random flow and plays it.
func (s *session) openNew() {
	f := s.cat.pick(s.r)
	wi := s.openURL(f.Name, f.Acts[0].URL)
	s.play(wi, f, 1)
}

// openURL opens u in a new tab (in a new window when the last one is
// full) and returns its window.
func (s *session) openURL(name, u string) int {
	wi := s.pickWindow()
	t0 := time.Now()
	snap := s.d.snapshot()
	fresh := false // a new window's own tab: navigate it instead
	cnt := 0
	for _, t := range snap.Tabs {
		if t.Window == wi {
			cnt++
			fresh = t.Active && (t.URL == "" || t.URL == "about:blank" || t.URL == "about:newtab")
		}
	}
	var err error
	if cnt == 1 && fresh {
		err = s.d.navigate(wi, u)
	} else {
		err = s.d.newTab(wi, u)
	}
	s.d.ev.log("open", "flow", name, "win", wi, "ms", ms(time.Since(t0)), "err", errStr(err))
	if t, ok := s.d.active(wi); ok {
		s.touch(t.ID)
	}
	return wi
}

// play runs the acts of f from index from in window wi's active tab.
func (s *session) play(wi int, f flow, from int) {
	for _, a := range f.Acts[from:] {
		if s.d.ctx.Err() != nil {
			return
		}
		t0 := time.Now()
		err := s.do(wi, a)
		if err != nil || a.Nav {
			s.d.ev.log("act", "flow", f.Name, "do", a.Do, "win", wi, "ms", ms(time.Since(t0)), "err", errStr(err))
		}
		if err != nil && !a.Opt {
			return // the rest of the flow depends on this step
		}
		sleep(s.d.ctx, time.Duration(300+s.r.IntN(1500))*time.Millisecond)
	}
}

func (s *session) do(wi int, a act) error {
	d := s.d
	switch a.Do {
	case "nav":
		return d.navigate(wi, a.URL)
	case "scroll":
		return d.scroll(wi, a.N, false, false)
	case "top":
		d.key(wi, "Home", "Home", 0)
		sleep(d.ctx, 300*time.Millisecond)
	case "back":
		d.key(wi, "ArrowLeft", "ArrowLeft", platformAlt)
		if a.Nav {
			return d.waitLoad(wi, 30*time.Second)
		}
	case "forward":
		d.key(wi, "ArrowRight", "ArrowRight", platformAlt)
		if a.Nav {
			return d.waitLoad(wi, 30*time.Second)
		}
	case "pause":
		sleep(d.ctx, a.D)
	case "type":
		pt, ok := d.target(wi, a.Sel, 0)
		if !ok {
			return errNoTarget
		}
		d.click(wi, pt.X, pt.Y)
		sleep(d.ctx, 200*time.Millisecond)
		d.typeText(wi, a.Text, 120*time.Millisecond, selKey)
		if a.Enter {
			d.key(wi, "Enter", "Enter", 0)
			if a.Nav {
				return d.waitLoad(wi, 45*time.Second)
			}
		} else {
			d.key(wi, "Escape", "Escape", 0)
		}
	case "click":
		n := max(a.N, 1)
		for i := 0; i < n; i++ {
			pt, ok := d.target(wi, a.Sel, i)
			if !ok {
				if i == 0 {
					return errNoTarget
				}
				break
			}
			d.click(wi, pt.X, pt.Y)
			if a.Nav {
				return d.waitLoad(wi, 45*time.Second)
			}
			sleep(d.ctx, 800*time.Millisecond)
		}
	}
	return nil
}

// touch records that tab id was used (recency for visit).
func (s *session) touch(id uint64) {
	for i, x := range s.recent {
		if x == id {
			s.recent = append(s.recent[:i], s.recent[i+1:]...)
			break
		}
	}
	s.recent = append(s.recent, id)
	if len(s.recent) > 200 {
		s.recent = s.recent[len(s.recent)-200:]
	}
}

// visit switches to another tab (60%: one of the 5 used last, as people
// do; else any) and reads it a little.
func (s *session) visit(read bool) {
	snap := s.d.snapshot()
	if len(snap.Tabs) < 2 {
		return
	}
	byID := map[uint64]ui.DevTab{}
	for _, t := range snap.Tabs {
		byID[t.ID] = t
	}
	var t ui.DevTab
	found := false
	if s.r.IntN(10) < 6 {
		var cands []uint64
		for i := len(s.recent) - 1; i >= 0 && len(cands) < 5; i-- {
			if tb, ok := byID[s.recent[i]]; ok && !tb.Active {
				cands = append(cands, tb.ID)
			}
		}
		if len(cands) > 0 {
			t, found = byID[cands[s.r.IntN(len(cands))]], true
		}
	}
	if !found {
		t = snap.Tabs[s.r.IntN(len(snap.Tabs))]
	}
	t0 := time.Now()
	ctx := s.d.ctx
	if err := s.d.h.Activate(ctx, t.Window, t.Index); err != nil {
		s.d.ev.log("visit", "err", err.Error())
		return
	}
	s.touch(t.ID)
	var err error
	if t.Discarded {
		err = s.d.waitLoad(t.Window, 45*time.Second)
	} else {
		sleep(ctx, 500*time.Millisecond)
	}
	s.d.ev.log("visit", "win", t.Window, "site", siteOf(t.URL), "discarded", t.Discarded, "ms", ms(time.Since(t0)), "err", errStr(err))
	if read {
		s.d.scroll(t.Window, 5+s.r.IntN(15), false, false)
		if s.r.IntN(2) == 0 {
			s.d.scroll(t.Window, 5, true, false)
		}
	}
}

// flowInActive plays a new flow in the active tab of a random window
// (history grows, documents go to the back/forward cache).
func (s *session) flowInActive() {
	snap := s.d.snapshot()
	if len(snap.Tabs) == 0 {
		return
	}
	wi := snap.Tabs[s.r.IntN(len(snap.Tabs))].Window
	f := s.cat.pick(s.r)
	s.d.ev.log("flow", "flow", f.Name, "win", wi)
	s.play(wi, f, 0)
}

func (s *session) backForward() {
	snap := s.d.snapshot()
	if len(snap.Tabs) == 0 {
		return
	}
	wi := snap.Tabs[s.r.IntN(len(snap.Tabs))].Window
	a := act{Do: "back", Nav: true}
	if s.r.IntN(3) == 0 {
		a.Do = "forward"
	}
	t0 := time.Now()
	err := s.do(wi, a)
	s.d.ev.log("history", "do", a.Do, "win", wi, "ms", ms(time.Since(t0)), "err", errStr(err))
}

func (s *session) pause(d time.Duration) {
	s.d.ev.log("pause", "secs", d.Seconds())
	sleep(s.d.ctx, d)
}

// closeOne closes a random tab (never the probe tab or a window's last
// tab).
func (s *session) closeOne() {
	snap := s.d.snapshot()
	count := map[int]int{}
	for _, t := range snap.Tabs {
		count[t.Window]++
	}
	var cands []ui.DevTab
	for _, t := range snap.Tabs {
		if count[t.Window] > 1 && t.ID != s.probeTab {
			cands = append(cands, t)
		}
	}
	if len(cands) == 0 {
		return
	}
	t := cands[s.r.IntN(len(cands))]
	err := s.d.h.CloseTab(s.d.ctx, t.Window, t.Index)
	s.closed++
	s.d.ev.log("close", "win", t.Window, "site", siteOf(t.URL), "discarded", t.Discarded, "err", errStr(err))
	sleep(s.d.ctx, time.Second)
	if s.d.win(t.Window) != nil && s.openTabs() < len(snap.Tabs) {
		return
	}
	// a beforeunload prompt: leave the page
	s.d.key(t.Window, "Enter", "Enter", 0)
}

// reopen reopens the last closed tab (Ctrl+Shift+T) in a window with
// room.
func (s *session) reopen() {
	wi := s.pickWindow()
	t0 := time.Now()
	s.d.key(wi, "T", "KeyT", platformCtrlShift)
	err := s.d.waitLoad(wi, 45*time.Second)
	s.closed--
	s.d.ev.log("reopen", "win", wi, "ms", ms(time.Since(t0)), "err", errStr(err))
	if t, ok := s.d.active(wi); ok {
		s.touch(t.ID)
		s.d.scroll(wi, 5, false, false)
	}
}

// probe is the latency probe: the same page every time (opened once in
// its own tab), scrolled and typed into from the top.
func (s *session) probe() {
	site, ok := s.cat.probeSite()
	if !ok {
		return
	}
	prev := s.smp.getPhase()
	s.phase("probe")
	defer s.phase(prev)
	snap := s.d.snapshot()
	var pt ui.DevTab
	found := false
	for _, t := range snap.Tabs {
		if t.ID == s.probeTab && s.probeTab != 0 {
			pt, found = t, true
		}
	}
	t0 := time.Now()
	var wi int
	if !found {
		wi = s.pickWindow()
		if err := s.d.newTab(wi, site.URL); err != nil {
			s.d.ev.log("probe", "err", err.Error())
			return
		}
		if t, ok := s.d.active(wi); ok {
			s.probeTab = t.ID
		}
	} else {
		wi = pt.Window
		if err := s.d.h.Activate(s.d.ctx, pt.Window, pt.Index); err != nil {
			return
		}
		if pt.Discarded {
			s.d.waitLoad(wi, 45*time.Second)
		}
		sleep(s.d.ctx, time.Second)
	}
	open := time.Since(t0)
	s.d.key(wi, "Home", "Home", 0)
	sleep(s.d.ctx, 500*time.Millisecond)
	s.d.scroll(wi, 20, false, true)
	s.d.scroll(wi, 20, true, true)
	if p, ok := s.d.target(wi, searchBoxes, 0); ok {
		s.d.click(wi, p.X, p.Y)
		sleep(s.d.ctx, 200*time.Millisecond)
		s.d.typeText(wi, "latency probe", 120*time.Millisecond, selProbeKey)
		s.d.key(wi, "Escape", "Escape", 0)
	}
	s.d.ev.log("probe", "win", wi, "open_ms", ms(open), "discarded", pt.Discarded)
}

// closeAll closes every tab but one and watches memory come back.
func (s *session) closeAll(watch time.Duration, mark func(string)) {
	s.phase("close-all")
	snap := s.d.snapshot()
	// newest windows first, their tabs last to first; window 0 keeps its
	// first tab
	tabs := append([]ui.DevTab(nil), snap.Tabs...)
	sort.Slice(tabs, func(i, j int) bool {
		if tabs[i].Window != tabs[j].Window {
			return tabs[i].Window > tabs[j].Window
		}
		return tabs[i].Index > tabs[j].Index
	})
	n := 0
	for _, t := range tabs {
		if t.Window == 0 && t.Index == 0 {
			continue
		}
		s.d.h.CloseTab(s.d.ctx, t.Window, t.Index)
		n++
		sleep(s.d.ctx, 100*time.Millisecond)
	}
	sleep(s.d.ctx, 2*time.Second)
	for i := 0; i < 3 && s.openTabs() > 1; i++ { // beforeunload prompts
		s.d.key(0, "Enter", "Enter", 0)
		sleep(s.d.ctx, time.Second)
	}
	s.d.h.Activate(s.d.ctx, 0, 0)
	s.d.navigate(0, "about:blank")
	s.d.ev.log("closed-all", "closed", n, "left", s.openTabs())
	mark("closed")
	site, ok := s.cat.probeSite()
	if s.closeUse <= 0 || !ok {
		sleep(s.d.ctx, watch)
		return
	}
	end := time.Now().Add(watch)
	s.d.navigate(0, site.URL)
	for i := 0; time.Now().Before(end) && s.d.ctx.Err() == nil; i++ {
		sleep(s.d.ctx, min(s.closeUse, time.Until(end)))
		if !time.Now().Before(end) {
			break
		}
		if i%2 == 1 {
			s.d.navigate(0, site.URL)
			s.d.ev.log("close-use", "do", "reload")
			continue
		}
		s.d.scroll(0, 5, false, false)
		s.d.scroll(0, 5, true, false)
		s.d.ev.log("close-use", "do", "scroll")
	}
}

var errNoTarget = fmt.Errorf("no target element")

func ms(d time.Duration) float64 { return float64(d.Microseconds()) / 1000 }

func errStr(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
