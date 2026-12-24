//go:build windows

package windows

// WASAPI shared-mode audio output (platform.AudioStream), through
// hand-written COM vtable calls over syscall (no cgo, no x/sys).
//
// Each stream owns a dedicated, locked OS thread that initialises COM
// (MTA), opens the default render endpoint and runs an event-driven
// loop: every device period WASAPI signals an event, and the loop tops
// the endpoint buffer up from the Go-side ring that Write fills. When
// the ring runs dry while playing, the loop pads with a little silence
// (keeping the stream clock continuous); an audiobuf.Timeline maps the
// IAudioClock position back to real frames so Position never counts
// that silence. Control calls (Pause, Resume, Flush, Close) are queued
// to the thread and it is woken with a second event.
//
// Device loss (AUDCLNT_E_DEVICE_INVALIDATED and friends, the device
// leaving the active state, or a new default render device, reported by
// an IMMNotificationClient) ends the stream with ErrAudioLost so that
// the pipeline reopens on the current default device.

import (
	"errors"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"browser/internal/brand"
	"browser/platform/internal/audiobuf"
	"browser/platform/internal/ptypes"
)

var (
	procCoCreateInstance       = ole32.NewProc("CoCreateInstance")
	procCoTaskMemFree          = ole32.NewProc("CoTaskMemFree")
	procCreateEventW           = kernel32.NewProc("CreateEventW")
	procSetEvent               = kernel32.NewProc("SetEvent")
	procCloseHandle            = kernel32.NewProc("CloseHandle")
	procWaitForMultipleObjects = kernel32.NewProc("WaitForMultipleObjects")
	procQueryPerfCounter       = kernel32.NewProc("QueryPerformanceCounter")
	procQueryPerfFrequency     = kernel32.NewProc("QueryPerformanceFrequency")
)

type guid struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

var (
	clsidMMDeviceEnumerator  = guid{0xBCDE0395, 0xE52F, 0x467C, [8]byte{0x8E, 0x3D, 0xC4, 0x57, 0x92, 0x91, 0x69, 0x2E}}
	iidIMMDeviceEnumerator   = guid{0xA95664D2, 0x9614, 0x4F35, [8]byte{0xA7, 0x46, 0xDE, 0x8D, 0xB6, 0x36, 0x17, 0xE6}}
	iidIAudioClient          = guid{0x1CB9AD4C, 0xDBFA, 0x4C32, [8]byte{0xB1, 0x78, 0xC2, 0xF5, 0x68, 0xA7, 0x03, 0xB2}}
	iidIAudioRenderClient    = guid{0xF294ACFC, 0x3146, 0x4483, [8]byte{0xA7, 0xBF, 0xAD, 0xDC, 0xA7, 0xC2, 0x60, 0xE2}}
	iidIAudioClock           = guid{0xCD63314F, 0x3FBA, 0x4A1B, [8]byte{0x81, 0x2C, 0xEF, 0x96, 0x35, 0x87, 0x28, 0xE7}}
	iidIAudioSessionControl  = guid{0xF4B1A599, 0x7266, 0x4319, [8]byte{0xA8, 0xCA, 0xE7, 0x0A, 0xCB, 0x11, 0xE8, 0xCD}}
	iidIMMNotificationClient = guid{0x7991EEC9, 0x7E89, 0x4D85, [8]byte{0x83, 0x90, 0x6C, 0x70, 0x3C, 0xEC, 0x60, 0xC0}}
	iidIUnknown              = guid{0x00000000, 0x0000, 0x0000, [8]byte{0xC0, 0, 0, 0, 0, 0, 0, 0x46}}
	subtypeIEEEFloat         = guid{0x00000003, 0x0000, 0x0010, [8]byte{0x80, 0x00, 0x00, 0xAA, 0x00, 0x38, 0x9B, 0x71}}
)

