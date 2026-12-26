//go:build darwin && !ios

package darwin

// CoreAudio devices and microphone capture through an AudioQueue input.
//
// Devices: AudioObjectGetPropertyData on the system object
// (kAudioHardwarePropertyDevices, default input/output) and per device
// (UID, name, model UID, nominal rate, stream configuration per scope to
// classify input/output). Property listeners on the system object report
// list and default changes.
//
// Capture: AudioQueueNewInput delivering interleaved float32 at the
// requested rate and channel count (the queue converts from the device
// format), bound to a device by kAudioQueueProperty_CurrentDevice with
// its UID (ids "coreaudio:<UID>"; "" = the system default input at open
// time). The input callback runs on the queue's own thread: it copies the
// samples into a bounded ring (the oldest audio is dropped beyond
// MaxAudioCaptureBuffer) and re-enqueues the buffer at once. A queue that
// stops by itself, a failed re-enqueue or the device leaving the device
// list ends the stream with ErrDeviceLost.
//
// AudioCaptureConfig.Voice opens the microphone through the
// VoiceProcessingIO unit instead (capture_vpio_darwin.go); this
// AudioQueue path is used without Voice and as the fallback when the unit
// cannot be set up. It does no OS voice processing: Processing() reports
// nothing.

import (
	"errors"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"browser/platform/internal/ptypes"
)

// maxAudioDevices bounds the device ids read from CoreAudio.
const maxAudioDevices = 4 * ptypes.MaxCaptureDevices

// ---------------------------------------------------------------- properties

func aoAddr(sel, scope uint32) *aoPropAddr {
	return &aoPropAddr{Selector: sel, Scope: scope, Element: kAudioObjectPropertyElementMain}
}

// aoUint32 reads a UInt32-sized property (AudioObjectID, flags).
func aoUint32(obj, sel, scope uint32) (uint32, bool) {
	var v uint32
	size := uint32(4)
	if aoGetPropertyData(obj, aoAddr(sel, scope), 0, nil, &size, unsafe.Pointer(&v)) != 0 || size != 4 {
		return 0, false
	}
	return v, true
}

func aoFloat64(obj, sel, scope uint32) float64 {
	var v float64
	size := uint32(8)
	if aoGetPropertyData(obj, aoAddr(sel, scope), 0, nil, &size, unsafe.Pointer(&v)) != 0 || size != 8 {
		return 0
	}
	return v
}

// aoString reads a CFString property (the caller owns the returned
// reference: released here).
func aoString(obj, sel uint32) string {
	var s uintptr
	size := uint32(unsafe.Sizeof(s))
	if aoGetPropertyData(obj, aoAddr(sel, kAudioObjectPropertyScopeGlobal), 0, nil, &size, unsafe.Pointer(&s)) != 0 || s == 0 {
		return ""
	}
	defer cfRelease(s)
	return labelString(s, maxNativeID)
}

// aoChannels returns the channel count of a device in scope (input or
// output) from its stream configuration.
func aoChannels(dev, scope uint32) int {
	addr := aoAddr(kAudioDevicePropertyStreamConfiguration, scope)
	var size uint32
	if aoGetPropertyDataSize(dev, addr, 0, nil, &size) != 0 || size < 8 || size > maxBufferListBytes {
		return 0
	}
	buf := make([]byte, size)
	if aoGetPropertyData(dev, addr, 0, nil, &size, unsafe.Pointer(&buf[0])) != 0 || int(size) > len(buf) {
		return 0
	}
	n, _ := bufferListChannels(buf[:size])
	return n
}

// aoDeviceIDs lists the AudioDeviceIDs of the system.
func aoDeviceIDs() []uint32 {
	addr := aoAddr(kAudioHardwarePropertyDevices, kAudioObjectPropertyScopeGlobal)
	var size uint32
	if aoGetPropertyDataSize(kAudioObjectSystemObject, addr, 0, nil, &size) != 0 || size < 4 {
		return nil
	}
	n := min(int(size/4), maxAudioDevices)
	ids := make([]uint32, n)
	size = uint32(4 * n)
	if aoGetPropertyData(kAudioObjectSystemObject, addr, 0, nil, &size, unsafe.Pointer(&ids[0])) != 0 {
		return nil
	}
	return ids[:min(int(size/4), n)]
}

