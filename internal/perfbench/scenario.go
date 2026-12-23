//go:build linux

package perfbench

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

// Driver is one browser under test, as the scenario runner sees it. Ours
// runs in the child process (ours.go), Chromium in the parent (chrome.go).
type Driver interface {
	Navigate(ctx context.Context, url string) error
	// Eval evaluates a JS expression and returns its JSON value; a
	// promise is awaited.
	Eval(ctx context.Context, expr string) (json.RawMessage, error)
	// Mouse sends a pointer event: kind is "move", "down" or "up" (left
	// button), at viewport CSS px (DPR 1).
	Mouse(ctx context.Context, kind string, x, y float64) error
	Wheel(ctx context.Context, x, y, dx, dy float64) error
	// Key sends a key press and release. text is what the key types
	// ("" for Enter, arrows).
	Key(ctx context.Context, k KeySpec) error
	// Sample reports the state used to detect quiet.
	Sample(ctx context.Context) Sample
	// CPU returns the main-thread and process CPU used so far.
	CPU() (main, proc time.Duration)
	// StepBoundary is called before step i starts (and with i = -1 at the
	// end): instrumented runs split their profile or trace there.
	StepBoundary(ctx context.Context, i int, name string)
}

// KeySpec is one key.
type KeySpec struct {
	Key, Code, Text string
	KeyCode         int // Windows virtual key code (CDP)
}

func charKey(r rune) KeySpec {
	s := string(r)
	k := KeySpec{Key: s, Text: s}
	switch {
	case r >= 'a' && r <= 'z':
		k.Code = "Key" + strings.ToUpper(s)
		k.KeyCode = int(r - 'a' + 'A')
	case r >= 'A' && r <= 'Z':
		k.Code = "Key" + s
		k.KeyCode = int(r)
	case r >= '0' && r <= '9':
		k.Code = "Digit" + s
		k.KeyCode = int(r)
	case r == ' ':
		k.Code, k.KeyCode = "Space", 32
	}
	return k
}

var (
	keyEnter     = KeySpec{Key: "Enter", Code: "Enter", KeyCode: 13}
	keyArrowDown = KeySpec{Key: "ArrowDown", Code: "ArrowDown", KeyCode: 40}
)

// Sample is a snapshot for quiet detection.
type Sample struct {
	Busy     time.Duration // main-thread busy time, cumulative
	Inflight int           // requests in flight (each counted for at most 10 s)
	LastNet  time.Time     // last network activity (start, data, end)
	Loads    int           // load events of top-level documents so far
}

// Step is one action of a scenario.
type Step struct {
	Name string
	Do   string // load, wheel, hover, click, clicktext, type, key, selectkey, focus, scrolltop, wait, quiet, waitjs, evaljs
	URL  string // load
	// Sel is a CSS selector (click, hover, focus); Text a button label
	// (clicktext, matched case-insensitively against trimmed text);
	// Alt are further selectors tried in order.
	Sel  string
	Alt  []string
	Text string
	// N is a count (wheel events, hover targets, clicks); Delta the
	// wheel step in px.
	N     int
	Delta float64
	// Type is the text typed key by key; Key a named key ("Enter",
	// "ArrowDown").
	Type string
	Key  string
	// Pace is the pause between inputs (human pace; also lets
	// autocomplete requests fire).
	Pace time.Duration
	// Nav: the step starts a navigation, so quiet also needs a new load
	// event. Quiet: wait for quiet after the step.
	Nav   bool
	Quiet bool
	// Optional: a missing target is not an error.
	Optional bool
	// Timeout bounds waitjs (default: the step cap).
	Timeout time.Duration
	// NoQuiet: a load step that does not wait for quiet (benchmarks).
	NoQuiet bool
	// First: click the first element in document order that matches and
	// has a box (scrolled into view), not the first visible one, so both
	// browsers pick the same element whatever their layout.
	First bool
	// FailOnError (waitjs): give up a minute into the step if the page
	// threw an uncaught error meanwhile (drivers that report errors).
	FailOnError bool
	// Poll (waitjs) is the polling interval (default 500 ms).
	Poll time.Duration
}

