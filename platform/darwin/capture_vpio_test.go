package darwin

// Unit tests of the GOOS-independent VoiceProcessingIO parts: rings,
// registry, callback bodies, voice output stream, conversion, layouts
// and constants (run on Linux too).

import (
	"errors"
	"math"
	"runtime"
	"sync"
	"testing"
	"time"
	"unsafe"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/ptypes"
)

func TestVPIOLayouts(t *testing.T) {
	sizes := []struct {
		name      string
		got, want uintptr
	}{
		{"AudioComponentDescription", unsafe.Sizeof(audioComponentDescription{}), 20},
		{"AURenderCallbackStruct", unsafe.Sizeof(auRenderCallbackStruct{}), 16},
		{"AudioBuffer", unsafe.Sizeof(audioBuffer{}), 16},
		{"AudioBufferList(1)", unsafe.Sizeof(audioBufferList1{}), 24},
		{"AudioBufferList.mBuffers", unsafe.Offsetof(audioBufferList1{}.Buffers), 8},
		{"AudioBuffer.mData", unsafe.Offsetof(audioBuffer{}.Data), 8},
		{"AudioStreamBasicDescription", unsafe.Sizeof(lpcmFormat{}), 40},
		{"AUVoiceIOOtherAudioDuckingConfiguration", unsafe.Sizeof(duckingConfig{}), 8},
		{"ducking level offset", unsafe.Offsetof(duckingConfig{}.Level), 4},
		{"AudioObjectPropertyAddress", unsafe.Sizeof(aoPropAddr{}), 12},
	}
	for _, s := range sizes {
		if s.got != s.want {
			t.Errorf("%s: %d bytes, want %d", s.name, s.got, s.want)
		}
	}
	if renderListSize(1) != int(unsafe.Sizeof(audioBufferList1{})) {
		t.Errorf("renderListSize(1) = %d", renderListSize(1))
	}
	f := floatFormat(48000, vpioUnitChannels)
	if f.FormatID != 0x6c70636d || f.FormatFlags != 9 || f.BytesPerFrame != 4 || f.BytesPerPacket != 4 ||
		f.FramesPerPacket != 1 || f.ChannelsPerFrame != 1 || f.BitsPerChannel != 32 || f.SampleRate != 48000 {
		t.Errorf("VPIO stream format %+v", f)
	}
}

func TestVPIOConstants(t *testing.T) {
	d := vpioDescription()
	if d.Type != 0x61756f75 || d.SubType != 0x7670696f || d.Manufacturer != 0x6170706c || d.Flags != 0 || d.FlagsMask != 0 {
		t.Errorf("component description %#x", d)
	}
	props := map[string][2]uint32{
		"StreamFormat":           {kAudioUnitPropertyStreamFormat, 8},
		"Latency":                {kAudioUnitPropertyLatency, 12},
		"MaximumFramesPerSlice":  {kAudioUnitPropertyMaximumFramesPerSlice, 14},
		"SetRenderCallback":      {kAudioUnitPropertySetRenderCallback, 23},
		"ShouldAllocateBuffer":   {kAudioUnitPropertyShouldAllocateBuffer, 51},
		"CurrentDevice":          {kAudioOutputUnitPropertyCurrentDevice, 2000},
		"IsRunning":              {kAudioOutputUnitPropertyIsRunning, 2001},
		"EnableIO":               {kAudioOutputUnitPropertyEnableIO, 2003},
		"SetInputCallback":       {kAudioOutputUnitPropertySetInputCallback, 2005},
		"BypassVoiceProcessing":  {kAUVoiceIOPropertyBypassVoiceProcessing, 2100},
		"EnableAGC":              {kAUVoiceIOPropertyVoiceProcessingEnableAGC, 2101},
		"MuteOutput":             {kAUVoiceIOPropertyMuteOutput, 2104},
		"OtherAudioDucking":      {kAUVoiceIOPropertyOtherAudioDuckingConfiguration, 2108},
		"scope global":           {kAudioUnitScopeGlobal, 0},
		"scope input":            {kAudioUnitScopeInput, 1},
		"scope output":           {kAudioUnitScopeOutput, 2},
		"output bus":             {vpioBusOutput, 0},
		"input bus":              {vpioBusInput, 1},
		"OutputIsSilence":        {kAudioUnitRenderActionOutputIsSilence, 16},
		"device latency ltnc":    {kAudioDevicePropertyLatency, 0x6c746e63},
		"device safety saft":     {kAudioDevicePropertySafetyOffset, 0x73616674},
		"device buffer fsiz":     {kAudioDevicePropertyBufferFrameSize, 0x6673697a},
		"device alive livn":      {kAudioDevicePropertyDeviceIsAlive, 0x6c69766e},
		"ducking level min (10)": {kAUVoiceIOOtherAudioDuckingLevelMin, 10},
	}
	for name, v := range props {
		if v[0] != v[1] {
			t.Errorf("%s = %d (%#x), want %d (%#x)", name, v[0], v[0], v[1], v[1])
		}
	}
	errs := map[int32]error{
		kAudioComponentErrInstanceInvalidated: ptypes.ErrDeviceLost,
		kAudioComponentErrNotPermitted:        ptypes.ErrCaptureDenied,
		kAudioUnitErrUnauthorized:             ptypes.ErrCaptureDenied,
		kAudioUnitErrFormatNotSupported:       ptypes.ErrCaptureFormat,
		aqeInvalidDevice:                      ptypes.ErrDeviceNotFound,
	}
	for st, want := range errs {
		if err := vpioStatusError("op", st); !errors.Is(err, want) {
			t.Errorf("vpioStatusError(%d) = %v, want %v", st, err, want)
		}
	}
}

