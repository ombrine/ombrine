//go:build linux

package perfbench

import (
	"bytes"
	"compress/gzip"
	"errors"
	"io"
	"math"
	"os"
	"strings"
)

// A minimal reader of pprof profile.proto (gzipped protobuf): just what
// the phase attribution needs.

type pbuf struct {
	b []byte
	i int
}

func (p *pbuf) varint() (uint64, error) {
	var v uint64
	for s := uint(0); s < 64; s += 7 {
		if p.i >= len(p.b) {
			return 0, io.ErrUnexpectedEOF
		}
		c := p.b[p.i]
		p.i++
		v |= uint64(c&0x7f) << s
		if c < 0x80 {
			return v, nil
		}
	}
	return 0, errors.New("varint overflow")
}

// field reads one field: number, wire type, varint value or bytes.
func (p *pbuf) field() (num int, wt int, v uint64, data []byte, err error) {
	k, err := p.varint()
	if err != nil {
		return
	}
	num, wt = int(k>>3), int(k&7)
	switch wt {
	case 0:
		v, err = p.varint()
	case 1:
		if p.i+8 > len(p.b) {
			err = io.ErrUnexpectedEOF
			return
		}
		p.i += 8
	case 2:
		var n uint64
		if n, err = p.varint(); err != nil {
			return
		}
		if uint64(len(p.b)-p.i) < n {
			err = io.ErrUnexpectedEOF
			return
		}
		data = p.b[p.i : p.i+int(n)]
		p.i += int(n)
	case 5:
		if p.i+4 > len(p.b) {
			err = io.ErrUnexpectedEOF
			return
		}
		p.i += 4
	default:
		err = errors.New("bad wire type")
	}
	return
}

// packed or repeated varints
func appendVarints(dst []uint64, wt int, v uint64, data []byte) []uint64 {
	if wt == 0 {
		return append(dst, v)
	}
	q := pbuf{b: data}
	for q.i < len(q.b) {
		x, err := q.varint()
		if err != nil {
			break
		}
		dst = append(dst, x)
	}
	return dst
}

type profFunc struct{ name, file string }

type profile struct {
	samples [][2][]uint64       // location ids (leaf first), values
	slabels [][][2]uint64       // per sample: (key, str) string indices of its labels
	locs    map[uint64][]uint64 // location id -> function ids (innermost first)
	funcs   map[uint64]profFunc
	valIdx  int // index of the cpu nanoseconds value
	strs    []string
}

func readProfile(path string) (*profile, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) > 2 && b[0] == 0x1f && b[1] == 0x8b {
		zr, err := gzip.NewReader(bytes.NewReader(b))
		if err != nil {
			return nil, err
		}
		if b, err = io.ReadAll(io.LimitReader(zr, 1<<30)); err != nil {
			return nil, err
		}
	}
	pr := &profile{locs: map[uint64][]uint64{}, funcs: map[uint64]profFunc{}}
	var strs []string
	type rawFunc struct{ id, name, file uint64 }
	var rfs []rawFunc
	var sampleTypes [][2]uint64
	p := pbuf{b: b}
	for p.i < len(p.b) {
		num, wt, _, data, err := p.field()
		if err != nil {
			return nil, err
		}
		switch num {
		case 1: // sample_type
			q := pbuf{b: data}
			var t [2]uint64
			for q.i < len(q.b) {
				n, _, v, _, err := q.field()
				if err != nil {
					break
				}
				if n == 1 || n == 2 {
					t[n-1] = v
				}
			}
			sampleTypes = append(sampleTypes, t)
		case 2: // sample
			q := pbuf{b: data}
			var locs, vals []uint64
			var labs [][2]uint64
			for q.i < len(q.b) {
				n, wt, v, d, err := q.field()
				if err != nil {
					break
				}
				switch n {
				case 1:
					locs = appendVarints(locs, wt, v, d)
				case 2:
					vals = appendVarints(vals, wt, v, d)
				case 3: // label {key, str, num}
					l := pbuf{b: d}
					var kv [2]uint64
					for l.i < len(l.b) {
						ln, _, lv, _, err := l.field()
						if err != nil {
							break
						}
						if ln == 1 || ln == 2 {
							kv[ln-1] = lv
						}
					}
					if len(labs) < 8 {
						labs = append(labs, kv)
					}
				}
			}
			pr.samples = append(pr.samples, [2][]uint64{locs, vals})
			pr.slabels = append(pr.slabels, labs)
		case 4: // location
			q := pbuf{b: data}
			var id uint64
			var fns []uint64
			for q.i < len(q.b) {
				n, _, v, d, err := q.field()
				if err != nil {
					break
				}
				switch n {
				case 1:
					id = v
				case 4: // line
					l := pbuf{b: d}
					for l.i < len(l.b) {
						ln, _, lv, _, err := l.field()
						if err != nil {
							break
						}
						if ln == 1 {
							fns = append(fns, lv)
						}
					}
				}
			}
			pr.locs[id] = fns
		case 5: // function
			q := pbuf{b: data}
			var f rawFunc
			for q.i < len(q.b) {
				n, _, v, _, err := q.field()
				if err != nil {
					break
				}
				switch n {
				case 1:
					f.id = v
				case 2:
					f.name = v
				case 4:
					f.file = v
				}
			}
			rfs = append(rfs, f)
		case 6:
			strs = append(strs, string(data))
		}
		_ = wt
	}
	str := func(i uint64) string {
		if i < uint64(len(strs)) {
			return strs[i]
		}
		return ""
	}
	for _, f := range rfs {
		pr.funcs[f.id] = profFunc{name: str(f.name), file: str(f.file)}
	}
	pr.strs = strs
	pr.valIdx = len(sampleTypes) - 1
	for i, t := range sampleTypes {
		if str(t[1]) == "nanoseconds" {
			pr.valIdx = i
		}
	}
	return pr, nil
}

