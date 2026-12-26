//go:build (!linux && !windows && !darwin) || android || ios || nogpu

package helper

import (
	"net"
	"os"
	"time"
)

// IsInvocation reports whether os.Args[1] is Marker.
func IsInvocation() bool { return len(os.Args) > 1 && os.Args[1] == Marker }

// Role is always "": no helpers here.
func Role() string { return "" }

// RunIfHelper exits with status 2 if os.Args[1] is Marker (no helpers
// here) and returns otherwise.
func RunIfHelper() {
	if IsInvocation() {
		os.Exit(2)
	}
}

// Stage2 exists for the role signatures only.
type Stage2 struct {
	Sock  int
	Shm   []byte
	Flags Flags
}

// Mark does nothing.
func (s *Stage2) Mark(phase string) {}

// LockDown returns ErrUnsupported.
func (s *Stage2) LockDown(extra ...string) error { return ErrUnsupported }

// Ready returns ErrUnsupported.
func (s *Stage2) Ready(payload any) error { return ErrUnsupported }

// Fail exits.
func (s *Stage2) Fail(err error) { os.Exit(5) }

// Probes returns nil.
func (s *Stage2) Probes() []uint32 { return nil }

// Available reports that helpers are unsupported.
func Available(allowNoUserns bool) (Mode, string) { return 0, "not supported on this system" }

// LandlockABIVersion returns 0.
func LandlockABIVersion() int { return 0 }

// LandlockABI returns 0.
func LandlockABI() int { return 0 }

// SeccompAvailable returns false.
func SeccompAvailable() bool { return false }

// UsernsAvailable returns false.
func UsernsAvailable() (bool, string) { return false, "not supported on this system" }

// RunProbes returns nil.
func RunProbes(o ProbeOptions) []uint32 { return nil }

// TestOptions are test-only spawn flags.
type TestOptions struct {
	Trap       bool
	Forbid     string
	Home       string
	BrowserPID int
}

// SpawnOptions describe a helper to start.
type SpawnOptions struct {
	Role    string
	Mode    Mode
	ShmSize int64
	Arg     string
	Test    *TestOptions
	Stderr  *os.File
}

// Process is a running helper (never, here).
type Process struct {
	Pid  int
	Conn *net.UnixConn
	Shm  []byte
}

// ErrStartup wraps a start-up failure reported by the helper.
var ErrStartup = ErrUnsupported

// Spawn returns ErrUnsupported.
func Spawn(o SpawnOptions) (*Process, error) { return nil, ErrUnsupported }

// WaitReady returns ErrUnsupported.
func (p *Process) WaitReady(timeout time.Duration, payload any) (Ready, error) {
	return Ready{}, ErrUnsupported
}

// Kill does nothing.
func (p *Process) Kill() {}

// Done returns a closed channel.
func (p *Process) Done() <-chan struct{} { c := make(chan struct{}); close(c); return c }

// ExitState returns nil.
func (p *Process) ExitState() *os.ProcessState { return nil }

// Unmap does nothing.
func (p *Process) Unmap() {}