func TestVPIORing(t *testing.T) {
	if r := newRTRing(100); r.size() != 128 {
		t.Fatalf("size %d, want 128", r.size())
	}
	if r := newRTRing(0); r.size() != rtRingMin {
		t.Fatalf("min size %d", r.size())
	}
	if r := newRTRing(math.MaxInt32); r.size() != rtRingMax {
		t.Fatalf("max size %d", r.size())
	}
	r := newRTRing(64)
	in := make([]float32, 100)
	for i := range in {
		in[i] = float32(i)
	}
	if n := r.write(in[:50], 2); n != 50 {
		t.Fatalf("write %d", n)
	}
	out := make([]float32, 64)
	if n := r.read(out[:41], 2); n != 40 { // rounded down to whole frames
		t.Fatalf("read %d", n)
	}
	if n := r.write(in[50:], 2); n != 50 { // 10 buffered, 54 free; wraps
		t.Fatalf("wrapped write %d", n)
	}
	if n := r.write(in, 3); n != 3 { // 4 free, whole 3-sample frames only
		t.Fatalf("partial write %d", n)
	}
	if n := r.write(in, 2); n != 0 { // 1 free
		t.Fatalf("write to a full ring: %d", n)
	}
	if n := r.discard(4); n != 4 {
		t.Fatalf("discard %d", n)
	}
	n := r.read(out, 1)
	if n != 59 {
		t.Fatalf("read %d", n)
	}
	for i := 0; i < n; i++ {
		want := float32(44 + i)
		if i >= 56 {
			want = float32(i - 56)
		}
		if out[i] != want {
			t.Fatalf("out[%d] = %v, want %v", i, out[i], want)
		}
	}
	if r.discard(10) != 0 || r.buffered() != 0 {
		t.Fatal("empty ring not empty")
	}
}

// TestVPIORingConcurrent runs one producer and one consumer flat out
// (under -race in the lab) and checks the sequence arrives intact.
func TestVPIORingConcurrent(t *testing.T) {
	const total = 400000
	r := newRTRing(256)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		buf := make([]float32, 37)
		next := 0
		for next < total {
			k := min(len(buf), total-next)
			for i := 0; i < k; i++ {
				buf[i] = float32(next + i)
			}
			next += r.write(buf[:k], 1)
			runtime.Gosched()
		}
	}()
	buf := make([]float32, 53)
	want := 0
	for want < total {
		n := r.read(buf, 1)
		for i := 0; i < n; i++ {
			if buf[i] != float32(want) {
				t.Fatalf("sample %d = %v", want, buf[i])
			}
			want++
		}
		if n == 0 {
			runtime.Gosched()
		}
	}
	wg.Wait()
}

// TestVPIOPlaybackConcurrent: a Write goroutine against a render
// "callback" goroutine with flushes and pauses in between.
func TestVPIOPlaybackConcurrent(t *testing.T) {
	v, err := newVoiceOut(ptypes.AudioConfig{SampleRate: 48000, Channels: 1, TargetLatency: 20 * time.Millisecond}, 48000, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // the render callback
		defer wg.Done()
		out := make([]float32, 480)
		for {
			select {
			case <-stop:
				return
			default:
			}
			v.pb.render(out, time.Now().UnixNano())
			for _, s := range out {
				if s != 0 && s != 0.5 {
					t.Errorf("rendered %v", s)
					return
				}
			}
			runtime.Gosched()
		}
	}()
	data := make([]float32, 4800)
	for i := range data {
		data[i] = 0.5
	}
	for i := 0; i < 20; i++ {
		if n, err := v.Write(data); n != len(data) || err != nil {
			t.Fatalf("Write = %d, %v", n, err)
		}
		switch i % 4 {
		case 1:
			v.Flush()
		case 2:
			v.Pause()
			v.Resume()
		}
	}
	if err := v.Drain(); err != nil {
		t.Fatal(err)
	}
	close(stop)
	wg.Wait()
	v.Close()
}