// COM / WASAPI constants.
const (
	coinitMultithreaded = 0x0
	clsctxAll           = 0x17

	eRender  = 0
	eConsole = 0

	deviceStateActive = 0x1

	audclntShareModeShared       = 0
	audclntStreamFlagsEventCB    = 0x00040000
	audclntStreamFlagsAutoConv   = 0x80000000
	audclntStreamFlagsSRCDefault = 0x08000000
	audclntBufferFlagsSilent     = 0x2

	waveFormatExtensible = 0xFFFE

	waitObject0  = 0
	waitTimeout  = 0x102
	waitInfinite = 0xFFFFFFFF

	sOK          = 0
	sFalse       = 1
	rpcEChanged  = 0x80010106 // RPC_E_CHANGED_MODE
	eNoInterface = 0x80004002
	eNotFound    = 0x80070490 // HRESULT_FROM_WIN32(ERROR_NOT_FOUND)
	eFileNF      = 0x80070002
	regdbClsNReg = 0x80040154 // REGDB_E_CLASSNOTREG
	rpcSUnavail  = 0x800706BA // RPC_S_SERVER_UNAVAILABLE (audio service stopped)
	rpcSCallFail = 0x800706BE // RPC_S_CALL_FAILED

	audclntEDeviceInvalidated    = 0x88890004
	audclntEUnsupportedFormat    = 0x88890008
	audclntEDeviceInUse          = 0x8889000A
	audclntEEndpointCreateFailed = 0x8889000F
	audclntEServiceNotRunning    = 0x88890010
	audclntEResourcesInvalidated = 0x88890026
)

// Vtable slots (after IUnknown's QueryInterface, AddRef, Release).
const (
	vtRelease = 2

	vtEnumGetDefaultAudioEndpoint = 4
	vtEnumRegisterNotification    = 6
	vtEnumUnregisterNotification  = 7

	vtDeviceActivate = 3
	vtDeviceGetID    = 5

	vtClientInitialize       = 3
	vtClientGetBufferSize    = 4
	vtClientGetStreamLatency = 5
	vtClientGetCurrentPad    = 6
	vtClientGetDevicePeriod  = 9
	vtClientStart            = 10
	vtClientStop             = 11
	vtClientReset            = 12
	vtClientSetEventHandle   = 13
	vtClientGetService       = 14

	vtRenderGetBuffer     = 3
	vtRenderReleaseBuffer = 4

	vtClockGetFrequency = 3
	vtClockGetPosition  = 4

	vtSessionSetDisplayName = 5
)

// waveFormatExtensible is WAVEFORMATEXTENSIBLE (40 bytes; Go's natural
// alignment of these fields matches the packed C layout).
type waveFormatExt struct {
	FormatTag      uint16
	Channels       uint16
	SamplesPerSec  uint32
	AvgBytesPerSec uint32
	BlockAlign     uint16
	BitsPerSample  uint16
	CbSize         uint16
	ValidBits      uint16
	ChannelMask    uint32
	SubFormat      guid
}

// hresultError is a failed COM call.
type hresultError struct {
	op string
	hr uint32
}

func (e *hresultError) Error() string { return fmt.Sprintf("wasapi: %s: HRESULT %#08x", e.op, e.hr) }

func failed(hr uintptr) bool { return int32(uint32(hr)) < 0 }

// comCall invokes method idx of the COM interface obj.
//
//go:uintptrescapes
func comCall(obj uintptr, idx int, args ...uintptr) uintptr {
	vtbl := *(*uintptr)(ptrFromUintptr(obj))
	fn := *(*uintptr)(ptrFromUintptr(vtbl + uintptr(idx)*unsafe.Sizeof(uintptr(0))))
	var a [12]uintptr
	a[0] = obj
	n := copy(a[1:], args)
	r, _, _ := syscall.SyscallN(fn, a[:1+n]...)
	return r
}

func comRelease(obj *uintptr) {
	if *obj != 0 {
		comCall(*obj, vtRelease)
		*obj = 0
	}
}

// i64args appends a 64-bit by-value argument (two slots on 32-bit).
func i64args(dst []uintptr, v int64) []uintptr {
	if unsafe.Sizeof(uintptr(0)) == 8 {
		return append(dst, uintptr(v))
	}
	return append(dst, uintptr(uint32(v)), uintptr(uint32(uint64(v)>>32)))
}