// classifyGoFrame maps one function to a phase (phNone: neutral, look
// further out). gc is reported separately: it wins wherever it appears.
func classifyGoFrame(f profFunc) (ph int, gc bool) {
	n := f.name
	switch {
	case strings.HasPrefix(n, "runtime.gc") || strings.HasPrefix(n, "runtime.bgsweep") || strings.HasPrefix(n, "runtime.bgscavenge") ||
		strings.HasPrefix(n, "runtime.markroot") || strings.HasPrefix(n, "runtime.scanobject") || strings.HasPrefix(n, "runtime.sweepone") ||
		strings.HasPrefix(n, "runtime.(*gcWork)") || strings.HasPrefix(n, "runtime.greyobject") || strings.HasPrefix(n, "runtime.(*mspan).sweep") ||
		strings.HasPrefix(n, "runtime.scanstack") || strings.HasPrefix(n, "runtime.wbBuf") || strings.HasPrefix(n, "runtime.(*sweepLocked)"):
		return phGC, true
	case strings.HasPrefix(n, "browser/imagecodec") || strings.HasPrefix(n, "image/"):
		return phDecode, false
	case strings.HasPrefix(n, "browser/js/syntax."), strings.HasPrefix(n, "browser/js.(*compiler)"),
		strings.HasPrefix(n, "browser/js.compile"), strings.HasPrefix(n, "browser/js.Compile"),
		strings.HasPrefix(n, "browser/js.(*Runtime).compile"), strings.HasPrefix(n, "browser/js.(*scope"),
		strings.HasPrefix(n, "browser/js.analyze"), strings.HasPrefix(n, "browser/js.resolve"):
		return phCompile, false
	case strings.HasPrefix(n, "browser/js") || strings.HasPrefix(n, "browser/webapi"):
		return phExec, false
	case strings.HasPrefix(n, "browser/html.") || strings.HasPrefix(n, "browser/xml."):
		return phHTML, false
	case strings.HasPrefix(n, "browser/css") || strings.HasPrefix(n, "browser/style") || strings.HasPrefix(n, "browser/anim"):
		return phStyle, false
	case strings.HasPrefix(n, "browser/layout."):
		file := f.file
		if i := strings.LastIndexByte(file, '/'); i >= 0 {
			file = file[i+1:]
		}
		if strings.HasPrefix(file, "paint") || file == "display.go" || file == "bands.go" || file == "mask.go" || file == "clippath.go" || file == "selection.go" {
			return phPaint, false
		}
		return phLayout, false
	case strings.HasPrefix(n, "browser/gfx/text"):
		return phNone, false // shaping for layout, glyphs for paint: the caller decides
	case strings.HasPrefix(n, "browser/gfx") || strings.HasPrefix(n, "browser/svg") || strings.HasPrefix(n, "browser/canvas"):
		return phPaint, false
	case strings.HasPrefix(n, "browser/engine."):
		ln := strings.ToLower(n)
		if strings.Contains(ln, "paint") || strings.Contains(ln, "tile") || strings.Contains(ln, "snapshot") || strings.Contains(ln, "framediff") {
			return phPaint, false
		}
		if strings.Contains(ln, "decode") {
			return phDecode, false
		}
		return phNone, false
	case strings.HasPrefix(n, "browser/netload") || strings.HasPrefix(n, "net/") || strings.HasPrefix(n, "net.") ||
		strings.HasPrefix(n, "crypto/") || strings.HasPrefix(n, "browser/internal/brotli") || strings.HasPrefix(n, "browser/internal/zstd") ||
		strings.HasPrefix(n, "compress/") || strings.HasPrefix(n, "vendor/golang.org/x/net") || strings.HasPrefix(n, "golang.org/x/net") ||
		strings.HasPrefix(n, "browser/internal/secfetch") || strings.HasPrefix(n, "browser/internal/perfbench.(*countingTransport)") ||
		strings.HasPrefix(n, "browser/internal/perfbench.(*countingBody)"):
		return phNetwork, false
	}
	return phNone, false
}

