//go:build linux && !android

package mediahelper

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// devices is what the media helper may reach: the DRM render nodes VA-API
// drives, the V4L2 memory-to-memory codec nodes, and the sysfs
// directories libdrm and the drivers read to identify them. Paths are
// absolute host paths.
type devices struct {
	Render  []string // /dev/dri/renderD* (never card*)
	Video   []string // /dev/videoN memory-to-memory codec nodes
	Extra   []string // other driver nodes (NVIDIA: nvidiactl, nvidia0 for nvidia-vaapi-driver)
	SysDirs []string
	Drivers []string // kernel drivers of the render nodes
}

func (d *devices) empty() bool { return len(d.Render) == 0 && len(d.Video) == 0 }

// devNodes lists every device node the sandbox exposes read/write.
func (d *devices) devNodes() []string {
	out := append(append(append([]string(nil), d.Render...), d.Video...), d.Extra...)
	sort.Strings(out)
	return out
}

const maxNodes = 16

// detect finds the devices under root ("" = the real system; tests pass a
// fake tree). vaapi: include the DRM render nodes (builds with VA-API).
// listM2M lists the V4L2 memory-to-memory codec nodes (videoNodes with
// queryCodec on the real system); nil skips them.
func detect(root string, vaapi bool, listM2M func() []string) *devices {
	at := func(p string) string { return filepath.Join(root, p) }
	isDir := func(p string) bool { st, err := os.Stat(at(p)); return err == nil && st.IsDir() }
	d := &devices{}
	seenSys := map[string]bool{}
	addSys := func(p string) {
		if p != "" && !seenSys[p] && isDir(p) {
			seenSys[p] = true
			d.SysDirs = append(d.SysDirs, p)
		}
	}
	var names []string
	if vaapi {
		names, _ = filepath.Glob(at("/dev/dri/renderD*"))
	}
	sort.Strings(names)
	nvidia := false
	for _, n := range names {
		if len(d.Render) == maxNodes {
			break
		}
		base := filepath.Base(n)
		if st, err := os.Stat(n); err != nil || (root == "" && st.Mode()&os.ModeCharDevice == 0) {
			continue
		}
		dev := at("/sys/class/drm/" + base + "/device")
		drv, err := os.Readlink(dev + "/driver")
		if err != nil {
			continue
		}
		d.Render = append(d.Render, "/dev/dri/"+base)
		d.Drivers = append(d.Drivers, filepath.Base(drv))
		if filepath.Base(drv) == "nvidia" {
			nvidia = true
		}
		if real, err := filepath.EvalSymlinks(dev); err == nil {
			rel := strings.TrimPrefix(real, root)
			if strings.HasPrefix(rel, "/sys/devices/") {
				addSys(rel)
			}
		}
	}
	if len(d.Render) > 0 {
		// libdrm resolves render nodes through /sys/dev/char and the DRM
		// class directory.
		addSys("/sys/dev/char")
		addSys("/sys/class/drm")
	}
	if nvidia {
		nv, _ := filepath.Glob(at("/dev/nvidia*"))
		sort.Strings(nv)
		for _, p := range nv {
			b := filepath.Base(p)
			if b == "nvidiactl" || (len(b) > 6 && strings.Trim(b[6:], "0123456789") == "") {
				d.Extra = append(d.Extra, "/dev/"+b)
			}
		}
		addSys("/sys/module/nvidia")
	}
	if listM2M != nil {
		for _, p := range listM2M() {
			if len(d.Video) == maxNodes {
				break
			}
			if strings.HasPrefix(p, "/dev/video") && !strings.ContainsAny(p[len("/dev/video"):], "/.") {
				d.Video = append(d.Video, p)
				if real, err := filepath.EvalSymlinks(at("/sys/class/video4linux/" + filepath.Base(p) + "/device")); err == nil {
					if rel := strings.TrimPrefix(real, root); strings.HasPrefix(rel, "/sys/devices/") {
						addSys(rel)
					}
				}
			}
		}
		if len(d.Video) > 0 {
			addSys("/sys/dev/char")
			addSys("/sys/class/video4linux")
		}
	}
	sort.Strings(d.SysDirs)
	return d
}

// readOnly lists the files besides the sandbox's base set (/usr, the
// loader cache) the helper reads: libva's configuration.
func readOnly(root string) []string {
	var out []string
	for _, p := range []string{"/etc/libva.conf"} {
		if _, err := os.Stat(filepath.Join(root, p)); err == nil {
			out = append(out, p)
		}
	}
	return out
}

// driverEnv is the helper's whole environment: nothing is inherited from
// the browser. Driver caches that would hold cross-site state are off and
// libva stays quiet on stderr.
func driverEnv() []string {
	return []string{
		"LIBVA_MESSAGING_LEVEL=0",
		"MESA_SHADER_CACHE_DISABLE=true",
		"MESA_GLSL_CACHE_DISABLE=true",
		"__GL_SHADER_DISK_CACHE=0",
	}
}