// Scenario is a named sequence of steps.
type Scenario struct {
	Name     string
	Site     string // archive name
	Category string
	Steps    []Step
}

// StepResult is the measurement of one step.
type StepResult struct {
	Name    string    `json:"name"`
	Do      string    `json:"do"`
	Skipped string    `json:"skipped,omitempty"`
	Error   string    `json:"error,omitempty"`
	Quiet   float64   `json:"quiet_ms"` // -1: not waited
	Capped  bool      `json:"capped,omitempty"`
	CapWhy  string    `json:"cap_why,omitempty"` // what kept the page from being quiet
	Load    float64   `json:"load_ms,omitempty"`
	Lat     []float64 `json:"latency_ms,omitempty"`
	MainCPU float64   `json:"main_cpu_ms"`
	ProcCPU float64   `json:"proc_cpu_ms"`
	// Wall is the step's duration over which MainCPU and ProcCPU were
	// measured (until quiet for steps that wait for it).
	Wall float64 `json:"wall_ms"`
	// IdleMain and IdleProc are the CPU rates (ms per s) over the
	// runOpts.IdleWindow after quiet (or after the cap): the steady
	// background cost of the page (animations, timers, pollers). -1: not
	// measured.
	IdleMain float64 `json:"idle_main_ms_per_s"`
	IdleProc float64 `json:"idle_proc_ms_per_s"`
	// Phases is the CPU by phase (instrumented runs). For ours the
	// profile is scaled to the process CPU of the profiled interval
	// (ProfCoverage = sampled / measured before scaling).
	Phases       map[string]float64 `json:"phases,omitempty"`
	ProfCoverage float64            `json:"prof_coverage,omitempty"`
	// ProfTruncated is the share of samples whose stack hit the
	// profiler's depth limit (ours).
	ProfTruncated float64 `json:"prof_truncated,omitempty"`
	// SpanPhases is ours' CPU by event-loop span and phase
	// ("script/layout": layout forced by script), scaled like Phases.
	SpanPhases map[string]float64 `json:"span_phases,omitempty"`
	// MainAlloc is ours' event-loop CPU in the Go allocator (samples
	// under runtime.mallocgc that are not GC assists), scaled like
	// Phases and included in them (booked under style, layout, ...).
	MainAlloc float64 `json:"main_alloc_ms,omitempty"`
	// Runtime is ours' Go runtime activity during the step (all runs).
	Runtime *StepRuntime `json:"runtime,omitempty"`
	// Value is the result of an evaljs step.
	Value json.RawMessage `json:"value,omitempty"`
}

// StepRuntime is the Go runtime activity of ours during a step
// (runtime/metrics): allocation, GC CPU (all threads), GC cycles, and the
// live heap after the last GC at the step's end.
type StepRuntime struct {
	AllocMB  float64 `json:"alloc_mb"`
	GCCPU    float64 `json:"gc_cpu_ms"`
	GCCycles int     `json:"gc_cycles"`
	LiveMB   float64 `json:"live_mb"`
	// GC CPU split (runtime/metrics /cpu/classes/gc/...): mark assists
	// (run by allocating goroutines, the main thread among them),
	// dedicated and idle-priority background mark workers (idle: spare
	// CPU only, not compulsory), stop-the-world pauses (CPU of all Ps).
	Assist    float64 `json:"gc_assist_ms"`
	Dedicated float64 `json:"gc_dedicated_ms"`
	Idle      float64 `json:"gc_idle_ms"`
	Pause     float64 `json:"gc_pause_ms"`
	// AllocObjs is the number of objects allocated (millions).
	AllocObjs float64 `json:"alloc_mobjects"`
}

