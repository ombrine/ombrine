//go:build windows

package windows

// WASAPI capture (ptypes.AudioCapture): shared mode, event driven, on a
// dedicated locked OS thread (COM MTA) per stream.
//
// The stream asks WASAPI for interleaved float32 at the requested rate
// and channel count (AUTOCONVERTPCM | SRC_DEFAULT_QUALITY); when the engine
// refuses, it captures the endpoint's mix format and converts itself
// (pcmConverter in capture_portable.go). Voice streams use the default
// communications device and the Communications stream category, so that
// Windows applies its communications processing where the driver has
// it; Processing reports only effects the OS says are on
// (IAudioEffectsManager, Windows 11), never guesses. Loopback streams
// capture the render endpoint (AUDCLNT_STREAMFLAGS_LOOPBACK) and fill the
// silence WASAPI does not deliver while nothing plays.
//
// AUDCLNT_E_DEVICE_INVALIDATED (device unplugged or disabled) ends the
// stream with ErrDeviceLost; E_ACCESSDENIED (privacy settings) maps to
// ErrCaptureDenied.

import (
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"browser/platform/internal/ptypes"
)

var iidIMMEndpoint = guid{0x1BE09788, 0x6894, 0x4089, [8]byte{0x85, 0x86, 0x9A, 0x2A, 0x6C, 0x26, 0x5A, 0xC5}}

const (
	audclntStreamFlagsLoopback = 0x00020000
	audclntSBufferEmpty        = 0x08890001
	audclntBufFlagSilent       = 0x2
	audclntBufFlagTSError      = 0x4
	audioCategoryComms         = 3
	waitFailed                 = 0xFFFFFFFF
	vtEndpointGetDataFlow      = 3
	maxPacketsPerWake          = 256
	captureBufferDuration      = 100 * time.Millisecond
)

// wasapiForceMixFormat makes streams skip the converted float32 format and
// capture the mix format (tests of our own conversion).
var wasapiForceMixFormat bool

// wasapiCapture is an open capture stream.
type wasapiCapture struct {
	cfg  ptypes.AudioCaptureConfig
	ring *captureRing

	wakeMu sync.Mutex
	wake   uintptr // auto-reset event that wakes the thread on Close (0 once closed)

	closing   atomic.Bool
	proc      ptypes.AudioProcessingFlags
	devLat    time.Duration
	mixFormat waveFormat // the endpoint format when we convert ourselves (zero otherwise)
	exited    chan struct{}
	done      chan struct{}
}

// wasapiCap is the COM state owned by the stream thread.
type wasapiCap struct {
	s        *wasapiCapture
	enum     uintptr
	device   uintptr
	client   uintptr
	capture  uintptr
	event    uintptr
	conv     *pcmConverter
	bufFr    int
	period   time.Duration
	running  bool
	loopback bool
	out      []float32

	start   time.Time
	inTotal int64 // input-rate frames received (with inserted silence)
}

func openWASAPICapture(c ptypes.AudioCaptureConfig) (ptypes.AudioCapture, error) {
	wake, _, _ := procCreateEventW.Call(0, 0, 0, 0)
	if wake == 0 {
		return nil, errors.New("wasapi: CreateEvent failed")
	}
	s := &wasapiCapture{cfg: c, wake: wake, exited: make(chan struct{}), done: make(chan struct{}),
		ring: newCaptureRing(c.Channels, int(int64(c.SampleRate)*int64(ptypes.MaxAudioCaptureBuffer)/int64(time.Second)))}
	ready := make(chan error, 1)
	go s.run(ready)
	select {
	case err := <-ready:
		if err != nil {
			<-s.exited
			return nil, err
		}
	case <-time.After(comTimeout):
		s.Close()
		return nil, errors.Join(ptypes.ErrDeviceBusy, errCOMTimeout)
	}
	go func() {
		<-s.exited
		<-s.ring.Done()
		close(s.done)
	}()
	return s, nil
}

