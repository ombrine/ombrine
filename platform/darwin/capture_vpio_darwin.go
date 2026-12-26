//go:build darwin && !ios

package darwin

// Microphone capture through the VoiceProcessingIO AudioUnit (Apple's
// echo canceller, noise suppressor and gain control), used when
// AudioCaptureConfig.Voice is set.
//
// Setup: AudioComponentFindNext('auou'/'vpio'/'appl'),
// AudioComponentInstanceNew, EnableIO on input element 1 and output
// element 0, kAudioOutputUnitProperty_CurrentDevice when a device is
// named (element 1 = that input, element 0 = the default output), mono
// float32 at the requested rate on element 1's output scope and element
// 0's input scope, an input callback (AudioUnitRender of element 1 into a
// preallocated AudioBufferList in C memory) and a render callback for
// element 0, AudioUnitInitialize, AGC on, AudioOutputUnitStart. The
// processing flags come from reading back BypassVoiceProcessing and
// VoiceProcessingEnableAGC.
//
// VPIO cancels the echo of what it renders itself on element 0, so call
// playback has to go through OpenVoiceOutput (ptypes.VoiceOutputter): the
// returned streams queue into lock-free rings that the render callback
// drains and mixes (silence when empty or when no voice output is open).
// Playback through the normal AudioQueue output is not part of the echo
// reference, and on the macOS VM an AudioQueue output open in the same
// process (even idle) stopped the cancellation altogether, so callers
// move all of the process's playback onto voice outputs while the
// capture is open (engine/rtcaudio.go).
//
// Real time: both callbacks only copy into or out of preallocated
// lock-free rings (capture_vpio_portable.go) and update atomics; the
// callback object is found through a lock-free registry. Anything that
// can block (ending the stream, listener reactions) runs on the watchdog
// goroutine, which also turns repeated render errors, a dead device or a
// unit the system stopped into ErrDeviceLost. An interruption or route
// change the unit survives keeps the stream running.
//
// When any setup step fails, OpenAudioInput logs the reason once and
// falls back to the AudioQueue path (Processing() all false, no
// VoiceOutputter).

import (
	"errors"
	"fmt"
	"log"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"

	"browser/platform/internal/ptypes"
)

var (
	acFindNext        func(comp uintptr, desc *audioComponentDescription) uintptr
	acInstanceNew     func(comp uintptr, out *uintptr) int32
	acInstanceDispose func(unit uintptr) int32
	auSetProperty     func(unit uintptr, id, scope, elem uint32, data unsafe.Pointer, size uint32) int32
	auGetProperty     func(unit uintptr, id, scope, elem uint32, data unsafe.Pointer, size *uint32) int32
	auInitialize      func(unit uintptr) int32
	auUninitialize    func(unit uintptr) int32
	aouStart          func(unit uintptr) int32
	aouStop           func(unit uintptr) int32
	auAddListener     func(unit uintptr, id uint32, proc, user uintptr) int32
	auRemoveListener  func(unit uintptr, id uint32, proc, user uintptr) int32
	aoRemoveListener  func(obj uint32, addr *aoPropAddr, proc, client uintptr) int32
	cCalloc           func(n, size uintptr) uintptr
	cFree             func(p uintptr)
	auRenderSym       uintptr // AudioUnitRender, called from the input callback through SyscallN

	vpioInputCB, vpioRenderCB, vpioUnitListenerCB, vpioAliveCB uintptr

	vpioLoadOnce sync.Once
	vpioLoadErr  error

	vpios rtRegistry[vpioStream]

	// Test hooks: vpioDisable forces the AudioQueue fallback;
	// vpioWatchInterval is the watchdog period.
	vpioDisable       bool
	vpioWatchInterval = 250 * time.Millisecond

	vpioLogOnce sync.Once
	vpioLastErr atomic.Pointer[error] // why the last Voice open fell back (tests, diagnostics)
)

func loadVPIO() error {
	vpioLoadOnce.Do(func() { vpioLoadErr = doLoadVPIO() })
	return vpioLoadErr
}

