package sandbox

import (
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// ErrNoDevice reports that no GPU usable by the helper was found.
var ErrNoDevice = errors.New("gpu/sandbox: no usable GPU device")

// Devices is the GPU the helper is allowed to reach and the files its
// driver needs. Paths are absolute host paths.
type Devices struct {
	Vendor     string   // "nvidia" (proprietary driver) or "mesa"
	Driver     string   // kernel driver of the render node ("amdgpu", "i915", "nvidia", ...)
	RenderNode string   // DRM render node (never a primary card* node); "" when the driver has none
	VendorJSON string   // glvnd EGL vendor file the helper pins
	DevNodes   []string // character devices exposed read/write (render node, NVIDIA nodes)
	SysDirs    []string // sysfs directories exposed read-only
}

// mesaDrivers are the kernel DRM drivers whose render nodes Mesa drives,
// in order of preference when several GPUs are present.
var mesaDrivers = []string{"amdgpu", "i915", "xe", "radeon", "nouveau", "msm", "panfrost", "panthor", "asahi",
	"v3d", "etnaviv", "lima", "virtio_gpu", "vc4"}

// charDevCheck tells device nodes apart (a test hook: fake trees hold
// regular files).
var charDevCheck = isCharDev

func isCharDev(fi os.FileInfo) bool { return fi.Mode()&os.ModeCharDevice != 0 }

// maxRenderNodes bounds the directory scan.
const maxRenderNodes = 64

// Detect finds the GPU device under root ("" for the real system; tests
// pass a fake tree). It prefers NVIDIA's proprietary driver when its
// device nodes, kernel module and glvnd vendor file are all present, and
// otherwise the first render node of a Mesa-driven kernel driver.
func Detect(root string) (*Devices, error) {
	at := func(p string) string { return filepath.Join(root, p) }
	exists := func(p string) bool { _, err := os.Stat(at(p)); return err == nil }
	isDir := func(p string) bool { st, err := os.Stat(at(p)); return err == nil && st.IsDir() }
	vendorFile := func(name string) string {
		for _, d := range []string{"/usr/share/glvnd/egl_vendor.d", "/etc/glvnd/egl_vendor.d"} {
			if p := d + "/" + name; exists(p) {
				return p
			}
		}
		return ""
	}

	type node struct{ path, driver, pciDir string }
	var nodes []node
	names, _ := filepath.Glob(at("/dev/dri/renderD*"))
	sort.Strings(names)
	if len(names) > maxRenderNodes {
		names = names[:maxRenderNodes]
	}
	for _, n := range names {
		base := filepath.Base(n)
		if st, err := os.Stat(n); err != nil || !charDevCheck(st) {
			continue
		}
		dev := at("/sys/class/drm/" + base + "/device")
		drv, err := os.Readlink(dev + "/driver")
		if err != nil {
			continue
		}
		rel, ok := resolveSys(root, dev)
		if !ok {
			continue
		}
		nodes = append(nodes, node{"/dev/dri/" + base, filepath.Base(drv), rel})
	}

	d := &Devices{}
	addSys := func(p string) {
		if isDir(p) {
			d.SysDirs = append(d.SysDirs, p)
		}
	}
	if nv := vendorFile("10_nvidia.json"); nv != "" && exists("/dev/nvidiactl") && isDir("/sys/module/nvidia") {
		d.Vendor, d.Driver, d.VendorJSON = "nvidia", "nvidia", nv
		for _, n := range nodes {
			if n.driver == "nvidia" {
				d.RenderNode = n.path
				d.DevNodes = append(d.DevNodes, n.path)
				addSys(n.pciDir)
				break
			}
		}
		if d.RenderNode == "" {
			// No nvidia-drm render node: expose the PCI functions bound to
			// the nvidia driver.
			devs, _ := filepath.Glob(at("/sys/bus/pci/drivers/nvidia/0000:*"))
			for i, p := range devs {
				if i == 8 {
					break
				}
				if rel, ok := resolveSys(root, p); ok {
					addSys(rel)
				}
			}
		}
		nv, _ := filepath.Glob(at("/dev/nvidia*"))
		sort.Strings(nv)
		for _, p := range nv {
			b := filepath.Base(p)
			ok := b == "nvidiactl" || b == "nvidia-modeset" || b == "nvidia-uvm" || b == "nvidia-uvm-tools"
			if !ok && len(b) > 6 && strings.Trim(b[6:], "0123456789") == "" {
				ok = true // nvidia0, nvidia1, ...
			}
			if st, err := os.Stat(p); ok && err == nil && charDevCheck(st) {
				d.DevNodes = append(d.DevNodes, "/dev/"+b)
			}
		}
		for _, m := range []string{"nvidia", "nvidia_modeset", "nvidia_drm", "nvidia_uvm"} {
			addSys("/sys/module/" + m)
		}
	} else {
		mesa := vendorFile("50_mesa.json")
		if mesa == "" {
			return nil, ErrNoDevice
		}
		best := -1
		for _, want := range mesaDrivers {
			for i, n := range nodes {
				if n.driver == want {
					best = i
					break
				}
			}
			if best >= 0 {
				break
			}
		}
		if best < 0 {
			return nil, ErrNoDevice
		}
		n := nodes[best]
		d.Vendor, d.Driver, d.VendorJSON, d.RenderNode = "mesa", n.driver, mesa, n.path
		d.DevNodes = []string{n.path}
		addSys(n.pciDir)
		addSys("/sys/module/" + n.driver)
	}
	if len(d.DevNodes) == 0 {
		return nil, ErrNoDevice
	}
	addSys("/sys/dev/char")
	addSys("/sys/devices/system/cpu")
	return d, nil
}

// resolveSys resolves the sysfs symlink p (under root) to a host path
// below /sys/devices.
func resolveSys(root, p string) (string, bool) {
	real, err := filepath.EvalSymlinks(p)
	if err != nil {
		return "", false
	}
	if root != "" {
		r, err := filepath.EvalSymlinks(root)
		if err != nil || !strings.HasPrefix(real, r+"/") {
			return "", false
		}
		real = real[len(r):]
	}
	if !strings.HasPrefix(real, "/sys/devices/") {
		return "", false
	}
	return real, true
}

// DriverEnv returns the environment the stage-2 helper runs with: glvnd
// pinned to the detected vendor (never a silent fall-through to another
// vendor, such as Mesa's llvmpipe on an NVIDIA machine), no external EGL
// platforms (X11, Wayland, GBM: the helper uses the device platform only),
// and the drivers' persistent shader caches off (cross-site state).
func DriverEnv(d *Devices) []string {
	env := []string{
		"__EGL_EXTERNAL_PLATFORM_CONFIG_DIRS=/nonexistent",
		"__EGL_EXTERNAL_PLATFORM_CONFIG_FILENAMES=",
		"__GL_SHADER_DISK_CACHE=0",
		"__GL_THREADED_OPTIMIZATIONS=0",
		"MESA_SHADER_CACHE_DISABLE=true",
		"MESA_GLSL_CACHE_DISABLE=true",
		"EGL_LOG_LEVEL=fatal",
	}
	if d != nil && d.VendorJSON != "" {
		env = append(env, "__EGL_VENDOR_LIBRARY_FILENAMES="+d.VendorJSON)
	}
	return env
}