func aoDefault(sel uint32) uint32 {
	v, _ := aoUint32(kAudioObjectSystemObject, sel, kAudioObjectPropertyScopeGlobal)
	return v
}

// aoFindDevice returns the device with this UID (0 if none).
func aoFindDevice(uid string) uint32 {
	for _, id := range aoDeviceIDs() {
		if aoString(id, kAudioDevicePropertyDeviceUID) == uid {
			return id
		}
	}
	return 0
}

// audioDevices lists one AudioInput entry per device with input channels
// and one AudioOutput entry per device with output channels.
func audioDevices() []ptypes.DeviceInfo {
	defIn := aoDefault(kAudioHardwarePropertyDefaultInputDevice)
	defOut := aoDefault(kAudioHardwarePropertyDefaultOutputDevice)
	var out []ptypes.DeviceInfo
	for _, id := range aoDeviceIDs() {
		uid := aoString(id, kAudioDevicePropertyDeviceUID)
		if uid == "" {
			continue
		}
		info := ptypes.DeviceInfo{
			ID:         idCoreAudio + uid,
			Label:      aoString(id, kAudioObjectPropertyName),
			GroupID:    aoString(id, kAudioDevicePropertyModelUID),
			SampleRate: int(min(max(aoFloat64(id, kAudioDevicePropertyNominalSampleRate, kAudioObjectPropertyScopeGlobal), 0), 1e6)),
		}
		if info.GroupID != "" {
			info.GroupID = idCoreAudio + info.GroupID
		}
		if ch := aoChannels(id, kAudioObjectPropertyScopeInput); ch > 0 {
			in := info
			in.Kind, in.Channels, in.Default = ptypes.AudioInput, ch, id == defIn
			out = append(out, in)
		}
		if ch := aoChannels(id, kAudioObjectPropertyScopeOutput); ch > 0 {
			o := info
			o.Kind, o.Channels, o.Default = ptypes.AudioOutput, ch, id == defOut
			out = append(out, o)
		}
	}
	return out
}

var audioListenOnce sync.Once

// installAudioListeners asks CoreAudio to report device-list and default
// device changes (once; they stay installed).
func installAudioListeners() {
	audioListenOnce.Do(func() {
		for _, s := range []uint32{kAudioHardwarePropertyDevices, kAudioHardwarePropertyDefaultInputDevice,
			kAudioHardwarePropertyDefaultOutputDevice} {
			aoAddPropertyListener(kAudioObjectSystemObject, aoAddr(s, kAudioObjectPropertyScopeGlobal), aoListenerCB, 0)
		}
	})
}

// aoListenerCallback is an AudioObjectPropertyListenerProc (CoreAudio's
// notification thread).
func aoListenerCallback(obj, n, addrs, client uintptr) uintptr {
	defer func() { recover() }()
	theCapture.signalChange()
	return 0
}

// ---------------------------------------------------------------- capture

// micStream is an open AudioQueue input (ptypes.AudioCapture).
type micStream struct {
	cfg       ptypes.AudioCaptureConfig
	uid       string // "" = default device
	ring      *captureRing
	id        uintptr
	bufFrames int
	bufCount  int
	done      chan struct{}

	closing atomic.Bool
	endOnce sync.Once
	opMu    sync.Mutex // guards q against teardown
	q       uintptr
}

var (
	mics    objRegistry[*micStream]
	micNext atomic.Uintptr

	// micIgnoreTCC lets tests run the queue machinery without consent
	// (the OS then records silence).
	micIgnoreTCC bool
)