// RunResult is one run of a scenario in one browser.
type RunResult struct {
	Browser      string `json:"browser"`
	Scenario     string `json:"scenario"`
	Run          int    `json:"run"`
	Instrumented bool   `json:"instrumented"`
	Version      string `json:"version,omitempty"` // browser product version (Chromium)
	// Expired lists requests that were still open after inflightMax and
	// stopped counting as network activity (they can delay quiet by up
	// to that long).
	Expired []string `json:"expired,omitempty"`
	// HostLoad is the 1-minute load average when the run started.
	HostLoad float64      `json:"host_load,omitempty"`
	Error    string       `json:"error,omitempty"`
	Steps    []StepResult `json:"steps"`
	// paint timing of the first document (ms from navigation start)
	FP  float64 `json:"fp_ms"`
	FCP float64 `json:"fcp_ms"`
	// load event of the first document (ms from navigation start)
	LoadEvent  float64 `json:"load_event_ms"`
	FirstFrame float64 `json:"first_frame_ms,omitempty"` // ours: first delivered frame
	PeakRSSKB  int64   `json:"peak_rss_kb"`
	// SettledRSSKB is ours' resident size settleWait after the last step
	// (steady state of a quiet page: what the GC policy gives back)
	SettledRSSKB int64 `json:"settled_rss_kb,omitempty"`
	// MaxSTWms is ours' longest stop-the-world pause of the run (upper
	// bound of its runtime/metrics histogram bucket)
	MaxSTWms   float64 `json:"max_stw_ms,omitempty"`
	PeakPSSKB  int64   `json:"peak_pss_kb,omitempty"`
	RendererKB int64   `json:"renderer_peak_kb,omitempty"`
	// ProcByKind is Chromium's CPU by process type for the whole run.
	ProcByKind map[string]float64 `json:"proc_by_kind_ms,omitempty"`
	// Spans is ours' exclusive main-thread wall time by span (ms).
	Spans    map[string]float64 `json:"spans_ms,omitempty"`
	Server   ServerStats        `json:"server"`
	JSErrors []string           `json:"js_errors,omitempty"` // first uncaught errors
	Files    []string           `json:"files,omitempty"`     // profiles, traces
	WallSecs float64            `json:"wall_s"`
}

// Run options shared by both browsers.
type runOpts struct {
	QuietWindow time.Duration
	QuietBudget time.Duration
	Cap         time.Duration // per step
	IdleWindow  time.Duration // CPU rate window after quiet (StepResult.IdleMain)
	Width       int
	Height      int
}

func defaultRunOpts() runOpts {
	// The budget allows steady background work (carousels, timers,
	// animations: Chromium spends ~20% of its main thread on amazon.fr
	// after load) while still requiring the load work to be over.
	return runOpts{QuietWindow: time.Second, QuietBudget: 250 * time.Millisecond, Cap: 30 * time.Second, IdleWindow: 2 * time.Second, Width: 1280, Height: 800}
}

func ms(d time.Duration) float64 { return math.Round(float64(d)/1e4) / 100 }

// runScenario executes sc on d. It fills res.Steps and the first-load
// metrics.
func runScenario(ctx context.Context, d Driver, sc Scenario, o runOpts, res *RunResult) {
	firstLoad := true
	for i, st := range sc.Steps {
		if ctx.Err() != nil {
			res.Error = "timeout"
			break
		}
		d.StepBoundary(ctx, i, st.Name)
		sr := runStep(ctx, d, st, o)
		res.Steps = append(res.Steps, sr)
		if st.Do == "load" && firstLoad && sr.Error == "" {
			firstLoad = false
			pt := paintTiming(ctx, d)
			res.FP, res.FCP, res.LoadEvent = pt[0], pt[1], pt[2]
		}
		if st.Do == "load" && sr.Error != "" {
			res.Error = st.Name + ": " + sr.Error
			break
		}
	}
	d.StepBoundary(ctx, -1, "")
}