// classifyOpen maps a setup failure to the platform errors.
func classifyOpen(op string, hr uintptr) error {
	e := &hresultError{op, uint32(hr)}
	switch uint32(hr) {
	case eNotFound, eFileNF, regdbClsNReg, rpcSUnavail, rpcSCallFail, audclntEServiceNotRunning, audclntEEndpointCreateFailed,
		audclntEDeviceInvalidated, audclntEDeviceInUse:
		return errors.Join(ptypes.ErrNoAudio, e)
	case audclntEUnsupportedFormat:
		return errors.Join(ptypes.ErrAudioFormat, e)
	}
	return e
}

// lostError wraps a runtime failure as ErrAudioLost.
func lostError(op string, hr uintptr) error {
	return errors.Join(ptypes.ErrAudioLost, &hresultError{op, uint32(hr)})
}

// qpc100ns returns QueryPerformanceCounter in 100 ns units (the unit of
// IAudioClock::GetPosition's QPC position).
func qpc100ns() int64 {
	var c, f int64
	procQueryPerfCounter.Call(uintptr(unsafe.Pointer(&c)))
	procQueryPerfFrequency.Call(uintptr(unsafe.Pointer(&f)))
	if f <= 0 {
		return 0
	}
	return c/f*10_000_000 + c%f*10_000_000/f
}

// AudioStream is a WASAPI shared-mode playback stream. It implements
// platform.AudioStream; all methods are goroutine-safe.
type AudioStream struct {
	cfg  ptypes.AudioConfig
	ring *audiobuf.Ring
	wake uintptr // auto-reset event: command queued / notification

	cmdMu    sync.Mutex
	cmds     []*audioCmd
	stopping bool // the thread no longer serves commands

	lostFlag atomic.Bool // set by the notification client

	mu      sync.Mutex // guards the snapshot below
	played  int64
	at      time.Time
	subReal int64 // real frames handed to WASAPI
	padding int   // frames in the endpoint buffer
	devLat  time.Duration
	paused  bool

	closeOnce sync.Once
	exited    chan struct{}
}

type audioCmd struct {
	op    int
	reply chan error
}

const (
	cmdPause = iota
	cmdResume
	cmdFlush
	cmdClose
)

// wasapi is the COM state owned by the stream thread.
type wasapi struct {
	s        *AudioStream
	enum     uintptr
	device   uintptr
	client   uintptr
	render   uintptr
	clock    uintptr
	event    uintptr
	notify   *notifyClient
	devID    string
	bufFr    int    // endpoint buffer size in frames
	minFill  int    // frames kept queued while playing (silence on underrun)
	freq     uint64 // IAudioClock frequency
	tl       audiobuf.Timeline
	running  bool
	devLat   time.Duration
	scratchF []float32
}

// OpenAudio opens a shared-mode stream on the default render endpoint.
// It returns an error wrapping ErrNoAudio when there is no device (or no
// audio service), ErrAudioFormat for an out-of-range config.
func OpenAudio(c ptypes.AudioConfig) (*AudioStream, error) {
	if err := ptypes.ValidAudioConfig(c); err != nil {
		return nil, err
	}
	c.ChannelMask = audiobuf.ChannelMask(c)
	c.TargetLatency = audiobuf.ClampLatency(c.TargetLatency)
	if c.Name == "" {
		c.Name = brand.Name
	}
	wake, _, _ := procCreateEventW.Call(0, 0, 0, 0)
	if wake == 0 {
		return nil, errors.New("wasapi: CreateEvent failed")
	}
	s := &AudioStream{cfg: c, wake: wake, exited: make(chan struct{})}
	ready := make(chan error, 1)
	go s.run(ready)
	if err := <-ready; err != nil {
		<-s.exited
		procCloseHandle.Call(wake)
		return nil, err
	}
	return s, nil
}

// run is the stream thread.
func (s *AudioStream) run(ready chan<- error) {
	runtime.LockOSThread()
	defer close(s.exited)
	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	if failed(hr) && uint32(hr) != rpcEChanged {
		ready <- classifyOpen("CoInitializeEx", hr)
		runtime.UnlockOSThread()
		return
	}
	w := &wasapi{s: s}
	err := w.open()
	if err == nil {
		ready <- nil
		w.loop()
	} else {
		ready <- err
	}
	w.close()
	if !failed(hr) {
		procCoUninitialize.Call()
	}
	runtime.UnlockOSThread()
}

