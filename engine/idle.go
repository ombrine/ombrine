package engine

import "time"

// Idle periods (requestIdleCallback): when the event loop has no task to
// run, no due timer and no rendering step due, it runs the documents'
// idle callbacks with a deadline before the next timer or rendering step,
// at most 50 ms away (W3C Cooperative Scheduling of Background Tasks).

// idleRunner is implemented by script windows with requestIdleCallback
// (webapi.Window).
type idleRunner interface {
	SetIdleDriven()
	HasIdleCallbacks() bool
	RunIdleCallbacks(deadline time.Time)
}

const (
	maxIdlePeriod = 50 * time.Millisecond
	minIdlePeriod = time.Millisecond
)

// markIdleDriven tells a new script window that the page runs its idle
// periods.
func markIdleDriven(w scriptWindow) {
	if ir, ok := w.(idleRunner); ok {
		ir.SetIdleDriven()
	}
}

// idlePeriod runs one idle period if a document has idle callbacks; it
// reports whether any ran.
func (p *Page) idlePeriod() bool {
	if p.queueLen() > 0 {
		return false
	}
	var runners []idleRunner
	var docs []*docState
	for _, ds := range p.allDocs() {
		if ds.unloaded {
			continue
		}
		if ir, ok := ds.win.(idleRunner); ok && ir.HasIdleCallbacks() {
			runners = append(runners, ir)
			docs = append(docs, ds)
		}
	}
	if len(runners) == 0 {
		return false
	}
	now := time.Now()
	deadline := now.Add(maxIdlePeriod)
	for _, ds := range p.allDocs() {
		if dl, ok := ds.win.NextTimerDeadline(); ok && dl.Before(deadline) {
			deadline = dl
		}
		if t, ok := ds.nextAnimation(); ok && t.Before(deadline) {
			deadline = t
		}
	}
	if p.wantsFrame() {
		if t := now.Add(p.frameWait()); t.Before(deadline) {
			deadline = t
		}
	}
	if deadline.Sub(now) < minIdlePeriod {
		return false
	}
	for i, ir := range runners {
		ds := docs[i]
		if ds.unloaded || p.queueLen() > 0 {
			break
		}
		p.safely("idle callbacks", func() { ir.RunIdleCallbacks(deadline) })
		if !ds.unloaded {
			p.safely("microtasks", ds.checkpoint)
		}
	}
	return true
}