// paintTiming reads first paint, first contentful paint and the load event
// from the page (ms from navigation start; -1 if unknown).
func paintTiming(ctx context.Context, d Driver) [3]float64 {
	out := [3]float64{-1, -1, -1}
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	raw, err := d.Eval(c, `(function(){var r=[-1,-1,-1];try{var p=performance.getEntriesByType('paint');
for(var i=0;i<p.length;i++){if(p[i].name==='first-paint')r[0]=p[i].startTime;if(p[i].name==='first-contentful-paint')r[1]=p[i].startTime;}
var n=performance.getEntriesByType('navigation')[0];if(n&&n.loadEventStart>0)r[2]=n.loadEventStart;
else if(performance.timing&&performance.timing.loadEventStart>0)r[2]=performance.timing.loadEventStart-performance.timing.navigationStart;}catch(e){}return r;})()`)
	if err != nil {
		return out
	}
	var v []float64
	if json.Unmarshal(raw, &v) == nil && len(v) == 3 {
		for i := range v {
			out[i] = math.Round(v[i]*10) / 10
		}
		if out[0] < 0 && out[1] >= 0 {
			out[0] = out[1]
		}
	}
	return out
}

func runStep(ctx context.Context, d Driver, st Step, o runOpts) (sr StepResult) {
	sr = StepResult{Name: st.Name, Do: st.Do, Quiet: -1, IdleMain: -1, IdleProc: -1}
	main0, proc0 := d.CPU()
	start := time.Now()
	loads0 := d.Sample(ctx).Loads
	measured := false
	measure := func() (time.Duration, time.Duration) {
		main1, proc1 := d.CPU()
		sr.MainCPU, sr.ProcCPU, sr.Wall = ms(main1-main0), ms(proc1-proc0), ms(time.Since(start))
		measured = true
		return main1, proc1
	}
	defer func() {
		if !measured {
			measure()
		}
	}()
	var err error
	switch st.Do {
	case "load":
		err = d.Navigate(ctx, st.URL)
	case "wheel":
		sr.Lat, err = doWheel(ctx, d, st)
	case "hover":
		sr.Lat, err = doHover(ctx, d, st)
	case "click", "clicktext":
		sr.Lat, err = doClick(ctx, d, st)
	case "type":
		sr.Lat, err = doType(ctx, d, st)
	case "key":
		k := keyEnter
		if st.Key == "ArrowDown" {
			k = keyArrowDown
		}
		var lat float64
		lat, err = timedInput(ctx, d, st.Nav, func() error { return d.Key(ctx, k) })
		if lat >= 0 {
			sr.Lat = []float64{lat}
		}
	case "selectkey":
		// focus a control without clicking (a click would open a
		// select's popup), then press a key on it
		var ok bool
		ok, err = focusTarget(ctx, d, st)
		if err == nil && !ok {
			err = skipError("no target " + st.Sel)
			break
		}
		if err == nil {
			k := keyArrowDown
			if st.Key == "Enter" {
				k = keyEnter
			}
			var lat float64
			lat, err = timedInput(ctx, d, st.Nav, func() error { return d.Key(ctx, k) })
			if lat >= 0 {
				sr.Lat = []float64{lat}
			}
		}
	case "focus":
		var ok bool
		ok, err = focusTarget(ctx, d, st)
		if err == nil && !ok && !st.Optional {
			err = fmt.Errorf("no target %s", st.Sel)
		}
	case "scrolltop":
		_, err = d.Eval(ctx, `(window.scrollTo(0,0),(window.__pb?__pb.frame():0))`)
	case "wait":
		sleepCtx(ctx, st.Pace)
	case "waitjs":
		// poll a JS condition (benchmarks): Text is the condition,
		// Timeout the limit
		lim := st.Timeout
		if lim <= 0 {
			lim = o.Cap
		}
		dl := time.Now().Add(lim)
		var je jsErrorer
		if st.FailOnError {
			je, _ = d.(jsErrorer)
		}
		errs0 := 0
		if je != nil {
			errs0 = je.errorCount()
		}
		for {
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			raw, e := d.Eval(c, "!!("+st.Text+")")
			cancel()
			if e == nil && string(raw) == "true" {
				break
			}
			// an uncaught error during the step and still not done a
			// minute later: the benchmark harness broke, do not wait
			// for the full limit
			if je != nil && je.errorCount() > errs0 && time.Since(start) > time.Minute {
				err = fmt.Errorf("page script error while waiting for %s: %s", st.Text, je.errorAt(errs0))
				break
			}
			if time.Now().After(dl) || ctx.Err() != nil {
				c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				page, _ := d.Eval(c, `(document.title+' | '+(document.body?document.body.innerText:'')).replace(/\s+/g,' ').slice(0,300)`)
				cancel()
				err = fmt.Errorf("timed out after %s waiting for %s; page: %s", lim, st.Text, page)
				break
			}
			poll := st.Poll
			if poll <= 0 {
				poll = 500 * time.Millisecond
			}
			sleepCtx(ctx, poll)
		}
		sr.Quiet = ms(time.Since(start))
	case "evaljs":
		c, cancel := context.WithTimeout(ctx, 60*time.Second)
		sr.Value, err = d.Eval(c, st.Text)
		cancel()
	case "quiet":
	default:
		err = fmt.Errorf("unknown step %q", st.Do)
	}
	if err != nil {
		if errSkip, ok := err.(skipError); ok {
			sr.Skipped = string(errSkip)
		} else {
			sr.Error = err.Error()
		}
		if st.Do == "load" {
			return
		}
	}
	if st.Quiet || st.Do == "load" && !st.NoQuiet {
		need := 0
		if st.Do == "load" || st.Nav {
			need = loads0 + 1
		}
		q, loadAt, capped, why := waitQuiet(ctx, d, start, need, o)
		sr.Quiet, sr.Capped = ms(q), capped
		if capped {
			sr.CapWhy = why
		}
		if loadAt > 0 {
			sr.Load = ms(loadAt)
		}
		if o.IdleWindow > 0 && ctx.Err() == nil {
			m1, p1 := measure()
			t1 := time.Now()
			sleepCtx(ctx, o.IdleWindow)
			m2, p2 := d.CPU()
			if dt := time.Since(t1).Seconds(); dt > 0 && ctx.Err() == nil {
				sr.IdleMain, sr.IdleProc = ms(m2-m1)/dt, ms(p2-p1)/dt
			}
		}
	}
	return
}