func doLoadVPIO() (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("darwin capture: binding AudioUnit: %v", r)
		}
	}()
	if err := loadCapture(); err != nil {
		return err
	}
	libs := map[string]uintptr{}
	for _, p := range []string{libSystem, fwCoreAudio, fwAudioToolbox} {
		h, err := purego.Dlopen(p, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			return fmt.Errorf("darwin capture: dlopen %s: %w", p, err)
		}
		libs[p] = h
	}
	var firstErr error
	sym := func(lib, name string) uintptr {
		s, err := purego.Dlsym(libs[lib], name)
		if (err != nil || s == 0) && firstErr == nil {
			firstErr = fmt.Errorf("darwin capture: missing symbol %s: %v", name, err)
		}
		return s
	}
	bind := func(fptr any, lib, name string) {
		if s := sym(lib, name); s != 0 {
			purego.RegisterFunc(fptr, s)
		}
	}
	bind(&acFindNext, fwAudioToolbox, "AudioComponentFindNext")
	bind(&acInstanceNew, fwAudioToolbox, "AudioComponentInstanceNew")
	bind(&acInstanceDispose, fwAudioToolbox, "AudioComponentInstanceDispose")
	bind(&auSetProperty, fwAudioToolbox, "AudioUnitSetProperty")
	bind(&auGetProperty, fwAudioToolbox, "AudioUnitGetProperty")
	bind(&auInitialize, fwAudioToolbox, "AudioUnitInitialize")
	bind(&auUninitialize, fwAudioToolbox, "AudioUnitUninitialize")
	bind(&aouStart, fwAudioToolbox, "AudioOutputUnitStart")
	bind(&aouStop, fwAudioToolbox, "AudioOutputUnitStop")
	bind(&auAddListener, fwAudioToolbox, "AudioUnitAddPropertyListener")
	bind(&auRemoveListener, fwAudioToolbox, "AudioUnitRemovePropertyListenerWithUserData")
	bind(&aoRemoveListener, fwCoreAudio, "AudioObjectRemovePropertyListener")
	bind(&cCalloc, libSystem, "calloc")
	bind(&cFree, libSystem, "free")
	auRenderSym = sym(fwAudioToolbox, "AudioUnitRender")
	if firstErr != nil {
		return firstErr
	}
	vpioInputCB = purego.NewCallback(vpioInputCallback)
	vpioRenderCB = purego.NewCallback(vpioRenderCallback)
	vpioUnitListenerCB = purego.NewCallback(vpioUnitListenerCallback)
	vpioAliveCB = purego.NewCallback(vpioAliveCallback)
	return nil
}

// vpioFallback records why a Voice open uses the AudioQueue path (logged
// once per process).
func vpioFallback(err error) {
	vpioLastErr.Store(&err)
	vpioLogOnce.Do(func() {
		log.Printf("darwin capture: VoiceProcessingIO unavailable, using an AudioQueue without OS voice processing: %v", err)
	})
}

// vpioMaxErrRun is how many input renders in a row may fail before the
// stream ends with ErrDeviceLost (about half a second of 10 ms slices).
const vpioMaxErrRun = 50

// vpioOpenTimeout bounds the unit's setup (AudioUnitInitialize may wait
// for the audio server).
const vpioOpenTimeout = 5 * time.Second

// vpioStream is a microphone opened through VoiceProcessingIO
// (ptypes.AudioCapture and ptypes.VoiceOutputter).
type vpioStream struct {
	cfg      ptypes.AudioCaptureConfig
	uid      string // "" = default device
	dev      uint32 // input device named by the caller (0 = system default)
	unitRate int
	key      uintptr
	rt       vpioRT
	rargs    []uintptr // AudioUnitRender arguments (input callback only)
	flags    ptypes.AudioProcessingFlags
	inLat    time.Duration
	outLat   time.Duration

	readMu  sync.Mutex
	scratch []float32
	timer   *time.Timer

	closing atomic.Bool
	stop    chan struct{} // closed when the stream ends (wakes Read, stops the watchdog)
	done    chan struct{} // closed once the unit is disposed
	kick    chan struct{} // capacity 1: a listener asks the watchdog to look now
	endOnce sync.Once
	errMu   sync.Mutex
	err     error

	opMu      sync.Mutex // guards the unit against teardown
	unit      uintptr
	inited    bool
	started   bool
	listenDev uint32 // device carrying our DeviceIsAlive listener
	listenRun bool   // IsRunning listener installed
	cmem      []uintptr
}

