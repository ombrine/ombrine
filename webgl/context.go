package webgl

import (
	"fmt"
	"runtime"
	"time"
)

// New creates a rendering context. It fails with ErrPerformanceCaveat
// when failIfMajorPerformanceCaveat is set (this is a software renderer),
// ErrDisabled when the page disables WebGL and ErrBlocked after repeated
// context losses. Creating a context beyond MaxContextsPerPage loses the
// page's oldest context.
func New(o Options) (*Context, error) {
	if o.Version != WebGL2 {
		o.Version = WebGL1
	}
	gpu := o.GPU
	o.GPU = nil // owned by the context (closed on every failure)
	if o.Attributes.FailIfMajorPerformanceCaveat && gpu == nil {
		return nil, ErrPerformanceCaveat
	}
	if o.Attributes.PowerPreference == "" {
		o.Attributes.PowerPreference = "default"
	}
	if o.Page == nil {
		o.Page = NewPage(0)
	}
	if o.Page.Disabled || o.Page.Blocked() {
		if gpu != nil {
			gpu.Close()
		}
		if o.Page.Disabled {
			return nil, ErrDisabled
		}
		return nil, ErrBlocked
	}
	if o.DrawDeadline <= 0 {
		o.DrawDeadline = defaultDeadline
	}
	if o.ContextBudget <= 0 {
		o.ContextBudget = DefaultContextBudget
	}
	if o.Workers <= 0 {
		o.Workers = runtime.GOMAXPROCS(0)
	}
	c := &Context{
		version: o.Version,
		attrs:   o.Attributes,
		page:    o.Page,
		opts:    o,
		gen:     1,
		budget:  o.ContextBudget,
		ext:     map[string]bool{},
		objs:    map[Object]struct{}{},
		created: o.Page.now(),
	}
	if c.gpu = openGPU(c, gpu); c.gpu == nil && o.Attributes.FailIfMajorPerformanceCaveat {
		return nil, ErrPerformanceCaveat
	}
	c.initDrawingBuffer(o.Width, o.Height)
	if c.gpu != nil && !c.gpu.started() {
		// the helper failed at once: software (silently)
		c.gpu.close()
		c.gpu = nil
		if o.Attributes.FailIfMajorPerformanceCaveat {
			c.freeDrawingBuffer()
			return nil, ErrPerformanceCaveat
		}
		c.initDrawingBuffer(o.Width, o.Height)
	}
	w, h := c.DrawingBufferSize()
	c.resetState(int32(w), int32(h))
	for _, e := range o.Page.register(c) {
		e.loseContext(LossEvicted)
	}
	return c, nil
}

// loseContext loses the context (no-op if already lost).
func (c *Context) loseContext(r LossReason) {
	if c.lost {
		return
	}
	c.lost = true
	c.lossReason = r
	if c.gpu != nil {
		c.gpu.onLoss()
	}
	if c.lossDetail == "" {
		c.lossDetail = r.String()
	}
	c.lostErr = true
	c.errs = c.errs[:0]
	// Free all storage: objects of a lost context are unusable.
	for o := range c.objs {
		freeStorage(o)
	}
	clear(c.objs)
	for lp := range c.machProgs {
		lp.fsMu.Lock()
		lp.vsM, lp.fsM, lp.machBytes = nil, nil, 0
		lp.fsMu.Unlock()
	}
	c.machProgs = nil
	c.tfActive = nil
	c.pipe = pipeline{} // scratch and the last draw's texture bindings
	c.freeDrawingBuffer()
	c.uncharge(c.bufCharged)
	c.pendingQ, c.pendingS = nil, nil
	c.page.unregister(c)
	switch r {
	case LossDrawAbuse, LossPanic, LossGPU:
		c.page.recordLoss()
	}
	if c.OnLost != nil {
		c.OnLost(r)
	}
}