type skipError string

func (e skipError) Error() string { return string(e) }

func sleepCtx(ctx context.Context, d time.Duration) {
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

// waitQuiet polls until the page is quiet: a window of o.QuietWindow with
// no request in flight or network activity (POST requests, which are
// beacons and logging on the heavy sites, are not counted, in both
// browsers; a request counts for at most 10 s), at most o.QuietBudget of
// main-thread work, and (needLoads > 0) after that many load events. It
// returns the start of that window and the load time relative to start,
// or o.Cap and capped.
func waitQuiet(ctx context.Context, d Driver, start time.Time, needLoads int, o runOpts) (quiet, loadAt time.Duration, capped bool, why string) {
	type pt struct {
		t    time.Duration
		busy time.Duration
	}
	var hist []pt
	loadSeen := needLoads <= 0
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		s := d.Sample(ctx)
		now := time.Since(start)
		if !loadSeen && s.Loads >= needLoads {
			loadSeen = true
			loadAt = now
		}
		hist = append(hist, pt{now, s.Busy})
		switch {
		case !loadSeen:
			why = "no load event"
		case s.Inflight > 0:
			why = fmt.Sprintf("%d requests in flight", s.Inflight)
		default:
			why = "network activity"
		}
		if loadSeen && s.Inflight == 0 && now >= o.QuietWindow {
			ws := now - o.QuietWindow
			netOK := s.LastNet.IsZero() || s.LastNet.Sub(start) <= ws
			loadOK := needLoads <= 0 || loadAt <= ws+50*time.Millisecond
			if netOK && loadOK {
				// busy at the window start: the last sample at or before ws
				var b0 time.Duration
				for i := len(hist) - 1; i >= 0; i-- {
					if hist[i].t <= ws {
						b0 = hist[i].busy
						break
					}
				}
				if s.Busy-b0 <= o.QuietBudget {
					return ws, loadAt, false, ""
				}
				why = fmt.Sprintf("main thread busy %.0f ms in the last %s", ms(s.Busy-b0), o.QuietWindow)
			}
		}
		if now >= o.Cap || ctx.Err() != nil {
			return o.Cap, loadAt, true, why
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
		}
	}
}

