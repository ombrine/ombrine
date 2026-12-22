package engine

import "time"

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