// openVPIO opens the microphone dev (0 = default) through the unit.
func openVPIO(c ptypes.AudioCaptureConfig, uid string, dev uint32) (*vpioStream, error) {
	if vpioDisable {
		return nil, errors.New("disabled by test hook")
	}
	if err := loadVPIO(); err != nil {
		return nil, err
	}
	s := &vpioStream{cfg: c, uid: uid, dev: dev, unitRate: c.SampleRate,
		stop: make(chan struct{}), done: make(chan struct{}), kick: make(chan struct{}, 1)}
	s.rt.ch = vpioUnitChannels
	frames := int(int64(c.SampleRate) * int64(ptypes.MaxAudioCaptureBuffer) / int64(time.Second))
	s.rt.cap = newRTCapture(vpioUnitChannels, frames)
	s.rt.mix = make([]float32, maxRenderBytes/4)
	s.scratch = make([]float32, vpioUnitChannels*max(c.Frames, 480))
	s.timer = time.NewTimer(time.Hour)
	s.timer.Stop()
	key, ok := vpios.add(s)
	if !ok {
		return nil, errors.New("too many voice-processing units open")
	}
	s.key = key

	setupErr := errors.New("setup panicked")
	if !runTimeout(vpioOpenTimeout, func() { setupErr = s.setup() }) {
		// The setup goroutine is still inside CoreAudio: tear down
		// whatever it built once it returns.
		go func() {
			defer func() { recover() }()
			s.opMu.Lock()
			s.opMu.Unlock()
			s.end(ptypes.ErrCaptureClosed)
		}()
		return nil, errors.New("setup timed out")
	}
	if setupErr != nil {
		s.end(setupErr)
		<-s.done
		return nil, setupErr
	}
	go s.watch(vpioWatchInterval)
	return s, nil
}

// setU32 sets a UInt32-sized property.
func (s *vpioStream) setU32(id, scope, elem, v uint32) int32 {
	return auSetProperty(s.unit, id, scope, elem, unsafe.Pointer(&v), 4)
}

func (s *vpioStream) getU32(id, scope, elem uint32) (uint32, bool) {
	var v uint32
	size := uint32(4)
	if auGetProperty(s.unit, id, scope, elem, unsafe.Pointer(&v), &size) != 0 || size != 4 {
		return 0, false
	}
	return v, true
}

// setVoice / getVoice access a global voice-processing property:
// element 1 (as WebRTC does), then element 0.
func (s *vpioStream) setVoice(id, v uint32) bool {
	return s.setU32(id, kAudioUnitScopeGlobal, vpioBusInput, v) == 0 ||
		s.setU32(id, kAudioUnitScopeGlobal, 0, v) == 0
}

func (s *vpioStream) getVoice(id uint32) (uint32, bool) {
	if v, ok := s.getU32(id, kAudioUnitScopeGlobal, vpioBusInput); ok {
		return v, true
	}
	return s.getU32(id, kAudioUnitScopeGlobal, 0)
}

// alloc returns zeroed C memory (freed at teardown).
func (s *vpioStream) alloc(n uintptr) uintptr {
	p := cCalloc(1, n)
	if p != 0 {
		s.cmem = append(s.cmem, p)
	}
	return p
}

