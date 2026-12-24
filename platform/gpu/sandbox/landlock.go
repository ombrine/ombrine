package sandbox

import (
	"path/filepath"

	phelper "browser/platform/helper"
)

// Policy returns what the GPU helper may reach besides platform/helper's
// base (/usr, the loader, /dev/{null,zero,urandom}, /proc): d's device
// nodes (read, write, ioctl; one rule per node, never /dev/dri/card*),
// a listing of the render node's directory (libdrm's device enumeration;
// its other nodes stay unreachable, and in ModeFull it holds nothing
// else), the glvnd and driconf configuration, NVIDIA's /proc/driver
// files (ModeLandlockOnly: ModeFull has a fresh /proc), d's sysfs
// directories, DriverEnv plus BROWSER_GPU_DEVICE, and SeccompExtra. d may
// be nil (the test backend): no device at all.
func Policy(d *Devices) *phelper.Policy {
	p := &phelper.Policy{
		ReadOnly: []string{"/etc/glvnd", "/etc/drirc", "/proc/driver/nvidia"},
		Env:      DriverEnv(d),
		Seccomp:  SeccompExtra,
	}
	if d != nil {
		p.DevNodes = append(p.DevNodes, d.DevNodes...)
		p.SysDirs = append(p.SysDirs, d.SysDirs...)
		if d.RenderNode != "" {
			p.ListDirs = []string{filepath.Dir(filepath.Clean(d.RenderNode))}
			p.Env = append(p.Env, "BROWSER_GPU_DEVICE="+d.RenderNode)
		}
	}
	return p
}