func (s *wasapiCapture) run(ready chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(s.exited)
	defer func() {
		s.wakeMu.Lock()
		procCloseHandle.Call(s.wake)
		s.wake = 0
		s.wakeMu.Unlock()
	}()
	w := &wasapiCap{s: s, loopback: s.cfg.Loopback}
	defer func() {
		if r := recover(); r != nil {
			err := errors.Join(ptypes.ErrDeviceLost, errors.New("wasapi: capture thread panic"))
			select {
			case ready <- err:
			default:
			}
			s.ring.Close(err)
			// The COM objects are leaked: releasing them after a panic
			// (possibly after CoUninitialize) is not safe.
		}
	}()
	hr, _, _ := procCoInitializeEx.Call(0, coinitMultithreaded)
	if failed(hr) && uint32(hr) != rpcEChanged {
		err := captureOpenError("CoInitializeEx", hr)
		s.ring.Close(err)
		ready <- err
		return
	}
	if !failed(hr) {
		defer procCoUninitialize.Call()
	}
	if err := w.open(); err != nil {
		w.close()
		s.ring.Close(err)
		ready <- err
		return
	}
	ready <- nil
	w.loop()
	w.close()
}

func (w *wasapiCap) open() error {
	s := w.s
	c := s.cfg
	hr, _, _ := procCoCreateInstance.Call(uintptr(unsafe.Pointer(&clsidMMDeviceEnumerator)), 0, clsctxAll,
		uintptr(unsafe.Pointer(&iidIMMDeviceEnumerator)), uintptr(unsafe.Pointer(&w.enum)))
	if failed(hr) {
		return captureOpenError("CoCreateInstance(MMDeviceEnumerator)", hr)
	}
	flow := uint32(eCapture)
	if w.loopback {
		flow = eRender
	}
	osID, _ := splitDeviceID(c.DeviceID, idPrefixWASAPI)
	if osID == "" {
		role := uintptr(eConsole)
		if c.Voice && !w.loopback {
			role = eCommunications
		}
		if hr := comCall(w.enum, vtEnumGetDefaultAudioEndpoint, uintptr(flow), role, uintptr(unsafe.Pointer(&w.device))); failed(hr) || w.device == 0 {
			if !failed(hr) {
				hr = eNotFound
			}
			return captureOpenError("GetDefaultAudioEndpoint", hr)
		}
	} else {
		if hr := comCall(w.enum, vtEnumGetDevice, uintptr(unsafe.Pointer(utf16Ptr(osID, maxEndpointID))), uintptr(unsafe.Pointer(&w.device))); failed(hr) || w.device == 0 {
			if !failed(hr) {
				hr = eNotFound
			}
			return captureOpenError("IMMDeviceEnumerator::GetDevice", hr)
		}
		var state uint32
		if hr := comCall(w.device, vtDeviceGetState, uintptr(unsafe.Pointer(&state))); failed(hr) || state != deviceStateActive {
			return ptypes.ErrDeviceNotFound
		}
		var ep uintptr
		if hr := comCall(w.device, vtQueryInterface, uintptr(unsafe.Pointer(&iidIMMEndpoint)), uintptr(unsafe.Pointer(&ep))); !failed(hr) && ep != 0 {
			var df uint32
			hr := comCall(ep, vtEndpointGetDataFlow, uintptr(unsafe.Pointer(&df)))
			comRelease(&ep)
			if !failed(hr) && df != flow {
				return ptypes.ErrDeviceNotFound
			}
		}
	}

	// First choice: float32 at the requested rate, converted by WASAPI.
	if err := w.activate(); err != nil {
		return err
	}
	req := encodeFloatFormat(c.SampleRate, c.Channels, defaultChannelMask(c.Channels))
	flags := uintptr(audclntStreamFlagsEventCB | audclntStreamFlagsAutoConv | audclntStreamFlagsSRCDefault)
	if wasapiForceMixFormat {
		hr = audclntEUnsupportedFormat
	} else {
		hr = w.initialize(flags, req)
	}
	runtime.KeepAlive(req)
	if failed(hr) {
		if uint32(hr) == hrEAccessDenied {
			return captureOpenError("IAudioClient::Initialize", hr)
		}
		// Fall back to the mix format on a fresh client.
		comRelease(&w.client)
		if err := w.activate(); err != nil {
			return err
		}
		var mix uintptr
		if hr := comCall(w.client, vtClientGetMixFormat, uintptr(unsafe.Pointer(&mix))); failed(hr) || mix == 0 {
			if !failed(hr) {
				hr = audclntEUnsupportedFormat
			}
			return captureOpenError("IAudioClient::GetMixFormat", hr)
		}
		blob := readWaveFormatBlob(mix)
		procCoTaskMemFree.Call(mix)
		in, err := parseWaveFormat(blob)
		if err != nil {
			return errors.Join(ptypes.ErrCaptureFormat, err)
		}
		hr = w.initialize(audclntStreamFlagsEventCB, blob)
		runtime.KeepAlive(blob)
		if failed(hr) {
			return captureOpenError("IAudioClient::Initialize(mix format)", hr)
		}
		w.conv = newPCMConverter(in, c.SampleRate, c.Channels)
		s.mixFormat = in
	} else {
		in := waveFormat{Float: true, Bits: 32, ValidBits: 32, Channels: c.Channels, Rate: c.SampleRate, BlockAlign: 4 * c.Channels}
		w.conv = newPCMConverter(in, c.SampleRate, c.Channels)
	}

	var bufFr uint32
	if hr := comCall(w.client, vtClientGetBufferSize, uintptr(unsafe.Pointer(&bufFr))); failed(hr) || bufFr == 0 {
		return captureOpenError("IAudioClient::GetBufferSize", hr)
	}
	w.bufFr = int(min(bufFr, uint32(w.conv.in.Rate)*4))
	var defPeriod, minPeriod int64
	w.period = 10 * time.Millisecond
	if hr := comCall(w.client, vtClientGetDevicePeriod, uintptr(unsafe.Pointer(&defPeriod)), uintptr(unsafe.Pointer(&minPeriod))); !failed(hr) && defPeriod > 0 {
		w.period = min(time.Duration(defPeriod)*100, 100*time.Millisecond)
	}
	var lat int64
	if hr := comCall(w.client, vtClientGetStreamLatency, uintptr(unsafe.Pointer(&lat))); !failed(hr) && lat > 0 {
		s.devLat = min(time.Duration(lat)*100, time.Second)
	}
	w.event, _, _ = procCreateEventW.Call(0, 0, 0, 0)
	if w.event == 0 {
		return errors.New("wasapi: CreateEvent failed")
	}
	if hr := comCall(w.client, vtClientSetEventHandle, w.event); failed(hr) {
		return captureOpenError("IAudioClient::SetEventHandle", hr)
	}
	if hr := comCall(w.client, vtClientGetService, uintptr(unsafe.Pointer(&iidIAudioCaptureClient)), uintptr(unsafe.Pointer(&w.capture))); failed(hr) || w.capture == 0 {
		return captureOpenError("GetService(IAudioCaptureClient)", hr)
	}
	if c.Voice && !w.loopback {
		s.proc = queryEffects(w.client)
	}
	if hr := comCall(w.client, vtClientStart); failed(hr) {
		return captureOpenError("IAudioClient::Start", hr)
	}
	w.running = true
	w.start = time.Now()
	return nil
}