func (w *wasapi) open() error {
	s := w.s
	c := s.cfg
	hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&w.enum)))
	if failed(hr) {
		return classifyOpen("CoCreateInstance(MMDeviceEnumerator)", hr)
	}
	if hr := comCall(w.enum, vtEnumGetDefaultAudioEndpoint, eRender, eConsole, uintptr(unsafe.Pointer(&w.device))); failed(hr) || w.device == 0 {
		if !failed(hr) {
			hr = eNotFound
		}
		return classifyOpen("GetDefaultAudioEndpoint", hr)
	}
	var idp uintptr
	if hr := comCall(w.device, vtDeviceGetID, uintptr(unsafe.Pointer(&idp))); !failed(hr) && idp != 0 {
		w.devID = utf16PtrToString(idp, 1024)
		procCoTaskMemFree.Call(idp)
	}
	if hr := comCall(w.device, vtDeviceActivate, uintptr(unsafe.Pointer(&iidIAudioClient)), clsctxAll, 0,
		uintptr(unsafe.Pointer(&w.client))); failed(hr) {
		return classifyOpen("IMMDevice::Activate(IAudioClient)", hr)
	}
	wf := &waveFormatExt{
		FormatTag:      waveFormatExtensible,
		Channels:       uint16(c.Channels),
		SamplesPerSec:  uint32(c.SampleRate),
		AvgBytesPerSec: uint32(c.SampleRate * c.Channels * 4),
		BlockAlign:     uint16(c.Channels * 4),
		BitsPerSample:  32,
		CbSize:         22,
		ValidBits:      32,
		ChannelMask:    c.ChannelMask,
		SubFormat:      subtypeIEEEFloat,
	}
	// The endpoint buffer holds about a third of the target latency
	// (30..200 ms); the ring holds the rest.
	devBuf := min(max(c.TargetLatency/3, 30*time.Millisecond), 200*time.Millisecond)
	// The 64-bit durations take two slots on 32-bit Windows, so the
	// arguments are packed: wf's address is hidden in an integer there,
	// and only pinning keeps it valid (a stack-allocated wf could move
	// with stack growth during the call).
	var pin runtime.Pinner
	pin.Pin(wf)
	args := []uintptr{audclntShareModeShared,
		audclntStreamFlagsEventCB | audclntStreamFlagsAutoConv | audclntStreamFlagsSRCDefault}
	args = i64args(args, int64(devBuf/100))
	args = i64args(args, 0)
	args = append(args, uintptr(unsafe.Pointer(wf)), 0)
	hr = comCall(w.client, vtClientInitialize, args...)
	pin.Unpin()
	if failed(hr) {
		return classifyOpen("IAudioClient::Initialize", hr)
	}
	var bufFr uint32
	if hr := comCall(w.client, vtClientGetBufferSize, uintptr(unsafe.Pointer(&bufFr))); failed(hr) || bufFr == 0 {
		return classifyOpen("IAudioClient::GetBufferSize", hr)
	}
	w.bufFr = int(bufFr)
	var defPeriod, minPeriod int64
	period := 10 * time.Millisecond
	if hr := comCall(w.client, vtClientGetDevicePeriod, uintptr(unsafe.Pointer(&defPeriod)), uintptr(unsafe.Pointer(&minPeriod))); !failed(hr) && defPeriod > 0 {
		period = time.Duration(defPeriod) * 100
	}
	w.minFill = min(audiobuf.Frames(2*period, c.SampleRate), w.bufFr)
	var lat int64
	if hr := comCall(w.client, vtClientGetStreamLatency, uintptr(unsafe.Pointer(&lat))); !failed(hr) && lat > 0 {
		w.devLat = time.Duration(lat) * 100
	}
	w.event, _, _ = procCreateEventW.Call(0, 0, 0, 0)
	if w.event == 0 {
		return errors.New("wasapi: CreateEvent failed")
	}
	if hr := comCall(w.client, vtClientSetEventHandle, w.event); failed(hr) {
		return classifyOpen("IAudioClient::SetEventHandle", hr)
	}
	if hr := comCall(w.client, vtClientGetService, uintptr(unsafe.Pointer(&iidIAudioRenderClient)), uintptr(unsafe.Pointer(&w.render))); failed(hr) {
		return classifyOpen("GetService(IAudioRenderClient)", hr)
	}
	if hr := comCall(w.client, vtClientGetService, uintptr(unsafe.Pointer(&iidIAudioClock)), uintptr(unsafe.Pointer(&w.clock))); failed(hr) {
		return classifyOpen("GetService(IAudioClock)", hr)
	}
	if hr := comCall(w.clock, vtClockGetFrequency, uintptr(unsafe.Pointer(&w.freq))); failed(hr) || w.freq == 0 {
		return classifyOpen("IAudioClock::GetFrequency", hr)
	}
	// Label the (process-wide default) session in the volume mixer.
	var sess uintptr
	if hr := comCall(w.client, vtClientGetService, uintptr(unsafe.Pointer(&iidIAudioSessionControl)), uintptr(unsafe.Pointer(&sess))); !failed(hr) && sess != 0 {
		comCall(sess, vtSessionSetDisplayName, uintptr(unsafe.Pointer(utf16Ptr(c.Name, 256))), 0)
		comRelease(&sess)
	}
	w.notify = registerNotify(w.enum, s, w.devID)

	ringFr := audiobuf.Frames(max(c.TargetLatency-audiobuf.Duration(int64(w.bufFr), c.SampleRate), 20*time.Millisecond), c.SampleRate)
	s.ring = audiobuf.NewRing(c.Channels, ringFr)
	s.devLat = w.devLat
	s.at = time.Now()

	// Prime with a little silence and start.
	if err := w.fill(); err != nil {
		return err
	}
	if hr := comCall(w.client, vtClientStart); failed(hr) {
		return classifyOpen("IAudioClient::Start", hr)
	}
	w.running = true
	return nil
}

