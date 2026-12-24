package netload

import (
	"context"
	"io"
	"sync"
	"sync/atomic"
	"time"
)

// The context of an exchange, as net/http gets it.
//
// The transport keeps contexts made from a request's for longer than
// the request lasts. A request that needs a connection is queued with a
// context for its dial ("we retain the request context's values"); with
// MaxConnsPerHost reached it waits in a second queue as well, and when
// a connection that became idle serves it, it stays in that queue, with
// its context, until a connection of the host closes: for as long as
// the pool's connections live, which is at least the idle timeout
// after the last use. A dial also goes on after its request has ended.
// The context a fetch comes with carries the hooks of whoever asked
// (the engine's content security policy and auth prompt hooks, its
// resource timing, the trace of the fetch), and those reach a document:
// a closed page stayed in memory for as long as a connection of its
// pool was alive.
//
// So net/http never sees the request's context. It gets a hopContext,
// which is done when the request's context is, with the same error, and
// answers Value from it while the exchange lasts: everything a dial,
// the proxy function or a trace asks for is there as before. Once the
// exchange is over (release) it is done and answers only what the dial
// path itself needs: the dialInfo, which the address checks of a dial
// still under way rely on. Whatever the transport keeps then keeps
// nothing of the request.
//
// It has no timer of its own: the deadline it reports is the request's,
// which for a fetch is advice for a dial and not the end of the body
// (download.go fetchTimer).
type hopContext struct {
	values   context.Context // the dialInfo
	deadline time.Time       // the request's, if timed
	timed    bool
	req      atomic.Pointer[hopRequestContext] // until release

	mu    sync.Mutex
	done  chan struct{}
	err   error
	after []*hopAfterFunc // what package context registered for derived contexts
}

type hopRequestContext struct{ ctx context.Context }

type hopAfterFunc struct{ f func() }

func (c *hopContext) Deadline() (time.Time, bool) { return c.deadline, c.timed }

func (c *hopContext) Done() <-chan struct{} { return c.done }

func (c *hopContext) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

func (c *hopContext) Value(key any) any {
	if v := c.values.Value(key); v != nil {
		return v // the same dialInfo the request's context has
	}
	if r := c.req.Load(); r != nil {
		return r.ctx.Value(key)
	}
	return nil
}

// AfterFunc is how package context attaches a derived context to one
// that is not its own (without it, it would start a goroutine for every
// context the transport derives): f runs once c is done, unless stop is
// called first (it then reports true).
func (c *hopContext) AfterFunc(f func()) (stop func() bool) {
	e := &hopAfterFunc{f: f}
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		go f()
		return func() bool { return false }
	}
	c.after = append(c.after, e)
	c.mu.Unlock()
	return func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for i, x := range c.after {
			if x == e {
				last := len(c.after) - 1
				c.after[i], c.after[last] = c.after[last], nil
				c.after = c.after[:last]
				return true
			}
		}
		return false
	}
}

// end makes c done with err, once.
func (c *hopContext) end(err error) {
	c.mu.Lock()
	if c.err != nil {
		c.mu.Unlock()
		return
	}
	c.err = err
	close(c.done)
	after := c.after
	c.after = nil
	c.mu.Unlock()
	for _, e := range after {
		e.f() // package context's: it cancels the derived context
	}
}

// newHopContext returns the context for the exchange of a request whose
// context is ctx (which holds di), and release, to be called when the
// exchange is over (the response body closed, or no response): the
// context is then done and holds nothing of ctx.
func newHopContext(ctx context.Context, di *dialInfo) (*hopContext, func()) {
	c := &hopContext{values: context.WithValue(context.Background(), dialInfoKey{}, di), done: make(chan struct{})}
	c.deadline, c.timed = ctx.Deadline()
	c.req.Store(&hopRequestContext{ctx})
	stop := context.AfterFunc(ctx, func() {
		if r := c.req.Load(); r != nil {
			if err := r.ctx.Err(); err != nil {
				c.end(err)
				return
			}
		}
		c.end(context.Canceled)
	})
	var once sync.Once
	return c, func() {
		once.Do(func() {
			stop()
			stop = nil // it holds ctx
			c.req.Store(nil)
			c.end(context.Canceled)
		})
	}
}

// hopBody is the body of a response sent with a hopContext: closing it
// ends the exchange.
type hopBody struct {
	io.ReadCloser
	release func()
}

func (b *hopBody) Close() error {
	err := b.ReadCloser.Close()
	b.release()
	return err
}