// activate creates the IAudioClient and, for voice streams, sets the
// communications category (before Initialize, as WASAPI requires).
func (w *wasapiCap) activate() error {
	if hr := comCall(w.device, vtDeviceActivate, uintptr(unsafe.Pointer(&iidIAudioClient)), clsctxAll, 0,
		uintptr(unsafe.Pointer(&w.client))); failed(hr) || w.client == 0 {
		if !failed(hr) {
			hr = eNoInterface
		}
		return captureOpenError("IMMDevice::Activate(IAudioClient)", hr)
	}
	if w.s.cfg.Voice && !w.loopback {
		var c2 uintptr
		if hr := comCall(w.client, vtQueryInterface, uintptr(unsafe.Pointer(&iidIAudioClient2)), uintptr(unsafe.Pointer(&c2))); !failed(hr) && c2 != 0 {
			// AudioClientProperties: cbSize, bIsOffload, eCategory, Options
			// (the last field exists from Windows 8.1 on).
			props := [4]uint32{16, 0, audioCategoryComms, 0}
			if hr := comCall(c2, vtClient2SetClientProperies, uintptr(unsafe.Pointer(&props))); failed(hr) {
				props[0] = 12
				comCall(c2, vtClient2SetClientProperies, uintptr(unsafe.Pointer(&props)))
			}
			comRelease(&c2)
		}
	}
	return nil
}

