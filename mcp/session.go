package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"sync"
	"sync/atomic"
	"time"
)

// Session is one agent session (a grant). stdio: the process. HTTP: an
// approved client (legacy: a Mcp-Session-Id session; modern: a grant
// keyed by token + clientInfo.name).
type Session struct {
	ID        string // random, 128-bit hex
	Label     string // client name for display (self-reported)
	Transport string // "stdio" or "http"
	Created   time.Time
	Data      any // owned by the application

	done      chan struct{}
	ctx       context.Context // cancelled on Close
	cancel    context.CancelFunc
	closeOnce sync.Once
	last      atomic.Int64 // unix nanoseconds of the last activity
	active    atomic.Int32 // requests in flight

	mu      sync.Mutex
	onClose []func()

	gateOnce sync.Once
	g        *gate
}

// NewSession returns a new live session.
func NewSession(transport, label string) *Session {
	var b [16]byte
	_, _ = rand.Read(b[:])
	s := &Session{
		ID:        hex.EncodeToString(b[:]),
		Label:     label,
		Transport: transport,
		Created:   time.Now(),
		done:      make(chan struct{}),
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.last.Store(s.Created.UnixNano())
	return s
}

// Done is closed when the session ends (Close, Stop, idle expiry, EOF).
func (s *Session) Done() <-chan struct{} { return s.done }

// Closed reports whether the session has ended.
func (s *Session) Closed() bool {
	select {
	case <-s.done:
		return true
	default:
		return false
	}
}

// Close ends the session: Done closes and in-flight requests of the
// session are cancelled. Idempotent.
func (s *Session) Close() {
	s.closeOnce.Do(func() {
		close(s.done)
		s.cancel()
		s.mu.Lock()
		fns := s.onClose
		s.onClose = nil
		s.mu.Unlock()
		for _, f := range fns {
			f()
		}
	})
}

// LastActive is the time of the session's last request activity.
func (s *Session) LastActive() time.Time { return time.Unix(0, s.last.Load()) }

func (s *Session) touch() { s.last.Store(time.Now().UnixNano()) }

// afterClose registers f to run when the session closes (immediately if
// it already has).
func (s *Session) afterClose(f func()) {
	s.mu.Lock()
	if s.Closed() {
		s.mu.Unlock()
		f()
		return
	}
	s.onClose = append(s.onClose, f)
	s.mu.Unlock()
}

// begin marks a request as started and returns a context that is also
// cancelled when the session closes; end must be called when done.
func (s *Session) begin(ctx context.Context) (context.Context, func()) {
	s.active.Add(1)
	s.touch()
	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(s.ctx, cancel)
	return ctx, func() {
		stop()
		cancel()
		s.touch()
		s.active.Add(-1)
	}
}

func (s *Session) gate(o *Options) *gate {
	s.gateOnce.Do(func() {
		s.g = &gate{
			max:    o.MaxConcurrent + o.MaxQueued,
			run:    make(chan struct{}, o.MaxConcurrent),
			rate:   o.RatePerSecond,
			burst:  float64(o.RateBurst),
			tokens: float64(o.RateBurst),
			last:   time.Now(),
		}
	})
	return s.g
}

// gate bounds the concurrent requests of a session and rate-limits its
// tools/call requests (token bucket).
type gate struct {
	mu       sync.Mutex
	admitted int // running + queued
	max      int
	run      chan struct{}

	rate, burst, tokens float64
	last                time.Time
}

// admit reserves a running-or-queued slot; false if the queue is full.
func (g *gate) admit() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.admitted >= g.max {
		return false
	}
	g.admitted++
	return true
}

func (g *gate) unadmit() {
	g.mu.Lock()
	g.admitted--
	g.mu.Unlock()
}

// acquire waits for a running slot (after admit). On error the caller
// must call unadmit.
func (g *gate) acquire(ctx context.Context) error {
	select {
	case g.run <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// release frees a running slot and the admission.
func (g *gate) release() {
	<-g.run
	g.unadmit()
}

// allowCall takes a token for one tools/call; if none is available it
// returns the time until one will be.
func (g *gate) allowCall(now time.Time) (bool, time.Duration) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.rate <= 0 {
		return true, 0
	}
	if el := now.Sub(g.last).Seconds(); el > 0 {
		g.tokens += el * g.rate
		if g.tokens > g.burst {
			g.tokens = g.burst
		}
	}
	g.last = now
	if g.tokens >= 1 {
		g.tokens--
		return true, 0
	}
	wait := time.Duration((1 - g.tokens) / g.rate * float64(time.Second))
	return false, wait
}