func (s *vpioStream) setup() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.closing.Load() {
		return ptypes.ErrCaptureClosed
	}
	desc := vpioDescription()
	comp := acFindNext(0, &desc)
	if comp == 0 {
		return errors.New("no VoiceProcessingIO component")
	}
	var unit uintptr
	if st := acInstanceNew(comp, &unit); st != 0 || unit == 0 {
		return vpioStatusError("AudioComponentInstanceNew", st)
	}
	s.unit = unit
	if st := s.setU32(kAudioOutputUnitPropertyEnableIO, kAudioUnitScopeInput, vpioBusInput, 1); st != 0 {
		return vpioStatusError("EnableIO(input)", st)
	}
	if st := s.setU32(kAudioOutputUnitPropertyEnableIO, kAudioUnitScopeOutput, vpioBusOutput, 1); st != 0 {
		return vpioStatusError("EnableIO(output)", st)
	}
	if s.dev != 0 {
		if st := s.setU32(kAudioOutputUnitPropertyCurrentDevice, kAudioUnitScopeGlobal, vpioBusInput, s.dev); st != 0 {
			return vpioStatusError("CurrentDevice(input)", st)
		}
		// As Chromium does: the echo reference is the default output.
		if out := aoDefault(kAudioHardwarePropertyDefaultOutputDevice); out != 0 {
			s.setU32(kAudioOutputUnitPropertyCurrentDevice, kAudioUnitScopeGlobal, vpioBusOutput, out)
		}
	}
	f := floatFormat(s.unitRate, vpioUnitChannels)
	if st := auSetProperty(unit, kAudioUnitPropertyStreamFormat, kAudioUnitScopeOutput, vpioBusInput, unsafe.Pointer(&f), uint32(unsafe.Sizeof(f))); st != 0 {
		return vpioStatusError("StreamFormat(input bus)", st)
	}
	if st := auSetProperty(unit, kAudioUnitPropertyStreamFormat, kAudioUnitScopeInput, vpioBusOutput, unsafe.Pointer(&f), uint32(unsafe.Sizeof(f))); st != 0 {
		return vpioStatusError("StreamFormat(output bus)", st)
	}
	s.setU32(kAudioUnitPropertyMaximumFramesPerSlice, kAudioUnitScopeGlobal, 0, vpioMaxFrames)
	s.setU32(kAudioUnitPropertyShouldAllocateBuffer, kAudioUnitScopeOutput, vpioBusInput, 0)

	// Preallocated input list and samples, in C memory (no Go pointer is
	// handed to CoreAudio).
	list := s.alloc(unsafe.Sizeof(audioBufferList1{}))
	data := s.alloc(uintptr(vpioMaxFrames * vpioUnitChannels * 4))
	if list == 0 || data == 0 {
		return errors.New("out of memory")
	}
	s.rt.inList = (*audioBufferList1)(audioPtr(list))
	s.rt.inAddr = list
	s.rt.inData = unsafe.Slice((*float32)(audioPtr(data)), vpioMaxFrames*vpioUnitChannels)
	s.rargs = []uintptr{unit, 0, 0, vpioBusInput, 0, 0}
	args := s.rargs
	s.rt.renderInput = func(flags, ts, frames, list uintptr) int32 {
		args[1], args[2], args[4], args[5] = flags, ts, frames, list
		r1, _, _ := purego.SyscallN(auRenderSym, args...)
		return int32(uint32(r1))
	}

	in := auRenderCallbackStruct{Proc: vpioInputCB, RefCon: s.key}
	if st := auSetProperty(unit, kAudioOutputUnitPropertySetInputCallback, kAudioUnitScopeGlobal, 0, unsafe.Pointer(&in), uint32(unsafe.Sizeof(in))); st != 0 {
		return vpioStatusError("SetInputCallback", st)
	}
	out := auRenderCallbackStruct{Proc: vpioRenderCB, RefCon: s.key}
	if st := auSetProperty(unit, kAudioUnitPropertySetRenderCallback, kAudioUnitScopeInput, vpioBusOutput, unsafe.Pointer(&out), uint32(unsafe.Sizeof(out))); st != 0 {
		return vpioStatusError("SetRenderCallback", st)
	}
	s.setVoice(kAUVoiceIOPropertyBypassVoiceProcessing, 0)
	s.setVoice(kAUVoiceIOPropertyVoiceProcessingEnableAGC, 1)
	// VPIO ducks other audio (our own page media included) a lot by
	// default; ask for the least ducking where the property exists.
	duck := duckingConfig{Level: kAUVoiceIOOtherAudioDuckingLevelMin}
	auSetProperty(unit, kAUVoiceIOPropertyOtherAudioDuckingConfiguration, kAudioUnitScopeGlobal, 0, unsafe.Pointer(&duck), uint32(unsafe.Sizeof(duck)))

	if st := auInitialize(unit); st != 0 {
		return vpioStatusError("AudioUnitInitialize", st)
	}
	s.inited = true

	// What the unit really does.
	bypass, ok := s.getVoice(kAUVoiceIOPropertyBypassVoiceProcessing)
	processing := !ok || bypass == 0 // the unit's default is to process
	agc, ok := s.getVoice(kAUVoiceIOPropertyVoiceProcessingEnableAGC)
	if !ok || agc == 0 {
		s.setVoice(kAUVoiceIOPropertyVoiceProcessingEnableAGC, 1)
		agc, ok = s.getVoice(kAUVoiceIOPropertyVoiceProcessingEnableAGC)
	}
	s.flags = ptypes.AudioProcessingFlags{EchoCancelled: processing, NoiseSuppressed: processing,
		GainControlled: processing && ok && agc != 0}

	// Device to watch: the named one, else whatever the unit picked.
	s.listenDev = s.dev
	if s.listenDev == 0 {
		s.listenDev, _ = s.getU32(kAudioOutputUnitPropertyCurrentDevice, kAudioUnitScopeGlobal, vpioBusInput)
	}
	s.inLat = vpioDeviceLatency(s.listenDev, kAudioObjectPropertyScopeInput)
	s.outLat = vpioDeviceLatency(aoDefault(kAudioHardwarePropertyDefaultOutputDevice), kAudioObjectPropertyScopeOutput)
	if s.listenDev != 0 {
		if aoAddPropertyListener(s.listenDev, aoAddr(kAudioDevicePropertyDeviceIsAlive, kAudioObjectPropertyScopeGlobal), vpioAliveCB, s.key) != 0 {
			s.listenDev = 0
		}
	}
	s.listenRun = auAddListener(unit, kAudioOutputUnitPropertyIsRunning, vpioUnitListenerCB, s.key) == 0

	if st := aouStart(unit); st != 0 {
		return vpioStatusError("AudioOutputUnitStart", st)
	}
	s.started = true
	return nil
}

