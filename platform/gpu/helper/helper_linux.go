//go:build linux && !android && !nogpu

package helper

import (
	"errors"
	"fmt"
	"os"

	"browser/platform/gpu/sandbox"
	phelper "browser/platform/helper"
)

// realBackend is the production GPU server: platform/gpu/gles, set by
// SetBackend from platform/gpu/helper/glesbackend (imported by cmd/browser).
var realBackend Backend

// fakeBackend serves helpers started with the fake=1 test argument (set by
// MainWithFake in test binaries).
var fakeBackend Backend

func init() {
	phelper.Register(Role, phelper.RoleSpec{Policy: policy, Main: serve})
}

// IsHelperInvocation reports whether this process was started as a
// helper process (os.Args[1] is platform/helper.Marker). Main then runs
// the role or exits; it never returns into the browser.
func IsHelperInvocation() bool { return phelper.IsInvocation() }

// Main runs the helper role (any registered role, after checking the
// invocation) and never returns.
func Main() {
	phelper.RunIfHelper()
	fmt.Fprintln(os.Stderr, "gpu helper: not a helper invocation")
	os.Exit(2)
}

// MainWithFake is Main for test binaries: helpers started with the fake=1
// test argument use fake instead of the GPU backend.
func MainWithFake(fake Backend) {
	fakeBackend = fake
	Main()
}

// policy runs in stage 1: GPU detection on the host's view.
func policy(f *phelper.Flags) (*phelper.Policy, error) {
	a, err := ParseArgs(f.Arg, f.Test)
	if err != nil {
		return nil, err
	}
	if int64(a.Upload)+int64(a.Download) != f.Shm {
		return nil, errors.New("gpu helper: shared memory size mismatch")
	}
	if a.Fake {
		return sandbox.Policy(nil), nil // the fake backend needs no device
	}
	dev, err := sandbox.Detect("")
	if err != nil {
		return nil, fmt.Errorf("detect GPU: %w", err)
	}
	return sandbox.Policy(dev), nil
}

// serve runs in stage 2: backend start-up, lockdown, ready, commands.
func serve(s *phelper.Stage2) {
	a, err := ParseArgs(s.Flags.Arg, s.Flags.Test)
	if err != nil {
		s.Fail(err)
	}
	b := realBackend
	if a.Fake {
		b = fakeBackend
	}
	if b == nil {
		s.Fail(errors.New("no GPU backend in this build"))
	}
	srv, ready, err := b(InitOptions{DeviceHint: os.Getenv("BROWSER_GPU_DEVICE"), AllowSoftware: a.AllowSW})
	if err != nil {
		s.Fail(fmt.Errorf("init: %w", err))
	}
	if ready == nil || srv == nil {
		s.Fail(errors.New("init: backend returned no server"))
	}
	if !ready.Robust {
		s.Fail(errors.New("init: no robust (lose-on-reset) context"))
	}
	if softwareRenderer(ready) && !a.AllowSW {
		s.Fail(errors.New("init: refusing a software renderer"))
	}
	s.Mark("init")
	if err := srv.Warm(); err != nil {
		s.Fail(fmt.Errorf("warm-up: %w", err))
	}
	s.Mark("warm")
	if err := s.LockDown(); err != nil {
		s.Fail(fmt.Errorf("seccomp: %w", err))
	}
	ready.Err = ""
	if err := s.Ready(ready); err != nil {
		// Too large: drop the bounded lists rather than fail.
		ready.Extensions, ready.Info = nil, nil
		if err := s.Ready(ready); err != nil {
			s.Fail(err)
		}
	}
	so := ServeOptions{TestMode: s.Flags.Test}
	if s.Flags.Test {
		so.Probe = s.Probes
	}
	if err := srv.Serve(s.Sock, s.Shm, a.Upload, a.Download, so); err != nil {
		fmt.Fprintln(os.Stderr, "gpu helper:", err)
		os.Exit(8)
	}
}
