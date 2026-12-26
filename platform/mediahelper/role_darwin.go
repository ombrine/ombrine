//go:build darwin && !ios && !nogpu

package mediahelper

import (
	"errors"
	"fmt"
	"os"
	"time"

	"browser/media/codec/video/hw/remote"
	_ "browser/media/codec/video/hw/vt" // the in-process VideoToolbox backend, served inside the helper
	"browser/platform/helper"
)

// backends are the in-process backends the helper serves on macOS.
var backends = []string{"videotoolbox"}

// readyTimeout bounds the helper's start-up (framework loading and the
// capability probe, which opens trial encoder sessions).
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
		logf("mediahelper: BROWSER_MEDIA_HELPER=0: hardware video codecs run inside the browser process (unsafe)")
		return
	}
	install(backends, launch)
}

// Dispatch runs the media helper role when this process is one, and never
// returns then; otherwise it returns at once. On macOS it must be called
// from main (test binaries: TestMain), never from an init function:
// VideoToolbox calls back into Go from its own threads, which the Go
// runtime holds until package initialisation is over. cmd/browser
// reaches the same code through its helper check at the top of main
// (platform/helper.RunIfHelper runs every registered role).
func Dispatch() {
	if helper.IsInvocation() {
		helper.RunIfHelper() // a malformed invocation exits with status 2
	}
}

// parseArg checks the role argument: "fake" (tests: serve the fake
// backend the test binary registered) or "".
func parseArg(s string, test bool) (fake bool, err error) {
	switch {
	case s == "":
		return false, nil
	case s == "fake" && test:
		return true, nil
	}
	return false, fmt.Errorf("media helper: bad argument %q", s)
}

// policy runs in the helper before its frameworks load: nothing to grant
// beyond the role's Seatbelt rules (vtRules).
func policy(f *helper.Flags) (*helper.Policy, error) {
	if _, err := parseArg(f.Arg, f.Test); err != nil {
		return nil, err
	}
	return &helper.Policy{}, nil
}

// vtRules are the Seatbelt rules VideoToolbox needs after LockDown, on
// top of helper.BaseProfile (which allows no file access at all). Each
// stream opens its own decompression or compression session after
// LockDown, and on macOS 26 every session, hardware or software, is run
// by Apple's out-of-process decoder or encoder service, reached over XPC:
// the helper may look up exactly those two services. Found by experiment
// on macOS 26.7 (Intel VM: sandbox violation reports) and checked on an
// Apple M2 (macOS 26.3); every other operation VideoToolbox makes
// (loading the frameworks and codec bundles, CoreFoundation and
// CoreMedia set-up) happens during the capability probe, before LockDown.
// A warm-up decode before LockDown was tried and is not needed.
var vtRules = []string{
	`(allow mach-lookup
  (xpc-service-name "com.apple.coremedia.videodecoder")
  (xpc-service-name "com.apple.coremedia.videoencoder"))`,
}

// launch starts a helper (browser side). Without the sandbox, hardware
// and OS codecs stay off.
func launch(shmSize int) (remote.Process, error) {
	m, why := helper.Available(false)
	if why != "" {
		return nil, fmt.Errorf("%w: sandbox unavailable: %s", remote.ErrNoHelper, why)
	}
	return spawn(helper.SpawnOptions{Role: Role, Mode: m, ShmSize: int64(shmSize)})
}

func spawn(o helper.SpawnOptions) (*process, error) {
	p, err := helper.Spawn(o)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", remote.ErrNoHelper, err)
	}
	var ready readyPayload
	r, err := p.WaitReady(readyTimeout, &ready)
	if err != nil {
		p.Kill()
		<-p.Done()
		p.Unmap()
		if errors.Is(err, helper.ErrStartup) {
			// Deterministic (the profile does not compile, VideoToolbox
			// failed to load): don't retry for this session.
			return nil, fmt.Errorf("%w: %v", remote.ErrNoHelper, err)
		}
		return nil, err
	}
	return &process{p: p, conn: remote.StreamConn(p.Conn), ready: r, payload: ready}, nil
}

// readyPayload is the role's part of the ready message.
type readyPayload struct {
	Backends []string `json:"backends,omitempty"`
	Probes   []uint32 `json:"probes,omitempty"` // test mode: escape probe results (helper.DarwinProbes)
	Files    []string `json:"files,omitempty"`  // test mode: descriptors open after LockDown
}

// serve is the helper's main function: load and probe VideoToolbox while
// the process is still unconfined (the probe opens trial encoder
// sessions), apply the Seatbelt profile, then answer the browser.
func serve(s *helper.Stage2) {
	fake, err := parseArg(s.Flags.Arg, s.Flags.Test)
	if err != nil {
		s.Fail(err)
	}
	// Every registered backend is probed now, also for a fake helper:
	// VideoToolbox cannot initialise inside the sandbox (its first use
	// there crashes in VTIsHardwareDecodeSupported), and the hw registry
	// probes all backends when a decoder opens.
	caps := remote.LocalCaps(10 * time.Second)
	s.Mark("probe")
	if fake {
		caps = testCaps()
	}
	if err := s.LockDown(vtRules...); err != nil {
		s.Fail(fmt.Errorf("seatbelt: %w", err))
	}
	var rp readyPayload
	for _, b := range caps {
		rp.Backends = append(rp.Backends, b.Name)
	}
	if s.Flags.Test {
		rp.Probes = s.Probes()
		rp.Files = helper.OpenFiles()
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

// testCaps is what a fake helper reports (test binaries register the fake
// backend under this name).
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
