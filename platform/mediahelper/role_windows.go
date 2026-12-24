//go:build windows && !nogpu

package mediahelper

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"

	"browser/media/codec/video/hw"
	"browser/media/codec/video/hw/remote"
	"browser/platform/helper"

	_ "browser/media/codec/video/hw/mf" // the in-process Media Foundation backend, served inside the helper
)

// backends are the in-process backends the helper serves on Windows.
var backends = []string{"mediafoundation"}

// readyTimeout bounds the helper's start-up (Media Foundation start-up,
// the D3D11 device and MFT enumeration of the capability probe).
const readyTimeout = 15 * time.Second

func init() {
	helper.Register(Role, helper.RoleSpec{Policy: policy, Main: serve})
	if helper.IsInvocation() {
		return // a helper process: Dispatch serves the media role; no proxies, no probing
	}
	if optOut() {
		mu.Lock()
		mode = "in-process (BROWSER_MEDIA_HELPER=0, unsafe)"
		mu.Unlock()
		logf("mediahelper: BROWSER_MEDIA_HELPER=0: Media Foundation runs inside the browser process (unsafe)")
		return
	}
	install(backends, launch)
}

// Dispatch runs the media helper role when this process is one, and never
// returns then; otherwise it returns at once. media/codec/video/hw/all
// calls it from its init, after every package (backends included) has
// registered; test binaries call it from TestMain.
func Dispatch() {
	if helper.Role() == Role {
		helper.RunIfHelper()
	}
}

// roleArg is the parsed role argument.
type roleArg struct {
	dxva    bool     // the helper may use D3D11 (window station and desktop access): fewer lock-down steps
	fake    bool     // tests: serve the fake backend the test binary registered
	failD3D bool     // tests: Media Foundation reports DXVA profiles but cannot create a D3D11 device
	lock    []string // tests: lock-down steps instead of the default ones (helper.Lock* names, or "none")
}

// parseArg parses the role argument, comma separated: "dxva"; in test
// mode also "fake", "faild3d" and "lock=a.b".
func parseArg(s string, test bool) (roleArg, error) {
	var a roleArg
	if s == "" {
		return a, nil
	}
	for _, p := range strings.Split(s, ",") {
		switch {
		case p == "dxva":
			a.dxva = true
		case p == "fake" && test:
			a.fake = true
		case p == "faild3d" && test:
			a.failD3D = true
		case strings.HasPrefix(p, "lock=") && test:
			a.lock = append(a.lock, strings.Split(p[5:], ".")...)
		default:
			return a, fmt.Errorf("media helper: bad argument %q", s)
		}
	}
	return a, nil
}

// Lock-down steps after Media Foundation is up, besides the base ones
// helper.LockDown always applies (no extension points, local
// non-low-label images with System32 first, no non-system fonts).
var (
	// lockFull: no D3D11 in the helper (DXVA off: user32 cannot even
	// load): untrusted integrity, no win32k system calls, no dynamic
	// code, Microsoft-signed images only, strict handle checks. Every
	// step must succeed.
	lockFull = []string{helper.LockUntrusted, helper.LockWin32k, helper.LockNoDynCode, helper.LockSignedOnly, helper.LockStrictHandle}
	// lockHardware: DXVA on and the adapter decodes in hardware. The GPU
	// driver runs in the helper for every hardware decode, so, as in
	// Chromium's GPU process, low integrity stays (no untrusted
	// integrity), win32k system calls stay, dynamic code and
	// third-party (vendor) images stay allowed. Strict handle checks
	// apply. Must succeed.
	lockHardware = []string{helper.LockStrictHandle}
	// lockNoHardware: DXVA on but the probe found no hardware decoder
	// (no D3D11 device or no decoder profile): only the software MFTs
	// will run, so the full set is tried. lockHardware's steps must
	// succeed; the others are best effort (d3d11, dxgi and user32 were
	// loaded by the probe; a step that fails leaves the helper at the
	// hardware level, which is accepted anyway, and shows as "-step" in
	// the sandbox description).
	lockNoHardware = []string{helper.LockStrictHandle, helper.LockUntrusted + "?", helper.LockWin32k + "?",
		helper.LockNoDynCode + "?", helper.LockSignedOnly + "?"}
)

// lockSteps picks the lock-down steps: hardware tells whether the probe
// found a hardware decoder.
func (a roleArg) lockSteps(hardware bool) []string {
	switch {
	case len(a.lock) == 1 && a.lock[0] == "none":
		return nil
	case a.lock != nil:
		return a.lock
	case !a.dxva:
		return lockFull
	case hardware:
		return lockHardware
	}
	return lockNoHardware
}

// hasHardware reports whether one of the role's backends (not a test
// backend) decodes in hardware.
func hasHardware(caps []remote.BackendCaps) bool {
	for _, b := range caps {
		if !slices.Contains(backends, b.Name) {
			continue
		}
		for _, c := range b.Caps {
			if c.Accel == hw.AccelHardware {
				return true
			}
		}
	}
	return false
}

// policy runs in the helper before the role: Windows has no per-file
// policy to build (the token and job are fixed by the browser), so it only
// validates the argument.
func policy(f *helper.Flags) (*helper.Policy, error) {
	if _, err := parseArg(f.Arg, f.Test); err != nil {
		return nil, err
	}
	return &helper.Policy{}, nil
}