// OpenAudioInput opens a microphone ("" = the default input device).
// Loopback capture is not available (it needs ScreenCaptureKit audio).
func (b *CaptureBackend) OpenAudioInput(c ptypes.AudioCaptureConfig) (ptypes.AudioCapture, error) {
	c, err := ptypes.NormalizeAudioCaptureConfig(c)
	if err != nil {
		return nil, err
	}
	if c.Loopback {
		return nil, errors.Join(ptypes.ErrNoCapture, errors.New("darwin capture: no loopback capture on macOS"))
	}
	if err := loadCapture(); err != nil {
		return nil, errors.Join(ptypes.ErrNoCapture, err)
	}
	// Without TCC consent the queue would deliver silence: refuse instead.
	if err := tccPreflight(ptypes.AudioInput); err != nil && !micIgnoreTCC {
		return nil, err
	}
	uid, dev := "", uint32(0)
	if c.DeviceID != "" {
		u, ok := nativeID(c.DeviceID, idCoreAudio)
		if !ok {
			return nil, ptypes.ErrDeviceNotFound
		}
		if dev = aoFindDevice(u); dev == 0 || aoChannels(dev, kAudioObjectPropertyScopeInput) == 0 {
			return nil, ptypes.ErrDeviceNotFound
		}
		uid = u
	} else if d := aoDefault(kAudioHardwarePropertyDefaultInputDevice); d == 0 || aoChannels(d, kAudioObjectPropertyScopeInput) == 0 {
		return nil, ptypes.ErrDeviceNotFound
	}
	installAudioListeners()
	b.startWatching()

	if c.Voice {
		s, err := openVPIO(c, uid, dev)
		if err == nil {
			return s, nil
		}
		vpioFallback(err)
	}

	s := &micStream{cfg: c, uid: uid, id: micNext.Add(1), done: make(chan struct{})}
	s.bufFrames, s.bufCount = micBuffers(c.SampleRate, c.Frames)
	s.ring = newCaptureRing(c.Channels, int(int64(c.SampleRate)*int64(ptypes.MaxAudioCaptureBuffer)/int64(time.Second)))
	mics.put(s.id, s)
	if err := s.open(); err != nil {
		s.end(err)
		<-s.done
		return nil, err
	}
	return s, nil
}

func (s *micStream) open() error {
	s.opMu.Lock()
	defer s.opMu.Unlock()
	f := floatFormat(s.cfg.SampleRate, s.cfg.Channels)
	var q uintptr
	if st := aqNewInput(unsafe.Pointer(&f), micInputCB, s.id, 0, 0, 0, unsafe.Pointer(&q)); st != 0 || q == 0 {
		return statusError("AudioQueueNewInput", st)
	}
	s.q = q
	if s.uid != "" {
		str := newNSString(s.uid)
		if str == 0 {
			return ptypes.ErrDeviceNotFound
		}
		st := aqSetProperty(q, kAudioQueuePropertyCurrentDevice, unsafe.Pointer(&str), uint32(unsafe.Sizeof(str)))
		release(str)
		if st != 0 {
			return statusError("AudioQueueSetProperty(CurrentDevice)", st)
		}
	}
	bytes := uint32(s.bufFrames * 4 * s.cfg.Channels)
	for i := 0; i < s.bufCount; i++ {
		var ref uintptr
		if st := aqAllocateBuffer(q, bytes, unsafe.Pointer(&ref)); st != 0 || ref == 0 {
			return statusError("AudioQueueAllocateBuffer", st)
		}
		if st := aqEnqueueBuffer(q, ref, 0, 0); st != 0 {
			return statusError("AudioQueueEnqueueBuffer", st)
		}
	}
	aqAddPropertyListener(q, kAudioQueuePropertyIsRunning, micListenerCB, s.id)
	if st := aqStart(q, 0); st != 0 {
		return statusError("AudioQueueStart", st)
	}
	return nil
}

