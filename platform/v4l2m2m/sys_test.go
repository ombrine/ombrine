//go:build linux && !android && (amd64 || arm64 || arm || 386 || riscv64 || loong64)

package v4l2m2m

import (
	"errors"
	"os"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

func TestWatchdog(t *testing.T) {
	release := make(chan struct{})
	d := &sysDev{fd: -1, timeout: 30 * time.Millisecond, rawIoctl: func(fd int, req, arg uintptr) syscall.Errno {
		<-release
		return 0
	}}
	var c v4l2Capability
	start := time.Now()
	if err := d.ioctl(vidiocQuerycap, unsafe.Pointer(&c)); !errors.Is(err, ErrTimeout) {
		t.Fatalf("stuck ioctl: %v", err)
	}
	if time.Since(start) > time.Second {
		t.Fatal("watchdog too slow")
	}
	if err := d.ioctl(vidiocQuerycap, unsafe.Pointer(&c)); !errors.Is(err, ErrTimeout) {
		t.Fatalf("dead handle: %v", err)
	}
	if _, err := d.poll(pollIn, time.Second); !errors.Is(err, ErrTimeout) {
		t.Fatalf("poll on dead handle: %v", err)
	}
	if _, err := d.mmap(0, 4096); !errors.Is(err, ErrTimeout) {
		t.Fatalf("mmap on dead handle: %v", err)
	}
	_ = d.close() // must not close fd -1 (or anything) on a dead handle
	close(release)

	ok := &sysDev{fd: -1, timeout: time.Second, rawIoctl: func(fd int, req, arg uintptr) syscall.Errno {
		if req != vidiocQuerycap {
			return syscall.ENOTTY
		}
		if arg != uintptr(unsafe.Pointer(&c)) {
			return syscall.EFAULT
		}
		c.Version = 42 // the "kernel" writes the caller's struct
		return 0
	}}
	if err := ok.ioctl(vidiocQuerycap, unsafe.Pointer(&c)); err != nil || c.Version != 42 {
		t.Fatalf("ioctl: %v %d", err, c.Version)
	}
	if err := ok.ioctl(vidiocGFmt, unsafe.Pointer(&c)); err != syscall.ENOTTY {
		t.Fatalf("errno passthrough: %v", err)
	}
}

func TestOpenSysRejectsNonV4L2(t *testing.T) {
	for _, p := range []string{"/dev/null", "/proc/self/status", "/nonexistent/video0"} {
		if d, err := openSys(p, time.Second); err == nil {
			d.close()
			t.Errorf("%s opened as a V4L2 device", p)
		}
	}
	if d, err := openDecoder(sysBackend, "/dev/null", "h264", DecoderOptions{}); err == nil || !errors.Is(err, ErrNoDevice) {
		if d != nil {
			d.Close()
		}
		t.Errorf("/dev/null decoder: %v", err)
	}
}

// TestProbeReal runs Probe on this machine. Lab hosts have no codec
// devices (at most a USB webcam, which must be skipped); on an ARM board
// with a codec the result is logged. V4L2M2M_EXPECT=none makes "found a
// device" a failure.
func TestProbeReal(t *testing.T) {
	nodes := listVideoNodes()
	for _, p := range nodes {
		d, err := openSys(p, time.Second)
		if err != nil {
			t.Logf("%s: %v", p, err)
			continue
		}
		ci, m2m, err := queryCaps(d)
		t.Logf("%s: driver=%q card=%q m2m=%v mplane=%v err=%v", p, ci.driver, ci.card, m2m, ci.mplane, err)
		d.close()
	}
	start := time.Now()
	devs := Probe()
	t.Logf("Probe() = %+v (%d nodes scanned in %v)", devs, len(nodes), time.Since(start))
	if devs == nil {
		t.Fatal("Probe returned nil")
	}
	if os.Getenv("V4L2M2M_EXPECT") == "none" && len(devs) > 0 {
		t.Fatalf("expected no codec devices, got %+v", devs)
	}
	for _, d := range devs {
		if len(d.Decode)+len(d.Encode) == 0 {
			t.Errorf("device without codecs: %+v", d)
		}
	}
}

// TestRealCaptureQueue streams a few frames from a real (non-m2m) capture
// device through this package's queue code: it checks struct v4l2_format,
// v4l2_requestbuffers, v4l2_buffer (incl. the 32-bit time ABI under
// GOARCH=386), mmap and ppoll against the running kernel. Opt-in
// (V4L2M2M_WEBCAM=1): it turns a camera on.
func TestRealCaptureQueue(t *testing.T) {
	if os.Getenv("V4L2M2M_WEBCAM") != "1" {
		t.Skip("set V4L2M2M_WEBCAM=1 to stream from a local camera")
	}
	for _, p := range listVideoNodes() {
		d, err := openSys(p, 2*time.Second)
		if err != nil {
			continue
		}
		var c v4l2Capability
		if d.ioctl(vidiocQuerycap, unsafe.Pointer(&c)) != nil {
			d.close()
			continue
		}
		caps := c.Capabilities
		if caps&capDeviceCaps != 0 {
			caps = c.DeviceCaps
		}
		if caps&capVideoCapture == 0 || caps&capStreaming == 0 {
			d.close()
			continue
		}
		fm := v4l2Format{Type: bufTypeVideoCapture}
		if err := d.ioctl(vidiocGFmt, unsafe.Pointer(&fm)); err != nil {
			t.Fatalf("%s: G_FMT: %v", p, err)
		}
		px := fm.pix()
		t.Logf("%s: %dx%d %s bytesperline %d sizeimage %d", p, px.Width, px.Height, fourccString(px.Pixelformat), px.Bytesperline, px.Sizeimage)
		q := queue{dev: d, typ: bufTypeVideoCapture, name: "CAPTURE"}
		if err := q.alloc(3, 0); err != nil {
			d.close()
			t.Skipf("%s: %v (camera busy?)", p, err)
		}
		for _, b := range q.bufs {
			if len(b.planes[0]) < int(px.Sizeimage) {
				t.Errorf("buffer %d bytes < sizeimage %d", len(b.planes[0]), px.Sizeimage)
			}
		}
		for i := range q.bufs {
			if err := q.qbuf(i, nil, v4l2Timeval{}, 0); err != nil {
				t.Fatal(err)
			}
		}
		if err := q.streamOn(); err != nil {
			t.Fatal(err)
		}
		got := 0
		deadline := time.Now().Add(5 * time.Second)
		var lastTS v4l2Timeval
		for got < 4 {
			if _, err := waitDev(d, pollIn, deadline); err != nil {
				t.Fatalf("%s: waiting for a frame: %v", p, err)
			}
			b, err := q.dqbuf()
			if err == errAgain {
				continue
			}
			if err != nil {
				t.Fatalf("%s: DQBUF: %v", p, err)
			}
			if len(b.data[0]) == 0 && b.flags&bufFlagError == 0 {
				t.Errorf("empty frame, flags %#x", b.flags)
			}
			if b.ts.Sec <= 0 || b.ts.Usec < 0 || b.ts.Usec >= 1000000 || (got > 0 && b.ts.Sec*1000000+b.ts.Usec <= lastTS.Sec*1000000+lastTS.Usec) {
				t.Errorf("implausible timestamp %+v after %+v", b.ts, lastTS)
			}
			lastTS = b.ts
			t.Logf("frame %d: index %d, %d bytes, flags %#x, ts %d.%06d", got, b.idx, len(b.data[0]), b.flags, b.ts.Sec, b.ts.Usec)
			got++
			if err := q.qbuf(b.idx, nil, v4l2Timeval{}, 0); err != nil {
				t.Fatal(err)
			}
		}
		if err := q.streamOff(); err != nil {
			t.Fatal(err)
		}
		q.release()
		d.close()
		return
	}
	t.Skip("no capture device")
}
