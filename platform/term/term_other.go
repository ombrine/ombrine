//go:build !(linux || darwin || freebsd || openbsd || netbsd || dragonfly || windows)

package term

// IsTerminal reports false: terminals are not supported on this system.
func IsTerminal(fd uintptr) bool { return false }

// Term is a terminal; on this system Open always fails.
type Term struct{}

// Open returns ErrUnsupported on this system.
func Open() (*Term, error) { return nil, ErrUnsupported }

// Raw returns ErrUnsupported.
func (t *Term) Raw() error { return ErrUnsupported }

// Restore does nothing.
func (t *Term) Restore() error { return nil }

// Suspend returns ErrUnsupported.
func (t *Term) Suspend() error { return ErrUnsupported }

// Resume returns ErrUnsupported.
func (t *Term) Resume() error { return ErrUnsupported }

// Size returns ErrUnsupported.
func (t *Term) Size() (cols, rows int, err error) { return 0, 0, ErrUnsupported }

// Resized returns nil (no notifications).
func (t *Term) Resized() <-chan struct{} { return nil }

// Read returns ErrUnsupported.
func (t *Term) Read(p []byte) (int, error) { return 0, ErrUnsupported }

// Write returns ErrUnsupported.
func (t *Term) Write(p []byte) (int, error) { return 0, ErrUnsupported }

// Close does nothing.
func (t *Term) Close() error { return nil }

var _ = errNotOpen
var _ = errClosed
