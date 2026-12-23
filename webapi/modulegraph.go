package webapi

import (
	"context"
	"fmt"
	"time"

	"browser/js/syntax"
	"browser/netload"
)

// Module graph fetching (HTML "fetch the descendants of a module script").
//
// The js runtime links a module graph synchronously: for every static
// import it asks moduleLoader.LoadModule for the source, one module at a
// time, on the event loop. Fetching each module only when the linker
// reaches it serializes the graph's network round trips and blocks the
// loop for all of them. PrefetchModuleGraph fetches the graph ahead, as
// browsers do: once a module's source is known, all its static imports
// are requested at once, each fetched module's imports as soon as it
// arrives, while the event loop keeps running; the engine runs the
// module script when the whole graph is in. LoadModule then takes the
// sources from this map instead of the network.
//
// The fetches are the ones LoadModule makes (scriptFetcher: CORS mode,
// strict MIME check, the loader's address-space, mixed content and size
// rules); specifiers are resolved on the loop by moduleLoader.ResolveModule
// (import maps, base URL). The map is keyed by URL, so a module shared by
// several graphs (or preloaded by <link rel=modulepreload>) is fetched
// once. It is a cache in front of LoadModule: a module the prefetch did
// not get (a limit, a resolution that changed) is still fetched by
// LoadModule itself, and a failed fetch fails at link time with the same
// generic error as before.
//
// Bounds: maxModEntries modules and maxModBytes of unconsumed source per
// window (beyond them nothing more is prefetched), modFetchPerHost
// fetches in flight per HTTP/1.1 origin (modFetchConcurrency for HTTP/2), maxModRequests imports considered per module. A
// consumed entry drops its text and keeps only its import list.

const (
	maxModEntries       = 2000
	maxModBytes         = 64 << 20
	modFetchConcurrency = 16 // per origin speaking HTTP/2
	modFetchPerHost     = 6  // per HTTP/1.1 origin, as browsers
	maxModRequests      = 1000
)

// modEntry is one module of the map.
type modEntry struct {
	ch chan struct{} // closed when text/err/reqs are set (fetch goroutine)

	text string
	err  error
	reqs []string // static import specifiers, in source order

	// loop goroutine only
	finished bool     // the completion task ran
	consumed bool     // LoadModule took the text
	waiters  []func() // run by the completion task
}

// modMap is a window's module map in progress.
type modMap struct {
	entries map[string]*modEntry
	bytes   int                      // unconsumed source bytes
	sem     map[string]chan struct{} // per origin (scheme://host)
}

// PrefetchModuleGraph fetches the modules reachable from the module at
// url (whose source is src) by static imports, concurrently, without
// blocking the event loop. done runs on the event loop once every module
// of the graph is fetched or failed (at once if there is nothing to
// fetch). Called on the event loop.
func (w *Window) PrefetchModuleGraph(url, src string, done func()) {
	g := &graphWalk{w: w, done: done, seen: map[string]bool{url: true}}
	g.pending++
	ctx := w.ctx
	go func() {
		reqs := moduleRequests(ctx, url, src)
		w.host.PostTask("networking", func() {
			if !w.halted() {
				g.expand(url, reqs)
			}
			g.finish()
		})
	}()
}

// PreloadModule implements <link rel=modulepreload>: it fetches the
// module at url into the module map (and its static imports, as
// browsers do) and calls done on the event loop with whether the module
// itself was fetched. Called on the event loop.
func (w *Window) PreloadModule(url string, done func(ok bool)) {
	e := w.modFetch(url)
	if e == nil {
		// over the limits
		w.host.PostTask("networking", func() { done(false) })
		return
	}
	g := &graphWalk{w: w, done: func() {}, seen: map[string]bool{url: true}}
	g.pending++
	g.whenFinished(e, func() {
		done(e.err == nil)
		if !w.halted() {
			g.expand(url, e.reqs)
		}
		g.finish()
	})
}

// graphWalk tracks one graph prefetch.
type graphWalk struct {
	w       *Window
	done    func()
	seen    map[string]bool
	pending int
}

