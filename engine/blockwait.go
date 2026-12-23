package engine

import "time"

// blockingWaiter is implemented by webapi.Window: a wait of the event
// loop that gives up when the script it happens in is interrupted.
type blockingWaiter interface {
	AwaitBlocking(done <-chan struct{}, d time.Duration) bool
}

// waitBlocking waits up to d for f while the parser blocks the event loop
// (a parser-blocking script, a script-blocking style sheet). When
// document.write wrote the element, the loop is inside that script: the
// wait then ends at an interrupt of it (Stop, page close, the script time
// limit) instead of holding the loop for up to d past them. It reports
// whether f completed.
func (ds *docState) waitBlocking(f *future, d time.Duration) bool {
	if bw, ok := ds.win.(blockingWaiter); ok {
		// (a fetch resolves when ds.ctx ends: that is no completion)
		return bw.AwaitBlocking(f.done, d) && ds.ctx.Err() == nil
	}
	return f.wait(ds.ctx, d)
}
