package engine

import (
	"net/url"
	"strings"

	"browser/netload"
)

// Local network access (netload/localnet.go): every document has the IP
// address space it was loaded from, fixed when it is created, and passes
// it with each of its requests (netload.Request.InitiatorAddressSpace).
// about:blank and about:srcdoc documents inherit their creator's space;
// netload cannot tell it from the URL (a public frame's srcdoc child
// inside a loopback page would otherwise get the top-level page's
// space), and the loader's host records are global and mutable (a page
// that floods them could make its own host look loopback later).

// docAddrSpace is the address space of a new document at u: creator is
// the document it inherits from (about:blank/srcdoc, blob:).
func docAddrSpace(l *netload.Loader, u *url.URL, creator *docState, failed bool) netload.AddressSpace {
	inherit := func() netload.AddressSpace {
		if creator != nil && creator.addrSpace != netload.AddressUnknown {
			return creator.addrSpace
		}
		return netload.AddressPublic
	}
	if failed || u == nil {
		return netload.AddressPublic
	}
	if n := aboutName(u); n == "blank" || n == "srcdoc" {
		return inherit()
	}
	switch strings.ToLower(u.Scheme) {
	case "file":
		return netload.AddressLoopback
	case "http", "https":
		if l != nil {
			return l.HostAddressSpace(u.Hostname())
		}
	case "blob":
		if creator != nil {
			return inherit()
		}
		if inner, err := url.Parse(u.Opaque); err == nil && l != nil && (inner.Scheme == "http" || inner.Scheme == "https") {
			return l.HostAddressSpace(inner.Hostname())
		}
	}
	return netload.AddressPublic // data:, internal pages, other schemes
}

// adoptResponseAddrSpace refines the space of an http(s) document with
// the address its response came from: the more public of that and the
// host record (a host seen at a public address stays public, as in
// netload's host records, but the document keeps its space even if the
// records later forget or change it).
func (ds *docState) adoptResponseAddrSpace(resp *netload.Response, err error) {
	if err != nil || resp == nil || resp.AddressSpace == netload.AddressUnknown || ds.url == nil {
		return
	}
	switch strings.ToLower(ds.url.Scheme) {
	case "http", "https":
	default:
		return
	}
	if publicness(resp.AddressSpace) > publicness(ds.addrSpace) {
		ds.addrSpace = resp.AddressSpace
	}
}

func publicness(s netload.AddressSpace) int {
	switch s {
	case netload.AddressPublic:
		return 3
	case netload.AddressPrivate:
		return 2
	case netload.AddressLoopback:
		return 1
	}
	return 0
}

// initiatorSpace is the address space to pass for a request started by
// ds (unknown for a nil document: browser-initiated).
func (ds *docState) initiatorSpace() netload.AddressSpace {
	if ds == nil {
		return netload.AddressUnknown
	}
	return ds.addrSpace
}

// AddressSpace reports the document's address space to webapi
// (webapi.AddressSpacer) for fetch, XHR, WebSocket and script requests.
func (h *host) AddressSpace() netload.AddressSpace { return h.ds.addrSpace }
