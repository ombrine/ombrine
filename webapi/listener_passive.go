package webapi

import "browser/dom"

// defaultPassive implements the DOM "default passive value": wheel,
// mousewheel, touchstart and touchmove listeners on the Window, the
// document, its document element or its body are passive unless
// registered with an explicit passive member (the scroll-blocking
// listener intervention every browser ships), so their preventDefault
// does not cancel scrolling or browser zoom.
func defaultPassive(typ string, t dom.EventTarget) bool {
	switch typ {
	case "wheel", "mousewheel", "touchstart", "touchmove":
	default:
		return false
	}
	switch x := t.(type) {
	case *Window:
		return true
	case *dom.Node:
		if x.Type == dom.DocumentNode {
			return true
		}
		if x.Type != dom.ElementNode || x.OwnerDocument == nil {
			return false
		}
		d := x.OwnerDocument
		return x == d.DocumentElement() || x == d.Body()
	}
	return false
}
