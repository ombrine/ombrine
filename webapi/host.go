// Package webapi implements the JavaScript bindings and Web platform APIs
// of the browser: one js.Runtime per Window whose global object is the
// window, wrappers for every dom.Node, events, timers, CSSOM, fetch/XHR,
// storage, canvas, observers and the other globals scripts expect.
//
// Threading: a Window and everything reachable from it must only be used
// on the page's event-loop goroutine. Work done on other goroutines
// (network fetches) is posted back with Host.PostTask. The only methods
// that may be called from another goroutine are Window.Interrupt and the
// Storage implementations supplied by the host.
package webapi

import (
	"image"
	"net/url"
	"time"

	"browser/css"
	"browser/dom"
	"browser/gfx/text"
	"browser/layout"
	"browser/netload"
	"browser/style"
	"browser/svg"
)

// Host is implemented by the engine (and by webapitest.FakeHost in tests).
// All methods are called on the event-loop goroutine except PostTask,
// which must be goroutine-safe.
type Host interface {
	// Document is the window's document.
	Document() *dom.Document
	// Resolver is the style resolver for the document.
	Resolver() *style.Resolver
	// Layout brings style and layout up to date synchronously and returns
	// the layout tree (used for offsetTop, getBoundingClientRect, ...).
	// It may return nil when no layout is available.
	Layout() *layout.Tree
	// Loader performs network loads (fetch, XHR, dynamic scripts).
	Loader() *netload.Loader
	// Fonts is the font database (canvas text).
	Fonts() *text.FontDB
	// BaseURL is the document base URL used to resolve relative URLs.
	BaseURL() *url.URL
	// Navigate starts a navigation of this browsing context
	// (location.href = ..., link activation, GET form submission).
	Navigate(url string, replace bool)
	// HistoryGo traverses the session history by delta (back = -1).
	HistoryGo(delta int)
	// PushState adds (replace=false) or replaces the current session
	// history entry without navigating. state is an opaque, runtime
	// independent serialized value (see Window.PopState); url is absolute.
	PushState(state any, title, url string, replace bool)
	// PostTask queues fn on the event loop. Goroutine-safe.
	PostTask(source string, fn func())
	// RequestRender tells the engine something changed visually.
	RequestRender()
	// ImageFor returns the decoded image of an <img> element (nil if not
	// loaded or broken).
	ImageFor(n *dom.Node) image.Image
	// Viewport is the layout viewport size in CSS px.
	Viewport() (w, h float64)
	// Scroll is the viewport scroll position in CSS px.
	Scroll() (x, y float64)
	// ScrollTo scrolls the viewport (the host clamps).
	ScrollTo(x, y float64)
	// Storage returns the per-origin localStorage (session=false) or
	// sessionStorage (session=true) area; nil disables storage.
	Storage(session bool) Storage
	// Dialog shows alert ("alert"), confirm ("confirm") or prompt
	// ("prompt") and returns the entered text / whether OK was chosen.
	Dialog(kind, msg, def string) (string, bool)
	// Console prints a console message. level is one of "log", "info",
	// "warn", "error", "debug".
	Console(level string, args string)
	// Now is the current time (virtualizable in tests).
	Now() time.Time
}

// Storage is a key/value storage area (Web Storage). Implementations may
// be shared between windows of the same origin and must then be
// goroutine-safe. The quota (about 5 MB) is enforced by webapi.
type Storage interface {
	Len() int
	Key(i int) (string, bool)
	Get(key string) (string, bool)
	Set(key, value string) error
	Remove(key string)
	Clear()
}

// Optional host extensions (detected with type assertions).

// AddressSpacer reports the IP address space of the window's document
// (local network access, netload.Request.InitiatorAddressSpace): the
// address it was loaded from, inherited by about:blank/srcdoc documents
// from their creator. Without it netload derives the space from the
// document URL, and documents without a host count as public.
type AddressSpacer interface {
	AddressSpace() netload.AddressSpace
}

// HistoryLengther reports the session history length (history.length).
type HistoryLengther interface {
	HistoryLength() int
}

