package audioproc

import (
	"math"
	"sync"
	"testing"
	"time"
)

func TestNewValidates(t *testing.T) {
	for _, c := range []Config{
		{SampleRate: 44100, CaptureChannels: 1},
		{SampleRate: 0, CaptureChannels: 1},
		{SampleRate: 16000, CaptureChannels: 0},
		{SampleRate: 16000, CaptureChannels: MaxChannels + 1},
		{SampleRate: 16000, CaptureChannels: 1, RenderChannels: -1},
	} {
		if _, err := New(c); err == nil {
			t.Errorf("New(%+v) succeeded", c)
		}
	}
	for _, r := range []int{8000, 16000, 24000, 32000, 48000} {
		p, err := New(Config{SampleRate: r, CaptureChannels: 2, RenderChannels: 2, EchoCancellation: true,
			NoiseSuppression: true, AutoGainControl: true, HighPass: true})
		if err != nil {
			t.Fatalf("rate %d: %v", r, err)
		}
		n := r / 100
		buf := make([]float32, 2*n)
		for i := 0; i < 50; i++ {
			p.AnalyzeRender(buf)
			p.ProcessCapture(buf, 50*time.Millisecond)
		}
	}
}

// With every stage off, processing is the identity (up to clamping).
func TestPassThrough(t *testing.T) {
	p := mustNew(t, Config{SampleRate: 48000, CaptureChannels: 2})
	buf := make([]float32, 960)
	want := make([]float32, 960)
	for i := range buf {
		buf[i] = float32(math.Sin(float64(i) * 0.01))
		want[i] = buf[i]
	}
	p.ProcessCapture(buf, 0)
	for i := range buf {
		if buf[i] != want[i] {
			t.Fatalf("sample %d changed: %v -> %v", i, want[i], buf[i])
		}
	}
}

func TestBadFrames(t *testing.T) {
	p := mustNew(t, allOn(16000))
	short := []float32{float32(math.NaN()), 3, -3, 0.5}
	p.ProcessCapture(short, 0)
	if short[0] != 0 || short[1] != 1 || short[2] != -1 || short[3] != 0.5 {
		t.Fatalf("wrong-length frame not sanitized: %v", short)
	}
	p.AnalyzeRender(make([]float32, 16000)) // 1 s: longer than accepted, ignored
	if p.Stats().BadFrames != 1 {
		t.Fatalf("BadFrames = %d", p.Stats().BadFrames)
	}
}

func TestConstraints(t *testing.T) {
	f, tr := false, true
	cases := []struct {
		c    Constraints
		want Settings
	}{
		{Constraints{}, Settings{true, true, true}},
		{Constraints{EchoCancellation: &f}, Settings{false, false, false}},
		{Constraints{EchoCancellation: &f, NoiseSuppression: &tr}, Settings{false, true, false}},
		{Constraints{AutoGainControl: &f}, Settings{true, true, false}},
		{Constraints{NoiseSuppression: &f, AutoGainControl: &f}, Settings{true, false, false}},
	}
	for _, tc := range cases {
		if got := ResolveConstraints(tc.c); got != tc.want {
			t.Errorf("%+v: got %+v want %+v", tc.c, got, tc.want)
		}
	}
	c := ConfigFor(Settings{true, true, true}, 48000, 1, 2, OSProcessing{EchoCancelled: true})
	if !c.HighPass || !c.EchoCancellation || c.RenderChannels != 2 {
		t.Fatalf("ConfigFor: %+v", c)
	}
	p := mustNew(t, c)
	if p.c.aecOn || !p.c.nsOn || !p.c.agcOn {
		t.Fatalf("OS echo cancellation not honoured: aec %v ns %v agc %v", p.c.aecOn, p.c.nsOn, p.c.agcOn)
	}
	c.OS = OSProcessing{NoiseSuppressed: true, GainControlled: true}
	if err := p.SetConfig(c); err != nil {
		t.Fatal(err)
	}
	if !p.c.aecOn || p.c.nsOn || p.c.agcOn {
		t.Fatalf("OS flags after SetConfig: aec %v ns %v agc %v", p.c.aecOn, p.c.nsOn, p.c.agcOn)
	}
}

func TestSetConfigRestartsOnFormatChange(t *testing.T) {
	p := mustNew(t, allOn(16000))
	old := p.c
	c := allOn(16000)
	c.AutoGainControl = true
	if err := p.SetConfig(c); err != nil || p.c != old {
		t.Fatalf("flag change rebuilt the core (err %v)", err)
	}
	if err := p.SetConfig(allOn(48000)); err != nil || p.c == old || p.c.n != 480 {
		t.Fatalf("rate change did not rebuild (err %v)", err)
	}
	if err := p.SetConfig(Config{SampleRate: 11025, CaptureChannels: 1}); err == nil {
		t.Fatal("bad rate accepted")
	}
}