func TestVPIOCaptureOverflow(t *testing.T) {
	c := newRTCapture(2, 64) // 128 samples
	frame := []float32{1, 2}
	big := make([]float32, 2*100)
	for i := range big {
		big[i] = float32(i / 2)
	}
	c.put(big, 1)
	c.put(big[:2*30], 2) // 64 frames fit: 100 stored partly, then nothing
	if !c.overflow.Load() || c.dropped.Load() != 100+30-64 {
		t.Fatalf("overflow %v dropped %d", c.overflow.Load(), c.dropped.Load())
	}
	if f, at := c.position(); f != 130 || at.UnixNano() != 2 {
		t.Fatalf("position %d %v", f, at)
	}
	out := make([]float32, 256)
	n := c.take(out)
	if n != 64 { // the oldest half was dropped
		t.Fatalf("take after overflow: %d samples", n)
	}
	if out[0] != 32 || out[1] != 32 { // frames 32..63 of the first put
		t.Fatalf("oldest kept frame %v", out[:2])
	}
	c.put(frame[:1], 3) // a partial frame is ignored
	if c.bufferedFrames() != 0 {
		t.Fatalf("partial frame stored")
	}
}

func TestVPIOReadFull(t *testing.T) {
	c := newRTCapture(1, 256)
	c.put([]float32{1, 2, 3}, 1)
	p := make([]float32, 6)
	scratch := make([]float32, 2)
	waits := 0
	wait := func(d time.Duration) error {
		if d < time.Millisecond || d > 20*time.Millisecond {
			t.Errorf("wait %v", d)
		}
		waits++
		if waits == 1 {
			c.put([]float32{4}, 2)
			return nil
		}
		return ptypes.ErrCaptureClosed
	}
	// Mono duplicated into stereo: 3 frames.
	if n, err := c.readFull(p, 2, 48000, scratch, wait); n != 6 || err != nil {
		t.Fatalf("readFull = %d, %v", n, err)
	}
	if want := []float32{1, 1, 2, 2, 3, 3}; !equalF32(p, want) {
		t.Fatalf("got %v, want %v", p, want)
	}
	// Needs 2 frames, 1 arrives after the first wait, then the stream ends.
	c.put([]float32{}, 3)
	if n, err := c.readFull(p[:4], 2, 48000, scratch, wait); n != 0 || err != ptypes.ErrCaptureClosed {
		t.Fatalf("readFull at end = %d, %v", n, err)
	}
	dst := make([]float32, 2)
	mapChannels(dst, []float32{1, 3, 0.5, 1.5}, 2, 1)
	if !equalF32(dst, []float32{2, 1}) {
		t.Fatalf("downmix %v", dst)
	}
	dst = make([]float32, 3)
	mapChannels(dst, []float32{1, 2}, 2, 3)
	if !equalF32(dst, []float32{1, 2, 2}) {
		t.Fatalf("upmix %v", dst)
	}
}

func equalF32(a, b []float32) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if math.Abs(float64(a[i]-b[i])) > 1e-6 {
			return false
		}
	}
	return true
}

func TestVPIOPollDelay(t *testing.T) {
	for _, c := range []struct {
		frames, rate int
		want         time.Duration
	}{{0, 48000, time.Millisecond}, {480, 48000, 10 * time.Millisecond}, {48000, 48000, 20 * time.Millisecond},
		{-5, 48000, time.Millisecond}, {10, 0, 20 * time.Millisecond}} {
		if got := pollDelay(c.frames, c.rate); got != c.want {
			t.Errorf("pollDelay(%d, %d) = %v, want %v", c.frames, c.rate, got, c.want)
		}
	}
}

