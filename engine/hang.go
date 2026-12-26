package engine

import (
	"sync/atomic"
	"time"
)

// Long-running scripts.
//
// A task's JS may run up to Config.ScriptTimeLimit (default 30 s: proof
// of work challenges and slow bootstraps take several seconds in this
// VM) before it is terminated. The page's event loop runs on its own
// goroutine, so the UI stays responsive meanwhile; it can poll Busy to
// show a "page unresponsive" notice and call StopScript (Stop, Navigate
// and Reload also stop a script that has been running for a while).

const (
	defaultScriptTimeLimit = 30 * time.Second
	// hungStop is how long a task must have been running for Stop,
	// Navigate and Reload to interrupt its script.
	hungStop = time.Second
)

// Busy reports how long the event loop has been running its current task
// (0 when it is idle). Goroutine-safe.
func (p *Page) Busy() time.Duration {
	if p.sec.inDialog.Load() {
		return 0 // waiting for the user to answer a dialog, not hung
	}
	s := p.busySince.Load()
	if s == 0 {
		return 0
	}
	return time.Since(time.Unix(0, s))
}

// StopScript interrupts the script of the task the event loop is running
// (the "stop script" action of a page-unresponsive notice): it throws an
// uncatchable termination at the next VM check. Goroutine-safe; it does
// nothing while the loop is idle.
func (p *Page) StopScript() {
	p.sec.stops.Add(1)
	if p.Busy() == 0 {
		return
	}
	ds := p.taskDoc.Load()
	if ds == nil {
		ds = p.running.Load()
	}
	if ds != nil {
		ds.interrupt("script stopped by the user")
	}
}

// stopHungScript runs StopScript when the current task has been running
// for at least hungStop.
func (p *Page) stopHungScript() {
	if p.Busy() >= hungStop {
		p.StopScript()
	}
}

// markBusy and markIdle bracket the work of one event-loop iteration.
func (p *Page) markBusy() { p.busySince.Store(time.Now().UnixNano()) }
func (p *Page) markIdle() { p.busySince.Store(0) }

// pageAbandon is the state of Abandon.
type pageAbandon struct {
	frozen atomic.Bool  // no more document tasks, timers
	taskAt atomic.Int64 // busySince of the task running when Abandon was called
}

// Abandon is for a caller that gives up waiting for the page (headless
// -timeout; Chrome's --timeout likewise issues a stop): loading stops,
// the running script is terminated, style resolution of the running task
// stops early, and the page is frozen: queued and later document tasks
// and timers no longer run. Browser-control tasks (Snapshot, Do) still
// run, so a following Snapshot renders what is there. Goroutine-safe.
func (p *Page) Abandon() {
	p.ab.taskAt.Store(p.busySince.Load())
	p.ab.frozen.Store(true)
	p.mu.Lock()
	p.queue.freeze()
	p.mu.Unlock()
	p.Stop()
	p.StopScript()
}

// aborting reports whether the page is closing outside its bounded closeUnload
// window, so long host work (style resolution, layout) should stop early.
func (p *Page) aborting() bool {
	return p.closing.Load() && !p.inCloseUnload.Load()
}

// chainStyleInterrupt makes the document's style resolution and layout
// (via dom.Document.InterruptHook) also stop early while the task that
// was running when Abandon was called still runs, or when the page is
// closing.
func (ds *docState) chainStyleInterrupt() {
	p := ds.p
	aborted := func() bool {
		if p.aborting() {
			return true
		}
		if at := p.ab.taskAt.Load(); at != 0 && p.ab.frozen.Load() && p.busySince.Load() == at {
			return true
		}
		return false
	}
	eng := ds.res.Engine
	inner := eng.Interrupt
	eng.Interrupt = func() bool {
		if aborted() {
			return true
		}
		return inner != nil && inner()
	}
	if ds.doc != nil {
		docInner := ds.doc.InterruptHook
		ds.doc.InterruptHook = func() bool {
			if aborted() {
				return true
			}
			return docInner != nil && docInner()
		}
	}
}