func TestNoAllocs(t *testing.T) {
	for _, rate := range []int{16000, 48000} {
		c := allOn(rate)
		c.AutoGainControl = true
		p := mustNew(t, c)
		n := rate / 100
		sp := speech(rate, 3, talker{f0: 120, seed: 5, levelDB: -20}, 0.8)
		buf := make([]float32, n)
		f := 0
		step := func() {
			off := (f % (len(sp)/n - 1)) * n
			p.AnalyzeRender(sp[off : off+n])
			for i := range buf {
				buf[i] = 0.5 * sp[off+i]
			}
			p.ProcessCapture(buf, 40*time.Millisecond)
			f++
		}
		for i := 0; i < 300; i++ { // warm up past start-up and the first delay lock
			step()
		}
		if a := testing.AllocsPerRun(200, step); a != 0 {
			t.Errorf("rate %d: %v allocations per frame", rate, a)
		}
	}
}

// The render and capture sides run on different goroutines in the audio
// engine (run with -race on the lab host).
func TestConcurrentRenderCapture(t *testing.T) {
	p := mustNew(t, allOn(16000))
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		buf := make([]float32, 160)
		for i := 0; i < 500; i++ {
			buf[i%160] = float32(i%7) * 0.1
			p.AnalyzeRender(buf)
		}
	}()
	go func() {
		defer wg.Done()
		buf := make([]float32, 160)
		for i := 0; i < 500; i++ {
			p.ProcessCapture(buf, 30*time.Millisecond)
		}
	}()
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = p.Stats()
			c := allOn(16000)
			c.NoiseSuppression = i%2 == 0
			_ = p.SetConfig(c)
		}
	}()
	wg.Wait()
}

// The delay estimate lands on the direct path for a range of delays.
func TestDelayEstimate(t *testing.T) {
	for _, rate := range []int{16000, 48000} {
		for _, d := range []float64{0.03, 0.12, 0.3, 0.55} {
			o := base(rate)
			o.dur, o.delay, o.hintErr = 6, d, -d // no hint
			sc := buildScenario(o)
			p := mustNew(t, allOn(rate))
			sc.run(p)
			st := p.Stats()
			got := st.Delay.Seconds()
			if !st.DelayLocked || math.Abs(got-d) > 0.012 {
				t.Errorf("rate %d delay %.0f ms: estimate %.1f ms (locked %v)", rate, d*1000, got*1000, st.DelayLocked)
			}
		}
	}
}

func TestAGC(t *testing.T) {
	rate := 16000
	c := Config{SampleRate: rate, CaptureChannels: 1, NoiseSuppression: true, AutoGainControl: true, HighPass: true}
	p := mustNew(t, c)
	near := speech(rate, 12, talker{f0: 200, seed: 9, levelDB: -42}, 0.9)
	bg := noise(len(near), -75, 3, false)
	n := rate / 100
	out := make([]float32, len(near))
	buf := make([]float32, n)
	for f := 0; f < len(near)/n; f++ {
		for i := range buf {
			buf[i] = near[f*n+i] + float32(bg[f*n+i])
		}
		p.ProcessCapture(buf, 0)
		copy(out[f*n:], buf)
	}
	st := p.Stats()
	// Active-speech level of the last 4 s.
	var e float64
	var cnt int
	for i := 8 * rate; i < len(near); i++ {
		if near[i] != 0 {
			e += float64(out[i]) * float64(out[i])
			cnt++
		}
	}
	lvl := 10 * math.Log10(e/float64(cnt))
	t.Logf("gain %.1f dB, output speech level %.1f dBFS, speech estimate %.1f dBFS", st.GainDB, lvl, st.SpeechLevelDBFS)
	if st.GainDB < 15 || lvl < -26 || lvl > -15 {
		t.Errorf("AGC did not bring -42 dBFS speech near the target: gain %.1f dB, level %.1f dBFS", st.GainDB, lvl)
	}
	// Loud input: the limiter keeps peaks under -1 dBFS.
	loud := make([]float32, n)
	for f := 0; f < 200; f++ {
		for i := range loud {
			loud[i] = float32(0.98 * math.Sin(float64(f*n+i)*0.2))
		}
		p.ProcessCapture(loud, 0)
		for _, v := range loud {
			if math.Abs(float64(v)) > limCeiling+1e-6 {
				t.Fatalf("limiter let %v through", v)
			}
		}
	}
}