func TestVPIOConverter(t *testing.T) {
	// Same rate: stereo averaged, 5.1 without LFE.
	v := newVoiceConverter(ptypes.AudioConfig{SampleRate: 48000, Channels: 2}, 48000)
	out, used := v.convert(nil, []float32{1, 0, 0.5, 0.5, 1})
	if used != 4 || !equalF32(out, []float32{0.5, 0.5}) {
		t.Fatalf("stereo: %v used %d", out, used)
	}
	v = newVoiceConverter(ptypes.AudioConfig{SampleRate: 48000, Channels: 6}, 48000)
	out, _ = v.convert(nil, []float32{1, 1, 1, 100, 1, 1})
	if !equalF32(out, []float32{1}) {
		t.Fatalf("5.1 downmix %v (LFE must be left out)", out)
	}
	// Upsampling a ramp: chunked conversion equals one pass, and is linear.
	ramp := make([]float32, 300)
	for i := range ramp {
		ramp[i] = float32(i)
	}
	one := newVoiceConverter(ptypes.AudioConfig{SampleRate: 16000, Channels: 1}, 48000)
	all, _ := one.convert(nil, ramp[:300])
	chunked := newVoiceConverter(ptypes.AudioConfig{SampleRate: 16000, Channels: 1}, 48000)
	var parts []float32
	for i := 0; i < 300; i += 7 {
		parts, _ = chunked.convert(parts, ramp[i:min(i+7, 300)])
	}
	if len(parts) < len(all) || !equalF32(parts[:len(all)], all) {
		t.Fatalf("chunked %d samples vs %d, first diff", len(parts), len(all))
	}
	for i, s := range parts {
		if want := float32(i) / 3; math.Abs(float64(s-want)) > 1e-3 {
			t.Fatalf("upsampled[%d] = %v, want %v", i, s, want)
		}
	}
	if n := len(parts); n < 3*299-3 || n > 3*300 {
		t.Fatalf("upsampled count %d", n)
	}
	// Downsampling by 3 keeps every third sample.
	down := newVoiceConverter(ptypes.AudioConfig{SampleRate: 48000, Channels: 1}, 16000)
	d, _ := down.convert(nil, ramp)
	for i, s := range d {
		if s != float32(3*i) {
			t.Fatalf("downsampled[%d] = %v", i, s)
		}
	}
	if len(d) > down.maxOut(300) {
		t.Fatalf("%d samples over the bound %d", len(d), down.maxOut(300))
	}
}

func TestVPIORegistry(t *testing.T) {
	var r rtRegistry[int]
	vals := make([]int, maxVPIO+1)
	keys := make([]uintptr, maxVPIO)
	for i := 0; i < maxVPIO; i++ {
		k, ok := r.add(&vals[i])
		if !ok {
			t.Fatalf("add %d failed", i)
		}
		keys[i] = k
	}
	if _, ok := r.add(&vals[maxVPIO]); ok {
		t.Fatal("registry over its bound")
	}
	if p := r.enter(keys[1]); p != &vals[1] {
		t.Fatal("enter returned the wrong object")
	}
	r.leave(keys[1])
	if !r.remove(keys[1], time.Second) {
		t.Fatal("remove with no callback inside timed out")
	}
	if r.enter(keys[1]) != nil {
		t.Fatal("removed key still found")
	}
	k, ok := r.add(&vals[maxVPIO])
	if !ok || k == keys[1] {
		t.Fatalf("slot reuse: key %#x ok %v (old key %#x)", k, ok, keys[1])
	}
	if r.enter(keys[1]) != nil {
		t.Fatal("stale key found the new object")
	}
	for _, bad := range []uintptr{0, 0xff, uintptr(maxVPIO + 1)} {
		if r.enter(bad) != nil {
			t.Fatalf("bad key %#x found something", bad)
		}
	}
	// A callback stuck inside: remove times out and the slot stays used.
	if r.enter(keys[2]) == nil {
		t.Fatal("enter")
	}
	if r.remove(keys[2], 5*time.Millisecond) {
		t.Fatal("remove did not wait for the callback")
	}
	r.leave(keys[2])
}

// TestVPIORegistryConcurrent: callbacks entering and leaving while the
// object is removed never see it after remove returned.
func TestVPIORegistryConcurrent(t *testing.T) {
	var r rtRegistry[int]
	for round := 0; round < 200; round++ {
		v := round
		key, _ := r.add(&v)
		done := make(chan struct{})
		go func() {
			defer close(done)
			for i := 0; i < 1000; i++ {
				p := r.enter(key)
				if p != nil {
					_ = *p
					r.leave(key)
				}
			}
		}()
		if !r.remove(key, time.Second) {
			t.Fatal("remove timed out")
		}
		if r.enter(key) != nil {
			t.Fatal("found after remove")
		}
		<-done
	}
}

