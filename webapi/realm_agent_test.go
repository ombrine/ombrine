package webapi_test

import "testing"

// TestSameOriginFramesShareSymbolRegistry: same-origin frames of a page
// are one agent, so Symbol.for returns the same symbol in every realm
// (one global symbol registry per agent, as in browsers).
func TestSameOriginFramesShareSymbolRegistry(t *testing.T) {
	p, c := newFramePair(t)
	c.Run(`var early = Symbol.for('before-join')`)
	p.Expect(`var W = frames[0]; [Symbol.for('k') === W.Symbol.for('k'), Symbol.keyFor(W.Symbol.for('k2')), W.Symbol.for('before-join') === W.early].join()`, "true,k2,true")
	c.Expect(`Symbol.for('k') === parent.Symbol.for('k')`, "true")
}
