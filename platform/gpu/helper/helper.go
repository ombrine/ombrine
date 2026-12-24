// Package helper is the GPU helper role ("gpu") of the browser executable,
// built on the shared helper mechanism of platform/helper.
//
// The browser (platform/gpu/client) starts its own executable again with
// platform/helper.Spawn. cmd/browser calls, first thing in main:
//
//	if helper.IsHelperInvocation() { helper.Main() }
//
// Main runs platform/helper.RunIfHelper, which dispatches every registered
// helper role (this package registers "gpu" from init) and refuses any
// invocation whose argument vector or descriptor layout is not the one
// Spawn sets up, so that neither a command line typed by a user nor
// anything a web page controls can enter a role.
//
// Stage 1 (platform/helper) detects the GPU (platform/gpu/sandbox.Detect)
// and confines the process to sandbox.Policy: the render node and the
// driver's device nodes, configuration and sysfs directories. Stage 2
// initialises the GPU backend (platform/gpu/gles) with the pinned driver
// environment, warms it up, locks down (seccomp on every thread), sends
// the ready message (platform/helper.ReadyMagic, the same value as
// proto.ReplyReady, followed by the JSON proto.Ready) and serves commands
// until the socket closes.
package helper

import (
	"errors"
	"strconv"
	"strings"

	"browser/platform/gpu/proto"
)

// Role is the platform/helper role name of the GPU helper.
const Role = "gpu"

// InitOptions mirror gles.InitOptions.
type InitOptions struct {
	DeviceHint    string // DRM render node path or ""
	AllowSoftware bool   // tests only
}

// ServeOptions mirror gles.ServeOptions.
type ServeOptions struct {
	TestMode bool
	Probe    func() []uint32 // OpTestProbe handler
}

// Server is the stage-2 GPU command executor (gles.Server).
type Server interface {
	// Warm runs one compile and draw so that the driver's threads and
	// memory mappings exist before the seccomp filter goes on.
	Warm() error
	// Serve executes commands from sock until EOF.
	Serve(sock int, shm []byte, uploadSize, downloadSize uint32, o ServeOptions) error
}

// Backend initialises a Server (gles.Init, or a fake in tests).
type Backend func(o InitOptions) (Server, *proto.Ready, error)

// Args is the role argument (platform/helper.Flags.Arg): the split of the
// shared memory and the test-only backend choices.
type Args struct {
	Upload   uint32 // upload ring size (the start of the shared memory)
	Download uint32 // download area size (the rest)
	Fake     bool   // tests: the test binary's fake backend
	AllowSW  bool   // tests: accept a software renderer
}

var errArgs = errors.New("gpu helper: bad role argument")

// String encodes a as "up=N,down=N[,fake=1][,sw=1]".
func (a Args) String() string {
	s := "up=" + strconv.FormatUint(uint64(a.Upload), 10) + ",down=" + strconv.FormatUint(uint64(a.Download), 10)
	if a.Fake {
		s += ",fake=1"
	}
	if a.AllowSW {
		s += ",sw=1"
	}
	return s
}

// ParseArgs is the strict inverse of Args.String: up and down required,
// page-aligned, their sum at most proto.MaxSharedMemory; the test-only
// keys only with test.
func ParseArgs(s string, test bool) (Args, error) {
	var a Args
	seen := map[string]bool{}
	parts := strings.Split(s, ",")
	if len(parts) > 4 {
		return a, errArgs
	}
	for _, p := range parts {
		k, v, ok := strings.Cut(p, "=")
		if !ok || seen[k] {
			return Args{}, errArgs
		}
		seen[k] = true
		switch k {
		case "up", "down":
			n, err := strconv.ParseUint(v, 10, 32)
			if err != nil || n == 0 || n%4096 != 0 {
				return Args{}, errArgs
			}
			if k == "up" {
				a.Upload = uint32(n)
			} else {
				a.Download = uint32(n)
			}
		case "fake", "sw":
			if v != "1" || !test {
				return Args{}, errArgs
			}
			if k == "fake" {
				a.Fake = true
			} else {
				a.AllowSW = true
			}
		default:
			return Args{}, errArgs
		}
	}
	if !seen["up"] || !seen["down"] || uint64(a.Upload)+uint64(a.Download) > proto.MaxSharedMemory {
		return Args{}, errArgs
	}
	return a, nil
}

// softwareRenderer reports driver strings of software rasterisers, which
// the helper refuses: an LLVM JIT in the helper buys nothing over the
// browser's own deterministic software WebGL.
func softwareRenderer(r *proto.Ready) bool {
	s := strings.ToLower(r.GLRenderer + " " + r.GLVendor)
	for _, w := range []string{"llvmpipe", "softpipe", "swiftshader", "software rasterizer", "lavapipe"} {
		if strings.Contains(s, w) {
			return true
		}
	}
	return false
}