func (w *wasapiCap) initialize(flags uintptr, format []byte) uintptr {
	if w.loopback {
		flags |= audclntStreamFlagsLoopback
	}
	// Packed arguments hide format's address in an integer: pin it for
	// the call.
	var pin runtime.Pinner
	defer pin.Unpin()
	pin.Pin(&format[0])
	args := []uintptr{audclntShareModeShared, flags}
	args = i64args(args, int64(captureBufferDuration/100))
	args = i64args(args, 0)
	args = append(args, uintptr(unsafe.Pointer(&format[0])), 0)
	return comCall(w.client, vtClientInitialize, args...)
}

// readWaveFormatBlob copies a WAVEFORMATEX(TENSIBLE) from OS memory: the
// 18-byte header, then at most the 22 extension bytes we understand.
func readWaveFormatBlob(p uintptr) []byte {
	b := foreignBytes(p, waveFormatExSize)
	if len(b) < waveFormatExSize {
		return b
	}
	ext := int(uint16(b[16]) | uint16(b[17])<<8)
	if ext > 0 {
		b = append(b, foreignBytes(p+waveFormatExSize, min(ext, waveFormatExtSize-waveFormatExSize))...)
	}
	return b
}

// queryEffects reports the communications effects the OS says are active
// on the stream (IAudioEffectsManager, Windows 11 22H2+); all false when
// it cannot tell.
func queryEffects(client uintptr) ptypes.AudioProcessingFlags {
	var f ptypes.AudioProcessingFlags
	var mgr uintptr
	if hr := comCall(client, vtClientGetService, uintptr(unsafe.Pointer(&iidIAudioEffectsMgr)), uintptr(unsafe.Pointer(&mgr))); failed(hr) || mgr == 0 {
		return f
	}
	defer comRelease(&mgr)
	var arr uintptr
	var n uint32
	if hr := comCall(mgr, vtEffectsGetAudioEffects, uintptr(unsafe.Pointer(&arr)), uintptr(unsafe.Pointer(&n))); failed(hr) || arr == 0 {
		return f
	}
	defer procCoTaskMemFree.Call(arr)
	// AUDIO_EFFECT: GUID id, BOOL canSetState, AUDIO_EFFECT_STATE state.
	const sz = 24
	b := foreignBytes(arr, int(min(n, 256))*sz)
	for i := 0; i+sz <= len(b); i += sz {
		id, _ := guidFromBytes(b[i:])
		on := b[i+20] == 1 && b[i+21] == 0 && b[i+22] == 0 && b[i+23] == 0
		if !on {
			continue
		}
		switch id {
		case audioEffectAEC:
			f.EchoCancelled = true
		case audioEffectNS:
			f.NoiseSuppressed = true
		case audioEffectAGC:
			f.GainControlled = true
		}
	}
	return f
}

// loop waits for capture events and drains the endpoint.
func (w *wasapiCap) loop() {
	s := w.s
	handles := [2]uintptr{w.event, s.wake}
	timeout := uintptr(min(max(2*w.period, 20*time.Millisecond), 100*time.Millisecond) / time.Millisecond)
	for {
		r, _, _ := procWaitForMultipleObjects.Call(2, uintptr(unsafe.Pointer(&handles[0])), 0, timeout)
		if s.closing.Load() || s.ring.Err() != nil {
			return
		}
		if r == waitFailed {
			s.ring.Close(errors.Join(ptypes.ErrDeviceLost, errors.New("wasapi: WaitForMultipleObjects failed")))
			return
		}
		if err := w.drain(); err != nil {
			s.ring.Close(err)
			return
		}
		if w.loopback {
			w.fillSilence()
		}
	}
}

