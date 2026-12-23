// Package term gives access to the terminal the process runs in: raw mode,
// window size and resize notifications, and byte-level input and output.
// It uses package syscall only (termios ioctls on Linux, macOS and the BSDs,
// kernel32 console functions on Windows). On other systems Open fails and
// IsTerminal reports false.
//
// Input bytes are VT sequences on every system (on Windows the console is
// put into virtual-terminal input mode), so they can be decoded with
// tui/vt.Decoder; output is expected to be VT sequences as written by
// tui/vt.Screen.
package term

import "errors"

// ErrNotTerminal is returned by Open when stdin or stdout is not a terminal.
var ErrNotTerminal = errors.New("term: stdin/stdout is not a terminal")

// ErrUnsupported is returned by Open on systems without terminal support.
var ErrUnsupported = errors.New("term: terminals are not supported on this system")

// errNotOpen is returned by the methods of a Term not created by Open.
var errNotOpen = errors.New("term: not open")

// errClosed is returned by Raw after Close.
var errClosed = errors.New("term: closed")

// notify does a coalescing send on a buffered (1) channel.
func notify(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}