// frameJS waits for the next rendered frame (rAF, then a task) and returns
// the scroll position.
const frameJS = `(window.__pb?__pb.frame():new Promise(function(r){requestAnimationFrame(function(){setTimeout(function(){r([scrollX,scrollY])},0)})}))`

// timedInput sends input and waits for the next frame; it returns the
// latency in ms. For navigations the frame wait is skipped (-1).
func timedInput(ctx context.Context, d Driver, nav bool, send func() error) (float64, error) {
	t0 := time.Now()
	if err := send(); err != nil {
		return -1, err
	}
	if nav {
		return -1, nil
	}
	c, cancel := context.WithTimeout(ctx, frameTimeout)
	defer cancel()
	if _, err := d.Eval(c, frameJS); err != nil {
		if ctx.Err() == nil {
			// counted as a frameTimeout sample: the input never got a frame
			return ms(frameTimeout), fmt.Errorf("no frame within %s", frameTimeout)
		}
		return -1, fmt.Errorf("frame wait: %v", err)
	}
	return ms(time.Since(t0)), nil
}

// frameTimeout bounds every frame wait; a timeout counts as a sample of
// this length and ends the input sequence.
const frameTimeout = 10 * time.Second

func scrollPos(raw json.RawMessage) (float64, float64) {
	var v []float64
	if json.Unmarshal(raw, &v) == nil && len(v) == 2 {
		return v[0], v[1]
	}
	return 0, 0
}

func doWheel(ctx context.Context, d Driver, st Step) ([]float64, error) {
	n, delta := st.N, st.Delta
	if n <= 0 {
		n = 20
	}
	if delta == 0 {
		delta = 100
	}
	raw, _ := d.Eval(ctx, frameJS)
	_, lastY := scrollPos(raw)
	var lat []float64
	stuck := 0
	for i := 0; i < n; i++ {
		t0 := time.Now()
		if err := d.Wheel(ctx, 640, 400, 0, delta); err != nil {
			return lat, err
		}
		c, cancel := context.WithTimeout(ctx, frameTimeout)
		raw, err := d.Eval(c, frameJS)
		cancel()
		if err != nil {
			if ctx.Err() == nil {
				return append(lat, ms(frameTimeout)), fmt.Errorf("no frame within %s", frameTimeout)
			}
			return lat, fmt.Errorf("frame wait: %v", err)
		}
		l := ms(time.Since(t0))
		_, y := scrollPos(raw)
		if y != lastY {
			lat = append(lat, l)
			stuck = 0
		} else if stuck++; stuck >= 3 {
			break // end of the page (or not scrollable)
		}
		lastY = y
		sleepCtx(ctx, st.Pace)
	}
	if len(lat) == 0 {
		return nil, skipError("page did not scroll")
	}
	return lat, nil
}

