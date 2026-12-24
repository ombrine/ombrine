package webgl

import (
	"sync"
	"time"
)

// Budget defaults.
const (
	// DefaultContextBudget bounds the bytes of buffers, textures,
	// renderbuffers and the drawing buffer of one context.
	DefaultContextBudget = 1 << 30
	// DefaultPageBudget bounds the bytes of all contexts of a page.
	DefaultPageBudget = 3 << 29 // 1.5 GiB
	// MaxContextsPerPage is the live context limit of a page: creating
	// one more loses the oldest (as Chrome does).
	MaxContextsPerPage = 16

	lossWindow      = 2 * time.Minute
	lossesToBlock   = 3
	blockDuration   = time.Minute
	abortWindow     = 30 * time.Second
	abortsToLose    = 3
	defaultDeadline = 2 * time.Second
)

// Page is the state shared by the WebGL contexts of one page (one
// Window: a worker has its own Page). All its contexts must be driven by
// the same goroutine, because eviction loses another context
// synchronously.
type Page struct {
	mu           sync.Mutex
	limit, used  int64
	contexts     []*Context // live contexts in creation order
	losses       []time.Time
	blockedUntil time.Time
	// Now is the clock (tests may replace it); nil means time.Now.
	Now func() time.Time
	// Disabled makes New fail with ErrDisabled (the WebGL pref).
	Disabled bool
}

// NewPage returns a Page with the given memory budget (0: the default).
func NewPage(limit int64) *Page {
	if limit <= 0 {
		limit = DefaultPageBudget
	}
	return &Page{limit: limit}
}

func (p *Page) now() time.Time {
	if p.Now != nil {
		return p.Now()
	}
	return time.Now()
}

// ReleaseAll releases every live context of the page (the window
// closed): their storage is freed without events, and later context
// creation fails.
func (p *Page) ReleaseAll() {
	p.mu.Lock()
	live := append([]*Context(nil), p.contexts...)
	p.Disabled = true
	p.mu.Unlock()
	for _, c := range live {
		c.Release()
	}
}

// Used returns the bytes charged to the page.
func (p *Page) Used() int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.used
}

// Live returns the number of live (not lost) contexts of the page.
func (p *Page) Live() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.contexts)
}

// Blocked reports whether context creation is currently blocked.
func (p *Page) Blocked() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.now().Before(p.blockedUntil)
}

// recordLoss notes an abuse loss (watchdog or panic) and blocks creation
// after lossesToBlock losses within lossWindow.
func (p *Page) recordLoss() {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	keep := p.losses[:0]
	for _, t := range p.losses {
		if now.Sub(t) < lossWindow {
			keep = append(keep, t)
		}
	}
	p.losses = append(keep, now)
	if len(p.losses) >= lossesToBlock {
		p.blockedUntil = now.Add(blockDuration)
		p.losses = p.losses[:0]
	}
}

// register adds c and returns the contexts to evict.
func (p *Page) register(c *Context) []*Context {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.contexts = append(p.contexts, c)
	var evict []*Context
	for len(p.contexts) > MaxContextsPerPage {
		evict = append(evict, p.contexts[0])
		p.contexts = p.contexts[1:]
	}
	return evict
}

func (p *Page) unregister(c *Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for i, x := range p.contexts {
		if x == c {
			p.contexts = append(p.contexts[:i], p.contexts[i+1:]...)
			return
		}
	}
}

func (p *Page) charge(n int64) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if n > 0 && p.used+n > p.limit {
		return false
	}
	p.used += n
	if p.used < 0 {
		p.used = 0
	}
	return true
}

// charge reserves n bytes in the context and page budgets.
func (c *Context) charge(n int64) bool {
	if n <= 0 {
		c.uncharge(-n)
		return true
	}
	if c.bufCharged+n > c.budget {
		return false
	}
	if !c.page.charge(n) {
		return false
	}
	c.bufCharged += n
	return true
}

// uncharge releases n bytes.
func (c *Context) uncharge(n int64) {
	if n <= 0 {
		return
	}
	if n > c.bufCharged {
		n = c.bufCharged
	}
	c.bufCharged -= n
	c.page.charge(-n)
}

// Charged returns the bytes charged by the context.
func (c *Context) Charged() int64 { return c.bufCharged }
