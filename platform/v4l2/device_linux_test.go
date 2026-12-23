package v4l2

import (
	"os"
	"syscall"
	"testing"
	"time"
)

func TestVideoIndex(t *testing.T) {
	for name, want := range map[string]int{"video0": 0, "video12": 12, "video": -1, "video01": -1, "video-1": -1,
		"videox": -1, "video99999": -1, "vbi0": -1, "video9999": 9999} {
		if got := videoIndex(name); got != want {
			t.Errorf("videoIndex(%q) = %d, want %d", name, got, want)
		}
	}
}

// queryOnly wraps a real device and lets only the read-only enumeration
// ioctls through: no S_FMT, REQBUFS, mmap or STREAMON can reach the
// camera.
type queryOnly struct {
	device
	l   *layout
	t   *testing.T
	log map[uintptr]int
}

func (q *queryOnly) ioctl(req uintptr, arg []byte) error {
	r := q.l.req
	switch req {
	case r.querycap, r.enumFmt, r.enumFrameSizes, r.enumFrameIntervals, r.gFmt:
		q.log[req]++
		return q.device.ioctl(req, arg)
	}
	q.t.Errorf("refused ioctl %#x", req)
	return syscall.EPERM
}

func (q *queryOnly) mmap(int64, int) ([]byte, error) {
	q.t.Error("refused mmap")
	return nil, syscall.EPERM
}

// TestRealDevicesQuery enumerates the real cameras of this machine with
// query ioctls only (QUERYCAP, ENUM_FMT, ENUM_FRAMESIZES,
// ENUM_FRAMEINTERVALS, G_FMT): it never streams. Opt in with
// V4L2_QUERY_TEST=1.
func TestRealDevicesQuery(t *testing.T) {
	if os.Getenv("V4L2_QUERY_TEST") != "1" {
		t.Skip("set V4L2_QUERY_TEST=1 to query the real cameras (no streaming)")
	}
	base := sysEnv()
	if base == nil {
		t.Skip("no V4L2 layout for this architecture")
	}
	counts := map[uintptr]int{}
	e := &env{l: base.l, nodes: base.nodes, now: time.Now,
		open: func(p string) (device, error) {
			d, err := openReal(p)
			if err != nil {
				return nil, err
			}
			return &queryOnly{device: d, l: base.l, t: t, log: counts}, nil
		}}
	nodes, err := e.nodes()
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range nodes {
		t.Logf("node %s id=%s group=%s", n.path, n.id, n.group)
		d, err := e.open(n.path)
		if err != nil {
			t.Logf("  open: %v", err)
			continue
		}
		c, err := queryCap(d, e.l)
		if err != nil {
			t.Errorf("  QUERYCAP: %v", err)
			d.close()
			continue
		}
		t.Logf("  driver=%q card=%q bus=%q version=%#x caps=%#x device_caps=%#x usable=%v",
			c.Driver, c.Card, c.BusInfo, c.Version, c.Caps, c.DevCaps, c.usable())
		b := e.l.encodeFormat(bufTypeVideoCapture, pixFormat{})
		if err := d.ioctl(e.l.req.gFmt, b); err == nil {
			typ, p := e.l.decodeFormat(b)
			t.Logf("  G_FMT type=%d %dx%d fourcc=%q field=%d bytesperline=%d sizeimage=%d colorspace=%d",
				typ, p.Width, p.Height, fourccString(p.PixelFormat), p.Field, p.BytesPerLine, p.SizeImage, p.Colorspace)
			if c.usable() {
				if _, err := validateFormat(p); err != nil && fourccPix(p.PixelFormat) != 0 {
					t.Errorf("  current format refused: %v", err)
				}
			}
		} else {
			t.Logf("  G_FMT: %v", err)
		}
		for i := uint32(0); i < maxFmtDescs; i++ {
			fb := e.l.encodeFmtdesc(fmtdesc{Index: i, Type: bufTypeVideoCapture})
			if d.ioctl(e.l.req.enumFmt, fb) != nil {
				break
			}
			fd := e.l.decodeFmtdesc(fb)
			t.Logf("  ENUM_FMT %d: %q %q flags=%#x", fd.Index, fourccString(fd.PixelFormat), fd.Description, fd.Flags)
		}
		d.close()
	}
	devs, err := e.devices()
	if err != nil {
		t.Fatal(err)
	}
	for _, dv := range devs {
		t.Logf("device id=%s label=%q group=%s default=%v formats=%d", dv.ID, dv.Label, dv.GroupID, dv.Default, len(dv.Formats))
		for _, f := range dv.Formats {
			t.Logf("  %v", f)
		}
	}
	t.Logf("ioctl counts: %v", counts)
}

func fourccString(f uint32) string {
	return string([]byte{byte(f), byte(f >> 8), byte(f >> 16), byte(f >> 24)})
}

func TestNetlinkSocket(t *testing.T) {
	fd, err := netlinkSocket()
	if err != nil {
		t.Skipf("netlink uevent socket unavailable (Watch polls /dev): %v", err)
	}
	syscall.Close(fd)
	// The real Watch starts and stops its listener.
	cancel := Watch(func() {})
	cancel()
}
