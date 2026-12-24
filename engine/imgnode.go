package engine

import "browser/dom"

// Per-element image state and element lifetime.
//
// The document keeps the current request of a connected <img> in
// ds.imgNodes, a registry that animation and image-budget code iterate.
// An element that is not connected (a removed image, or new Image() with
// a src that was never inserted) keeps its current request in its own
// user data instead, so that the document never holds a strong reference
// to elements script dropped: they are collected with their subtrees and
// JS wrappers. Reads look in both places; setImgCurrent and parkImg move
// the state when an element is inserted or removed. The state on the node
// names its document (nodeOwner), so an element adopted into another
// document starts afresh there.

// nodeOwner identifies a document in node user data without referencing
// the docState (an adopted node must not keep its old document alive).
type nodeOwner struct{ _ byte } // not zero-size: distinct allocations

// imgReqKey is the node user data key of a detached element's current
// request.
const imgReqKey = "engine.imgReq"

// imgNodeReq is the current request (image cache key, "" for none) of an
// element that is not connected.
type imgNodeReq struct {
	owner *nodeOwner
	u     string
}

// nodeOwner returns ds's identity for node user data.
func (ds *docState) nodeOwner() *nodeOwner {
	if ds.owner == nil {
		ds.owner = &nodeOwner{}
	}
	return ds.owner
}

// imgCurrent returns the current request key of the <img> element n and
// whether it has one (ds.imgNodes for connected elements, user data for
// the others).
func (ds *docState) imgCurrent(n *dom.Node) (string, bool) {
	if u, ok := ds.imgNodes[n]; ok {
		return u, true
	}
	if r, _ := n.UserData(imgReqKey).(*imgNodeReq); r != nil && ds.owner != nil && r.owner == ds.owner {
		return r.u, true
	}
	return "", false
}

// setImgCurrent records u as the current request of n.
func (ds *docState) setImgCurrent(n *dom.Node, u string) {
	if n.IsConnected() {
		ds.registerImg(n, u)
		if n.UserData(imgReqKey) != nil {
			n.SetUserData(imgReqKey, nil)
		}
		return
	}
	ds.unregisterImg(n)
	n.SetUserData(imgReqKey, &imgNodeReq{owner: ds.nodeOwner(), u: u})
	ds.setImgHeld(n, "") // a detached element shows nothing (imghold.go)
}

// parkImg moves the current request of a removed element from the
// document's registry onto the element (nodeRemoved).
func (ds *docState) parkImg(n *dom.Node) {
	u, ok := ds.imgNodes[n]
	if !ok {
		return
	}
	ds.unregisterImg(n)
	n.SetUserData(imgReqKey, &imgNodeReq{owner: ds.nodeOwner(), u: u})
	ds.setImgHeld(n, "") // a detached element shows nothing (imghold.go)
}

// registerImg and unregisterImg maintain ds.imgNodes together with its
// index by request key, ds.imgByKey: work for one image (its arrival, a
// re-decode, an animation frame) visits the elements showing that image,
// not every <img> of the document.
func (ds *docState) registerImg(n *dom.Node, u string) {
	if old, ok := ds.imgNodes[n]; ok {
		if old == u {
			return
		}
		ds.unindexImg(n, old)
	}
	ds.imgNodes[n] = u
	set := ds.imgByKey[u]
	if set == nil {
		if ds.imgByKey == nil {
			ds.imgByKey = map[string]map[*dom.Node]struct{}{}
		}
		set = map[*dom.Node]struct{}{}
		ds.imgByKey[u] = set
	}
	set[n] = struct{}{}
}

func (ds *docState) unregisterImg(n *dom.Node) {
	if old, ok := ds.imgNodes[n]; ok {
		ds.unindexImg(n, old)
		delete(ds.imgNodes, n)
	}
}

func (ds *docState) unindexImg(n *dom.Node, u string) {
	if set := ds.imgByKey[u]; set != nil {
		delete(set, n)
		if len(set) == 0 {
			delete(ds.imgByKey, u)
		}
	}
}

// imgNodesOf returns the registered (connected when registered) <img>
// elements whose current request is key u. The map must not be modified;
// callers that change the registry while iterating copy it first.
func (ds *docState) imgNodesOf(u string) map[*dom.Node]struct{} {
	return ds.imgByKey[u]
}