// FormSubmission describes a form submission that is not a plain GET
// navigation.
type FormSubmission struct {
	Method  string // "post" (GET submissions use Host.Navigate)
	Action  string // absolute URL
	Enctype string // application/x-www-form-urlencoded, multipart/form-data or text/plain
	Body    []byte
	// ContentType is the Content-Type header value (includes the
	// multipart boundary).
	ContentType string
	Target      string
}

// DocumentCloser may be implemented by a Host to run the end of a
// script-created parser at document.close() (in a frame, the frame
// element's load event).
type DocumentCloser interface {
	DocumentClosed()
}

// FormSubmitter is implemented by hosts that can submit POST forms.
type FormSubmitter interface {
	SubmitForm(s FormSubmission)
}

// DevicePixelRatioer reports the device pixel ratio (window.devicePixelRatio).
type DevicePixelRatioer interface {
	DevicePixelRatio() float64
}

// ScreenInfo is the geometry behind the Screen object and the window's
// outer size and position, in CSS px (integers, as browsers report
// them). Left/Top and AvailLeft/AvailTop are desktop coordinates.
type ScreenInfo struct {
	Width, Height                                int
	AvailLeft, AvailTop, AvailWidth, AvailHeight int
	// HasFrame: OuterWidth/OuterHeight (the window with its frame and
	// the browser chrome) and ScreenX/ScreenY (its top left corner) are
	// known; otherwise outer* is the viewport and screenX 0.
	HasFrame                bool
	OuterWidth, OuterHeight int
	ScreenX, ScreenY        int
}

// ScreenHost may be implemented by a Host that knows the monitor showing
// the page. ScreenInfo is read live by every screen.* and outer*/screenX
// getter; ok=false falls back to Options.ScreenWidth/Height (or
// 1920x1080). Call Window.ScreenChanged after the monitor changes.
type ScreenHost interface {
	ScreenInfo() (si ScreenInfo, ok bool)
}

// FocusHandler is notified when script moves the focus (element.focus(),
// blur()) so the engine can update caret/scroll state.
type FocusHandler interface {
	FocusChanged(el *dom.Node)
}

// ElementScroller is implemented by hosts that own element scroll
// offsets (they must survive relayout). When present, element.scrollTop/
// scrollLeft/scrollTo use it instead of writing to the layout tree; the
// host clamps, records the offset and queues the scroll event (through
// Window.FireScroll).
type ElementScroller interface {
	ElementScroll(n *dom.Node) (x, y float64)
	SetElementScroll(n *dom.Node, x, y float64)
}

// SmoothScroller is an optional Host extension for CSSOM View smooth
// scrolling (scroll-behavior, ScrollOptions.behavior) and rendering-step
// scroll/scrollend event delivery. When present, window.scroll/scrollTo/
// scrollBy, Element.scroll/scrollTo/scrollBy, and Element.scrollTop/
// scrollLeft setters route through it instead of Host.ScrollTo /
// ElementScroller.SetElementScroll.
//
// hasX and hasY indicate which axes were supplied (false keeps the
// existing axis position, or the target of an ongoing smooth scroll on
// that axis when the new scroll is also smooth); rel indicates a
// relative delta (scrollBy).
type SmoothScroller interface {
	ScrollViewport(x, y float64, hasX, hasY, rel bool, b ScrollBehavior)
	ScrollElement(n *dom.Node, x, y float64, hasX, hasY, rel bool, b ScrollBehavior)
}

// ImageState is the state of an <img> element's current request.
type ImageState int

// Image request states reported by ImageStater.
const (
	ImageUnknown   ImageState = iota // the host does not track the element
	ImageLoading                     // a fetch or decode is in progress
	ImageAvailable                   // decoded; Host.ImageFor returns it
	ImageBroken                      // the request failed (network or decode error)
)

// ImageProvenancer is implemented by hosts that record the provenance of
// the image data they return from ImageFor: canvas drawImage,
// createPattern and createImageBitmap taint the canvas unless the image
// is origin-clean. clean reports that the bytes came from a response that
// was same-origin with the document's effective origin (all redirect hops
// included) or passed the CORS check of the CORS request the element's
// crossorigin attribute selected when the load started; known is false
// if the host has no record for n (treated as not clean).
type ImageProvenancer interface {
	ImageOriginClean(n *dom.Node) (clean, known bool)
}