// vpioDeviceLatency is a device's latency, safety offset and buffer in
// scope, at its nominal rate (10 ms when unknown).
func vpioDeviceLatency(dev, scope uint32) time.Duration {
	const unknown = 10 * time.Millisecond
	if dev == 0 {
		return unknown
	}
	rate := aoFloat64(dev, kAudioDevicePropertyNominalSampleRate, kAudioObjectPropertyScopeGlobal)
	if rate < 1000 || rate > 1e6 {
		return unknown
	}
	var frames uint64
	for _, sel := range []uint32{kAudioDevicePropertyLatency, kAudioDevicePropertySafetyOffset, kAudioDevicePropertyBufferFrameSize} {
		if v, ok := aoUint32(dev, sel, scope); ok && v < 1<<20 {
			frames += uint64(v)
		}
	}
	return time.Duration(float64(frames) / rate * float64(time.Second))
}

// ---------------------------------------------------------------- callbacks

// vpioInputCallback is the unit's AURenderCallback for input (CoreAudio's
// real-time I/O thread).
func vpioInputCallback(refCon, flags, ts, bus, frames, ioData uintptr) uintptr {
	s := vpios.enter(refCon)
	if s == nil {
		return 0
	}
	defer func() {
		recover() // never unwind into CoreAudio
		vpios.leave(refCon)
	}()
	return uintptr(uint32(s.rt.input(flags, ts, uint32(frames))))
}

// vpioRenderCallback is the AURenderCallback of output element 0 (real
// time): the voice output's queue, or silence.
func vpioRenderCallback(refCon, flags, ts, bus, frames, ioData uintptr) uintptr {
	s := vpios.enter(refCon)
	if s == nil {
		defer func() { recover() }()
		renderSilenceOr(flags, ioData, nil, nil)
		return 0
	}
	defer func() {
		recover()
		vpios.leave(refCon)
	}()
	return uintptr(uint32(s.rt.render(flags, ioData)))
}