// loop services the endpoint until the stream closes or fails.
func (w *wasapi) loop() {
	s := w.s
	handles := [2]uintptr{w.event, s.wake}
	for {
		timeout := uintptr(200)
		if !w.running {
			timeout = waitInfinite
		}
		r, _, _ := procWaitForMultipleObjects.Call(2, uintptr(unsafe.Pointer(&handles[0])), 0, timeout)
		if r != waitObject0 && r != waitObject0+1 && r != waitTimeout {
			s.fail(errors.Join(ptypes.ErrAudioLost, errors.New("wasapi: WaitForMultipleObjects failed")))
			return
		}
		if s.lostFlag.Load() {
			s.fail(errors.Join(ptypes.ErrAudioLost, errors.New("wasapi: default audio device changed or removed")))
			return
		}
		for _, c := range s.takeCmds() {
			err := w.exec(c.op)
			c.reply <- err
			if c.op == cmdClose {
				s.failPending(ptypes.ErrAudioClosed)
				return
			}
			if err != nil && errors.Is(err, ptypes.ErrAudioLost) {
				s.fail(err)
				s.failPending(err)
				return
			}
		}
		if err := w.fill(); err != nil {
			s.fail(err)
			s.failPending(err)
			return
		}
	}
}

// fill tops the endpoint buffer up and refreshes the position snapshot.
func (w *wasapi) fill() error {
	s := w.s
	ch := s.cfg.Channels
	var pad uint32
	if hr := comCall(w.client, vtClientGetCurrentPad, uintptr(unsafe.Pointer(&pad))); failed(hr) {
		return lostError("IAudioClient::GetCurrentPadding", hr)
	}
	padding := int(pad)
	avail := w.bufFr - padding
	real := min(avail, s.ring.Buffered())
	total := real
	if w.running || !s.isPaused() {
		// Keep minFill frames queued while playing so the clock never
		// stalls; the padding silence is not counted as played.
		total = max(total, min(w.minFill-padding, avail))
	}
	if total > 0 {
		var data uintptr
		if hr := comCall(w.render, vtRenderGetBuffer, uintptr(total), uintptr(unsafe.Pointer(&data))); failed(hr) {
			return lostError("IAudioRenderClient::GetBuffer", hr)
		}
		flags := uintptr(0)
		got := 0
		if data != 0 {
			buf := unsafe.Slice((*float32)(ptrFromUintptr(data)), total*ch)
			got = s.ring.Read(buf[:real*ch]) / ch
			clear(buf[got*ch:])
		} else {
			flags = audclntBufferFlagsSilent
		}
		if got == 0 {
			flags = audclntBufferFlagsSilent
		}
		if hr := comCall(w.render, vtRenderReleaseBuffer, uintptr(total), flags); failed(hr) {
			return lostError("IAudioRenderClient::ReleaseBuffer", hr)
		}
		w.tl.Submit(total, got)
		padding += total
	}
	return w.snapshot(padding)
}