// fakeRT builds callback state over Go memory: renderInput writes a ramp
// starting at base.
func fakeRT(t testing.TB) (*vpioRT, *float32) {
	r := &vpioRT{ch: 1, cap: newRTCapture(1, 48000), mix: make([]float32, maxRenderBytes/4)}
	list := &heapList().hdr
	r.inList, r.inAddr = list, uintptr(unsafe.Pointer(list))
	r.inData = make([]float32, vpioMaxFrames)
	base := new(float32)
	r.renderInput = func(flags, ts, frames, l uintptr) int32 {
		hdr := (*audioBufferList1)(rtPtr(l))
		d := unsafe.Slice((*float32)(rtPtr(hdr.Buffers[0].Data)), frames)
		for i := range d {
			d[i] = *base + float32(i)
		}
		return 0
	}
	return r, base
}

// renderList is an AudioBufferList with two buffers in Go memory.
type renderList struct {
	hdr  audioBufferList1
	more audioBuffer
}

// vpioTestSink forces test buffers handed around as uintptrs onto the
// heap (a stack object moves when the stack grows; the uintptr would not
// follow).
var vpioTestSink []any

func heapF32(n int) []float32 {
	b := make([]float32, n)
	vpioTestSink = append(vpioTestSink, b)
	return b
}

func heapList() *renderList {
	l := new(renderList)
	vpioTestSink = append(vpioTestSink, l)
	return l
}

func heapU32() *uint32 {
	p := new(uint32)
	vpioTestSink = append(vpioTestSink, p)
	return p
}

