//go:build linux && !android && (amd64 || arm64) && !novaapi && !nogpu

package mediahelper

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// fakeTree builds a sysfs/dev tree: an AMD render node and its KMS node,
// a USB camera (video0, video1) and a SoC memory-to-memory codec (video2).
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
	for _, d := range []string{gpu, cam, soc, "/sys/dev/char", "/sys/bus/pci/drivers/amdgpu"} {
		mk(d)
	}
	file("/dev/dri/renderD128")
	file("/dev/dri/card0")
	for _, v := range []string{"video0", "video1", "video2", "videox"} {
		file("/dev/" + v)
	}
	link(gpu, "/sys/class/drm/renderD128/device")
	link(gpu, "/sys/class/drm/card0/device")
	link("/sys/bus/pci/drivers/amdgpu", gpu+"/driver")
	link(cam, "/sys/class/video4linux/video0/device")
	link(cam, "/sys/class/video4linux/video1/device")
	link(soc, "/sys/class/video4linux/video2/device")
	file("/etc/libva.conf")
	return root
}

func TestDetectDevices(t *testing.T) {
	root := fakeTree(t)
	v := videoNodes(root)
	if !slices.Equal(v, []string{"/dev/video2"}) {
		t.Fatalf("videoNodes = %v, want only the SoC codec (cameras excluded)", v)
	}
	d := detect(root, func() []string { return v })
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
	d = detect(root, func() []string { return []string{"/dev/video2/../sda", "/dev/sda", "/dev/video.3"} })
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
