package audioproc

import (
	"fmt"
	"math"
	"os"
	"sort"
	"strings"
	"testing"
	"time"
)

func allOn(rate int) Config {
	return Config{SampleRate: rate, CaptureChannels: 1, RenderChannels: 1,
		EchoCancellation: true, NoiseSuppression: true, AutoGainControl: false, HighPass: true}
}

func mustNew(t testing.TB, c Config) *Processor {
	t.Helper()
	p, err := New(c)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func cpuStats(cpu []time.Duration) (mean, p99, worst time.Duration) {
	s := append([]time.Duration(nil), cpu...)
	sort.Slice(s, func(i, j int) bool { return s[i] < s[j] })
	var sum time.Duration
	for _, v := range s {
		sum += v
	}
	return sum / time.Duration(len(s)), s[len(s)*99/100], s[len(s)-1]
}

// reconvergence returns the first time >= at where the ERLE over half-second
// windows reaches want and stays there for the following window.
func reconvergence(sc *scenario, out []float32, at, want float64) float64 {
	for t := at; t+1 <= sc.dur; t += 0.1 {
		if erleWindow(sc, out, t, t+0.5) >= want && erleWindow(sc, out, t+0.5, t+1) >= want {
			return t - at
		}
	}
	return math.Inf(1)
}

type qualityResult struct {
	name                string
	erle2, erleAll, lin float64
	dtAtten, dtSDR      float64
	reconv              float64
	nr                  float64
	cpuMean, cpuWorst   time.Duration
	delay               time.Duration
}

func (r qualityResult) String() string {
	return fmt.Sprintf("%-28s ERLE@2s %5.1f  ERLE %5.1f  linERLE %5.1f  DTatt %5.2f  DTsdr %5.1f  reconv %4.2fs  NR %5.1f  cpu %6.1fus (max %6.1fus)  delay %v",
		r.name, r.erle2, r.erleAll, r.lin, r.dtAtten, r.dtSDR, r.reconv, r.nr,
		float64(r.cpuMean)/1e3, float64(r.cpuWorst)/1e3, r.delay)
}

func runSingleTalk(t testing.TB, name string, o scenarioOpts) qualityResult {
	sc := buildScenario(o)
	p := mustNew(t, allOn(o.rate))
	out, cpu, _ := sc.run(p)
	st := p.Stats()
	m, _, w := cpuStats(cpu)
	return qualityResult{name: name, erle2: erleWindow(sc, out, 2, 3), erleAll: erleWindow(sc, out, 2, o.dur),
		lin: st.LinearERLE, cpuMean: m, cpuWorst: w, delay: st.Delay, reconv: math.NaN(), dtAtten: math.NaN(),
		dtSDR: math.NaN(), nr: math.NaN()}
}

func runDoubleTalk(t testing.TB, name string, o scenarioOpts) qualityResult {
	o.nearFrom, o.nearTo = 8, o.dur
	sc := buildScenario(o)
	p := mustNew(t, allOn(o.rate))
	out, cpu, _ := sc.run(p)
	st := p.Stats()
	m, _, w := cpuStats(cpu)
	lat := o.rate / 200
	att, sdr := nearEndQuality(sc, out, 8, o.dur, lat)
	return qualityResult{name: name, erle2: erleWindow(sc, out, 2, 3), erleAll: erleWindow(sc, out, 2, 8),
		lin: st.LinearERLE, dtAtten: att, dtSDR: sdr, cpuMean: m, cpuWorst: w, delay: st.Delay,
		reconv: math.NaN(), nr: math.NaN()}
}

func runEarlyDoubleTalk(t testing.TB, name string, o scenarioOpts) qualityResult {
	o.nearFrom, o.nearTo = 1, 6
	sc := buildScenario(o)
	p := mustNew(t, allOn(o.rate))
	out, cpu, _ := sc.run(p)
	st := p.Stats()
	m, _, w := cpuStats(cpu)
	att, sdr := nearEndQuality(sc, out, 1, 6, o.rate/200)
	return qualityResult{name: name, erle2: math.NaN(), erleAll: erleWindow(sc, out, 7, o.dur),
		lin: st.LinearERLE, dtAtten: att, dtSDR: sdr, cpuMean: m, cpuWorst: w, delay: st.Delay,
		reconv: math.NaN(), nr: math.NaN()}
}

func runDelayJump(t testing.TB, name string, o scenarioOpts) qualityResult {
	o.jumpAt, o.jumpBy = 8, 0.1
	sc := buildScenario(o)
	p := mustNew(t, allOn(o.rate))
	out, cpu, _ := sc.run(p)
	st := p.Stats()
	m, _, w := cpuStats(cpu)
	return qualityResult{name: name, erle2: erleWindow(sc, out, 2, 3), erleAll: erleWindow(sc, out, 10, o.dur),
		lin: st.LinearERLE, reconv: reconvergence(sc, out, 8, 20), cpuMean: m, cpuWorst: w, delay: st.Delay,
		dtAtten: math.NaN(), dtSDR: math.NaN(), nr: math.NaN()}
}

func runNoise(t testing.TB, name string, o scenarioOpts) qualityResult {
	o.farFrom, o.farTo = o.dur, o.dur // no far end
	o.nearFrom, o.nearTo = 3, o.dur
	sc := buildScenario(o)
	p := mustNew(t, allOn(o.rate))
	out, cpu, _ := sc.run(p)
	m, _, w := cpuStats(cpu)
	// Noise reduction on frames without near-end speech, after 2 s.
	n := o.rate / 100
	var in, ou float64
	for f := 200; (f+1)*n <= len(out); f++ {
		var ne float64
		for i := f * n; i < (f+1)*n; i++ {
			ne += float64(sc.near[i]) * float64(sc.near[i])
		}
		// Also skip the frame after speech (gain release).
		if ne > 0 || (f > 0 && energy32(sc.near[(f-1)*n:f*n]) > 0) {
			continue
		}
		for i := f * n; i < (f+1)*n; i++ {
			in += sc.bg[i] * sc.bg[i]
			ou += float64(out[i]) * float64(out[i])
		}
	}
	att, sdr := nearEndQuality(sc, out, 3, o.dur, o.rate/200)
	return qualityResult{name: name, nr: 10 * math.Log10(in/math.Max(ou, 1e-20)), dtAtten: att, dtSDR: sdr,
		cpuMean: m, cpuWorst: w, erle2: math.NaN(), erleAll: math.NaN(), lin: math.NaN(), reconv: math.NaN()}
}

func energy32(x []float32) float64 {
	var e float64
	for _, v := range x {
		e += float64(v) * float64(v)
	}
	return e
}

func base(rate int) scenarioOpts {
	return scenarioOpts{rate: rate, dur: 14, delay: 0.08, rt60: 0.3, echoGainDB: -6, noiseDB: -65, seed: 1}
}

// TestQualityReport runs the acceptance scenarios and logs the metrics
// (go test -run QualityReport -v). The assertions are the design's
// acceptance bar.
func TestQualityReport(t *testing.T) {
	if testing.Short() {
		t.Skip("long")
	}
	if v := os.Getenv("AUDIOPROC_OVER"); v != "" {
		fmt.Sscan(v, &echoOver)
		defer func(v float64) { echoOver = v }(echoOver)
	}
	if v := os.Getenv("AUDIOPROC_XS"); v != "" {
		old := xsDecay
		fmt.Sscan(v, &xsDecay)
		defer func() { xsDecay = old }()
	}
	if v := os.Getenv("AUDIOPROC_HEAD"); v != "" {
		old := capHeadroom
		fmt.Sscan(v, &capHeadroom)
		defer func() { capHeadroom = old }()
	}
	if v := os.Getenv("AUDIOPROC_REL"); v != "" {
		old := erleRelease
		var db float64
		fmt.Sscan(v, &db)
		erleRelease = math.Pow(10, -db/1000)
		defer func() { erleRelease = old }()
	}
	var res []qualityResult
	for _, rate := range []int{16000, 48000} {
		r := fmt.Sprint(rate/1000, "k")
		o := base(rate)
		res = append(res, runSingleTalk(t, "single-talk "+r, o))
		o2 := o
		o2.nonlinear = true
		res = append(res, runSingleTalk(t, "single-talk nonlinear "+r, o2))
		o3 := o
		o3.rt60, o3.delay = 0.6, 0.25
		res = append(res, runSingleTalk(t, "single-talk rt60=.6 d=250ms "+r, o3))
		o3b := o
		o3b.rt60 = 0.45
		res = append(res, runSingleTalk(t, "single-talk rt60=.45 "+r, o3b))
		o4 := o
		o4.hintErr = -0.06
		res = append(res, runSingleTalk(t, "single-talk hint-60ms "+r, o4))
		o5 := o
		o5.dur = 16
		res = append(res, runDoubleTalk(t, "double-talk "+r, o5))
		res = append(res, runDelayJump(t, "delay-jump+100ms "+r, o5))
		o6 := o
		o6.noiseDB, o6.pinkNoise = -40, true
		res = append(res, runNoise(t, "noise pink -40dBFS "+r, o6))
		o7 := o
		o7.echoGainDB = 6
		res = append(res, runSingleTalk(t, "single-talk echo+6dB "+r, o7))
		o7.dur = 16
		res = append(res, runDoubleTalk(t, "double-talk echo+6dB "+r, o7))
		o8 := o
		o8.echoGainDB = -120
		o8.dur = 16
		res = append(res, runDoubleTalk(t, "double-talk no echo "+r, o8))
		for seed := int64(2); seed <= 3; seed++ {
			o9 := o
			o9.seed, o9.dur = seed, 16
			res = append(res, runSingleTalk(t, fmt.Sprintf("single-talk seed %d %s", seed, r), o9))
			res = append(res, runDoubleTalk(t, fmt.Sprintf("double-talk seed %d %s", seed, r), o9))
		}
		o10 := o
		res = append(res, runEarlyDoubleTalk(t, "double-talk from 1s "+r, o10))
	}
	for _, r := range res {
		t.Log(r.String())
	}
	for _, r := range res {
		// A 0.6 s reverberation time outlasts the 220 ms filter; the tail
		// beyond it is left to the suppressor, which gets about 22 dB
		// overall (see TODO.md). It is a stress case with a lower bar.
		minERLE := 25.0
		if strings.Contains(r.name, "rt60=.6") {
			minERLE = 20
		}
		if !math.IsNaN(r.erle2) && r.erle2 < minERLE {
			t.Errorf("%s: ERLE after 2 s %.1f dB < %.0f", r.name, r.erle2, minERLE)
		}
		if !math.IsNaN(r.dtAtten) && r.dtAtten > 3 {
			t.Errorf("%s: near-end attenuation %.2f dB > 3", r.name, r.dtAtten)
		}
		if !math.IsNaN(r.reconv) && r.reconv > 2 {
			t.Errorf("%s: re-convergence %.2f s > 2", r.name, r.reconv)
		}
		if !math.IsNaN(r.nr) && r.nr < 12 {
			t.Errorf("%s: noise reduction %.1f dB < 12", r.name, r.nr)
		}
	}
}

// TestDiag prints the canceller's internals per second for one scenario
// (AUDIOPROC_DIAG=single|dt|jump|nl|rt|hint|noecho, AUDIOPROC_RATE=16000).
func TestDiag(t *testing.T) {
	kind := os.Getenv("AUDIOPROC_DIAG")
	if kind == "" {
		t.Skip("set AUDIOPROC_DIAG")
	}
	rate := 16000
	if r := os.Getenv("AUDIOPROC_RATE"); r != "" {
		fmt.Sscan(r, &rate)
	}
	o := base(rate)
	o.dur = 16
	switch kind {
	case "dt":
		o.nearFrom, o.nearTo = 8, o.dur
	case "jump":
		o.jumpAt, o.jumpBy = 8, 0.1
	case "nl":
		o.nonlinear = true
	case "rt":
		o.rt60, o.delay = 0.6, 0.25
	case "hint":
		o.hintErr = -0.06
	case "noecho":
		o.echoGainDB = -120
		o.nearFrom, o.nearTo = 8, o.dur
	}
	sc := buildScenario(o)
	p := mustNew(t, allOn(o.rate))
	n := o.rate / 100
	capt := sc.capture()
	out := make([]float32, len(capt))
	buf := make([]float32, n)
	var sd, sf float64
	sw := 0
	for f := 0; f < len(capt)/n; f++ {
		p.AnalyzeRender(sc.far[f*n : (f+1)*n])
		copy(buf, capt[f*n:(f+1)*n])
		p.ProcessCapture(buf, sc.hint)
		copy(out[f*n:], buf)
		a := p.c.aec
		if a.switched {
			sw++
		}
		for i := 0; i < n; i++ {
			sd += p.c.d[i] * p.c.d[i]
			sf += a.ef[i] * a.ef[i]
		}
		if f%100 == 99 {
			sec := float64(f+1) / 100
			su := p.c.sup
			var gb, lb float64
			for b := range su.gainB {
				gb += su.gainB[b]
				lb += su.leakB[b]
			}
			line := fmt.Sprintf("t=%2.0fs lin %5.1f out %5.1f leak %.4f adapt %v sw %2d delay %d align %d div %d est %d conf %.0f gainB %.3g leakB %.3g fast %d",
				sec, 10*math.Log10(sd/sf), erleWindow(sc, out, sec-1, sec), a.leak, a.adapted, sw, p.c.delay, p.c.align,
				a.divergences, p.c.dly.est*p.c.dly.q, p.c.dly.conf, gb/float64(su.nband), lb/float64(su.nband), su.fast)
			if sc.near != nil && sec > o.nearFrom {
				at, sdr := nearEndQuality(sc, out, sec-1, sec, n/2)
				line += fmt.Sprintf(" nearAtt %.2f sdr %.1f", at, sdr)
			}
			t.Log(line)
			sd, sf, sw = 0, 0, 0
		}
	}
}
