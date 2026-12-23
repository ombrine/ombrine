package engine

import "browser/dom"

// Inline <style> elements still being parsed (HTML "update a style
// block" runs when the parser pops the element). The resolver neither
// reads the text of an open <style> nor parses it (style.Resolver
// StyleOpen): every streamed append used to re-read and re-parse the
// whole sheet (a 1.4 MB <style> allocated 5 GB; 2.8 MB ran out of
// memory). Once the parser has closed it, flushOpenStyles makes the next
// sync collect its sheet.

// styleOpen implements style.Resolver.StyleOpen, remembering the
// elements it reported open (at most the parser's open-element depth).
func (ds *docState) styleOpen(n *dom.Node) bool {
	if ds.parser == nil || ds.parseDone || !ds.parser.IsOpen(n) {
		return false
	}
	for _, o := range ds.openStyles {
		if o == n {
			return true
		}
	}
	ds.openStyles = append(ds.openStyles, n)
	return true
}

// flushOpenStyles re-collects the sheets once an element styleOpen
// reported is no longer open in the parser (closed, parsing finished or
// stopped, or a new parser).
func (ds *docState) flushOpenStyles() {
	if len(ds.openStyles) == 0 {
		return
	}
	keep := ds.openStyles[:0]
	closed := false
	for _, n := range ds.openStyles {
		if ds.parser != nil && !ds.parseDone && ds.parser.IsOpen(n) {
			keep = append(keep, n)
		} else {
			closed = true
		}
	}
	clear(ds.openStyles[len(keep):])
	ds.openStyles = keep
	if closed && ds.res != nil && !ds.unloaded {
		ds.res.StyleBlocksUpdated()
		ds.sheetsChanged()
	}
}