// LoseContext implements WEBGL_lose_context.loseContext: the context is
// lost (OnLost is called) and may be restored with RestoreContext. It is
// INVALID_OPERATION when already lost.
func (c *Context) LoseContext() {
	if c.lost {
		// errors are normally dropped while lost; this one is required
		c.lostErrPending = INVALID_OPERATION
		return
	}
	c.loseContext(LossExtension)
}

// LossReason returns why the context was lost (LossNone if it is not).
func (c *Context) LossReason() LossReason {
	if !c.lost {
		return LossNone
	}
	return c.lossReason
}

// CanRestore reports whether RestoreContext may succeed: the context was
// lost through WEBGL_lose_context, or by a GPU helper failure (restored
// in software; other implementation losses are final).
func (c *Context) CanRestore() bool { return c.lost && c.canRestoreLoss() }

// RestoreContext restores a context lost with LoseContext: every object
// of the old generation becomes invalid, state is reset and the drawing
// buffer reallocated. It returns false (and records INVALID_OPERATION,
// readable after the restore) when the context is not lost by the
// extension, or when creation is blocked.
func (c *Context) RestoreContext() bool {
	if !c.CanRestore() || c.page.Blocked() {
		if !c.lost {
			c.setError(INVALID_OPERATION)
		} else {
			c.lostErrPending = INVALID_OPERATION
		}
		return false
	}
	c.lost = false
	c.lostErr = false
	c.lossReason = LossNone
	c.lossDetail = ""
	c.gen++
	c.errs = c.errs[:0]
	c.aborts = nil
	// extensions must be requested again (WEBGL_lose_context excepted:
	// pages keep using the object they obtained before the loss)
	lc := c.ext["WEBGL_lose_context"]
	clear(c.ext)
	if lc {
		c.ext["WEBGL_lose_context"] = true
	}
	c.initDrawingBuffer(c.opts.Width, c.opts.Height)
	w, h := c.DrawingBufferSize()
	c.resetState(int32(w), int32(h))
	for _, e := range c.page.register(c) {
		e.loseContext(LossEvicted)
	}
	return true
}

// Release frees the context (canvas collected or page closed): it is lost
// without an event and leaves the page's live list.
func (c *Context) Release() {
	on := c.OnLost
	c.OnLost = nil
	c.loseContext(LossMemory)
	c.OnLost = on
}

// LossDetail describes why the context was lost ("" when it is not).
func (c *Context) LossDetail() string {
	if !c.lost {
		return ""
	}
	return c.lossDetail
}

// SetOnWarning sets a callback for implementation warnings (aborted
// draws), which the bindings print to the console.
func (c *Context) SetOnWarning(f func(string)) { c.onWarn = f }

func (c *Context) warn(s string) {
	if c.onWarn != nil {
		c.onWarn(s)
	}
}

// losePanic loses the context after an internal error.
func (c *Context) losePanic(what string, v any) {
	c.lossDetail = fmt.Sprintf("internal error in %s: %v", what, v)
	c.loseContext(LossPanic)
}

// noteAbort records an aborted draw (why: the budget that ran out) and
// loses the context after abortsToLose aborts within abortWindow.
func (c *Context) noteAbort(why string) {
	c.warn("draw call aborted: " + why)
	now := c.page.now()
	keep := c.aborts[:0]
	for _, t := range c.aborts {
		if now.Sub(t) < abortWindow {
			keep = append(keep, t)
		}
	}
	c.aborts = append(keep, now)
	if len(c.aborts) >= abortsToLose {
		c.lossDetail = fmt.Sprintf("%d draw calls in %v were aborted (last: %s)", len(c.aborts), abortWindow, why)
		c.loseContext(LossDrawAbuse)
	}
}

// SetDrawDeadline changes the per-draw wall-clock budget (tests).
func (c *Context) SetDrawDeadline(d time.Duration) {
	if d > 0 {
		c.opts.DrawDeadline = d
	}
}
