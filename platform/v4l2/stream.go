package v4l2

import (
	"math"
	"sync"
	"syscall"
	"time"

	"browser/platform/internal/ptypes"
)

// maxDQErrors bounds consecutive failed dequeues (EAGAIN after a ready
// poll, error buffers) before the device is considered lost.
const maxDQErrors = 64

// stream is an open camera: buffers mapped, streaming from Start.
type stream struct {
	e    *env
	d    device
	l    *layout
	dec  *frameDecoder
	bufs [][]byte

	mu        sync.Mutex
	started   bool
	closed    bool
	streaming bool
	err       error
	done      chan struct{}
}

func (e *env) findNode(id string) (node, error) {
	if id == "" {
		devs, err := e.devices()
		if err != nil {
			return node{}, err
		}
		if len(devs) == 0 {
			return node{}, ptypes.ErrDeviceNotFound
		}
		id = devs[0].ID
	}
	nodes, err := e.nodes()
	if err != nil {
		return node{}, err
	}
	for _, n := range nodes {
		if n.id == id || "v4l2:"+n.path == id {
			return n, nil
		}
	}
	return node{}, ptypes.ErrDeviceNotFound
}

func (e *env) openCapture(id string, want ptypes.VideoFormat) (vc ptypes.VideoCapture, err error) {
	n, err := e.findNode(id)
	if err != nil {
		return nil, err
	}
	e.waitReleased(n.path)
	d, err := e.open(n.path)
	if err != nil {
		return nil, mapOpenErr(err)
	}
	s := &stream{e: e, d: d, l: e.l, done: make(chan struct{})}
	e.setLive(n.path, s)
	defer func() {
		if err != nil {
			s.release()
			s.end(err)
			close(s.done)
		}
	}()
	c, err := queryCap(d, e.l)
	if err != nil {
		return nil, mapOpenErr(err)
	}
	if !c.usable() {
		return nil, ptypes.ErrDeviceNotFound
	}
	modes := enumModes(d, e.l)
	formats := make([]ptypes.VideoFormat, len(modes))
	for i, m := range modes {
		formats[i] = m.f
	}
	best, ok := ptypes.BestVideoFormat(formats, want)
	if !ok {
		return nil, ptypes.ErrCaptureFormat
	}
	var fcc uint32
	for _, m := range modes {
		if m.f == best {
			fcc = m.fourcc
			break
		}
	}
	ff, err := s.setFormat(best, fcc)
	if err != nil {
		return nil, err
	}
	fps := s.setRate(best.FPS)
	s.dec = newFrameDecoder(ff, fps)
	if err := s.mapBuffers(ff); err != nil {
		return nil, err
	}
	return s, nil
}

// waitReleased waits (bounded) until a stream on path that was closed
// but whose goroutine has not yet unmapped its buffers is gone, so that
// a quick close-and-reopen at another format does not fail with EBUSY.
// A stream still in use is not waited for (the driver says busy).
func (e *env) waitReleased(path string) {
	e.liveMu.Lock()
	prev := e.live[path]
	e.liveMu.Unlock()
	if prev == nil || !prev.isClosed() {
		return
	}
	t := time.NewTimer(releaseWait)
	defer t.Stop()
	select {
	case <-prev.done:
	case <-t.C:
	}
}

func (e *env) setLive(path string, s *stream) {
	e.liveMu.Lock()
	defer e.liveMu.Unlock()
	if e.live == nil {
		e.live = map[string]*stream{}
	}
	e.live[path] = s
}

func (s *stream) setFormat(f ptypes.VideoFormat, fcc uint32) (frameFormat, error) {
	l := s.l
	b := l.encodeFormat(bufTypeVideoCapture, pixFormat{Width: uint32(f.Width), Height: uint32(f.Height),
		PixelFormat: fcc, Field: fieldAny})
	if err := s.d.ioctl(l.req.sFmt, b); err != nil {
		return frameFormat{}, mapOpenErr(err)
	}
	_, p := l.decodeFormat(b)
	return validateFormat(p)
}

