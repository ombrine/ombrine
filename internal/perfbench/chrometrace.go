//go:build linux

package perfbench

import (
	"bufio"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"sort"
	"strconv"
	"strings"
)

// Phases of the CPU breakdown, in report order.
var Phases = []string{"network", "html_parse", "script_compile", "script_exec", "style", "layout", "paint", "image_decode", "gc", "other"}

const (
	phNetwork = iota
	phHTML
	phCompile
	phExec
	phStyle
	phLayout
	phPaint
	phDecode
	phGC
	phOther
	phNone = -1
)

var chromeExact = map[string]int{
	"ParseHTML":  phHTML,
	"v8.compile": phCompile, "v8.compileModule": phCompile, "v8.parseOnBackground": phCompile, "v8.produceCache": phCompile,
	"v8.produceModuleCache": phCompile, "v8.deserializeOnBackground": phCompile, "v8.compileEval": phCompile,
	"EvaluateScript": phExec, "v8.evaluateModule": phExec, "FunctionCall": phExec, "TimerFire": phExec,
	"FireAnimationFrame": phExec, "EventDispatch": phExec, "v8.run": phExec, "V8.Execute": phExec, "v8.callFunction": phExec,
	"RunMicrotasks": phExec, "V8.RunMicrotasks": phExec, "XHRReadyStateChange": phExec, "XHRLoad": phExec,
	"FireIdleCallback": phExec, "v8.callModuleMethodSafe": phExec, "v8.callModuleMethod": phExec, "V8.InvokeApiInterruptCallbacks": phExec,
	"UpdateLayoutTree": phStyle, "RecalculateStyles": phStyle, "ParseAuthorStyleSheet": phStyle, "Document::UpdateStyle": phStyle,
	"StyleRecalc": phStyle,
	"Layout":      phLayout, "UpdateLayout": phLayout, "LocalFrameView::layout": phLayout,
	"Paint": phPaint, "PrePaint": phPaint, "PaintImage": phPaint, "Layerize": phPaint, "UpdateLayer": phPaint,
	"UpdateLayerTree": phPaint, "CompositeLayers": phPaint, "Commit": phPaint, "RasterTask": phPaint, "Rasterize": phPaint,
	"ActivateLayerTree": phPaint, "DrawFrame": phPaint, "Display::DrawAndSwap": phPaint, "PaintArtifactCompositor::Update": phPaint,
	"LayerTreeHostImpl::PrepareToDraw": phPaint, "GPUTask": phPaint, "Decode LazyPixelRef": phDecode, "Decode Image": phDecode,
	"ImageDecodeTask": phDecode, "MinorGC": phGC, "MajorGC": phGC,
}

var chromePrefix = []struct {
	p  string
	ph int
}{
	{"V8.GC", phGC}, {"BlinkGC", phGC}, {"CppGC", phGC}, {"V8.Scavenge", phGC}, {"ThreadState::", phGC}, {"V8.ConcurrentMark", phGC},
	{"V8.Compile", phCompile}, {"V8.Parse", phCompile}, {"V8.Optimize", phCompile}, {"V8.TurboFan", phCompile},
	{"V8.Maglev", phCompile}, {"V8.TF", phCompile}, {"V8.Baseline", phCompile}, {"V8.Deserialize", phCompile},
	{"ImageFrameGenerator::", phDecode}, {"ImageDecoder", phDecode},
	{"SkiaOutputSurfaceImplOnGpu::", phPaint}, {"TileManager::", phPaint}, {"PictureLayerImpl::", phPaint},
	{"DisplayScheduler::", phPaint}, {"cc::", phPaint}, {"viz::", phPaint},
}

func classifyChrome(name string) int {
	if ph, ok := chromeExact[name]; ok {
		return ph
	}
	for _, p := range chromePrefix {
		if strings.HasPrefix(name, p.p) {
			return p.ph
		}
	}
	return phNone
}

type tev struct {
	ts, end float64 // µs
	cpu     float64 // tdur/dur of the event (−1 unknown)
	ph      int8
	thread  int64 // pid<<32 | tid
}