// micInputCallback is the AudioQueueInputCallback (queue thread): copy,
// re-enqueue, return.
func micInputCallback(user, q, buf, start, nDesc, descs uintptr) {
	defer func() { recover() }()
	s, ok := mics.get(user)
	if !ok || buf == 0 || s.closing.Load() {
		return
	}
	ab := (*audioQueueBuffer)(audioPtr(buf))
	if ab.Data != 0 {
		n := int(min(ab.ByteSize, ab.Capacity) / 4)
		s.ring.write(unsafe.Slice((*float32)(audioPtr(ab.Data)), n), time.Now())
	}
	ab.ByteSize = 0
	if s.closing.Load() {
		return
	}
	if st := aqEnqueueBuffer(q, buf, 0, 0); st != 0 && st != aqeEnqueueInReset && !s.closing.Load() {
		s.end(errors.Join(ptypes.ErrDeviceLost, &captureStatusError{"AudioQueueEnqueueBuffer", st}))
	}
}

// micListenerCallback runs when kAudioQueueProperty_IsRunning changes.
// A queue that stopped without being asked to lost its device; confirm a
// little later, off the queue's thread.
func micListenerCallback(user, q, prop uintptr) {
	defer func() { recover() }()
	s, ok := mics.get(user)
	if !ok || uint32(prop) != kAudioQueuePropertyIsRunning || s.closing.Load() {
		return
	}
	time.AfterFunc(200*time.Millisecond, s.checkRunning)
}

func (s *micStream) checkRunning() {
	defer func() { recover() }()
	s.opMu.Lock()
	running := true
	if !s.closing.Load() && s.q != 0 {
		var v uint32
		size := uint32(4)
		running = aqGetProperty(s.q, kAudioQueuePropertyIsRunning, unsafe.Pointer(&v), unsafe.Pointer(&size)) == 0 && v != 0
	}
	s.opMu.Unlock()
	if !running {
		s.end(errors.Join(ptypes.ErrDeviceLost, errors.New("darwin capture: audio queue stopped (input device lost)")))
	}
}

// checkMicDevices ends streams whose device left the device list (watch
// goroutine).
func checkMicDevices() {
	wakeVPIO()
	for _, s := range mics.all() {
		if s.uid != "" && !s.closing.Load() && aoFindDevice(s.uid) == 0 {
			s.end(ptypes.ErrDeviceLost)
		}
	}
}

// end stops the stream with err (first caller wins); the queue is
// disposed on a goroutine, which closes Done. Never blocks.
func (s *micStream) end(err error) {
	s.endOnce.Do(func() {
		s.closing.Store(true)
		s.ring.close(err)
		go func() {
			defer close(s.done)
			defer func() { recover() }()
			s.opMu.Lock()
			if q := s.q; q != 0 {
				aqRemovePropertyListen(q, kAudioQueuePropertyIsRunning, micListenerCB, s.id)
				aqStop(q, true)
				aqDispose(q, true)
				s.q = 0
			}
			s.opMu.Unlock()
			mics.del(s.id)
		}()
	})
}

// Read fills p with interleaved float32 samples (blocks until enough
// were captured).
func (s *micStream) Read(p []float32) (int, error) { return s.ring.read(p) }

// Position returns the frames captured since the start and when the last
// buffer arrived.
func (s *micStream) Position() (int64, time.Time) { return s.ring.position() }

// Latency is the buffered audio plus one queue buffer.
func (s *micStream) Latency() time.Duration {
	frames := int64(s.ring.buffered() + s.bufFrames)
	return time.Duration(frames * int64(time.Second) / int64(s.cfg.SampleRate))
}

// Processing: the AudioQueue path does no echo cancellation, noise
// suppression or gain control.
func (s *micStream) Processing() ptypes.AudioProcessingFlags { return ptypes.AudioProcessingFlags{} }

func (s *micStream) Config() ptypes.AudioCaptureConfig { return s.cfg }
func (s *micStream) Done() <-chan struct{}             { return s.done }
func (s *micStream) Err() error                        { return s.ring.errValue() }

// Close stops the capture; Read returns ErrCaptureClosed. It returns at
// once; Done closes when the queue is disposed.
func (s *micStream) Close() error {
	s.end(ptypes.ErrCaptureClosed)
	return nil
}
