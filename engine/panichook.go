package engine

// PanicCount returns how many panics the page's event loop has recovered
// from so far (crash detection for test runners such as cmd/wpt). Call it
// inside Page.Do.
func (d *Doc) PanicCount() int {
	if d.ds == nil || d.ds.p == nil {
		return 0
	}
	return d.ds.p.panics
}
