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
		ds.imgNodes[n] = u
		if n.UserData(imgReqKey) != nil {
			n.SetUserData(imgReqKey, nil)
		}
		return
	}
	delete(ds.imgNodes, n)
	n.SetUserData(imgReqKey, &imgNodeReq{owner: ds.nodeOwner(), u: u})
}

// parkImg moves the current request of a removed element from the
// document's registry onto the element (nodeRemoved).
func (ds *docState) parkImg(n *dom.Node) {
	u, ok := ds.imgNodes[n]
	if !ok {
		return
	}
	delete(ds.imgNodes, n)
	n.SetUserData(imgReqKey, &imgNodeReq{owner: ds.nodeOwner(), u: u})
}