// maxProfDepth is the runtime profiler's stack depth limit: deeper stacks
// lose their outer frames.
const maxProfDepth = 64

// profStats is the analysis of one step's CPU profile.
type profStats struct {
	phases    map[string]float64 // ms
	spanPh    map[string]float64 // "task/phase" ms ("-" off the event loop)
	mainAlloc float64            // event-loop samples in the allocator (not GC assists), ms
	total     float64            // ms sampled
	truncated float64            // share of samples at the depth limit
}

// taskPhase is the phase of a sample no frame classifies (a leaf in
// neutral code whose outer frames were cut): the event-loop task it ran in.
func taskPhase(task string) int {
	switch task {
	case "", "-":
		return phOther
	case "parser":
		return phHTML
	case "layout":
		return phLayout
	case "style":
		return phStyle
	case "paint", "render", "svg raster", "task rendering", "rendering observers":
		return phPaint
	case "task networking":
		return phNetwork
	}
	return phExec // script, timers, microtasks, dispatch and other tasks run script
}

// analyzeProfile attributes the CPU samples of a profile to phases: the
// innermost classified frame decides, GC frames anywhere win, and samples
// with no classified frame fall back to their task label (tracer.go).
func analyzeProfile(path string) (*profStats, error) {
	pr, err := readProfile(path)
	if err != nil {
		return nil, err
	}
	str := func(i uint64) string {
		if i < uint64(len(pr.strs)) {
			return pr.strs[i]
		}
		return ""
	}
	totals := make([]float64, len(Phases))
	spanPh := map[string]float64{}
	cache := map[uint64]int{}
	var all, trunc, mainAlloc float64
	for si, s := range pr.samples {
		locs, vals := s[0], s[1]
		if pr.valIdx >= len(vals) {
			continue
		}
		v := float64(vals[pr.valIdx])
		task := "-"
		if si < len(pr.slabels) {
			for _, kv := range pr.slabels[si] {
				if str(kv[0]) == "task" {
					task = str(kv[1])
				}
			}
		}
		ph := phNone
		gc, alloc := false, false
		for _, lid := range locs {
			for _, fid := range pr.locs[lid] {
				c, ok := cache[fid]
				if !ok {
					p, g := classifyGoFrame(pr.funcs[fid])
					c = p
					if g {
						c = 100
					} else if strings.HasPrefix(pr.funcs[fid].name, "runtime.mallocgc") {
						c = 101
					}
					cache[fid] = c
				}
				switch {
				case c == 100:
					gc = true
				case c == 101:
					alloc = true
				case c != phNone && ph == phNone:
					ph = c
				}
			}
		}
		if alloc && !gc && task != "-" {
			mainAlloc += v
		}
		switch {
		case gc:
			ph = phGC
		case ph == phNone:
			ph = taskPhase(task)
		}
		all += v
		if len(locs) >= maxProfDepth {
			trunc += v
		}
		totals[ph] += v
		if k := task + "/" + Phases[ph]; len(spanPh) < 400 || spanPh[k] > 0 {
			spanPh[k] += v
		}
	}
	st := &profStats{phases: map[string]float64{}, spanPh: map[string]float64{}, total: all / 1e6, mainAlloc: mainAlloc / 1e6}
	if all > 0 {
		st.truncated = trunc / all
	}
	for i, t := range totals {
		if t > 0 {
			st.phases[Phases[i]] = t / 1e6
		}
	}
	for k, t := range spanPh {
		if t >= 1e6 { // at least 1 ms
			st.spanPh[k] = t / 1e6
		}
	}
	return st, nil
}

// scaleMS multiplies every value of m by f, rounding to 0.1 ms.
func scaleMS(m map[string]float64, f float64) map[string]float64 {
	out := make(map[string]float64, len(m))
	for k, v := range m {
		out[k] = math.Round(v*f*10) / 10
	}
	return out
}

// profilePhases is the unscaled phase breakdown of a profile (ms).
func profilePhases(path string) (map[string]float64, error) {
	st, err := analyzeProfile(path)
	if err != nil {
		return nil, err
	}
	return scaleMS(st.phases, 1), nil
}
