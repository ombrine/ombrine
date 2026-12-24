// Package mediahelper runs the hardware and OS video codecs in a
// separate, sandboxed process: the media helper (owner decision
// 2026-12-24; Linux, macOS, Windows and Android).
//
// In the browser process this package replaces the platform's in-process
// codec backends (hw.Replace) with proxies of the same names
// (media/codec/video/hw/remote). The first probe or codec open starts the
// browser's own executable again (os.StartProcess, never os/exec, never
// another program) in the "media" helper role through platform/helper,
// which builds the sandbox from the role's policy: on Linux a user, mount,
// PID, network, IPC and UTS namespace with a root holding only /usr, the
// loader cache, libva's and libdrm's data files, the DRM render nodes and
// V4L2 memory-to-memory nodes and a minimal /sys; Landlock; no_new_privs
// and no capabilities; then seccomp-bpf once the codecs are initialised.
// On macOS a deny-default Seatbelt profile, applied after VideoToolbox is
// loaded and probed, allows only Apple's coremedia decoder and encoder
// XPC services. On Windows an AppContainer with no capabilities, a
// restricted low-integrity token and a kill-on-close job; DXVA is on by
// default (desktop access; with a hardware decoder the driver keeps
// win32k, dynamic code and vendor images, otherwise the helper drops to
// untrusted integrity with those locked too); BROWSER_MEDIA_HELPER_DXVA=0
// runs the software MFTs only, fully locked down. The
// helper owns every OS codec handle; the browser keeps all bitstream
// validation and only sends validated access units.
//
// On Linux and Windows the helper role is dispatched from init (Dispatch,
// called by media/codec/video/hw/all), so every binary that links the
// media stack (the browser, cmd/rtcinterop, test binaries) can serve as
// its own helper. On macOS it is dispatched from main (cmd/browser's helper check;
// test binaries: TestMain), because VideoToolbox's callbacks cannot run
// before package initialisation ends; other binaries get no hardware
// codecs there (Spawn refuses).
//
// Linux device admission: a /dev/videoN node enters the sandbox only when
// VIDIOC_QUERYCAP reports a memory-to-memory codec (USB nodes are never
// opened, capture nodes never admitted). -tags novaapi keeps the helper
// for V4L2 alone. Linux builds without a helper (-tags nogpu, architectures
// other than amd64 and arm64) replace the platform backends with disabled
// stand-ins: hardware codecs never run in the browser process by default.
//
// On Android the helper is the shell's MediaService, an Android service
// in the app's own ":media" process running MediaCodec (a crash boundary,
// not a sandbox: same uid and SELinux domain), which the shell starts on the
// browser's request (androidshell.go, android/PROTOCOL.md); the browser
// side is the same remote.Client with the "mediacodec" proxy.
//
// BROWSER_MEDIA_HELPER=0 keeps the codecs in the browser process. It is a
// debugging aid and unsafe: native codec and driver code then parses
// untrusted video in the process that holds the profile.
package mediahelper

import (
	"log"
	"os"
	"sync"

	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/remote"
)

// Role is the platform/helper role name.
const Role = "media"

var (
	mu     sync.Mutex
	client *remote.Client
	mode   = "off"
)

// optOut reports whether the user asked for in-process codecs.
func optOut() bool { return os.Getenv("BROWSER_MEDIA_HELPER") == "0" }

func logf(format string, args ...any) { log.Printf(format, args...) }

// install puts proxies for the named backends in place of the in-process
// ones.
func install(names []string, launch remote.Launcher) *remote.Client {
	return installWith(names, remote.Options{Launch: launch}, "helper")
}

// installWith is install with client options (o.Launch set) and the
// Status text.
func installWith(names []string, o remote.Options, status string) *remote.Client {
	o.Logf = logf
	c := remote.NewClient(o)
	for _, n := range names {
		hw.Replace(c.Backend(n))
	}
	mu.Lock()
	client, mode = c, status
	mu.Unlock()
	return c
}

// Status describes where hardware and OS codecs run (about pages, logs):
// "helper" (sandboxed media helper), "helper (disabled after crashes)",
// "in-process (BROWSER_MEDIA_HELPER=0, unsafe)", "in-process (no helper on
// this platform yet)" or "off".
func Status() string {
	mu.Lock()
	defer mu.Unlock()
	if client != nil && client.Disabled() {
		return "helper (disabled)"
	}
	return mode
}

// Shutdown stops the helper process if one runs (it restarts on demand).
func Shutdown() {
	mu.Lock()
	c := client
	mu.Unlock()
	if c != nil {
		c.Shutdown()
	}
}

// inProcess records that hardware and OS codecs on this build run in the
// browser process (no media helper role here).
// It keeps the status of a helper installed by another file of this
// package (the Android media service, androidshell.go).
func inProcess(why string) {
	mu.Lock()
	if client == nil {
		mode = "in-process (" + why + ")"
	}
	mu.Unlock()
}
