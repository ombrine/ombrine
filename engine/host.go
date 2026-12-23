package engine

import (
	"fmt"
	"image"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"browser/dom"
	"browser/gfx/text"
	"browser/layout"
	"browser/netload"
	"browser/style"
)

// host implements webapi.Host for one document. All methods except
// PostTask must be called on the page's loop goroutine.
type host struct{ ds *docState }

func (h *host) Document() *dom.Document          { return h.ds.doc }
func (h *host) Resolver() *style.Resolver        { return h.ds.res }
func (h *host) Layout() *layout.Tree             { return h.ds.layoutTree() }
func (h *host) Loader() *netload.Loader          { return h.ds.p.loader }
func (h *host) Fonts() *text.FontDB              { return h.ds.fontDB() }
func (h *host) BaseURL() *url.URL                { return h.ds.baseURL() }
func (h *host) URL() *url.URL                    { return h.ds.url }
func (h *host) UserAgent() string                { return h.ds.p.loader.UserAgent }
func (h *host) Now() time.Time                   { return time.Now() }
func (h *host) ImageFor(n *dom.Node) image.Image { return h.ds.imageFor(n) }

// ImageDensity implements webapi.ImageDensityHost (naturalWidth of a
// srcset candidate).
func (h *host) ImageDensity(n *dom.Node) float64 { return h.ds.imageDensity(n) }

// Navigate implements location assignment and form-like navigations of
// this document's own browsing context: a frame navigates itself (not
// the top-level page), with this document as the initiator.
func (h *host) Navigate(rawURL string, replace bool) {
	ds := h.ds
	if ds.unloaded {
		return
	}
	ds.afPageNavigated() // password manager: a typed login is submitted (autofill.go)
	if u, err := netload.Resolve(ds.baseURL(), rawURL); err == nil && ds.parent == nil && ds == ds.p.cur &&
		strings.Contains(rawURL, "#") && sameDocURL(ds.url, u) {
		// fragment navigations are synchronous
		ds.p.fragmentNavigate(u, replace, emptyFragment(rawURL))
		return
	}
	init := ds.url
	ds.post("navigation", func() {
		ds.navigate(navRequest{url: rawURL, replace: replace, initiator: init, source: ds})
	})
}

// NavigatePost submits a POST navigation (form submission from script)
// of this document's browsing context.
func (h *host) NavigatePost(rawURL string, body []byte, contentType string) {
	h.navigatePostTarget(rawURL, body, contentType, "")
}

func (h *host) navigatePostTarget(rawURL string, body []byte, contentType, target string) {
	ds := h.ds
	if ds.unloaded {
		return
	}
	ds.navigateNamed(target, navRequest{url: rawURL, method: "POST", body: body, contentType: contentType})
}

// Reload implements location.reload() of this document's browsing
// context.
func (h *host) Reload() {
	ds := h.ds
	if ds.parent != nil {
		ds.post("navigation", func() { ds.navigate(navRequest{reload: true, initiator: ds.url, source: ds}) })
		return
	}
	ds.post("navigation", func() { ds.p.reloadFrom(true) })
}

// HistoryGo implements history.go/back/forward. delta 0 reloads the
// caller's own browsing context (a frame reloads itself, HTML). Frames
// have no session history entries of their own, so any other traversal
// changes the top-level navigable: HTML "apply the history step" aborts
// it unless the initiating document is allowed by sandboxing to navigate
// every navigable that would change, i.e. a sandboxed frame needs
// allow-top-navigation (allowedToNavigate).
func (h *host) HistoryGo(delta int) {
	ds := h.ds
	if ds.unloaded {
		return
	}
	if delta == 0 {
		h.Reload()
		return
	}
	ds.post("navigation", func() {
		top := ds.p.cur
		if ds.unloaded || top == nil || ds.top() != top {
			return
		}
		if !allowedToNavigate(ds, top) {
			ds.p.console("error", "Unsafe attempt to traverse the session history of a browsing context that this document is not allowed to navigate")
			return
		}
		ds.p.historyGoFrom(delta, true)
	})
}

func (h *host) HistoryLength() int { return len(h.ds.p.hist) }

func (h *host) HistoryState() (any, bool) { return h.ds.p.historyState() }

func (h *host) PushState(state any, title, rawURL string, replace bool) error {
	ds := h.ds
	if ds.unloaded {
		return errPushStateOrigin
	}
	if ds.parent != nil {
		return ds.framePushState(rawURL) // frames change their own URL only
	}
	if ds != ds.p.cur {
		return errPushStateOrigin
	}
	if err := ds.p.pushState(state, title, rawURL, replace); err != nil {
		return err
	}
	ds.afSPASubmitted() // password manager (autofill.go)
	return nil
}

func (h *host) PostTask(source string, fn func()) { h.ds.post(source, fn) }

func (h *host) RequestRender() { h.ds.p.dirty = true }

func (h *host) Viewport() (w, hgt float64) {
	vp := h.ds.viewport()
	return vp.W, vp.H
}

func (h *host) DevicePixelRatio() float64 { return h.ds.p.dpr }

func (h *host) Scroll() (x, y float64) { return h.ds.scrollX, h.ds.scrollY }

func (h *host) ScrollTo(x, y float64) { h.ds.scrollTo(x, y) }

// ElementScroll / SetElementScroll implement element.scrollTop/Left.
func (h *host) ElementScroll(n *dom.Node) (x, y float64) {
	if t := h.ds.layoutTree(); t != nil {
		return t.ScrollPosition(n)
	}
	return 0, 0
}

