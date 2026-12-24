package engine

// Navigation and Resource Timing data for webapi (performance.timing,
// getEntriesByType('navigation'/'resource'), PerformanceObserver).
//
// Top-level navigations carry a navPerf (pendingNav.perf): its NetTimer
// traces the document fetch (webapi.NetTimer, net/http/httptrace) and
// commit hands the result to the new document through Page.perfNext;
// webHost implements webapi.NavigationTimingHost from it. Every
// subresource future carries a NetTimer too (fetch.go): fetchSub,
// fetchCORS, preloads and frame loads call trackRes, which reports a
// webapi.ResourceTiming to the document's window when the fetch finishes
// (Window.AddResourceTiming applies the Timing-Allow-Origin check).

import (
	"context"
	"net/url"
	"strings"
	"time"

	"browser/internal/origin"
	"browser/netload"
	"browser/webapi"
)

// navTimingData is the document's navigation timing (docState.perf,
// Page.perfNext).
type navTimingData = webapi.NavigationTiming

// netTimer traces a subresource fetch (future.nt).
type netTimer = webapi.NetTimer

var newNetTimer = webapi.NewNetTimer

// navPerf collects the timing of one top-level navigation.
type navPerf struct {
	start                time.Time
	nt                   *webapi.NetTimer
	unloadStart, unloadE time.Time
	begun                bool // the document fetch started (begin)
}

func newNavPerf() *navPerf { return newNavPerfAt(time.Now()) }

// newNavPerfAt starts the timing of a navigation that started at start
// (HTML's navigation start time, before beforeunload: the new
// document's time origin).
func newNavPerfAt(start time.Time) *navPerf {
	if start.IsZero() || start.After(time.Now()) {
		start = time.Now()
	}
	return &navPerf{start: start, nt: webapi.NewNetTimer()}
}

// begin marks the start of the document fetch (fetchStart), once: before
// the service worker lookup, on the navigation's goroutine.
func (np *navPerf) begin() {
	if np == nil || np.begun {
		return
	}
	np.begun = true
	np.nt.Restart()
}

// fetch performs the document fetch with timing (worker goroutine).
func (np *navPerf) fetch(l *netload.Loader, ctx context.Context, req netload.Request) (*netload.Response, error) {
	if np == nil {
		return l.Fetch(ctx, req)
	}
	np.begin()
	resp, err := l.Fetch(np.nt.Context(ctx), req)
	np.nt.Finish(resp)
	return resp, err
}

// fetchStream is fetch through netload.FetchStream (a streamed HTML
// document, streamparse.go); the timing ends with the response headers.
func (np *navPerf) fetchStream(l *netload.Loader, ctx context.Context, req netload.Request) (*netload.Response, *netload.Stream, error) {
	if np == nil {
		return l.FetchStream(ctx, req)
	}
	np.begin()
	resp, st, err := l.FetchStream(np.nt.Context(ctx), req)
	np.nt.Finish(resp)
	return resp, st, err
}

// unload runs old.unload(), recording the unload event times when the old
// document is same-origin with the navigation's final URL.
func (np *navPerf) unload(old *docState, final *url.URL) {
	if np == nil || old == nil || final == nil {
		if old != nil {
			old.unload()
		}
		return
	}
	same := !old.org.IsOpaque() && origin.SameOriginURL(old.org, final) && old.scripting
	t0 := time.Now()
	old.unload()
	if same {
		np.unloadStart, np.unloadE = t0, time.Now()
	}
}

// timing builds the webapi.NavigationTiming of the navigation.
func (np *navPerf) timing(req navRequest, resp *netload.Response, final *url.URL) *webapi.NavigationTiming {
	if np == nil {
		return nil
	}
	np.nt.Finish(resp)
	nt := &webapi.NavigationTiming{Type: "navigate", Start: np.start, Fetch: np.nt.Timing(),
		UnloadEventStart: np.unloadStart, UnloadEventEnd: np.unloadE}
	switch {
	case req.traversal:
		nt.Type = "back_forward"
	case req.reload:
		nt.Type = "reload"
	}
	if resp != nil && len(resp.URLList) > 1 && final != nil {
		fo := origin.FromURL(final)
		all := !fo.IsOpaque()
		for _, u := range resp.URLList {
			if u == nil || !origin.SameOriginURL(fo, u) {
				all = false
				break
			}
		}
		if all {
			nt.RedirectCount = len(resp.URLList) - 1
		} else {
			nt.Fetch.RedirectStart, nt.Fetch.RedirectEnd = time.Time{}, time.Time{}
		}
	}
	return nt
}

// NavigationTiming implements webapi.NavigationTimingHost.
func (h webHost) NavigationTiming() (webapi.NavigationTiming, bool) {
	if h.ds == nil || h.ds.perf == nil {
		return webapi.NavigationTiming{}, false
	}
	return *h.ds.perf, true
}

// takePerf hands the pending navigation timing to the document being
// created (newDocIn).
func (p *Page) takePerf() *webapi.NavigationTiming {
	nt := p.perfNext
	p.perfNext = nil
	return nt
}

// initiatorFor maps a fetch destination to a Resource Timing initiatorType.
func initiatorFor(dest netload.Destination) string {
	switch dest {
	case netload.DestScript:
		return "script"
	case netload.DestStyle:
		return "link"
	case netload.DestImage:
		return "img"
	case netload.DestFont:
		return "css"
	case netload.DestIframe:
		return "iframe"
	}
	return "other"
}

// trackRes reports f's resource timing to the document's window once the
// fetch finishes (before the future resolves, so the entry is queued
// ahead of the consumer's task). cors: a CORS-mode fetch (its response
// passed the CORS check if it succeeded).
func (ds *docState) trackRes(f *future, dest netload.Destination, cors bool) *future {
	if f == nil || f.nt == nil || !ds.scripting {
		return f
	}
	nt, u := f.nt, f.url
	nt.OnFinish(func() {
		if !nt.HasResponse() {
			return
		}
		ds.post("networking", func() { ds.reportRes(nt, u, dest, cors) })
	})
	return f
}

func (ds *docState) reportRes(nt *webapi.NetTimer, u string, dest netload.Destination, cors bool) {
	w, ok := ds.win.(*webWindow)
	if !ok || ds.unloaded {
		return
	}
	rt := nt.Timing()
	rt.Name = u
	rt.InitiatorType = initiatorFor(dest)
	rt.CORSSameOrigin = cors || ds.urlsSameOrigin(rt.URLList)
	w.AddResourceTiming(rt)
}

// urlsSameOrigin reports whether every URL is same-origin with the
// document (data: URLs count as same-origin), as noCORSClean.
func (ds *docState) urlsSameOrigin(list []string) bool {
	if len(list) == 0 {
		return false
	}
	for _, s := range list {
		u, err := netload.ParseURL(s)
		if err != nil {
			return false
		}
		if strings.EqualFold(u.Scheme, "data") {
			continue
		}
		if !origin.SameOriginURL(ds.org, u) {
			return false
		}
	}
	return true
}