// analyzeChromeTrace computes the CPU by phase (ms) per step from a trace
// written by saveTrace: steps are delimited by the pb-step-N clock sync
// markers. Self time of each event goes to its own phase, or the nearest
// classified ancestor's, or "other"; complete events with thread time
// scale their subtree to CPU. Threads of the network service count as
// network.
func analyzeChromeTrace(path string) ([]map[string]float64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	zr, err := gzip.NewReader(bufio.NewReaderSize(f, 1<<20))
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(zr)
	type raw struct {
		Name string          `json:"name"`
		Ph   string          `json:"ph"`
		Ts   float64         `json:"ts"`
		Dur  float64         `json:"dur"`
		TDur float64         `json:"tdur"`
		Pid  int64           `json:"pid"`
		Tid  json.RawMessage `json:"tid"`
		Args json.RawMessage `json:"args"`
	}
	// find the event array: either a top-level array or "traceEvents"
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	if d, ok := tok.(json.Delim); ok && d == '{' {
		for {
			t, err := dec.Token()
			if err != nil {
				return nil, err
			}
			if k, ok := t.(string); ok && k == "traceEvents" {
				if _, err := dec.Token(); err != nil { // [
					return nil, err
				}
				break
			}
			var skip json.RawMessage
			if err := dec.Decode(&skip); err != nil {
				return nil, err
			}
		}
	} else if !ok || d != '[' {
		return nil, errors.New("unexpected trace format")
	}
	var evs []tev
	markers := map[string]float64{}
	procNames := map[int64]string{}
	open := map[int64][]raw{} // B events by thread
	for dec.More() {
		var e raw
		if err := dec.Decode(&e); err != nil {
			if err == io.ErrUnexpectedEOF {
				break
			}
			return nil, err
		}
		tid, _ := strconv.ParseInt(strings.Trim(string(e.Tid), `"`), 10, 64)
		th := e.Pid<<32 | (tid & 0xffffffff)
		switch e.Ph {
		case "M":
			if e.Name == "process_name" {
				var a struct {
					Name string `json:"name"`
				}
				json.Unmarshal(e.Args, &a)
				procNames[e.Pid] = a.Name
			}
		case "X":
			if e.Dur <= 0 {
				continue
			}
			cpu := -1.0
			if e.TDur > 0 {
				cpu = min(e.TDur/e.Dur, 1)
			}
			evs = append(evs, tev{ts: e.Ts, end: e.Ts + e.Dur, cpu: cpu, ph: int8(classifyChrome(e.Name)), thread: th})
		case "B":
			open[th] = append(open[th], e)
		case "E":
			st := open[th]
			if len(st) == 0 {
				continue
			}
			b := st[len(st)-1]
			open[th] = st[:len(st)-1]
			if e.Ts > b.Ts {
				evs = append(evs, tev{ts: b.Ts, end: e.Ts, cpu: -1, ph: int8(classifyChrome(b.Name)), thread: th})
			}
		case "R", "I", "i", "n", "c":
			if e.Name == "clock_sync" || e.Name == "ClockSyncEvent" {
				var a struct {
					SyncID string `json:"sync_id"`
				}
				json.Unmarshal(e.Args, &a)
				if a.SyncID != "" {
					markers[a.SyncID] = e.Ts
				}
			}
		}
	}
	// step boundaries
	var bounds []float64
	for i := 0; ; i++ {
		ts, ok := markers["pb-step-"+strconv.Itoa(i)]
		if !ok {
			break
		}
		bounds = append(bounds, ts)
	}
	if len(bounds) == 0 {
		return nil, errors.New("no step markers in trace")
	}
	endTs, ok := markers["pb-end"]
	if !ok {
		endTs = 1e300
	}
	// processes counted: the page's renderers (not Chrome's own WebUI),
	// the GPU process (its unclassified work is compositing: paint) and
	// the network service (network); the browser process and the
	// tracing service are left out (Chrome's own UI and the tracing
	// overhead of the instrumented run)
	netProc, gpuProc, skipProc := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	for pid, n := range procNames {
		switch {
		case strings.Contains(n, "NetworkService"):
			netProc[pid] = true
		case n == "GPU Process":
			gpuProc[pid] = true
		case n == "Renderer":
		default:
			skipProc[pid] = true
		}
	}
	out := make([]map[string]float64, len(bounds))
	for i := range out {
		out[i] = map[string]float64{}
	}
	stepOf := func(ts float64) int {
		if ts < bounds[0] || ts >= endTs {
			return -1
		}
		return sort.SearchFloat64s(bounds, ts+1e-9) - 1
	}
	sort.Slice(evs, func(i, j int) bool {
		a, b := evs[i], evs[j]
		if a.thread != b.thread {
			return a.thread < b.thread
		}
		if a.ts != b.ts {
			return a.ts < b.ts
		}
		return a.end > b.end
	})
	type frame struct {
		ev    tev
		ph    int // effective phase
		scale float64
		child float64
	}
	var stack []frame
	flush := func(fr frame) {
		self := fr.ev.end - fr.ev.ts - fr.child
		if self <= 0 {
			return
		}
		s := stepOf(fr.ev.ts)
		if s < 0 {
			return
		}
		pid := int64(uint64(fr.ev.thread) >> 32)
		if skipProc[pid] {
			return
		}
		ph := fr.ph
		switch {
		case netProc[pid]:
			ph = phNetwork
		case ph == phNone && gpuProc[pid]:
			ph = phPaint
		case ph == phNone:
			ph = phOther
		}
		out[s][Phases[ph]] += self * fr.scale / 1000
	}
	var cur int64 = -1
	for _, e := range evs {
		if e.thread != cur {
			for len(stack) > 0 {
				flush(stack[len(stack)-1])
				stack = stack[:len(stack)-1]
			}
			cur = e.thread
		}
		for len(stack) > 0 && stack[len(stack)-1].ev.end <= e.ts {
			fr := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			flush(fr)
		}
		ph, scale := int(e.ph), 1.0
		if e.cpu >= 0 {
			scale = e.cpu
		}
		if len(stack) > 0 {
			top := &stack[len(stack)-1]
			if e.end > top.ev.end { // overlapping, not nested: clip
				e.end = top.ev.end
			}
			top.child += e.end - e.ts
			if ph == phNone {
				ph = top.ph
			}
			if e.cpu < 0 {
				scale = top.scale
			}
		}
		stack = append(stack, frame{ev: e, ph: ph, scale: scale})
	}
	for len(stack) > 0 {
		flush(stack[len(stack)-1])
		stack = stack[:len(stack)-1]
	}
	for _, m := range out {
		for k, v := range m {
			m[k] = float64(int64(v*10)) / 10
		}
	}
	return out, nil
}
