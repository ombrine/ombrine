package netload

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"browser/internal/brotli"
	"browser/internal/zstd"
)

// Downloads.
//
// A navigation response the engine decides to download (Content-
// Disposition: attachment, a type it cannot render) continues as a
// download on the same connection: the request is never sent twice,
// which matters for POST responses and single-use URLs. The navigation
// fetch runs under the document limits (fetch timeout, body size), so
// its Stream can be promoted: ContinueAsDownload lifts the timeout,
// raises the size limit and stops caching. Requests the download
// manager makes itself (<a download>, resumption with Range, retry) set
// Request.Download instead.

// ErrTimeout is the error of a fetch that ran out of time (Loader.Timeout).
// It matches context.DeadlineExceeded (and not context.Canceled).
var ErrTimeout error = timeoutError{}

type timeoutError struct{}

func (timeoutError) Error() string { return "netload: fetch timed out: context deadline exceeded" }
func (timeoutError) Unwrap() error { return context.DeadlineExceeded }
func (timeoutError) Timeout() bool { return true }

// fetchTimer is a fetch's timeout: unlike context.WithTimeout its timer
// closure reaches the cancel function only through an atomic pointer
// cleared on stop, so a stopped timer remaining in Go's timer heap never
// keeps the request context (and a closed page's document behind it)
// reachable; it can also be stopped (ContinueAsDownload, Live headers)
// or reset as an idle timeout (DestMedia streams).
type fetchTimer struct {
	mu    sync.Mutex
	t     *time.Timer
	state atomic.Int32 // 0 running, 1 fired, 2 stopped
	// cancel is the context's cancel function until the timer is
	// stopped. The timer's closure reaches it only through ft: a stopped
	// timer stays in the runtime's timer heap until its deadline, and
	// must not keep the request context (and a closed page's document
	// behind it) alive that long.
	cancel atomic.Pointer[context.CancelCauseFunc]
}

// deadlineCtx reports the timer's deadline to code that plans with it
// (a dialer) and reports context.DeadlineExceeded when the fetchTimer
// fired; cancellation comes from the embedded context.
type deadlineCtx struct {
	context.Context
	dl time.Time
	ft *fetchTimer
}

func (c deadlineCtx) Deadline() (time.Time, bool) {
	if d, ok := c.Context.Deadline(); ok && d.Before(c.dl) {
		return d, true
	}
	return c.dl, true
}

func (c deadlineCtx) Err() error {
	if err := c.Context.Err(); err != nil {
		if c.ft != nil && c.ft.fired() && errors.Is(context.Cause(c.Context), context.DeadlineExceeded) {
			return context.DeadlineExceeded
		}
		return err
	}
	return nil
}

// newFetchTimer returns a context that is cancelled with
// context.DeadlineExceeded after d (or with parent), its cancel function
// and the timer.
func newFetchTimer(parent context.Context, d time.Duration) (context.Context, context.CancelFunc, *fetchTimer) {
	ctx, cancel := context.WithCancelCause(parent)
	ft := &fetchTimer{}
	ft.cancel.Store(&cancel)
	ft.t = time.AfterFunc(d, func() {
		if ft.state.CompareAndSwap(0, 1) {
			if c := ft.cancel.Load(); c != nil {
				(*c)(context.DeadlineExceeded)
			}
		}
	})
	stopAll := func() {
		ft.mu.Lock()
		ft.t.Stop()
		ft.state.CompareAndSwap(0, 2)
		ft.mu.Unlock()
		ft.cancel.Store(nil)
		cancel(nil)
	}
	return deadlineCtx{ctx, time.Now().Add(d), ft}, stopAll, ft
}

// fired reports whether the timeout expired.
func (ft *fetchTimer) fired() bool { return ft != nil && ft.state.Load() == 1 }

// stop stops the timer; false if it already fired.
func (ft *fetchTimer) stop() bool {
	if ft == nil {
		return true
	}
	ft.mu.Lock()
	ft.t.Stop()
	ft.state.CompareAndSwap(0, 2)
	ft.mu.Unlock()
	if ft.state.Load() != 2 {
		return false
	}
	ft.cancel.Store(nil) // the stream keeps its own reference
	return true
}

// reset pushes the timeout forward to d from now if the timer is still
// running (idle timeout for DestMedia streams).
func (ft *fetchTimer) reset(d time.Duration) {
	if ft == nil || d <= 0 {
		return
	}
	ft.mu.Lock()
	if ft.state.Load() == 0 {
		ft.t.Reset(d)
	}
	ft.mu.Unlock()
}

// timeoutErr turns the cancellation caused by an expired fetch timer into
// ErrTimeout.
func (ft *fetchTimer) timeoutErr(err error) error {
	if err != nil && ft.fired() && !errors.Is(err, ErrTooLarge) && !errors.Is(err, ErrDecompressionBomb) {
		return ErrTimeout
	}
	return err
}

// ContinueAsDownload turns the rest of a navigation response into a
// download body: the fetch timeout no longer applies (the caller watches
// for stalls and closes the stream), the body may grow to limit bytes,
// the body is no longer stored in the HTTP cache, and a body the network
// cut short ends with io.ErrUnexpectedEOF instead of io.EOF (so the
// download fails, and can be resumed, rather than completing with a
// truncated file). It reports false if the stream already failed or its
// timeout expired. Call it from the goroutine that owns the stream.
func (s *Stream) ContinueAsDownload(limit int64) bool {
	if s == nil || s.err != nil || limit <= 0 {
		return false
	}
	if !s.ft.stop() {
		return false
	}
	s.idleTimeout = 0
	s.limit = max(limit, s.limit)
	if lr, ok := s.raw.r.(*io.LimitedReader); ok {
		lr.N = s.limit + 1 - s.raw.n
	}
	if d, ok := s.r.(*lazyDecoder); ok {
		d.limit = s.limit
		switch r := d.r.(type) {
		case *brotli.Reader:
			r.SetLimit(s.limit)
		case *zstd.Reader:
			r.SetLimit(s.limit)
		}
	}
	s.store, s.acc, s.accOK = nil, nil, false
	s.strictEOF = true
	return true
}

// RawBytes reports the bytes of the body read from the network so far
// (before Content-Encoding decoding), prefix included.
func (s *Stream) RawBytes() int64 {
	if s == nil || s.raw == nil {
		return 0
	}
	return s.raw.n
}