// snapshot reads the device clock and publishes Position/Latency state.
func (w *wasapi) snapshot(padding int) error {
	s := w.s
	var pos, qpc uint64
	if hr := comCall(w.clock, vtClockGetPosition, uintptr(unsafe.Pointer(&pos)), uintptr(unsafe.Pointer(&qpc))); failed(hr) {
		return lostError("IAudioClock::GetPosition", hr)
	}
	played := w.tl.Played(audiobuf.ClockFrames(pos, w.freq, s.cfg.SampleRate))
	at := time.Now()
	if qpc != 0 {
		if d := qpc100ns() - int64(qpc); d >= 0 && d < int64(time.Second/100) {
			at = at.Add(-time.Duration(d) * 100)
		}
	}
	s.mu.Lock()
	s.played = played
	s.at = at
	s.subReal = w.tl.SubmittedReal()
	s.padding = padding
	s.mu.Unlock()
	return nil
}

func (w *wasapi) exec(op int) error {
	s := w.s
	switch op {
	case cmdPause:
		if w.running {
			if hr := comCall(w.client, vtClientStop); failed(hr) {
				return lostError("IAudioClient::Stop", hr)
			}
			w.running = false
		}
		return w.snapshot(w.currentPadding())
	case cmdResume:
		if !w.running {
			if err := w.fill(); err != nil {
				return err
			}
			if hr := comCall(w.client, vtClientStart); failed(hr) {
				return lostError("IAudioClient::Start", hr)
			}
			w.running = true
		}
		return nil
	case cmdFlush:
		was := w.running
		if was {
			if hr := comCall(w.client, vtClientStop); failed(hr) {
				return lostError("IAudioClient::Stop", hr)
			}
			w.running = false
		}
		var pos, qpc uint64
		if hr := comCall(w.clock, vtClockGetPosition, uintptr(unsafe.Pointer(&pos)), uintptr(unsafe.Pointer(&qpc))); failed(hr) {
			return lostError("IAudioClock::GetPosition", hr)
		}
		played := w.tl.Played(audiobuf.ClockFrames(pos, w.freq, s.cfg.SampleRate))
		if hr := comCall(w.client, vtClientReset); failed(hr) {
			return lostError("IAudioClient::Reset", hr)
		}
		w.tl.Reset(played)
		s.ring.Discard()
		if err := w.snapshot(0); err != nil {
			return err
		}
		if was {
			if err := w.fill(); err != nil {
				return err
			}
			if hr := comCall(w.client, vtClientStart); failed(hr) {
				return lostError("IAudioClient::Start", hr)
			}
			w.running = true
		}
		return nil
	case cmdClose:
		if w.running {
			comCall(w.client, vtClientStop)
			w.running = false
		}
		return nil
	}
	return nil
}

func (w *wasapi) currentPadding() int {
	var pad uint32
	if hr := comCall(w.client, vtClientGetCurrentPad, uintptr(unsafe.Pointer(&pad))); failed(hr) {
		return 0
	}
	return int(pad)
}

// close releases the COM objects (on the stream thread).
func (w *wasapi) close() {
	if w.client != 0 && w.running {
		comCall(w.client, vtClientStop)
	}
	if w.notify != nil {
		unregisterNotify(w.enum, w.notify)
		w.notify = nil
	}
	comRelease(&w.clock)
	comRelease(&w.render)
	comRelease(&w.client)
	comRelease(&w.device)
	comRelease(&w.enum)
	if w.event != 0 {
		procCloseHandle.Call(w.event)
		w.event = 0
	}
}

// --- AudioStream methods ---------------------------------------------------