func (g *graphWalk) finish() {
	g.pending--
	if g.pending == 0 && g.done != nil {
		d := g.done
		g.done = nil
		d()
	}
}

// expand starts (or joins) the fetches of the modules referrer imports.
func (g *graphWalk) expand(referrer string, reqs []string) {
	ml := &moduleLoader{w: g.w}
	for _, spec := range reqs {
		u, err := ml.ResolveModule(spec, referrer)
		if err != nil || g.seen[u] {
			continue // a resolution error fails at link time
		}
		g.seen[u] = true
		e := g.w.modFetch(u)
		if e == nil {
			continue // limits: LoadModule fetches it
		}
		g.pending++
		g.whenFinished(e, func() {
			if e.err == nil && !g.w.halted() {
				g.expand(u, e.reqs)
			}
			g.finish()
		})
	}
}

// whenFinished runs fn on the loop once e's completion task has run.
func (g *graphWalk) whenFinished(e *modEntry, fn func()) {
	if e.finished {
		fn()
		return
	}
	e.waiters = append(e.waiters, fn)
}

// modFetch returns the map entry of url, starting its fetch if it has
// none; nil when the map is full.
func (w *Window) modFetch(u string) *modEntry {
	m := &w.mods
	if e := m.entries[u]; e != nil {
		return e
	}
	if len(m.entries) >= maxModEntries || m.bytes >= maxModBytes {
		return nil
	}
	pu, err := netload.ParseURL(u)
	if err != nil {
		return nil
	}
	if m.entries == nil {
		m.entries = map[string]*modEntry{}
		m.sem = map[string]chan struct{}{}
	}
	ok := pu.Scheme + "://" + pu.Host
	if m.sem[ok] == nil {
		n := modFetchPerHost
		if ld := w.host.Loader(); ld != nil && ld.Multiplexed(pu) {
			n = modFetchConcurrency
		}
		m.sem[ok] = make(chan struct{}, n)
	}
	e := &modEntry{ch: make(chan struct{})}
	m.entries[u] = e
	fetch := w.scriptFetcher(pu, true, CORSAnonymous)
	ctx, sem := w.ctx, m.sem[ok]
	go func() {
		defer func() {
			if r := recover(); r != nil {
				e.text, e.err, e.reqs = "", fmt.Errorf("internal error: %v", r), nil
			}
			close(e.ch)
			w.host.PostTask("networking", func() {
				e.finished = true
				if e.err == nil && !e.consumed {
					m.bytes += len(e.text)
				}
				ws := e.waiters
				e.waiters = nil
				for _, f := range ws {
					f()
				}
			})
		}()
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			e.err = ctx.Err()
			return
		}
		defer func() { <-sem }()
		fctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		sf, err := fetch(fctx)
		if err != nil {
			e.err = err
			return
		}
		e.text = sf.text
		e.reqs = moduleRequests(ctx, u, sf.text)
	}()
	return e
}

// takeModule returns the source of a module of the map for LoadModule,
// waiting (interruptibly) for a fetch in flight; ok is false when the
// map has no source for url.
func (w *Window) takeModule(u string) (text string, err error, ok bool) {
	e := w.mods.entries[u]
	if e == nil || e.consumed {
		return "", nil, false
	}
	if _, done := awaitInterruptible(w, (<-chan struct{})(e.ch), func() {}); !done {
		return "", errModuleFetch, true
	}
	text, err = e.text, e.err
	e.consumed = true
	if e.finished && err == nil {
		w.mods.bytes -= len(text)
	}
	e.text = ""
	return text, err, true
}

// moduleRequests returns the static import specifiers of a module (none
// if it does not parse: linking reports the error). Safe on any
// goroutine.
func moduleRequests(ctx context.Context, url, src string) []string {
	s := syntax.NewSource(url, src)
	s.Interrupt = func() bool { return ctx.Err() != nil }
	prog, err := syntax.ParseModule(s)
	if err != nil || prog == nil || prog.Module == nil {
		return nil
	}
	n := min(len(prog.Module.Requests), maxModRequests)
	out := make([]string, n)
	for i := range out {
		out[i] = prog.Module.Requests[i].Specifier
	}
	return out
}