// vpioUnitListenerCallback runs when kAudioOutputUnitProperty_IsRunning
// changes (not real time). A unit the system stopped lost its device;
// the watchdog confirms a little later.
func vpioUnitListenerCallback(refCon, unit, id, scope, elem uintptr) {
	defer func() { recover() }()
	s := vpios.enter(refCon)
	if s == nil {
		return
	}
	defer vpios.leave(refCon)
	if !s.closing.Load() {
		time.AfterFunc(200*time.Millisecond, s.wake)
	}
}

// vpioAliveCallback is the DeviceIsAlive listener of the input device.
func vpioAliveCallback(obj, n, addrs, client uintptr) uintptr {
	defer func() { recover() }()
	if s := vpios.enter(client); s != nil {
		s.wake()
		vpios.leave(client)
	}
	return 0
}

// wake asks the watchdog to check now.
func (s *vpioStream) wake() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

// wakeVPIO asks every voice-processing stream to check its device (device
// list or default device changed).
func wakeVPIO() {
	for i := range vpios.slots {
		if s := vpios.slots[i].p.Load(); s != nil {
			s.wake()
		}
	}
}

// watch is the stream's watchdog goroutine.
func (s *vpioStream) watch(every time.Duration) {
	defer func() { recover() }()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-s.stop:
			return
		case <-t.C:
		case <-s.kick:
		}
		if err := s.check(); err != nil {
			s.end(err)
			return
		}
	}
}

// check reports device loss: repeated render errors, a dead device or a
// unit the system stopped. A unit that survived an interruption or route
// change keeps running.
func (s *vpioStream) check() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	if s.unit == 0 || s.closing.Load() {
		return nil
	}
	if run := s.rt.errRun.Load(); run >= vpioMaxErrRun {
		return errors.Join(ptypes.ErrDeviceLost, &captureStatusError{"AudioUnitRender", s.rt.lastErr.Load()})
	}
	dev := s.dev
	if dev == 0 {
		dev, _ = s.getU32(kAudioOutputUnitPropertyCurrentDevice, kAudioUnitScopeGlobal, vpioBusInput)
	}
	if dev != 0 {
		alive, ok := aoUint32(dev, kAudioDevicePropertyDeviceIsAlive, kAudioObjectPropertyScopeGlobal)
		if (ok && alive == 0) || (!ok && !deviceListed(dev)) {
			return errors.Join(ptypes.ErrDeviceLost, errors.New("darwin capture: input device gone"))
		}
	}
	if running, ok := s.getU32(kAudioOutputUnitPropertyIsRunning, kAudioUnitScopeGlobal, 0); ok && running == 0 {
		return errors.Join(ptypes.ErrDeviceLost, errors.New("darwin capture: voice-processing unit stopped"))
	}
	if s.uid != "" && aoFindDevice(s.uid) == 0 {
		return ptypes.ErrDeviceLost
	}
	return nil
}

func deviceListed(dev uint32) bool {
	for _, id := range aoDeviceIDs() {
		if id == dev {
			return true
		}
	}
	return false
}

// end stops the stream with err (first caller wins). The unit is stopped
// and disposed on a goroutine, which closes Done. Never blocks.
func (s *vpioStream) end(err error) {
	s.endOnce.Do(func() {
		s.errMu.Lock()
		s.err = err
		s.errMu.Unlock()
		s.closing.Store(true)
		close(s.stop)
		for i := range s.rt.outs {
			if o := s.rt.outs[i].Load(); o != nil {
				o.lose()
			}
		}
		go s.teardown()
	})
}