func (h *host) SetElementScroll(n *dom.Node, x, y float64) { h.ds.setElementScroll(n, x, y) }

// ScrollIntoView: see scrollintoview.go.

// Focus moves focus to n (nil blurs), firing focus events.
func (h *host) Focus(n *dom.Node) { h.ds.focus(n, false) }

// Blur removes focus from n if it is focused.
func (h *host) Blur(n *dom.Node) {
	if h.ds.doc.Focused() == n {
		h.ds.focus(nil, false)
	}
}

// DocumentWrite implements document.write(); false if ignored.
func (h *host) DocumentWrite(s string) bool { return h.ds.documentWrite(s) }
func (h *host) DocumentOpen()               { h.ds.documentOpen() }
func (h *host) DocumentClose()              { h.ds.documentClose() }

// DocumentClosed implements webapi.DocumentCloser.
func (h *host) DocumentClosed() { h.ds.scriptParserClosed() }

// Storage returns the Web Storage area of the document's effective
// origin (nil for opaque origins: sandboxed and data: documents have no
// storage, whatever their URL).
//
// Storage is partitioned by top-level site (storagekey.go): a frame
// gets the area of its origin in the partition of the top-level
// document's site. localStorage comes from the profile when the page
// has one (persistent, shared by every page of the partition);
// sessionStorage, documents without a profile and documents under an
// opaque top-level origin use per-page memory areas. file: documents
// (each with its own opaque origin, as in Chrome) share one per-page
// memory area, never the profile.
func (h *host) Storage(session bool) storageArea {
	p := h.ds.p
	if h.ds.org.IsOpaque() && !h.ds.org.IsFile() {
		return nil
	}
	memKey := "file:"
	if !h.ds.org.IsFile() {
		key, mk, ok := h.storageKey()
		if !ok {
			return nil
		}
		memKey = mk
		if !session && p.cfg.Profile != nil && key.TopSite != "" {
			if s := p.cfg.Profile.LocalStorageFor(key); s != nil {
				return s // never a typed nil in the interface
			}
		}
	}
	m := p.storage
	if session {
		m = p.session
	}
	s := m[memKey]
	if s == nil {
		s = &memStorage{m: map[string]string{}}
		m[memKey] = s
	}
	return s
}

// Dialog implements alert/confirm/prompt (navui.go jsDialog).
func (h *host) Dialog(kind, msg, def string) (string, bool) {
	return h.ds.p.jsDialog(h.ds, kind, msg, def)
}

// Console delivers script console output, capped per top-level document
// (frames included): webapi caps each window, the engine caps the page so
// many frames cannot multiply the flood.
func (h *host) Console(level, msg string) {
	top := h.ds.top()
	if top.consoleCount >= maxConsolePerDoc {
		if !top.consoleDropped {
			top.consoleDropped = true
			h.ds.p.console("warn", "console output truncated: too many messages from this page")
		}
		return
	}
	top.consoleCount++
	h.ds.p.console(level, msg)
}

const (
	maxConsolePerDoc   = 20000
	maxConsoleMsgBytes = 64 << 10
)

func (p *Page) console(level, msg string) {
	if len(msg) > maxConsoleMsgBytes {
		cut := maxConsoleMsgBytes - len("…")
		for cut > 0 && msg[cut]&0xC0 == 0x80 {
			cut--
		}
		msg = msg[:cut] + "…"
	}
	p.agentConsole(level, msg) // agentapi.go
	if p.cfg.OnConsole != nil {
		p.cfg.OnConsole(level, msg)
		return
	}
	if Verbose {
		fmt.Fprintf(os.Stderr, "console.%s: %s\n", level, TerminalSafe(msg))
	}
}

// Verbose makes pages without OnConsole print console output to stderr.
var Verbose = false

// storageArea is a Web Storage area (method set of webapi.Storage):
// *memStorage or *profile.Storage.
type storageArea interface {
	Len() int
	Key(i int) (string, bool)
	Get(key string) (string, bool)
	Set(key, value string) error
	Remove(key string)
	Clear()
}

// memStorage is an in-memory Web Storage area (per origin, per page).
type memStorage struct {
	mu   sync.Mutex
	m    map[string]string
	keys []string
	size int
}

const maxStorageBytes = 5 << 20

func (s *memStorage) Len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.m)
}

func (s *memStorage) Key(i int) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.keys == nil {
		for k := range s.m {
			s.keys = append(s.keys, k)
		}
		sort.Strings(s.keys)
	}
	if i < 0 || i >= len(s.keys) {
		return "", false
	}
	return s.keys[i], true
}

func (s *memStorage) Get(k string) (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.m[k]
	return v, ok
}

func (s *memStorage) Set(k, v string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	old, had := s.m[k]
	ns := s.size + len(k) + len(v)
	if had {
		ns -= len(k) + len(old)
	}
	if ns > maxStorageBytes {
		return &dom.DOMException{Name: "QuotaExceededError", Message: "storage quota exceeded"}
	}
	s.size = ns
	s.m[k] = v
	if !had {
		s.keys = nil
	}
	return nil
}

func (s *memStorage) Remove(k string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.m[k]; ok {
		s.size -= len(k) + len(v)
		delete(s.m, k)
		s.keys = nil
	}
}

func (s *memStorage) Clear() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m = map[string]string{}
	s.keys = nil
	s.size = 0
}