// setRate asks for fps (best effort) and returns the rate in effect.
func (s *stream) setRate(fps float64) float64 {
	l := s.l
	if fps > 0 && fps <= ptypes.MaxVideoFPS {
		b := l.encodeStreamParm(streamParm{Type: bufTypeVideoCapture, Num: 1000, Den: uint32(math.Round(fps * 1000))})
		if s.d.ioctl(l.req.sParm, b) == nil {
			if p := l.decodeStreamParm(b); p.Capability&capTimePerFrame != 0 {
				if r := fpsOf(p.Num, p.Den); r > 0 {
					return r
				}
			}
		}
	}
	b := l.encodeStreamParm(streamParm{Type: bufTypeVideoCapture})
	if s.d.ioctl(l.req.gParm, b) == nil {
		if p := l.decodeStreamParm(b); p.Capability&capTimePerFrame != 0 {
			if r := fpsOf(p.Num, p.Den); r > 0 {
				return r
			}
		}
	}
	return fps
}

func (s *stream) mapBuffers(ff frameFormat) error {
	l := s.l
	b := l.encodeReqbufs(requestBuffers{Count: numBuffers, Type: bufTypeVideoCapture, Memory: memoryMMAP})
	if err := s.d.ioctl(l.req.reqbufs, b); err != nil {
		return mapOpenErr(err)
	}
	n := l.decodeReqbufs(b).Count
	if n == 0 || n > maxBuffers {
		return ptypes.ErrCaptureFormat
	}
	for i := uint32(0); i < n; i++ {
		qb := l.encodeBuffer(buffer{Index: i, Type: bufTypeVideoCapture, Memory: memoryMMAP})
		if err := s.d.ioctl(l.req.querybuf, qb); err != nil {
			return mapOpenErr(err)
		}
		bi := l.decodeBuffer(qb)
		if bi.Length == 0 || bi.Length > maxBufferLen || int(bi.Length) < ff.need {
			return ptypes.ErrCaptureFormat
		}
		m, err := s.d.mmap(int64(bi.Offset), int(bi.Length))
		if err != nil {
			return mapOpenErr(err)
		}
		if len(m) != int(bi.Length) {
			s.d.munmap(m)
			return ptypes.ErrCaptureFormat
		}
		s.bufs = append(s.bufs, m)
	}
	return nil
}

func (s *stream) qbuf(i int) error {
	b := s.l.encodeBuffer(buffer{Index: uint32(i), Type: bufTypeVideoCapture, Memory: memoryMMAP})
	return s.d.ioctl(s.l.req.qbuf, b)
}

// streamOn queues every buffer and starts streaming.
func (s *stream) streamOn() error {
	for i := range s.bufs {
		if err := s.qbuf(i); err != nil {
			return err
		}
	}
	if err := s.d.ioctl(s.l.req.streamon, s.l.intArg(bufTypeVideoCapture)); err != nil {
		return err
	}
	s.streaming = true
	return nil
}

func (s *stream) streamOff() error {
	s.streaming = false
	return s.d.ioctl(s.l.req.streamoff, s.l.intArg(bufTypeVideoCapture))
}

// release stops streaming, unmaps the buffers and closes the node. It
// runs on the capture goroutine after the last deliver returned, or on
// Close/Open failure when the goroutine never started.
func (s *stream) release() {
	if s.streaming {
		s.streamOff()
	}
	for _, b := range s.bufs {
		s.d.munmap(b)
	}
	s.bufs = nil
	s.d.close()
}

func (s *stream) Format() ptypes.VideoFormat { return s.dec.out }
func (s *stream) Done() <-chan struct{}      { return s.done }

func (s *stream) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

func (s *stream) Start(deliver func(*ptypes.RawFrame)) error {
	if deliver == nil {
		return ptypes.ErrCaptureFormat
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		if s.err != nil {
			return s.err
		}
		return ptypes.ErrCaptureClosed
	}
	if s.started {
		return ptypes.ErrCaptureStarted
	}
	if err := s.streamOn(); err != nil {
		return mapOpenErr(err)
	}
	s.started = true
	go s.run(deliver)
	return nil
}