// Two laptops in one room, each running the processor with gain control:
// A's output is played in B's room and B's is played in A's room. A burst of
// speech at the start must die away instead of building up (howling).
func TestNoHowlingLoop(t *testing.T) {
	if testing.Short() {
		t.Skip("long")
	}
	rate := 16000
	n := rate / 100
	mk := func() *Processor {
		c := allOn(rate)
		c.AutoGainControl = true
		return mustNew(t, c)
	}
	pa, pb := mk(), mk()
	ca := newStreamConv(rir(rate, 0.3, 0.002, 0, 101), n) // loud speakers: echo as loud as the far end
	cb := newStreamConv(rir(rate, 0.35, 0.003, 0, 102), n)
	// Quiet talkers (the gain control lifts them by about 15 dB): A talks
	// at 0-3 s and 10-13 s, B at 5-8 s; then both rooms are silent.
	talkA := speech(rate, 30, talker{f0: 150, seed: 77, levelDB: -35}, 0.9)
	talkB := speech(rate, 30, talker{f0: 220, seed: 78, levelDB: -35}, 0.9)
	gate := func(x []float32, spans ...[2]float64) {
		for i := range x {
			t := float64(i) / float64(rate)
			on := false
			for _, s := range spans {
				on = on || t >= s[0] && t < s[1]
			}
			if !on {
				x[i] = 0
			}
		}
	}
	gate(talkA, [2]float64{0, 3}, [2]float64{10, 13})
	gate(talkB, [2]float64{5, 8})
	const net = 6 // frames of network + jitter buffer delay each way
	const total = 30 * 100
	aOut := make([]float32, total*n)
	bOut := make([]float32, total*n)
	bgA := noise(total*n, -60, 4, true)
	bgB := noise(total*n, -60, 5, true)
	silence := make([]float32, n)
	echo := make([]float64, n)
	buf := make([]float32, n)
	for f := 0; f < total; f++ {
		spkA, spkB := silence, silence // what each loudspeaker plays now
		if f >= net {
			spkA = bOut[(f-net)*n : (f-net+1)*n]
			spkB = aOut[(f-net)*n : (f-net+1)*n]
		}
		pa.AnalyzeRender(spkA)
		ca.push(spkA, echo)
		for i := 0; i < n; i++ {
			buf[i] = float32(echo[i] + bgA[f*n+i] + float64(talkA[f*n+i]))
		}
		pa.ProcessCapture(buf, 20*time.Millisecond)
		copy(aOut[f*n:], buf)

		pb.AnalyzeRender(spkB)
		cb.push(spkB, echo)
		for i := 0; i < n; i++ {
			buf[i] = float32(echo[i] + bgB[f*n+i] + float64(talkB[f*n+i]))
		}
		pb.ProcessCapture(buf, 20*time.Millisecond)
		copy(bOut[f*n:], buf)
		if testing.Verbose() && f%100 == 99 {
			sa, sb := pa.Stats(), pb.Stats()
			sec := float64(f+1) / 100
			t.Logf("t=%2.0f A %6.1f dBFS gain %5.1f erle %5.1f lin %5.1f delay %v | B %6.1f dBFS gain %5.1f erle %5.1f lin %5.1f delay %v",
				sec, levelDB(aOut, rate, sec-1, sec), sa.GainDB, sa.ERLE, sa.LinearERLE, sa.Delay,
				levelDB(bOut, rate, sec-1, sec), sb.GainDB, sb.ERLE, sb.LinearERLE, sb.Delay)
		}
	}
	burst := levelDB(aOut, rate, 0, 3)
	var late float64 = -200
	for s := 15.0; s < 30; s++ { // every second of the silent part
		late = math.Max(late, math.Max(levelDB(aOut, rate, s, s+1), levelDB(bOut, rate, s, s+1)))
	}
	t.Logf("A output while talking %.1f dBFS (gain %.1f dB), loudest second of the silent part %.1f dBFS",
		burst, pa.Stats().GainDB, late)
	// What is left must be the (gain-controlled) noise floor, not a loop:
	// below the gain control's noise ceiling and not growing.
	early := math.Max(levelDB(aOut, rate, 15, 20), levelDB(bOut, rate, 15, 20))
	end := math.Max(levelDB(aOut, rate, 25, 30), levelDB(bOut, rate, 25, 30))
	if late > agcMaxNoiseDBF+3 || end > early+3 {
		t.Errorf("loop does not die away: loudest silent second %.1f dBFS, 15-20 s %.1f, 25-30 s %.1f", late, early, end)
	}
}