func (s *AudioStream) isPaused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.paused
}

func (s *AudioStream) fail(err error) {
	s.ring.Close(err)
}

func (s *AudioStream) takeCmds() []*audioCmd {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	c := s.cmds
	s.cmds = nil
	return c
}

// failPending answers commands queued after the thread stopped serving.
func (s *AudioStream) failPending(err error) {
	s.cmdMu.Lock()
	defer s.cmdMu.Unlock()
	s.stopping = true
	for _, c := range s.cmds {
		c.reply <- err
	}
	s.cmds = nil
}

// do runs op on the stream thread and waits for its result.
func (s *AudioStream) do(op int) error {
	c := &audioCmd{op: op, reply: make(chan error, 1)}
	s.cmdMu.Lock()
	if s.stopping {
		s.cmdMu.Unlock()
		if err := s.ring.Err(); err != nil {
			return err
		}
		return ptypes.ErrAudioClosed
	}
	s.cmds = append(s.cmds, c)
	s.cmdMu.Unlock()
	procSetEvent.Call(s.wake)
	select {
	case err := <-c.reply:
		return err
	case <-s.exited:
		select {
		case err := <-c.reply:
			return err
		default:
		}
		if err := s.ring.Err(); err != nil {
			return err
		}
		return ptypes.ErrAudioClosed
	}
}

// Write queues interleaved samples; see platform.AudioStream.
func (s *AudioStream) Write(p []float32) (int, error) { return s.ring.Write(p) }

// Writable returns the frames Write accepts without blocking.
func (s *AudioStream) Writable() int { return s.ring.Writable() }

// Position returns the real frames played and when that was measured.
func (s *AudioStream) Position() (int64, time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.played, s.at
}

// Latency returns the delay for the next sample written: ring plus
// endpoint buffer plus the stream latency WASAPI reports.
func (s *AudioStream) Latency() time.Duration {
	s.mu.Lock()
	pad, lat := s.padding, s.devLat
	s.mu.Unlock()
	return audiobuf.Duration(int64(s.ring.Buffered()+pad), s.cfg.SampleRate) + lat
}

// Pause stops playback, keeping queued samples.
func (s *AudioStream) Pause() error {
	s.mu.Lock()
	s.paused = true
	s.mu.Unlock()
	return s.do(cmdPause)
}

// Resume restarts playback.
func (s *AudioStream) Resume() error {
	s.mu.Lock()
	s.paused = false
	s.mu.Unlock()
	return s.do(cmdResume)
}

// Flush discards queued, unplayed samples.
func (s *AudioStream) Flush() error { return s.do(cmdFlush) }

// Drain blocks until every queued sample has been played.
func (s *AudioStream) Drain() error {
	if err := s.ring.WaitEmpty(); err != nil {
		return err
	}
	t := time.NewTicker(5 * time.Millisecond)
	defer t.Stop()
	for {
		if err := s.ring.Err(); err != nil {
			return err
		}
		s.mu.Lock()
		done := s.played >= s.subReal
		s.mu.Unlock()
		if done && s.ring.Buffered() == 0 {
			return nil
		}
		select {
		case <-s.ring.Done():
		case <-t.C:
		}
	}
}

// Close stops playback and releases the stream.
func (s *AudioStream) Close() error {
	s.closeOnce.Do(func() {
		s.ring.Close(ptypes.ErrAudioClosed)
		s.do(cmdClose)
		<-s.exited
		procCloseHandle.Call(s.wake)
	})
	return nil
}

// Done is closed when the stream ends (Close or device loss).
func (s *AudioStream) Done() <-chan struct{} { return s.ring.Done() }

// Err reports why the stream ended (nil while open).
func (s *AudioStream) Err() error { return s.ring.Err() }

// Config returns the stream's format (with defaults filled in).
func (s *AudioStream) Config() ptypes.AudioConfig { return s.cfg }

// --- IMMNotificationClient --------------------------------------------------

// notifyClient is a COM object implemented in Go. Its address is handed
// to the enumerator; the Go value is kept alive (and pinned) by the
// stream until it is unregistered. AddRef/Release are no-ops: the
// lifetime is the registration's.
type notifyClient struct {
	vtbl  *[8]uintptr
	s     *AudioStream
	devID string
	pin   runtime.Pinner
}

