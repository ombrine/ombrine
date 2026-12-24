package engine

import "browser/dom"

// An <img> whose source changes keeps showing its old image until the new
// request completes, as in Chromium: ImageLoader::UpdateLayoutObject only
// hands the layout object the new image once it is complete (or when there
// was nothing shown), "to prevent flickering in the case where a dynamic
// change is happening between two images". A gallery or colour swatch that
// swaps src therefore never blanks while the next photo loads (slow phone
// networks). Script sees the new request at once (currentSrc, complete,
// naturalWidth), as in Chromium; only what is painted is held.
//
// The held entry is kept on the element's user data (like a detached
// element's current request, imgnode.go), so the document never holds a
// strong reference to the element; it is cleared when the new request
// completes or fails, when the source is removed, and when the element is
// removed from the document.

// imgHoldKey is the node user data key of the held image.
const imgHoldKey = "engine.imgHold"

// imgHoldRec is the image cache key an <img> keeps displaying while its
// current request is loading.
type imgHoldRec struct {
	owner *nodeOwner
	u     string
}

// imgHeld returns the key of the image n keeps showing ("" none).
func (ds *docState) imgHeld(n *dom.Node) string {
	if r, _ := n.UserData(imgHoldKey).(*imgHoldRec); r != nil && ds.owner != nil && r.owner == ds.owner {
		return r.u
	}
	return ""
}

// setImgHeld records that n keeps showing the image of key u ("" clears).
func (ds *docState) setImgHeld(n *dom.Node, u string) {
	if u == "" {
		if n.UserData(imgHoldKey) != nil {
			n.SetUserData(imgHoldKey, nil)
		}
		return
	}
	n.SetUserData(imgHoldKey, &imgHoldRec{owner: ds.nodeOwner(), u: u})
}

// heldImage returns the loaded image n keeps showing while its current
// request loads (ok false: none).
func (ds *docState) heldImage(n *dom.Node) (shownImg, *imgEntry, bool) {
	h := ds.imgHeld(n)
	if h == "" {
		return shownImg{}, nil, false
	}
	e := ds.images[h]
	if e == nil || e.state != imgOK || (e.img == nil && e.svg == nil) {
		return shownImg{}, nil, false
	}
	return shownImg{e.img, e.svg}, e, true
}

// displayedImage is what <img> element n displays with current request
// key: the loaded image of key, else, while key is loading, the image it
// holds (heldImage).
func (ds *docState) displayedImage(n *dom.Node, key string) shownImg {
	if s := ds.shownImage(key); s != (shownImg{}) {
		return s
	}
	if e := ds.images[key]; key != "" && e != nil && e.state == imgLoading {
		if s, _, ok := ds.heldImage(n); ok {
			return s
		}
	}
	return shownImg{}
}

// holdCandidate returns what n should keep showing when its current
// request changes from old (still current) to a new one: the image old
// shows, or the one n already holds while old loads (a second swap before
// the first completed). "" when n is not connected or shows nothing.
func (ds *docState) holdCandidate(n *dom.Node, old string) string {
	if !n.IsConnected() || old == "" {
		return ""
	}
	if ds.shownImage(old) != (shownImg{}) {
		return old
	}
	if e := ds.images[old]; e != nil && e.state == imgLoading {
		if _, _, ok := ds.heldImage(n); ok {
			return ds.imgHeld(n)
		}
	}
	return ""
}