func (s *vpioStream) teardown() {
	defer close(s.done)
	defer func() { recover() }()
	s.opMu.Lock()
	defer s.opMu.Unlock()
	unit := s.unit
	if unit != 0 && s.started {
		aouStop(unit)
	}
	// No callback may still be using the stream (or its C memory) once
	// remove returns true.
	clean := vpios.remove(s.key, time.Second)
	if unit != 0 {
		if s.listenRun {
			auRemoveListener(unit, kAudioOutputUnitPropertyIsRunning, vpioUnitListenerCB, s.key)
		}
		if s.inited {
			auUninitialize(unit)
		}
		acInstanceDispose(unit)
		s.unit = 0
	}
	if s.listenDev != 0 {
		aoRemoveListener(s.listenDev, aoAddr(kAudioDevicePropertyDeviceIsAlive, kAudioObjectPropertyScopeGlobal), vpioAliveCB, s.key)
		s.listenDev = 0
	}
	if clean {
		for _, p := range s.cmem {
			cFree(p)
		}
	} // else a callback is stuck inside: leak rather than free under it
	s.cmem = nil
}

func (s *vpioStream) Err() error {
	s.errMu.Lock()
	defer s.errMu.Unlock()
	return s.err
}

func (s *vpioStream) waitRead(d time.Duration) error {
	s.timer.Reset(d)
	select {
	case <-s.timer.C:
	case <-s.stop:
	}
	s.timer.Stop()
	return s.Err()
}

// Read fills p with interleaved float32 samples (the unit's mono signal
// on every channel), blocking until enough were captured.
func (s *vpioStream) Read(p []float32) (int, error) {
	if len(p) == 0 || len(p)%s.cfg.Channels != 0 {
		return 0, ptypes.ErrCaptureFormat
	}
	s.readMu.Lock()
	defer s.readMu.Unlock()
	if err := s.Err(); err != nil {
		return 0, err
	}
	return s.rt.cap.readFull(p, s.cfg.Channels, s.unitRate, s.scratch, s.waitRead)
}

// Position returns the frames captured since the start and when the last
// slice arrived.
func (s *vpioStream) Position() (int64, time.Time) { return s.rt.cap.position() }

// Latency is the buffered audio plus the input device latency.
func (s *vpioStream) Latency() time.Duration {
	return time.Duration(int64(s.rt.cap.bufferedFrames())*int64(time.Second)/int64(s.unitRate)) + s.inLat
}

// Processing reports what the unit does (read back after setup).
func (s *vpioStream) Processing() ptypes.AudioProcessingFlags { return s.flags }

func (s *vpioStream) Config() ptypes.AudioCaptureConfig { return s.cfg }
func (s *vpioStream) Done() <-chan struct{}             { return s.done }

// Close stops the capture (and its voice output, which ends with
// ErrAudioLost). It returns at once; Done closes when the unit is
// disposed.
func (s *vpioStream) Close() error {
	s.end(ptypes.ErrCaptureClosed)
	return nil
}

// OpenVoiceOutput opens the playback stream whose audio the unit renders
// on its output element, so that it is the echo reference. Any rate and
// channel count is accepted: channels are averaged to the unit's mono
// (LFE left out) and the rate converted linearly to the capture rate.
// Up to maxVoiceOutputs streams may be open at once; the render callback
// mixes them (the sum is clipped), so every one is in the echo reference.
func (s *vpioStream) OpenVoiceOutput(c ptypes.AudioConfig) (ptypes.AudioStream, error) {
	if s.closing.Load() {
		return nil, ptypes.ErrAudioLost
	}
	o, err := newVoiceOut(c, s.unitRate, s.outLat, func(o *voiceOut) {
		for i := range s.rt.outs {
			if s.rt.outs[i].CompareAndSwap(o, nil) {
				return
			}
		}
	})
	if err != nil {
		return nil, err
	}
	placed := false
	for i := range s.rt.outs {
		if s.rt.outs[i].CompareAndSwap(nil, o) {
			placed = true
			break
		}
	}
	if !placed {
		return nil, errors.Join(ptypes.ErrNoAudio, fmt.Errorf("darwin capture: more than %d voice outputs", maxVoiceOutputs))
	}
	if s.closing.Load() {
		o.lose()
		return nil, ptypes.ErrAudioLost
	}
	return o, nil
}

var (
	_ ptypes.AudioCapture   = (*vpioStream)(nil)
	_ ptypes.VoiceOutputter = (*vpioStream)(nil)
)