// SheetProvenancer is implemented by hosts that record the provenance of
// <link rel=stylesheet> responses: CSSStyleSheet.cssRules throws a
// SecurityError unless the sheet is origin-clean (same-origin response or
// a passed CORS check). known is false if the host has no loaded sheet
// for link.
type SheetProvenancer interface {
	SheetOriginClean(link *dom.Node) (clean, known bool)
}

// StyleSheetProvenancer is implemented by hosts that record the
// provenance of every style sheet parsed from a fetched response (<link>
// and @import loads), keyed by the sheet object itself: a later change of
// the owner (href, crossorigin) never changes the answer for a sheet
// object script already holds. known is false if the host has no record
// for sheet (treated as not clean).
type StyleSheetProvenancer interface {
	StyleSheetOriginClean(sheet *css.Stylesheet) (clean, known bool)
}

// ImageStater reports the request state of <img> elements, so that
// img.complete, decode() and canvas drawImage (InvalidStateError for
// broken images) are exact.
type ImageStater interface {
	ImageState(n *dom.Node) ImageState
}

// ImageCurrentURLer reports the URL of an <img> element's current request
// (img.currentSrc): the source the host's "update the image data"
// selected (srcset candidate, <picture> <source>), "" if none was
// selected; ok is false if the host has no record for n.
type ImageCurrentURLer interface {
	ImageCurrentURL(n *dom.Node) (u string, ok bool)
}

// WebSocketURLHost is an optional Host extension applying the network
// policy of `new WebSocket(url)` before webapi connects: it returns the
// URL to connect to (ws: becomes wss: for HSTS hosts) or an error (one
// wrapping netload.ErrMixedContent for a ws: URL opened from an https
// context, also from about:blank/srcdoc frames of https pages); the host
// logs the console warning. On error the constructor throws a
// SecurityError, as in Chrome. Without the extension webapi applies the
// same rules itself with Host.Loader()'s HSTS store (worker hosts always
// do, from the worker's URL and its creator's top-level URL). It is
// called on the event-loop goroutine.
type WebSocketURLHost interface {
	WebSocketURL(u *url.URL) (*url.URL, error)
}

// TraversalRestoreHost is an optional Host extension called by
// Window.PopState right after popstate (and before hashchange) of a
// same-document history traversal: HTML "restore persisted state". The
// host restores the entry's persisted scroll position when
// scrollRestoration is "auto" and one was saved, scrolls to the fragment
// otherwise (fragmentChanged), and updates :target. Without it webapi
// scrolls to the new fragment when it changed.
type TraversalRestoreHost interface {
	RestorePersistedState(scrollRestoration string, fragmentChanged bool)
}

// SVGTimelineHost is an optional Host extension giving script access to
// the document's SMIL animation timeline (svg/README.md). It backs
// SVGAnimationElement (beginElement, beginElementAt, endElement,
// endElementAt, getStartTime, getCurrentTime, getSimpleDuration),
// SVGSVGElement (pauseAnimations, unpauseAnimations, animationsPaused,
// getCurrentTime, setCurrentTime) and SVGAnimatedXxx.animVal (through
// tl.AnimatedValue).
//
// SVGTimeline returns the timeline of the window's document (tl nil: the
// document has no timeline; webapi then uses a script-only fallback) and
// now, the current value of the clock (seconds) the engine passes to
// tl.Update, read at call time (not the time of the last Update). It is
// called on the event-loop goroutine, only for nodes of Host.Document().
// After a script call that changes the timeline (beginElement*,
// endElement*, pauseAnimations, unpauseAnimations, setCurrentTime) webapi
// calls Host.RequestRender so that the engine runs tl.Update on the next
// frame; the change becomes visible (and getStartTime/animVal reflect
// it) after that Update.
//
// The engine dispatches the events from tl.TakeEvents after each Update
// with Window.DispatchEvent: a non-bubbling, non-cancelable event of type
// ev.Type ("beginEvent", "endEvent", "repeatEvent") at ev.Target with
// dom.Event.Interface = "TimeEvent" and dom.Event.Detail =
// &EventData{Detail: ev.Detail} (TimeEvent.detail; view is the window).
type SVGTimelineHost interface {
	SVGTimeline() (tl *svg.Timeline, now float64) // tl nil: no timeline
}