// drain moves every queued packet into the ring.
func (w *wasapiCap) drain() error {
	s := w.s
	ba := w.conv.in.BlockAlign
	for i := 0; i < maxPacketsPerWake; i++ {
		var n uint32
		if hr := comCall(w.capture, vtCaptureGetNextPacketSize, uintptr(unsafe.Pointer(&n))); failed(hr) {
			return captureRunError("IAudioCaptureClient::GetNextPacketSize", hr)
		}
		if n == 0 {
			return nil
		}
		var data uintptr
		var frames, flags uint32
		var devPos, qpcPos uint64
		hr := comCall(w.capture, vtCaptureGetBuffer, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&frames)),
			uintptr(unsafe.Pointer(&flags)), uintptr(unsafe.Pointer(&devPos)), uintptr(unsafe.Pointer(&qpcPos)))
		if uint32(hr) == audclntSBufferEmpty {
			return nil
		}
		if failed(hr) {
			return captureRunError("IAudioCaptureClient::GetBuffer", hr)
		}
		now := time.Now()
		use := int(min(frames, uint32(w.bufFr)))
		if flags&audclntBufFlagSilent != 0 || data == 0 {
			w.out = w.conv.silence(w.out[:0], use)
		} else {
			src := unsafe.Slice((*byte)(ptrFromUintptr(data)), use*ba)
			w.out = w.conv.convert(w.out[:0], src, use)
		}
		if hr := comCall(w.capture, vtCaptureReleaseBuffer, uintptr(frames)); failed(hr) {
			return captureRunError("IAudioCaptureClient::ReleaseBuffer", hr)
		}
		w.inTotal += int64(use)
		at := now
		if qpcPos != 0 && flags&audclntBufFlagTSError == 0 {
			if d := qpc100ns() - int64(qpcPos); d >= 0 && d < int64(time.Second/100) {
				at = now.Add(-time.Duration(d) * 100).Add(audioDur(use, w.conv.in.Rate))
			}
		}
		s.ring.Write(w.out, at)
	}
	return nil
}

// fillSilence inserts the silence a loopback stream does not deliver
// while nothing plays, keeping Read flowing at the stream rate.
func (w *wasapiCap) fillSilence() {
	rate := int64(w.conv.in.Rate)
	expected := int64(time.Since(w.start)) * rate / int64(time.Second)
	periodFr := int64(w.period) * rate / int64(time.Second)
	gap := expected - w.inTotal
	if gap <= 3*periodFr {
		return
	}
	n := min(gap-periodFr, rate) // at most a second at a time
	w.out = w.conv.silence(w.out[:0], int(n))
	w.inTotal += n
	w.s.ring.Write(w.out, time.Now())
	if gap-n > rate {
		w.inTotal = expected - periodFr // resynchronise after a long stall
	}
}

func audioDur(frames, rate int) time.Duration {
	if rate <= 0 {
		return 0
	}
	return time.Duration(int64(frames) * int64(time.Second) / int64(rate))
}

func (w *wasapiCap) close() {
	if w.client != 0 && w.running {
		comCall(w.client, vtClientStop)
		w.running = false
	}
	comRelease(&w.capture)
	comRelease(&w.client)
	comRelease(&w.device)
	comRelease(&w.enum)
	if w.event != 0 {
		procCloseHandle.Call(w.event)
		w.event = 0
	}
}

// --- ptypes.AudioCapture -------------------------------------------------------

func (s *wasapiCapture) Read(p []float32) (int, error) { return s.ring.Read(p) }

func (s *wasapiCapture) Position() (int64, time.Time) {
	n, at := s.ring.Position()
	if at.IsZero() {
		at = time.Now()
	}
	return n, at
}

func (s *wasapiCapture) Latency() time.Duration {
	_, at := s.ring.Position()
	d := audioDur(s.ring.Buffered(), s.cfg.SampleRate)
	if at.IsZero() {
		return d + s.devLat
	}
	if since := time.Since(at); since > 0 {
		d += since
	}
	return d
}

func (s *wasapiCapture) Processing() ptypes.AudioProcessingFlags { return s.proc }
func (s *wasapiCapture) Config() ptypes.AudioCaptureConfig       { return s.cfg }
func (s *wasapiCapture) Done() <-chan struct{}                   { return s.done }
func (s *wasapiCapture) Err() error                              { return s.ring.Err() }

// Close stops the stream; it returns once the capture thread was told to
// stop (the thread releases the device right after).
func (s *wasapiCapture) Close() error {
	s.closing.Store(true)
	s.ring.Close(ptypes.ErrCaptureClosed)
	s.wakeMu.Lock()
	if s.wake != 0 {
		procSetEvent.Call(s.wake)
	}
	s.wakeMu.Unlock()
	return nil
}