// targetsJS returns up to n visible targets as [x,y] viewport centres:
// elements matching one of sels (first selector with results wins), or
// with text label txt, or (sels empty, txt empty, mode "links"/"text")
// generic picks. Elements outside the viewport are skipped unless
// scroll is set, in which case the first match is scrolled into view.
func targetsJS(sels []string, txt, mode string, n int, scroll bool) string {
	if sels == nil {
		sels = []string{}
	}
	b, _ := json.Marshal(sels)
	t, _ := json.Marshal(strings.ToLower(txt))
	return fmt.Sprintf(`(function(){var sels=%s,txt=%s,mode=%q,n=%d,scroll=%v,out=[];
var W=innerWidth,H=innerHeight;
function vis(e){var r=e.getBoundingClientRect();if(r.width<4||r.height<4)return null;
 var x=r.left+Math.min(r.width/2,r.width-2),y=r.top+Math.min(r.height/2,r.height-2);
 if(x<1||y<1||x>W-2||y>H-2)return null;var s=getComputedStyle(e);if(s.visibility==='hidden'||s.display==='none'||+s.opacity===0)return null;
 return [Math.round(x),Math.round(y)];}
function pick(list){for(var i=0;i<list.length&&out.length<n;i++){var p=vis(list[i]);
 if(!p&&scroll&&out.length===0){list[i].scrollIntoView({block:'center'});p=vis(list[i]);}
 if(p)out.push(p);}}
if(mode==='first'){for(var f=0;f<sels.length&&out.length===0;f++){var fl=[];try{fl=document.querySelectorAll(sels[f]);}catch(e){}
 for(var g=0;g<fl.length&&g<30;g++){var fe=fl[g];fe.scrollIntoView({block:'center'});var fr=fe.getBoundingClientRect();if(fr.width>0&&fr.height>0){
  out.push([Math.round(Math.min(Math.max(fr.left+Math.min(fr.width/2,20),1),W-2)),Math.round(Math.min(Math.max(fr.top+fr.height/2,1),H-2))]);break;}}}return out;}
for(var i=0;i<sels.length&&out.length===0;i++){try{pick(document.querySelectorAll(sels[i]));}catch(e){}}
if(out.length===0&&txt){var all=document.querySelectorAll('button,a,input[type=submit],input[type=button],[role=button],span');var m=[];
 for(var j=0;j<all.length;j++){var e=all[j],s=(e.value||e.textContent||'').trim().toLowerCase();if(s===txt)m.push(e);}pick(m);}
if(out.length===0&&mode==='links'){pick(document.querySelectorAll('a[href]'));}
if(out.length===0&&mode==='text'){var c=document.querySelectorAll('p,h1,h2,h3,li');var m2=[];
 for(var k=0;k<c.length;k++){var e2=c[k];if(!e2.textContent.trim())continue;if(e2.closest('a,button,input,label,select,textarea,[onclick],[role=button],[contenteditable]'))continue;m2.push(e2);}pick(m2);}
if(out.length===0&&mode==='field'){pick(document.querySelectorAll('input[type=search],input[type=text],input:not([type]),textarea'));}
return out;})()`, b, t, mode, n, scroll)
}

func findTargets(ctx context.Context, d Driver, st Step, mode string, n int, scroll bool) ([][2]float64, error) {
	var sels []string
	if st.Sel != "" {
		sels = append(sels, st.Sel)
	}
	sels = append(sels, st.Alt...)
	c, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	raw, err := d.Eval(c, targetsJS(sels, st.Text, mode, n, scroll))
	if err != nil {
		return nil, err
	}
	var pts [][2]float64
	json.Unmarshal(raw, &pts)
	if scroll && len(pts) > 0 {
		d.Eval(c, frameJS) // a scrollIntoView needs a frame
	}
	return pts, nil
}

func doHover(ctx context.Context, d Driver, st Step) ([]float64, error) {
	n := st.N
	if n <= 0 {
		n = 6
	}
	pts, err := findTargets(ctx, d, st, "links", n, false)
	if err != nil {
		return nil, err
	}
	if len(pts) == 0 {
		return nil, skipError("no hover targets")
	}
	var lat []float64
	for _, p := range pts {
		l, err := timedInput(ctx, d, false, func() error { return d.Mouse(ctx, "move", p[0], p[1]) })
		if l >= 0 {
			lat = append(lat, l)
		}
		if err != nil {
			return lat, err
		}
		sleepCtx(ctx, st.Pace)
	}
	return lat, nil
}

