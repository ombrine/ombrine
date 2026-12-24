//go:build linux && !android && (amd64 || arm64) && !nogpu

package mediahelper

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"unsafe"
)

// fakeTree builds a sysfs/dev tree: an AMD render node and its KMS node,
// a USB camera (video0, video1), a SoC memory-to-memory codec (video2)
// and a SoC camera interface (video3, a non-USB capture node).
func fakeTree(t *testing.T) string {
	root := t.TempDir()
	mk := func(p string) {
		if err := os.MkdirAll(filepath.Join(root, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := func(p string) {
		mk(filepath.Dir(p))
		if err := os.WriteFile(filepath.Join(root, p), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, p string) {
		mk(filepath.Dir(p))
		if err := os.Symlink(filepath.Join(root, target), filepath.Join(root, p)); err != nil {
			t.Fatal(err)
		}
	}
	gpu := "/sys/devices/pci0000:00/0000:00:08.1/0000:03:00.0"
	cam := "/sys/devices/pci0000:00/0000:00:14.0/usb1/1-2/1-2:1.0"
	soc := "/sys/devices/platform/soc/fdea0000.video-codec"
	csi := "/sys/devices/platform/soc/fe801000.csi"
	for _, d := range []string{gpu, cam, soc, csi, "/sys/dev/char", "/sys/bus/pci/drivers/amdgpu"} {
		mk(d)
	}
	file("/dev/dri/renderD128")
	file("/dev/dri/card0")
	for _, v := range []string{"video0", "video1", "video2", "video3", "videox"} {
		file("/dev/" + v)
	}
	link(gpu, "/sys/class/drm/renderD128/device")
	link(gpu, "/sys/class/drm/card0/device")
	link("/sys/bus/pci/drivers/amdgpu", gpu+"/driver")
	link(cam, "/sys/class/video4linux/video0/device")
	link(cam, "/sys/class/video4linux/video1/device")
	link(soc, "/sys/class/video4linux/video2/device")
	link(csi, "/sys/class/video4linux/video3/device")
	file("/etc/libva.conf")
	return root
}

func TestDetectDevices(t *testing.T) {
	root := fakeTree(t)
	// what VIDIOC_QUERYCAP answers for each node
	m2m := map[string]bool{"video2": true}
	var asked []string
	isCodec := func(node string) bool {
		asked = append(asked, filepath.Base(node))
		return m2m[filepath.Base(node)]
	}
	v := videoNodes(root, isCodec)
	if !slices.Equal(v, []string{"/dev/video2"}) {
		t.Fatalf("videoNodes = %v, want only the SoC codec (cameras and capture nodes excluded)", v)
	}
	if !slices.Equal(asked, []string{"video2", "video3"}) {
		t.Fatalf("queried %v, want the non-USB nodes only (USB cameras are never opened)", asked)
	}
	if v := videoNodes(root, nil); len(v) != 0 {
		t.Fatalf("videoNodes without a classifier admitted %v", v)
	}
	if d := detect(root, false, func() []string { return v }); len(d.Render) != 0 || len(d.Extra) != 0 ||
		!slices.Equal(d.devNodes(), []string{"/dev/video2"}) {
		t.Fatalf("without VA-API: device nodes %v (no render node)", d.devNodes())
	}
	d := detect(root, true, func() []string { return v })
	if !slices.Equal(d.Render, []string{"/dev/dri/renderD128"}) || !slices.Equal(d.Drivers, []string{"amdgpu"}) {
		t.Fatalf("render %v drivers %v", d.Render, d.Drivers)
	}
	if !slices.Equal(d.devNodes(), []string{"/dev/dri/renderD128", "/dev/video2"}) {
		t.Fatalf("device nodes %v (no KMS node, no camera)", d.devNodes())
	}
	want := []string{"/sys/class/drm", "/sys/class/video4linux", "/sys/dev/char",
		"/sys/devices/pci0000:00/0000:00:08.1/0000:03:00.0", "/sys/devices/platform/soc/fdea0000.video-codec"}
	if !slices.Equal(d.SysDirs, want) {
		t.Fatalf("sys dirs %v\nwant %v", d.SysDirs, want)
	}
	if ro := readOnly(root); !slices.Equal(ro, []string{"/etc/libva.conf"}) {
		t.Fatalf("read-only %v", ro)
	}
	// Hostile lister output is filtered.
	d = detect(root, true, func() []string { return []string{"/dev/video2/../sda", "/dev/sda", "/dev/video.3"} })
	if len(d.Video) != 0 {
		t.Fatalf("accepted %v", d.Video)
	}
}

func TestParseArg(t *testing.T) {
	if fake, err := parseArg("", false); err != nil || fake {
		t.Fatal("empty arg")
	}
	if _, err := parseArg("fake", false); err == nil {
		t.Fatal("fake accepted outside test mode")
	}
	if _, err := parseArg("/etc/passwd", true); err == nil {
		t.Fatal("bad arg accepted")
	}
}

// QUERYCAP classification: the node's device_caps decide when present (a
// device whose capture node and codec node share capabilities), else the
// device's capabilities.
func TestIsM2M(t *testing.T) {
	const capture, output, streaming = 0x1, 0x2, 0x04000000
	for _, c := range []struct {
		caps, dev uint32
		want      bool
	}{
		{v4l2CapVideoM2M | streaming, 0, true},
		{v4l2CapVideoM2MMplane | streaming, 0, true},
		{capture | streaming, 0, false},
		{output, 0, false},
		{v4l2CapDeviceCaps | v4l2CapVideoM2M | capture, capture | streaming, false},
		{v4l2CapDeviceCaps | capture, v4l2CapVideoM2MMplane | streaming, true},
		{v4l2CapDeviceCaps | v4l2CapVideoM2M, 0, false},
	} {
		if got := isM2M(v4l2Capability{Capabilities: c.caps, DeviceCaps: c.dev}); got != c.want {
			t.Errorf("caps %#x device caps %#x: %v, want %v", c.caps, c.dev, got, c.want)
		}
	}
	if got := unsafe.Sizeof(v4l2Capability{}); got != 104 {
		t.Errorf("struct v4l2_capability is %d bytes, want 104", got)
	}
	// a node that is not a character device, or does not exist, is no codec
	if queryCodec("/dev/null") || queryCodec(filepath.Join(t.TempDir(), "video0")) {
		t.Error("queryCodec accepted a non-V4L2 node")
	}
}