// allowReduced mirrors the browser-wide setting for the reduced sandbox
// (restricted low-integrity token without AppContainer: the helper keeps
// network access); off by default.
func allowReduced() bool { return os.Getenv("BROWSER_HELPER_NO_APPCONTAINER") == "1" }

// dxva reports whether DXVA hardware decode runs in the helper: on
// unless BROWSER_MEDIA_HELPER_DXVA=0 (or BROWSER_MF_NO_DXVA is set, which
// the helper's clean environment would not see). With DXVA the helper
// gets read and create-window access to the desktop, which D3D11 needs,
// and fewer lock-down steps (lockHardware, lockNoHardware); without it
// only Media Foundation's software decoders and encoder run, fully
// locked down (lockFull).
func dxva() bool {
	return os.Getenv("BROWSER_MEDIA_HELPER_DXVA") != "0" && os.Getenv("BROWSER_MF_NO_DXVA") == ""
}

// launch starts a helper (browser side). Without the sandbox, Media
// Foundation stays off.
func launch(shmSize int) (remote.Process, error) {
	o, err := launchOptions(shmSize)
	if err != nil {
		return nil, err
	}
	return spawn(o)
}

// launchOptions are the spawn options of a production helper.
func launchOptions(shmSize int) (helper.SpawnOptions, error) {
	m, why := helper.Available(allowReduced())
	if why != "" {
		return helper.SpawnOptions{}, fmt.Errorf("%w: sandbox unavailable: %s", remote.ErrNoHelper, why)
	}
	if allowReduced() {
		m = helper.ModeLandlockOnly
	}
	o := helper.SpawnOptions{Role: Role, Mode: m, ShmSize: int64(shmSize)}
	if dxva() {
		o.Desktop, o.Arg = true, "dxva"
	}
	return o, nil
}

func spawn(o helper.SpawnOptions) (*process, error) {
	p, err := helper.Spawn(o)
	if err != nil {
		if errors.Is(err, helper.ErrUnsupported) {
			// The token or job could not be built: deterministic.
			return nil, fmt.Errorf("%w: %v", remote.ErrNoHelper, err)
		}
		return nil, err
	}
	var ready readyPayload
	r, err := p.WaitReady(readyTimeout, &ready)
	if err != nil {
		p.Kill()
		<-p.Done()
		p.Conn.Close()
		p.Unmap()
		if errors.Is(err, helper.ErrStartup) {
			// Deterministic (Media Foundation missing, sandbox check
			// failed): don't retry for this session.
			return nil, fmt.Errorf("%w: %v", remote.ErrNoHelper, err)
		}
		return nil, err
	}
	return &process{p: p, conn: remote.StreamConn(p.Conn), ready: r, payload: ready}, nil
}

// readyPayload is the role's part of the ready message.
type readyPayload struct {
	Backends []string `json:"backends,omitempty"`
	Probes   []uint32 `json:"probes,omitempty"` // test mode: escape probe results (helper.WinProbes)
}

// serve runs in the helper, which starts confined (AppContainer and
// restricted low-integrity token, job object): initialise Media
// Foundation and probe it, lock down further (lockSteps and process
// mitigations), then answer the browser.
func serve(s *helper.Stage2) {
	a, err := parseArg(s.Flags.Arg, s.Flags.Test)
	if err != nil {
		s.Fail(err)
	}
	var caps []remote.BackendCaps
	if a.failD3D {
		os.Setenv("BROWSER_MF_TEST_FAIL_D3D", "1") // read by media/codec/video/hw/mf
	}
	if a.fake {
		caps = testCaps()
	} else {
		caps = remote.LocalCaps(10 * time.Second)
	}
	s.Mark("probe")
	if err := s.LockDown(a.lockSteps(hasHardware(caps))...); err != nil {
		s.Fail(fmt.Errorf("lock down: %w", err))
	}
	var rp readyPayload
	for _, b := range caps {
		rp.Backends = append(rp.Backends, b.Name)
	}
	if s.Flags.Test && s.Flags.Home != "" {
		rp.Probes = s.Probes()
	}
	if err := s.Ready(&rp); err != nil {
		s.Fail(err)
	}
	remote.Serve(remote.StreamConn(s.Conn), s.Shm, remote.ServeOptions{
		AllowTest: s.Flags.Test,
		Crash:     func() { os.Exit(3) },
		Probe:     func() []remote.BackendCaps { return caps },
		ZeroCopy:  true,
	})
}

// testCaps is what a fake helper reports (test binaries register the
// fake backend under this name).
var testCaps = func() []remote.BackendCaps { return remote.LocalCaps(time.Second) }

// process adapts a helper.Process to remote.Process.
type process struct {
	p       *helper.Process
	conn    remote.Conn
	ready   helper.Ready
	payload readyPayload
}

func (p *process) Conn() remote.Conn     { return p.conn }
func (p *process) Shm() []byte           { return p.p.Shm }
func (p *process) Kill()                 { p.p.Kill(); p.p.Conn.Close() }
func (p *process) Done() <-chan struct{} { return p.p.Done() }

// Release unmaps the shared memory (the client calls it once no frame can
// still read it).
func (p *process) Release() { p.p.Unmap() }