// end marks the capture finished with err (the first reason wins) and
// reports whether the capture goroutine is running.
func (s *stream) end(err error) (running bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.closed {
		s.closed = true
		s.err = err
	}
	return s.started
}

// Close implements VideoCapture: it returns at once; the capture
// goroutine (if any) wakes, releases the device after the running
// deliver returned and closes Done.
func (s *stream) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.err = ptypes.ErrCaptureClosed
	started := s.started
	s.mu.Unlock()
	if started {
		s.d.wake()
		return nil
	}
	s.release()
	close(s.done)
	return nil
}

func (s *stream) isClosed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.closed
}

func (s *stream) run(deliver func(*ptypes.RawFrame)) {
	var err error
	defer func() {
		if r := recover(); r != nil {
			err = ptypes.ErrDeviceLost
		}
		if err != nil {
			s.end(err)
		}
		s.release()
		close(s.done)
	}()
	err = s.loop(deliver)
}

// loop dequeues, decodes and delivers frames until Close (nil) or a
// failure (the error).
func (s *stream) loop(deliver func(*ptypes.RawFrame)) error {
	l := s.l
	restarts, dqErrs := 0, 0
	for {
		if s.isClosed() {
			return nil
		}
		r, err := s.d.wait(s.e.pollTimeout)
		if err != nil {
			if errnoOf(err) == syscall.EINTR {
				continue
			}
			return mapStreamErr(err)
		}
		switch r {
		case waitWoken:
			continue
		case waitTimeout:
			// Stalled: restart streaming a bounded number of times.
			if restarts >= s.e.maxRestarts {
				return ptypes.ErrDeviceLost
			}
			restarts++
			if s.isClosed() {
				return nil
			}
			if err := s.streamOff(); err != nil {
				return mapStreamErr(err)
			}
			if err := s.streamOn(); err != nil {
				return mapStreamErr(err)
			}
			continue
		}
		b := l.encodeBuffer(buffer{Type: bufTypeVideoCapture, Memory: memoryMMAP})
		if err := s.d.ioctl(l.req.dqbuf, b); err != nil {
			if en := errnoOf(err); en == syscall.EAGAIN || en == syscall.EINTR {
				if dqErrs++; dqErrs > maxDQErrors {
					return ptypes.ErrDeviceLost
				}
				continue
			}
			return mapStreamErr(err)
		}
		bi := l.decodeBuffer(b)
		if uint64(bi.Index) >= uint64(len(s.bufs)) {
			return ptypes.ErrDeviceLost // a driver returning foreign buffers is broken
		}
		restarts = 0
		idx := int(bi.Index)
		if bi.Flags&bufFlagError != 0 {
			if dqErrs++; dqErrs > maxDQErrors {
				return ptypes.ErrDeviceLost
			}
		} else if fr, ferr := s.dec.decode(s.bufs[idx], bi.BytesUsed); ferr == nil {
			dqErrs = 0
			fr.Captured = s.captureTime(bi)
			s.mu.Lock()
			closed := s.closed
			s.mu.Unlock()
			if closed {
				return nil
			}
			deliver(fr)
		}
		if err := s.qbuf(idx); err != nil {
			return mapStreamErr(err)
		}
	}
}

// captureTime converts a monotonic buffer timestamp to wall time,
// clamped to the last second (now when the driver gives no monotonic
// stamp).
func (s *stream) captureTime(b buffer) time.Time {
	now := s.e.now()
	if b.Flags&bufFlagTimestampMask != bufFlagTimestampMono || b.Sec < 0 || b.Usec < 0 || b.Usec >= 1e6 ||
		b.Sec > math.MaxInt64/int64(time.Second)-1 {
		return now
	}
	ts := time.Duration(b.Sec)*time.Second + time.Duration(b.Usec)*time.Microsecond
	age := s.d.monotonic() - ts
	if age < 0 {
		age = 0
	}
	if age > time.Second {
		age = time.Second
	}
	return now.Add(-age)
}