func TestVPIOCallbackBodies(t *testing.T) {
	r, base := fakeRT(t)
	*base = 10
	if st := r.input(0, 0, 480); st != 0 {
		t.Fatalf("input = %d", st)
	}
	got := make([]float32, 480)
	if r.cap.take(got) != 480 || got[0] != 10 || got[479] != 489 {
		t.Fatalf("captured %v..%v", got[0], got[479])
	}
	if st := r.input(0, 0, vpioMaxFrames+1); st != kAudioUnitErrTooManyFramesToProcess || r.errRun.Load() != 1 {
		t.Fatalf("oversized slice: %d run %d", st, r.errRun.Load())
	}
	fail := r.renderInput
	r.renderInput = func(_, _, _, _ uintptr) int32 { return -1 }
	r.input(0, 0, 480)
	if r.errRun.Load() != 2 || r.lastErr.Load() != -1 {
		t.Fatalf("error run %d last %d", r.errRun.Load(), r.lastErr.Load())
	}
	r.renderInput = fail
	r.input(0, 0, 480)
	if r.errRun.Load() != 0 {
		t.Fatal("success did not reset the error run")
	}

	// Render without a voice output: silence, flagged.
	a, b := heapF32(480), heapF32(480)
	for i := range a {
		a[i], b[i] = 9, 9
	}
	l := heapList()
	l.hdr.NumberBuffers = 2
	l.hdr.Buffers[0] = audioBuffer{NumberChannels: 1, DataByteSize: 480 * 4, Data: uintptr(unsafe.Pointer(&a[0]))}
	l.more = audioBuffer{NumberChannels: 1, DataByteSize: 480 * 4, Data: uintptr(unsafe.Pointer(&b[0]))}
	flags := heapU32()
	r.render(uintptr(unsafe.Pointer(flags)), uintptr(unsafe.Pointer(l)))
	if *flags&kAudioUnitRenderActionOutputIsSilence == 0 || a[0] != 0 || a[479] != 0 || b[0] != 0 || b[479] != 0 {
		t.Fatalf("silence: flags %#x a %v b %v", *flags, a[0], b[0])
	}
	// With a voice output: its samples, then silence on underrun.
	o, err := newVoiceOut(ptypes.AudioConfig{SampleRate: 48000, Channels: 1}, 48000, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.outs[0].Store(o)
	o.Write([]float32{0.25, 0.25, 0.25})
	*flags = 0
	r.render(uintptr(unsafe.Pointer(flags)), uintptr(unsafe.Pointer(l)))
	if *flags != 0 || a[0] != 0.25 || a[2] != 0.25 || a[3] != 0 || o.pb.underruns.Load() != 1 {
		t.Fatalf("voice render: flags %#x %v underruns %d", *flags, a[:4], o.pb.underruns.Load())
	}
	if p, _ := o.Position(); p != 3 {
		t.Fatalf("played %d", p)
	}
	// Hostile lists: too many buffers, nil list.
	l.hdr.NumberBuffers = 1 << 30
	r.render(0, uintptr(unsafe.Pointer(l)))
	r.render(0, 0)
	if _, ok := renderListBuffers(maxRenderBuffers+1, 1<<20); ok {
		t.Fatal("over-long list accepted")
	}
	if n, ok := renderListBuffers(2, renderListSize(2)); !ok || n != 2 {
		t.Fatal("valid list refused")
	}
	if _, ok := renderListBuffers(2, renderListSize(2)-1); ok {
		t.Fatal("truncated list accepted")
	}
	runtime.KeepAlive(a) // referenced through uintptrs in l
	runtime.KeepAlive(b)
}

// TestVPIOCallbackAllocs: the real-time paths allocate nothing.
func TestVPIOCallbackAllocs(t *testing.T) {
	r, base := fakeRT(t)
	o, err := newVoiceOut(ptypes.AudioConfig{SampleRate: 48000, Channels: 2}, 48000, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.outs[0].Store(o)
	o2, err := newVoiceOut(ptypes.AudioConfig{SampleRate: 44100, Channels: 1}, 48000, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.outs[5].Store(o2)
	a := heapF32(480)
	l := heapList()
	l.hdr.NumberBuffers = 1
	l.hdr.Buffers[0] = audioBuffer{NumberChannels: 1, DataByteSize: 480 * 4, Data: uintptr(unsafe.Pointer(&a[0]))}
	flags := heapU32()
	var reg rtRegistry[vpioRT]
	key, _ := reg.add(r)
	read := make([]float32, 480)
	stereo := make([]float32, 960)
	checks := map[string]func(){
		"input": func() { *base++; r.input(0, 0, 480); r.cap.take(read) },
		"render": func() {
			o.pb.push(read)
			r.render(uintptr(unsafe.Pointer(flags)), uintptr(unsafe.Pointer(l)))
		},
		"render mixed": func() {
			o.pb.push(read)
			o2.pb.push(read)
			r.render(uintptr(unsafe.Pointer(flags)), uintptr(unsafe.Pointer(l)))
		},
		"render silence": func() { renderSilenceOr(uintptr(unsafe.Pointer(flags)), uintptr(unsafe.Pointer(l)), nil, nil) },
		"registry":       func() { reg.enter(key); reg.leave(key) },
		"ring":           func() { r.cap.ring.write(read, 1); r.cap.ring.read(read, 1) },
		"write+render": func() {
			o.Write(stereo)
			r.render(uintptr(unsafe.Pointer(flags)), uintptr(unsafe.Pointer(l)))
		},
	}
	for name, fn := range checks {
		if n := testing.AllocsPerRun(200, fn); n != 0 {
			t.Errorf("%s: %v allocations per run", name, n)
		}
	}
	runtime.KeepAlive(a) // only referenced through a uintptr in l
}

func TestVPIOVoiceOutContract(t *testing.T) {
	cfg := ptypes.AudioConfig{SampleRate: 48000, Channels: 2, TargetLatency: 10 * time.Millisecond}
	if _, err := newVoiceOut(ptypes.AudioConfig{SampleRate: 1, Channels: 1}, 48000, 0, nil); !errors.Is(err, ptypes.ErrAudioFormat) {
		t.Fatalf("bad rate: %v", err)
	}
	if _, err := newVoiceOut(cfg, 1, 0, nil); !errors.Is(err, ptypes.ErrAudioFormat) {
		t.Fatalf("bad unit rate: %v", err)
	}
	detached := 0
	v, err := newVoiceOut(cfg, 48000, 5*time.Millisecond, func(*voiceOut) { detached++ })
	if err != nil {
		t.Fatal(err)
	}
	if v.Config() != cfg {
		t.Fatal("Config")
	}
	if n, err := v.Write(make([]float32, 3)); n != 0 || err != ptypes.ErrAudioFormat {
		t.Fatalf("odd Write = %d, %v", n, err)
	}
	if w := v.Writable(); w != 960 { // 20 ms minimum buffer
		t.Fatalf("Writable %d", w)
	}
	if n, err := v.Write(make([]float32, 2*960)); n != 2*960 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if v.Writable() != 0 {
		t.Fatalf("full: Writable %d", v.Writable())
	}
	if l := v.Latency(); l != 25*time.Millisecond {
		t.Fatalf("Latency %v", l)
	}
	// Backpressure: Write blocks until the "callback" drains.
	wrote := make(chan error, 1)
	go func() {
		_, err := v.Write(make([]float32, 2*960))
		wrote <- err
	}()
	out := make([]float32, 240)
	rendered := 0
	for done := false; !done; {
		select {
		case err := <-wrote:
			if err != nil {
				t.Fatal(err)
			}
			done = true
		default:
			rendered += v.pb.render(out, time.Now().UnixNano())
			runtime.Gosched()
		}
	}
	if rendered < 960 {
		t.Fatalf("Write returned after only %d frames were rendered", rendered)
	}
	p0, _ := v.Position()
	if p0 != int64(rendered) {
		t.Fatalf("Position %d, rendered %d", p0, rendered)
	}
	// Pause: nothing rendered, Position frozen.
	v.Pause()
	if v.pb.render(out, 1) != 0 {
		t.Fatal("rendered while paused")
	}
	if p, _ := v.Position(); p != p0 {
		t.Fatal("Position moved while paused")
	}
	v.Resume()
	// Flush discards at once (before the callback applies it).
	v.Flush()
	if v.pb.queued() != 0 || v.Writable() != 960 {
		t.Fatalf("after Flush: queued %d writable %d", v.pb.queued(), v.Writable())
	}
	if v.pb.render(out, 1) != 0 {
		t.Fatal("flushed audio rendered")
	}
	if p, _ := v.Position(); p != p0 {
		t.Fatal("Flush moved Position")
	}
	// Drain returns once rendered.
	v.Write(make([]float32, 2*100))
	drained := make(chan error, 1)
	go func() { drained <- v.Drain() }()
	for done := false; !done; {
		select {
		case err := <-drained:
			if err != nil {
				t.Fatal(err)
			}
			done = true
		default:
			v.pb.render(out, time.Now().UnixNano())
			runtime.Gosched()
		}
	}
	// Lost (capture closed): blocked Write and Drain return ErrAudioLost.
	v.Write(make([]float32, 2*960))
	blocked := make(chan error, 2)
	go func() { _, err := v.Write(make([]float32, 2*960)); blocked <- err }()
	go func() { blocked <- v.Drain() }()
	v.lose()
	for i := 0; i < 2; i++ {
		if err := <-blocked; err != ptypes.ErrAudioLost {
			t.Fatalf("blocked call after loss: %v", err)
		}
	}
	<-v.Done()
	if v.Err() != ptypes.ErrAudioLost || v.Writable() != 0 || v.Pause() != ptypes.ErrAudioLost {
		t.Fatalf("after loss: %v", v.Err())
	}
	if v.pb.render(out, 1) != 0 {
		t.Fatal("rendered after the end")
	}
	// Close after loss reports ErrAudioClosed; detach ran once.
	v.Close()
	v.Close()
	if v.Err() != ptypes.ErrAudioClosed || detached != 1 {
		t.Fatalf("after Close: %v, detached %d", v.Err(), detached)
	}
	if _, err := v.Write(make([]float32, 2)); err != ptypes.ErrAudioClosed {
		t.Fatalf("Write after Close: %v", err)
	}
}

// TestVPIOVoiceOutLargeSlices: a unit asking for slices larger than the
// requested buffer grows the queue to two slices.
func TestVPIOVoiceOutLargeSlices(t *testing.T) {
	v, err := newVoiceOut(ptypes.AudioConfig{SampleRate: 48000, Channels: 1, TargetLatency: 20 * time.Millisecond}, 48000, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer v.Close()
	if v.Writable() != 960 {
		t.Fatalf("Writable %d", v.Writable())
	}
	v.pb.render(make([]float32, 4096), 1)
	if v.Writable() != 8192 {
		t.Fatalf("Writable after a 4096-frame slice: %d", v.Writable())
	}
	v.pb.render(make([]float32, 1<<20), 1) // bounded by the ring
	if w := v.Writable(); w != v.pb.ring.size()/2 {
		t.Fatalf("Writable after a huge slice: %d", w)
	}
}

func TestVPIOVoiceOutResampled(t *testing.T) {
	v, err := newVoiceOut(ptypes.AudioConfig{SampleRate: 16000, Channels: 1}, 48000, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := v.Write(make([]float32, 1000)); n != 1000 || err != nil {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if q := v.pb.queued(); q < 2990 || q > 3000 {
		t.Fatalf("queued %d unit frames for 1000 at 16 kHz", q)
	}
	out := make([]float32, 3000)
	v.pb.render(out, 1)
	if p, _ := v.Position(); p < 996 || p > 1000 {
		t.Fatalf("Position %d client frames", p)
	}
	v.Close()
}

func FuzzVPIOConvert(f *testing.F) {
	f.Add(uint32(48000), uint32(16000), uint8(2), []byte{1, 2, 3, 4, 5, 6, 7, 8})
	f.Add(uint32(8000), uint32(192000), uint8(6), make([]byte, 64))
	f.Fuzz(func(t *testing.T, in, out uint32, ch uint8, b []byte) {
		fuzzcheck.Run(t, func() {
			c := ptypes.AudioConfig{SampleRate: int(in%200000) + 1, Channels: int(ch%10) + 1, ChannelMask: in}
			if ptypes.ValidAudioConfig(c) != nil || out < ptypes.AudioMinRate || out > ptypes.AudioMaxRate {
				return
			}
			v := newVoiceConverter(c, int(out))
			src := make([]float32, len(b))
			for i, x := range b {
				src[i] = float32(int8(x)) / 128
			}
			var dst []float32
			for len(src) >= c.Channels {
				before := len(dst)
				var used int
				dst, used = v.convert(dst, src)
				if used <= 0 || used%c.Channels != 0 || len(dst)-before > v.maxOut(used/c.Channels) {
					t.Fatalf("used %d produced %d (bound %d)", used, len(dst)-before, v.maxOut(used/c.Channels))
				}
				src = src[used:]
			}
			for _, s := range dst {
				if s != s || s > 1.0001 || s < -1.0001 {
					t.Fatalf("sample %v out of range", s)
				}
			}
		}, in, out, ch, b)
	})
}

func FuzzVPIORenderList(f *testing.F) {
	f.Add(uint32(1), 24)
	f.Add(uint32(1<<31), 1<<20)
	f.Fuzz(func(t *testing.T, count uint32, size int) {
		fuzzcheck.Run(t, func() {
			if n, ok := renderListBuffers(count, size); ok && (n > maxRenderBuffers || renderListSize(n) > size || n != int(count)) {
				t.Fatalf("count %d size %d -> %d", count, size, n)
			}
		}, count, size)
	})
}

// TestVPIOMixVoices: several voice outputs are summed (clipped) into the
// render buffer, each advancing its own position; free slots and
// underruns contribute silence.
func TestVPIOMixVoices(t *testing.T) {
	r, _ := fakeRT(t)
	mk := func() *voiceOut {
		o, err := newVoiceOut(ptypes.AudioConfig{SampleRate: 48000, Channels: 1}, 48000, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		return o
	}
	a, b, c := mk(), mk(), mk()
	r.outs[3].Store(a)
	r.outs[7].Store(b)
	r.outs[maxVoiceOutputs-1].Store(c)
	a.Write([]float32{0.25, 0.25, 0.25, 0.25})
	b.Write([]float32{0.5, -0.5})
	c.Write([]float32{0.5, 0.5, 0.5})
	out := heapF32(8)
	l := heapList()
	l.hdr.NumberBuffers = 1
	l.hdr.Buffers[0] = audioBuffer{NumberChannels: 1, DataByteSize: 8 * 4, Data: uintptr(unsafe.Pointer(&out[0]))}
	flags := heapU32()
	r.render(uintptr(unsafe.Pointer(flags)), uintptr(unsafe.Pointer(l)))
	want := []float32{1, 0.25, 0.75, 0.25, 0, 0, 0, 0} // 1.25 clipped
	for i := range want {
		if out[i] != want[i] {
			t.Fatalf("mixed %v, want %v", out, want)
		}
	}
	if *flags != 0 {
		t.Fatalf("flags %#x", *flags)
	}
	for _, x := range []struct {
		o    *voiceOut
		want int64
	}{{a, 4}, {b, 2}, {c, 3}} {
		if p, _ := x.o.Position(); p != x.want {
			t.Fatalf("position %d, want %d", p, x.want)
		}
	}
	// A short scratch mixes only its length; nothing queued: silence.
	r.mix = r.mix[:2]
	a.Write([]float32{0.1, 0.1, 0.1})
	b.Write([]float32{0.1, 0.1, 0.1})
	r.render(uintptr(unsafe.Pointer(flags)), uintptr(unsafe.Pointer(l)))
	if out[0] != float32(0.1)+float32(0.1) || out[2] != 0.1 || out[3] != 0 {
		t.Fatalf("short scratch: %v", out)
	}
	for i := range r.outs {
		r.outs[i].Store(nil)
	}
	*flags = 0
	r.render(uintptr(unsafe.Pointer(flags)), uintptr(unsafe.Pointer(l)))
	if *flags&kAudioUnitRenderActionOutputIsSilence == 0 || out[0] != 0 {
		t.Fatalf("no outputs: flags %#x %v", *flags, out[:2])
	}
	runtime.KeepAlive(out)
}