var (
	notifyVtblOnce sync.Once
	notifyVtbl     [8]uintptr
)

func notifyFrom(this uintptr) *notifyClient { return (*notifyClient)(ptrFromUintptr(this)) }

func initNotifyVtbl() {
	notifyVtbl[0] = syscall.NewCallback(func(this, riid, ppv uintptr) uintptr {
		if ppv == 0 {
			return 0x80004003 // E_POINTER
		}
		g := (*guid)(ptrFromUintptr(riid))
		out := (*uintptr)(ptrFromUintptr(ppv))
		if riid != 0 && (*g == iidIUnknown || *g == iidIMMNotificationClient) {
			*out = this
			return sOK
		}
		*out = 0
		return eNoInterface
	})
	notifyVtbl[1] = syscall.NewCallback(func(this uintptr) uintptr { return 1 })
	notifyVtbl[2] = syscall.NewCallback(func(this uintptr) uintptr { return 1 })
	// OnDeviceStateChanged(id, newState)
	notifyVtbl[3] = syscall.NewCallback(func(this, id, state uintptr) uintptr {
		n := notifyFrom(this)
		if n.devID != "" && id != 0 && uint32(state) != deviceStateActive && utf16PtrToString(id, 1024) == n.devID {
			n.lost()
		}
		return sOK
	})
	notifyVtbl[4] = syscall.NewCallback(func(this, id uintptr) uintptr { return sOK }) // OnDeviceAdded
	notifyVtbl[5] = syscall.NewCallback(func(this, id uintptr) uintptr {               // OnDeviceRemoved
		n := notifyFrom(this)
		if n.devID != "" && id != 0 && utf16PtrToString(id, 1024) == n.devID {
			n.lost()
		}
		return sOK
	})
	// OnDefaultDeviceChanged(flow, role, id)
	notifyVtbl[6] = syscall.NewCallback(func(this, flow, role, id uintptr) uintptr {
		n := notifyFrom(this)
		if uint32(flow) == eRender && uint32(role) == eConsole {
			if id == 0 || utf16PtrToString(id, 1024) != n.devID {
				n.lost()
			}
		}
		return sOK
	})
	// OnPropertyValueChanged(id, PROPERTYKEY): the 20-byte struct is
	// passed by reference on 64-bit and by value (5 slots) on 386.
	if unsafe.Sizeof(uintptr(0)) == 8 {
		notifyVtbl[7] = syscall.NewCallback(func(this, id, key uintptr) uintptr { return sOK })
	} else {
		notifyVtbl[7] = syscall.NewCallback(func(this, id, k1, k2, k3, k4, k5 uintptr) uintptr { return sOK })
	}
}

func (n *notifyClient) lost() {
	n.s.lostFlag.Store(true)
	procSetEvent.Call(n.s.wake)
}

// registerNotify registers a notification client for s (nil on failure:
// loss is then only detected through WASAPI errors).
func registerNotify(enum uintptr, s *AudioStream, devID string) *notifyClient {
	notifyVtblOnce.Do(initNotifyVtbl)
	n := &notifyClient{vtbl: &notifyVtbl, s: s, devID: devID}
	n.pin.Pin(n)
	if hr := comCall(enum, vtEnumRegisterNotification, uintptr(unsafe.Pointer(n))); failed(hr) {
		n.pin.Unpin()
		return nil
	}
	return n
}

func unregisterNotify(enum uintptr, n *notifyClient) {
	comCall(enum, vtEnumUnregisterNotification, uintptr(unsafe.Pointer(n)))
	n.pin.Unpin()
}

// utf16PtrToString copies a NUL-terminated UTF-16 string of at most maxUnits
// units from foreign memory.
func utf16PtrToString(p uintptr, maxUnits int) string {
	if p == 0 {
		return ""
	}
	var u []uint16
	for i := 0; i < maxUnits; i++ {
		c := *(*uint16)(ptrFromUintptr(p + uintptr(i)*2))
		if c == 0 {
			break
		}
		u = append(u, c)
	}
	return syscall.UTF16ToString(u)
}
