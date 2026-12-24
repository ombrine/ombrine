// Package client is the browser side of the GPU helper: it starts the
// helper process, owns the transport (a SOCK_SEQPACKET socketpair and a
// sealed shared memfd), implements proto.Conn for the webgl GPU mirror and
// supervises the helper (deadlines, crash detection, kill, restart with
// backoff, context loss callbacks, site blocking, the required-feature check,
// idle shutdown).
//
// The helper is treated as compromisable: replies with unknown tokens are
// dropped, shared memory it writes is only exposed as short-lived views
// that the caller copies out at once, sizes and counts it reports are
// never used for allocations, and the memfd is sealed so that the helper
// cannot shrink it under the browser.
//
// Linux only; elsewhere (and with the nogpu build tag) Available reports
// false and Open fails.
package client

import (
	"errors"

	"browser/platform/gpu/proto"
)

// OpenOptions describe a new GPU WebGL context.
type OpenOptions struct {
	Version       int // 1 or 2
	Flags         proto.ContextFlag
	Width, Height int
	Site          string // registrable domain of the page (site blocking)
}

// Errors.
var (
	// ErrUnavailable: GPU WebGL cannot be used (see Available's reason).
	ErrUnavailable = errors.New("gpu/client: GPU helper unavailable")
	// ErrBlocked: this site (or every site, for a while) is blocked from
	// the GPU after hangs or resets.
	ErrBlocked = errors.New("gpu/client: GPU blocked")
	// ErrLost: the context is lost; every method fails fast.
	ErrLost = errors.New("gpu/client: GPU context lost")
	// ErrNoSpace: the upload ring or download area cannot satisfy the
	// request right now (or ever, if larger than the area).
	ErrNoSpace = errors.New("gpu/client: no shared memory space")
)

// reasonError carries a human-readable reason with a sentinel.
type reasonError struct {
	err    error
	reason string
}

func (e *reasonError) Error() string { return e.err.Error() + ": " + e.reason }
func (e *reasonError) Unwrap() error { return e.err }