func doClick(ctx context.Context, d Driver, st Step) ([]float64, error) {
	n := st.N
	if n <= 0 {
		n = 1
	}
	mode := ""
	switch {
	case st.First:
		mode = "first"
	case st.Sel == "" && st.Text == "":
		mode = "text"
	}
	pts, err := findTargets(ctx, d, st, mode, n, true)
	if err != nil {
		return nil, err
	}
	if len(pts) == 0 {
		if st.Optional {
			return nil, skipError("no click target")
		}
		return nil, fmt.Errorf("no click target (%s %q)", st.Sel, st.Text)
	}
	var lat []float64
	for _, p := range pts {
		d.Mouse(ctx, "move", p[0], p[1])
		l, err := timedInput(ctx, d, st.Nav, func() error {
			if err := d.Mouse(ctx, "down", p[0], p[1]); err != nil {
				return err
			}
			return d.Mouse(ctx, "up", p[0], p[1])
		})
		if l >= 0 {
			lat = append(lat, l)
		}
		if err != nil {
			return lat, err
		}
		if st.Nav {
			break
		}
		sleepCtx(ctx, st.Pace)
	}
	return lat, nil
}

func focusTarget(ctx context.Context, d Driver, st Step) (bool, error) {
	sels := append([]string{st.Sel}, st.Alt...)
	b, _ := json.Marshal(sels)
	raw, err := d.Eval(ctx, fmt.Sprintf(`(function(){var s=%s;for(var i=0;i<s.length;i++){var e=null;try{e=document.querySelector(s[i]);}catch(x){}
if(e){e.scrollIntoView({block:'center'});e.focus();return document.activeElement===e;}}return false;})()`, b))
	if err != nil {
		return false, err
	}
	d.Eval(ctx, frameJS)
	return string(raw) == "true", nil
}

func doType(ctx context.Context, d Driver, st Step) ([]float64, error) {
	// focus the field with a real click first
	if st.Sel != "" || len(st.Alt) > 0 || st.Text == "" {
		mode := ""
		if st.Sel == "" && len(st.Alt) == 0 {
			mode = "field"
		}
		pts, err := findTargets(ctx, d, Step{Sel: st.Sel, Alt: st.Alt}, mode, 1, true)
		if err != nil {
			return nil, err
		}
		if len(pts) == 0 {
			if st.Optional {
				return nil, skipError("no text field")
			}
			return nil, fmt.Errorf("no text field %s", st.Sel)
		}
		p := pts[0]
		d.Mouse(ctx, "move", p[0], p[1])
		d.Mouse(ctx, "down", p[0], p[1])
		d.Mouse(ctx, "up", p[0], p[1])
		d.Eval(ctx, frameJS)
		sleepCtx(ctx, st.Pace)
	}
	var lat []float64
	for _, r := range st.Type {
		k := charKey(r)
		l, err := timedInput(ctx, d, false, func() error { return d.Key(ctx, k) })
		if l >= 0 {
			lat = append(lat, l)
		}
		if err != nil {
			return lat, err
		}
		sleepCtx(ctx, st.Pace)
	}
	return lat, nil
}

// percentile of sorted-copied values (nearest rank); -1 when empty.
func percentile(v []float64, p float64) float64 {
	if len(v) == 0 {
		return -1
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	i := int(math.Ceil(p/100*float64(len(s)))) - 1
	if i < 0 {
		i = 0
	}
	if i >= len(s) {
		i = len(s) - 1
	}
	return s[i]
}

// median is the middle value, the mean of the two middle ones for an
// even count (percentile(v, 50) would return the lower one).
func median(v []float64) float64 {
	if len(v) == 0 {
		return -1
	}
	s := append([]float64(nil), v...)
	sort.Float64s(s)
	n := len(s)
	if n%2 == 1 {
		return s[n/2]
	}
	return (s[n/2-1] + s[n/2]) / 2
}

// jsErrorer is implemented by drivers that collect uncaught page errors.
type jsErrorer interface {
	errorCount() int
	errorAt(i int) string
}

// inflightMax is how long one open request counts as network activity
// (long polls, hanging beacons), the same in both browsers.
const inflightMax = 10 * time.Second

// evalLimit bounds an evaluation whose context has no deadline: a page
// that never answers (stuck loop, lost frame callback) must not hang the
// harness.
const evalLimit = 30 * time.Second

func boundCtx(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, ok := ctx.Deadline(); ok {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, evalLimit)
}
