package engine

import (
	"strings"
	"time"

	"browser/internal/secfetch"
	"browser/netload"
)

// Module scripts wait for their module graph (HTML "fetch the
// descendants of a module script and link"): once a module script's own
// source is in, webapi fetches everything it imports statically,
// concurrently and without blocking the event loop
// (webapi.Window.PrefetchModuleGraph); the script runs when the graph is
// complete, and linking then takes the sources from the module map.
// Without this, the js linker fetched each import synchronously in turn,
// with the loop blocked (10 imports of 300 ms: 3.4 s instead of 0.6 s).

// moduleGraphFetcher is implemented by webapi.Window.
type moduleGraphFetcher interface {
	PrefetchModuleGraph(url, src string, done func())
	PreloadModule(url string, done func(ok bool))
}

const (
	graphNone    = iota // not started
	graphPending        // fetching
	graphReady          // complete (or nothing to fetch)
)

// startModuleGraph starts fetching the graph of a module script whose
// own source is available (inline, or its fetch completed). It does
// nothing for classic scripts or if already started.
func (ds *docState) startModuleGraph(ps *pendingScript) {
	if !ps.module || ps.graph != graphNone {
		return
	}
	mg, ok := ds.win.(moduleGraphFetcher)
	if !ok || ds.unloaded || !ds.scripting {
		ps.graph = graphReady
		return
	}
	src, url := ps.src, ps.url
	if ps.fut != nil {
		if !ps.fut.ready() {
			return
		}
		resp := ps.fut.resp
		if ps.fut.err != nil || resp == nil || !resp.OK() || !secfetch.ScriptMIMEOK(resp) {
			ps.graph = graphReady // execFetched reports the failure
			return
		}
		s, err := netload.DecodeText(resp.Body, resp.Charset)
		if err != nil {
			s = netload.DecodeUTF8(resp.Body)
		}
		src, url = s, resp.URL.String()
	}
	ps.graph = graphPending
	// a blocking=render module script keeps rendering blocked until it
	// runs (HTML "render-blocking"): it runs in the task its graph
	// completes in, so no frame comes in between
	block := ps.el != nil && hasToken(strings.ToLower(ps.el.GetAttr("blocking")), "render") && !ds.loadFired
	if block {
		ds.renderBlockScripts++
	}
	mg.PrefetchModuleGraph(url, src, func() {
		ps.graph = graphReady
		ws := ps.graphWait
		ps.graphWait = nil
		for _, f := range ws {
			f()
		}
		if block {
			ds.renderBlockScripts--
		}
	})
}

// whenModuleReady runs fn once ps can execute: at once for classic
// scripts, after its module graph is fetched for module scripts (whose
// own fetch, if any, has completed).
func (ds *docState) whenModuleReady(ps *pendingScript, fn func()) {
	ds.startModuleGraph(ps)
	if !ps.module || ps.graph == graphReady || ps.graph == graphNone {
		fn()
		return
	}
	ps.graphWait = append(ps.graphWait, fn)
}

// scriptRenderBlocked reports whether a blocking=render module script is
// still fetching its graph: the document is render-blocked, so neither
// painting nor animation frame callbacks happen (bounded like stylesheet
// render blocking).
func (ds *docState) scriptRenderBlocked() bool {
	return ds.renderBlockScripts > 0 && !ds.loadFired && time.Since(ds.start) < renderBlockLimit
}
