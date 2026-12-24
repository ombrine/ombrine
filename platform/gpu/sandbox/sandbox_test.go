package sandbox

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// fakeTree builds a fake /dev + /sys + glvnd tree under a temp root.
func fakeTree(t *testing.T, nvidia bool, drivers ...string) string {
	root := t.TempDir()
	mk := func(p string) {
		if err := os.MkdirAll(filepath.Join(root, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	file := func(p string) {
		mk(filepath.Dir(p))
		if err := os.WriteFile(filepath.Join(root, p), []byte("{}"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	link := func(target, p string) {
		mk(filepath.Dir(p))
		if err := os.Symlink(target, filepath.Join(root, p)); err != nil {
			t.Fatal(err)
		}
	}
	file("/usr/share/glvnd/egl_vendor.d/50_mesa.json")
	mk("/dev/dri")
	mk("/sys/dev/char")
	mk("/sys/devices/system/cpu")
	for i, drv := range drivers {
		node := "renderD" + strconv.Itoa(128+i)
		pci := "/sys/devices/pci0000:00/0000:00:0" + strconv.Itoa(i) + ".0"
		mk(pci + "/drm/" + node)
		mk("/sys/bus/pci/drivers/" + drv)
		mk("/sys/module/" + drv)
		link("../../../bus/pci/drivers/"+drv, pci+"/driver")
		link("../../.."+pci+"/drm/"+node, "/sys/class/drm/"+node)
		link("../..", pci+"/drm/"+node+"/device")
		// a character device cannot be created without privileges: use
		// a regular file and accept it through the test hook below.
		file("/dev/dri/" + node)
		file("/dev/dri/card" + strconv.Itoa(i))
	}
	if nvidia {
		file("/usr/share/glvnd/egl_vendor.d/10_nvidia.json")
		file("/dev/nvidiactl")
		file("/dev/nvidia0")
		file("/dev/nvidia-uvm")
		file("/dev/nvidia-caps/nvidia-cap1")
		mk("/sys/module/nvidia")
	}
	return root
}

func TestDetect(t *testing.T) {
	charDevCheck = func(os.FileInfo) bool { return true }
	defer func() { charDevCheck = isCharDev }()

	d, err := Detect(fakeTree(t, false, "simpledrm", "i915", "amdgpu"))
	if err != nil {
		t.Fatal(err)
	}
	if d.Vendor != "mesa" || d.Driver != "amdgpu" || d.RenderNode != "/dev/dri/renderD130" {
		t.Errorf("mesa pick: %+v", d)
	}
	if len(d.DevNodes) != 1 || d.DevNodes[0] != "/dev/dri/renderD130" {
		t.Errorf("mesa dev nodes: %v", d.DevNodes)
	}
	wantSys := []string{"/sys/devices/pci0000:00/0000:00:02.0", "/sys/module/amdgpu", "/sys/dev/char", "/sys/devices/system/cpu"}
	if strings.Join(d.SysDirs, ",") != strings.Join(wantSys, ",") {
		t.Errorf("mesa sys dirs: %v", d.SysDirs)
	}
	if d.VendorJSON != "/usr/share/glvnd/egl_vendor.d/50_mesa.json" {
		t.Errorf("vendor json %q", d.VendorJSON)
	}

	d, err = Detect(fakeTree(t, true, "nvidia"))
	if err != nil {
		t.Fatal(err)
	}
	if d.Vendor != "nvidia" || d.RenderNode != "/dev/dri/renderD128" ||
		d.VendorJSON != "/usr/share/glvnd/egl_vendor.d/10_nvidia.json" {
		t.Errorf("nvidia pick: %+v", d)
	}
	nodes := strings.Join(d.DevNodes, ",")
	if nodes != "/dev/dri/renderD128,/dev/nvidia-uvm,/dev/nvidia0,/dev/nvidiactl" {
		t.Errorf("nvidia dev nodes: %s", nodes)
	}
	for _, n := range d.DevNodes {
		if strings.Contains(n, "card") || strings.Contains(n, "caps") {
			t.Errorf("exposed %s", n)
		}
	}

	if _, err := Detect(fakeTree(t, false, "vgem")); err != ErrNoDevice {
		t.Errorf("vgem only: %v", err)
	}
	if _, err := Detect(t.TempDir()); err != ErrNoDevice {
		t.Errorf("empty tree: %v", err)
	}
	env := strings.Join(DriverEnv(d), " ")
	for _, w := range []string{"__EGL_VENDOR_LIBRARY_FILENAMES=/usr/share/glvnd/egl_vendor.d/10_nvidia.json",
		"__EGL_EXTERNAL_PLATFORM_CONFIG_DIRS=/nonexistent", "__GL_SHADER_DISK_CACHE=0", "MESA_SHADER_CACHE_DISABLE=true"} {
		if !strings.Contains(env, w) {
			t.Errorf("driver env lacks %s", w)
		}
	}
}

func TestPolicy(t *testing.T) {
	d := &Devices{Vendor: "mesa", RenderNode: "/dev/dri/renderD128", VendorJSON: "/usr/share/glvnd/egl_vendor.d/50_mesa.json",
		DevNodes: []string{"/dev/dri/renderD128"}, SysDirs: []string{"/sys/dev/char"}}
	p := Policy(d)
	if len(p.DevNodes) != 1 || p.DevNodes[0] != "/dev/dri/renderD128" || len(p.ListDirs) != 1 || p.ListDirs[0] != "/dev/dri" {
		t.Errorf("devices %v, list %v", p.DevNodes, p.ListDirs)
	}
	env := strings.Join(p.Env, " ")
	for _, w := range []string{"BROWSER_GPU_DEVICE=/dev/dri/renderD128", "__EGL_VENDOR_LIBRARY_FILENAMES=" + d.VendorJSON,
		"MESA_SHADER_CACHE_DISABLE=true", "__GL_SHADER_DISK_CACHE=0"} {
		if !strings.Contains(env, w) {
			t.Errorf("env lacks %s: %s", w, env)
		}
	}
	for _, n := range append(append([]string{}, p.DevNodes...), p.ReadOnly...) {
		if strings.HasPrefix(n, "/dev/dri/card") || n == "/dev" || n == "/dev/dri" {
			t.Errorf("policy exposes %s", n)
		}
	}
	if q := Policy(nil); len(q.DevNodes) != 0 || len(q.ListDirs) != 0 || len(q.SysDirs) != 0 {
		t.Errorf("policy without a device: %+v", q)
	}
}
