//go:build windows && !nogpu

package mediahelper

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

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
	dxva bool     // the helper may use D3D11 (window station and desktop access): fewer lock-down steps
	fake bool     // tests: serve the fake backend the test binary registered
	lock []string // tests: lock-down steps instead of the default ones (helper.Lock* names, or "none")
}

// parseArg parses the role argument, comma separated: "dxva"; in test
// mode also "fake" and "lock=a.b".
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
		case strings.HasPrefix(p, "lock=") && test:
			a.lock = append(a.lock, strings.Split(p[5:], ".")...)
		default:
			return a, fmt.Errorf("media helper: bad argument %q", s)
		}
	}
	return a, nil
}

// lockSteps are the lock-down steps after Media Foundation is up. Without
// D3D11 (the default: user32 cannot even load in the helper) every step
// applies: untrusted integrity, no win32k system calls, no dynamic code,
// Microsoft-signed images only, strict handle checks. With DXVA the GPU
// driver needs win32k and may generate code, so only the base steps
// apply.
func (a roleArg) lockSteps() []string {
	switch {
	case len(a.lock) == 1 && a.lock[0] == "none":
		return nil
	case a.lock != nil:
		return a.lock
	case a.dxva:
		return nil
	}
	return []string{helper.LockUntrusted, helper.LockWin32k, helper.LockNoDynCode, helper.LockSignedOnly, helper.LockStrictHandle}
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

// dxva reports whether the user allowed DXVA hardware decode in the
// helper (BROWSER_MEDIA_HELPER_DXVA=1): the helper then gets read and
// create-window access to the desktop, which D3D11 needs, and keeps
// win32k system calls. Off by default: Media Foundation's software
// decoders and encoder run with neither.
func dxva() bool { return os.Getenv("BROWSER_MEDIA_HELPER_DXVA") == "1" }

// launch starts a helper (browser side). Without the sandbox, Media
// Foundation stays off.
func launch(shmSize int) (remote.Process, error) {
	m, why := helper.Available(allowReduced())
	if why != "" {
		return nil, fmt.Errorf("%w: sandbox unavailable: %s", remote.ErrNoHelper, why)
	}
	if allowReduced() {
		m = helper.ModeLandlockOnly
	}
	o := helper.SpawnOptions{Role: Role, Mode: m, ShmSize: int64(shmSize)}
	if dxva() {
		o.Desktop, o.Arg = true, "dxva"
	}
	return spawn(o)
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
	if a.fake {
		caps = testCaps()
	} else {
		caps = remote.LocalCaps(10 * time.Second)
	}
	s.Mark("probe")
	if err := s.LockDown(a.lockSteps()...); err != nil {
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
