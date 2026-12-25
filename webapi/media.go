package webapi

// HTMLMediaElement (HTMLVideoElement, HTMLAudioElement): the load and
// resource selection algorithms, ready states, playing/pausing, seeking,
// ending and looping, events and the autoplay policy, driven by the
// playback pipeline (media/pipeline) and, for MediaSource, by
// media_mse.go. Behaviour follows the HTML spec where Chromium does, and
// Chromium where they differ (event order on load, readyState jumping
// from HAVE_METADATA to HAVE_ENOUGH_DATA, play() rejections, autoplay).
//
// Threading: everything here runs on the event loop. The pipeline's
// workers call Notify, which posts a task running mediaEl.update.

import (
	"browser/internal/csp"
	"browser/internal/origin"
	"browser/internal/secfetch"
	"context"
	"errors"
	"image"
	"io"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"weak"

	"browser/css"
	"browser/dom"
	"browser/js"
	"browser/media"
	_ "browser/media/all" // registers every container and codec
	"browser/media/pipeline"
	"browser/media/support"
	"browser/netload"
)

const fkMediaEl = "webapi.media.el"

// Network and ready states.
const (
	netEmpty = iota
	netIdle
	netLoading
	netNoSource
)

const (
	haveNothing = iota
	haveMetadata
	haveCurrentData
	haveFutureData
	haveEnoughData
)

// timeupdateInterval is Chromium's periodic timeupdate interval.
const timeupdateInterval = 250 * time.Millisecond

// progressInterval is the progress event interval while fetching.
const progressInterval = 350 * time.Millisecond

// MediaHost is an optional Host extension giving media elements an audio
// output and engine-side services. Without it media plays silently on the
// wall clock.
type MediaHost interface {
	// OpenAudio opens an audio output stream (nil, error: no device).
	OpenAudio(sampleRate, channels int) (pipeline.AudioStream, error)
	// MediaFrameChanged tells the engine the current frame (or the
	// controls) of a <video>/<audio> element changed: repaint its box.
	MediaFrameChanged(n *dom.Node)
}

// StickyActivationHost is an optional Host extension reporting whether
// the document (or an ancestor) ever had user activation ("sticky
// activation"), which Chromium's autoplay policy requires for unmuted
// playback. Without it, transient activation is used.
type StickyActivationHost interface {
	HasStickyActivation() bool
}

// mediaState is the window's media bookkeeping.
type mediaState struct {
	els        map[weak.Pointer[mediaEl]]struct{} // every element (media_gc.go)
	pins       map[*mediaEl]struct{}              // elements kept alive
	pruned     int
	hidden     bool
	frozen     bool
	autoplayOK bool // testing hook: allow unmuted autoplay
}

// pendingPlay is a play() promise.
type pendingPlay struct {
	resolve, reject func(js.Value)
}

type mediaEl struct {
	w     *Window
	n     *dom.Node
	video bool

	networkState int
	readyState   int
	paused       bool
	seeking      bool
	err          *mediaError
	errObj       js.Value
	currentSrc   string
	canAutoplay  bool
	showPoster   bool
	autoplayed   bool // playing because of autoplay (muted policy)
	firedData    bool // loadeddata fired since the last load
	loadGen      int  // bumped by the load algorithm: stale async steps stop

	defRate, rate  float64
	volume         float64
	muted          bool
	preservesPitch bool
	srcObject      js.Value
	streaming      bool // HTTP resource without range support (seekable [0,0])
	holdReady      bool // metadata events queued: later states wait for them

	officialPos  float64 // seconds
	posCached    bool
	defStartPos  float64
	duration     float64 // NaN until metadata
	videoW       int
	videoH       int
	ended        bool
	endedFired   bool
	waiting      bool
	pending      []pendingPlay
	played       media.Ranges
	playedFrom   float64
	lastTU       time.Time
	lastProgress time.Time
	progressSeen int64
	stalledTimer int

	player   *pipeline.Player
	prov     *mediaProv // origin-clean state of the current load (nil: none)
	src      *pipeline.ByteSource
	cancel   context.CancelFunc
	ms       *mediaSource // attached MediaSource
	seekGen  uint64
	frameGen uint64
	timer    int
	dropped  int
	decoded  int
	created  time.Time
	res      *mediaRes // released when the element is collected

	seekTarget    float64
	deferredFetch func()

	// source element iteration (children mode)
	candidate *dom.Node
	waitSrc   bool // waiting for a new <source> child

	rvfc     []rvfcEntry
	rvfcNext int

	textTracks *textTrackList
	cuesActive []*vttCue

	// Hardware video layer state (Android SurfaceView punch-through).
	pixelRead bool   // script read pixels (drawImage/texImage2D/createImageBitmap/VideoFrame): software only
	hwLayerID uint32 // requested hardware Surface layer ID (0 = software)
	hadHwHole bool   // page already painted the transparent hole for hwLayerID
}

type rvfcEntry struct {
	id int
	cb js.Value
}

func (w *Window) mediaSt() *mediaState {
	if w.media == nil {
		w.media = &mediaState{}
	}
	return w.media
}

// mediaOf returns the media state of a <video>/<audio> element.
func (w *Window) mediaOf(n *dom.Node) *mediaEl {
	if m, ok := n.UserData(fkMediaEl).(*mediaEl); ok && m.w == w {
		return m
	}
	m := &mediaEl{w: w, n: n, video: n.LocalName == "video", paused: true, canAutoplay: true, showPoster: true,
		defRate: 1, rate: 1, volume: 1, muted: n.HasAttribute("muted"), preservesPitch: true, srcObject: js.Null,
		duration: math.NaN(), created: w.host.Now()}
	n.SetUserData(fkMediaEl, m)
	w.mediaSt().track(m)
	return m
}

func isMediaNode(n *dom.Node) bool {
	return n != nil && n.Type == dom.ElementNode && n.IsHTML() && (n.LocalName == "video" || n.LocalName == "audio")
}

// ---------------------------------------------------------------------------
// Event and task helpers

// queue runs fn as a media element task unless a load intervened.
func (m *mediaEl) queue(fn func()) {
	gen := m.loadGen
	m.w.Post("media", func() {
		if m.loadGen != gen {
			return
		}
		fn()
	})
}

// fire queues a simple event at the element.
func (m *mediaEl) fire(name string) {
	m.queue(func() { m.w.FireEvent(m.n, name, false, false) })
}

// fireNow dispatches synchronously (inside a task already).
func (m *mediaEl) fireNow(name string) { m.w.FireEvent(m.n, name, false, false) }

func (m *mediaEl) resolvePending() {
	ps := m.pending
	m.pending = nil
	for _, p := range ps {
		p.resolve(js.Undefined)
	}
}

func (m *mediaEl) rejectPending(name, msg string) {
	ps := m.pending
	m.pending = nil
	if len(ps) == 0 {
		return
	}
	v := m.w.ErrorValue(DOMErr(name, msg))
	for _, p := range ps {
		p.reject(v)
	}
}

// takePending removes the pending play promises (to settle in a task).
func (m *mediaEl) takePending() []pendingPlay {
	ps := m.pending
	m.pending = nil
	return ps
}

func (m *mediaEl) repaint() {
	if h, ok := m.w.host.(MediaHost); ok {
		h.MediaFrameChanged(m.n)
	} else {
		m.w.host.RequestRender()
	}
}

// ---------------------------------------------------------------------------
// Load algorithm

// load implements the media element load algorithm.
func (m *mediaEl) load() {
	m.loadGen++
	m.abortSelection()
	if m.networkState == netLoading || m.networkState == netIdle {
		m.fire("abort")
	}
	if m.networkState != netEmpty {
		m.fire("emptied")
		m.teardown()
		m.forgetTracks()
		if m.readyState != haveNothing {
			m.readyState = haveNothing
		}
		if !m.paused {
			m.paused = true
			ps := m.takePending()
			m.queue(func() {
				v := m.w.ErrorValue(DOMErr("AbortError", "The play() request was interrupted by a new load request. https://goo.gl/LdLk22"))
				for _, p := range ps {
					p.reject(v)
				}
			})
		}
		m.seeking = false
		m.officialPos, m.defStartPos = 0, 0
		m.ended, m.endedFired = false, false
		if !math.IsNaN(m.duration) {
			m.duration = math.NaN()
			m.fire("durationchange")
		}
		m.videoW, m.videoH = 0, 0
	}
	if !(m.defRate > 0) {
		m.rate = 0
	} else {
		m.rate = max(0.0625, min(16, m.defRate))
	}
	m.err, m.errObj = nil, js.Undefined
	m.canAutoplay = true
	m.firedData = false
	m.autoplayed = false
	m.pixelRead = false
	m.hwLayerID = 0
	m.hadHwHole = false
	m.played = nil
	m.selectResource()
	m.review()
}

func (m *mediaEl) abortSelection() {
	m.candidate = nil
	m.waitSrc = false
}

// teardown stops fetching and playback machinery.
func (m *mediaEl) teardown() {
	m.detachMediaStream()
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.closePlayer()
	if m.timer != 0 {
		m.w.clearTimer(m.timer)
		m.timer = 0
	}
	if m.stalledTimer != 0 {
		m.w.clearTimer(m.stalledTimer)
		m.stalledTimer = 0
	}
	m.src = nil
	if m.ms != nil {
		m.ms.detach()
		m.ms = nil
	}
	m.frameGen = 0
	m.repaint()
}

func (m *mediaEl) forgetTracks() {
	if m.textTracks != nil {
		m.textTracks.removeSourceTracks(m.w)
	}
}

// selectResource implements the resource selection algorithm.
func (m *mediaEl) selectResource() {
	m.networkState = netNoSource
	m.showPoster = true
	gen := m.loadGen
	// "await a stable state": Chromium runs the rest from a zero-delay
	// timer
	m.w.addTimer(0, false, func() {
		if m.loadGen != gen || m.w.closed {
			return
		}
		m.selectResourceStable()
	})
}

func (m *mediaEl) selectResourceStable() {
	n := m.n
	var mode string
	switch {
	case !m.srcObject.IsNull() && !m.srcObject.IsUndefined():
		mode = "object"
	case n.HasAttribute("src"):
		mode = "attribute"
	default:
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			if c.IsHTMLElement("source") {
				mode = "children"
				m.candidate = c
				break
			}
		}
	}
	if mode == "" {
		m.networkState = netEmpty
		return
	}
	m.networkState = netLoading
	m.fire("loadstart")
	switch mode {
	case "object":
		m.currentSrc = ""
		if m.attachMediaStream() {
			return
		}
		if ms, ok := m.srcObject.Object().Host().(*mediaSource); ok && m.srcObject.Object() != nil {
			m.attachMediaSource(ms)
			return
		}
		m.sourceFailure("MEDIA_ELEMENT_ERROR: Format error")
	case "attribute":
		raw, _ := n.GetAttribute("src")
		if strings.TrimSpace(raw) == "" {
			m.sourceFailure("MEDIA_ELEMENT_ERROR: Empty src attribute")
			return
		}
		u, err := m.w.resolveURL(raw)
		if err != nil {
			m.sourceFailure("MEDIA_ELEMENT_ERROR: Format error")
			return
		}
		m.currentSrc = u.String()
		m.fetchResource(u, "", func(msg string) { m.sourceFailure(msg) })
	case "children":
		m.tryCandidate()
	}
}

// tryCandidate walks <source> children from m.candidate.
func (m *mediaEl) tryCandidate() {
	for c := m.candidate; c != nil; c = c.NextSibling {
		if !c.IsHTMLElement("source") {
			continue
		}
		next := c.NextSibling
		raw, ok := c.GetAttribute("src")
		fail := func() {
			src := c
			m.queue(func() { m.w.FireEvent(src, "error", false, false) })
		}
		if !ok || strings.TrimSpace(raw) == "" {
			fail()
			continue
		}
		u, err := m.w.resolveURL(raw)
		if err != nil {
			fail()
			continue
		}
		if t, ok := c.GetAttribute("type"); ok && strings.TrimSpace(t) != "" && m.w.canPlayTypeHere(t) == "" {
			fail()
			continue
		}
		if t, ok := c.GetAttribute("type"); ok && m.w.noPlatformVideo() && support.NeedsPlatform(t) && m.laterSourceWithoutPlatform(next) {
			// a site without hardware video: prefer a later VP8/VP9/AV1
			// source over one that needs a hardware/OS decoder
			fail()
			continue
		}
		if mq, ok := c.GetAttribute("media"); ok && strings.TrimSpace(mq) != "" && !m.w.mediaQueryMatches(mq) {
			fail()
			continue
		}
		m.currentSrc = u.String()
		m.candidate = next
		typ, _ := c.GetAttribute("type")
		m.fetchResource(u, typ, func(string) {
			fail()
			m.candidate = next
			m.tryCandidate()
		})
		return
	}
	// no more candidates: wait for a new <source> child
	m.networkState = netNoSource
	m.showPoster = true
	m.waitSrc = true
	m.candidate = nil
}

// sourceInserted continues resource selection when a <source> child is
// added (HTMLSourceElement insertion steps).
func (m *mediaEl) sourceInserted(src *dom.Node) {
	if m.n.HasAttribute("src") {
		return
	}
	if m.networkState == netEmpty {
		m.load()
		return
	}
	if m.waitSrc {
		m.waitSrc = false
		m.networkState = netLoading
		m.candidate = src
		gen := m.loadGen
		m.w.addTimer(0, false, func() {
			if m.loadGen == gen {
				m.tryCandidate()
			}
		})
	}
}

// sourceFailure runs the dedicated media source failure steps.
func (m *mediaEl) sourceFailure(msg string) {
	m.err = &mediaError{code: pipeline.ErrSrcUnsupported, message: msg}
	m.errObj = js.Undefined
	m.teardown()
	m.forgetTracks()
	m.networkState = netNoSource
	m.showPoster = true
	m.fire("error")
	ps := m.takePending()
	m.queue(func() {
		v := m.w.ErrorValue(DOMErr("NotSupportedError", "The element has no supported sources."))
		for _, p := range ps {
			p.reject(v)
		}
	})
}

// exposedErrorMessage is the MediaError.message script may see for a
// pipeline error: the demuxer/decoder detail is computed from the
// response bytes, so for a resource that is not origin-clean only the
// leading status name (a fixed vocabulary such as
// DEMUXER_ERROR_COULD_NOT_OPEN) is kept (security review 3, M6).
func (m *mediaEl) exposedErrorMessage(msg string) string {
	if m.prov != nil && m.prov.clean.Load() {
		return msg
	}
	i := 0
	for i < len(msg) && i < 64 && (msg[i] >= 'A' && msg[i] <= 'Z' || msg[i] == '_') {
		i++
	}
	if i == 0 || i < len(msg) && msg[i] != ':' {
		return "MEDIA_ELEMENT_ERROR: Format error"
	}
	return msg[:i]
}

// fatalError handles a decode or network error after metadata.
func (m *mediaEl) fatalError(code int, msg string) {
	m.err = &mediaError{code: code, message: msg}
	m.errObj = js.Undefined
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	if m.player != nil {
		m.player.Pause()
	}
	m.networkState = netIdle
	m.fire("error")
	if code == pipeline.ErrDecode && m.ms != nil {
		m.ms.endOfStreamError("decode")
	}
}

// fetchResource fetches a URL (attribute or <source> candidate): blob
// URLs of a MediaSource attach it, everything else is fetched and played
// progressively.
func (m *mediaEl) fetchResource(u *url.URL, typ string, failed func(string)) {
	// CSP (csp.go): upgrade-insecure-requests, then media-src, which
	// also governs blob: (MediaSource) URLs; blocked is
	// MEDIA_ERR_SRC_NOT_SUPPORTED, as in Chromium
	u = m.w.cspUpgrade(u)
	if !m.w.cspAllowsRequest(csp.MediaSrc, u) {
		failed("MEDIA_ELEMENT_ERROR: Media load rejected by URL safety check")
		return
	}
	if u.Scheme == "blob" {
		if ms := lookupMediaSourceURL(u.String()); ms != nil {
			if ms.w != m.w {
				failed("MEDIA_ELEMENT_ERROR: Format error")
				return
			}
			m.attachMediaSource(ms)
			return
		}
	}
	preload := m.preload()
	if preload == "none" && !m.autoplayAttr() && m.paused {
		// suspend until play() / load()
		m.networkState = netIdle
		m.fire("suspend")
		m.deferredFetch = func() { m.startFetch(u, typ, failed) }
		return
	}
	m.startFetch(u, typ, failed)
}

// preload returns the effective preload state (Chromium: autoplay
// implies auto, unless the site setting ignores it, autoplay.go; the
// default is metadata).
func (m *mediaEl) preload() string {
	if m.autoplayAttr() {
		return "auto"
	}
	v, ok := m.n.GetAttribute("preload")
	if !ok {
		return "metadata"
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "none":
		return "none"
	case "metadata":
		return "metadata"
	}
	return "auto"
}

// resumeDeferred starts a fetch deferred by preload=none.
func (m *mediaEl) resumeDeferred() {
	if f := m.deferredFetch; f != nil {
		m.deferredFetch = nil
		m.networkState = netLoading
		f()
	}
}

var errNoAudioHost = errors.New("no audio output")

// mediaRouteChanged runs when createMediaElementSource routed n's audio
// into a Web Audio graph: a playing element reopens its output there.
func (w *Window) mediaRouteChanged(n *dom.Node) {
	if m, ok := n.UserData(fkMediaEl).(*mediaEl); ok && m.w == w && m.player != nil {
		m.player.ReopenAudio()
	}
}

// mediaProv is the origin-clean state of one resource load of a media
// element (HTML "CORS-same-origin"): clean once the response of the load
// is same-origin with the document after every redirect, or passed the
// CORS check on every hop in CORS mode; data: and MediaSource are clean.
// It is only ever set by the load it belongs to and never derived from
// the current attributes. A MediaElementAudioSourceNode outputs silence
// while it is not clean (security review 3, M1), and MediaError.message
// carries no response-derived detail (M6). Read from the pipeline's
// audio goroutine, hence atomic.
type mediaProv struct {
	clean atomic.Bool
	url   string // resource URL for the console warning
	warn  atomic.Bool
}

// cleanProv is the provenance of resources that are always clean
// (MediaSource: the page appended the bytes itself).
func cleanProv() *mediaProv {
	p := &mediaProv{}
	p.clean.Store(true)
	return p
}

// silencedStream feeds silence to a MediaElementAudioSourceNode in place
// of the element's audio while its resource is not origin-clean
// (Chromium's MediaElementAudioSourceHandler "outputs zeroes due to CORS
// access restrictions"); timing (Position, blocking Write) is kept.
type silencedStream struct {
	pipeline.AudioStream
	prov  *mediaProv
	zeros []float32
}

func (s *silencedStream) Write(p []float32) (int, error) {
	if s.prov.clean.Load() {
		return s.AudioStream.Write(p)
	}
	if cap(s.zeros) < len(p) {
		s.zeros = make([]float32, len(p))
	}
	z := s.zeros[:len(p)]
	clear(z)
	return s.AudioStream.Write(z)
}

func (m *mediaEl) newPlayer(prov *mediaProv) *pipeline.Player {
	w := m.w
	m.prov = prov
	// the callbacks run on the player's goroutines: they hold the element
	// and its node weakly, so that a dropped element can be collected
	// (media_gc.go)
	wm, wn := weak.Make(m), weak.Make(m.n)
	cfg := pipeline.Config{
		Now:       w.host.Now,
		RealClock: true,
		Notify: func() {
			w.Post("media", func() {
				if m := wm.Value(); m != nil {
					m.update()
				}
			})
		},
	}
	if w.noPlatformVideo() { // hwvideo_policy.go: decided when the session starts
		cfg.NoPlatformVideo = true
		cfg.OnPlatformNeeded = func(codec string) {
			w.Post("media", func() {
				if m := wm.Value(); m != nil {
					w.hwVideoNeeded(codec, !m.muted && m.volume > 0)
				}
			})
		}
	}
	h, _ := w.host.(MediaHost)
	cfg.OpenAudio = func(rate, ch int) (pipeline.AudioStream, error) {
		n := wn.Value()
		if n == nil {
			return nil, errNoAudioHost // the element is gone
		}
		// a MediaElementAudioSourceNode takes the element's audio
		// (called on the pipeline's audio goroutine; the route lookup
		// locks)
		if open := w.mediaAudioRoute(n); open != nil {
			s, err := open(rate, ch)
			if err != nil {
				return nil, err
			}
			if !prov.clean.Load() && !prov.warn.Swap(true) {
				w.Post("media", func() {
					w.consoleOut("warn", "MediaElementAudioSource outputs zeroes due to CORS access restrictions for "+prov.url)
				})
			}
			return &silencedStream{AudioStream: s, prov: prov}, nil
		}
		if h == nil {
			return nil, errNoAudioHost
		}
		return h.OpenAudio(rate, ch)
	}
	p := pipeline.New(cfg)
	p.SetVolume(m.volume, m.muted)
	p.SetRate(m.rate)
	if m.hwLayerID != 0 && !m.pixelRead && !cfg.NoPlatformVideo {
		p.SetSurfaceLayer(m.hwLayerID)
	}
	if len(m.rvfc) > 0 {
		p.SetHasRVFC(true)
	}
	if m.w.mediaSt().frozen {
		p.SetFrozen(true)
	}
	m.setPlayerRes(p)
	return p
}

// startFetch fetches u on a goroutine into a ByteSource and opens the
// player on it. The fetch goes through secfetch (no-cors with
// credentials, or CORS mode from the crossorigin attribute, as
// Chromium's media loader), so every redirect hop gets its own CORS
// check and origin tainting, and the response tainting decides the
// load's provenance (security review 3, M1/M7).
func (m *mediaEl) startFetch(u *url.URL, typ string, failed func(string)) {
	w := m.w
	gen := m.loadGen
	src := pipeline.NewByteSource(0)
	m.src = src
	prov := &mediaProv{url: netload.StripFragment(u).String()}
	m.player = m.newPlayer(prov)
	m.lastProgress = w.host.Now()
	ctx, cancel := context.WithCancel(w.ctx)
	m.cancel = cancel
	ld := w.host.Loader()
	if ld == nil {
		failed("MEDIA_ELEMENT_ERROR: Format error")
		return
	}
	// a subresource of the document (never the <base> URL as initiator):
	// its top-level site drives SameSite, third-party cookie blocking,
	// the HTTP cache partition, mixed content and Sec-Fetch-Site
	req := secfetch.Request{URL: u, Dest: netload.DestMedia, Origin: w.effOrigin(), Initiator: w.docURL(), TopLevel: w.topDocURL(),
		InitiatorAddressSpace: w.addrSpace(), MaxBodySize: pipeline.MaxProgressiveBytes,
		Mode: secfetch.NoCORS, Credentials: secfetch.CredInclude, CrossSiteAncestor: w.crossSiteAncestor(),
		ReferrerPolicy: w.docReferrerPolicy()} // referrer.go
	m.streaming = false
	httpURL := u.Scheme == "http" || u.Scheme == "https"
	// crossorigin: CORS mode (the response must pass the CORS check on
	// every hop); without it no-cors with credentials
	if co, ok := m.n.GetAttribute("crossorigin"); ok {
		req.Mode = secfetch.CORS
		req.Credentials = secfetch.CredSameOrigin
		if strings.EqualFold(strings.TrimSpace(co), "use-credentials") {
			req.Credentials = secfetch.CredInclude
		}
		req.Header = http.Header{}
		req.Header.Set("Sec-Fetch-Mode", "cors")
	}
	coep, coiReport := w.opts.EmbedderPolicy, w.coiReporter()
	coiNoCORSRequest(coep, &req) // COEP credentialless (coi.go)
	mime := ""
	if typ != "" {
		mime, _, _, _ = support.ParseType(typ)
	}
	started := false
	var cspList *csp.List // the redirect hops are checked against media-src (csp.go)
	if l := w.CSPList(); !l.Empty() {
		cspList = l
		cspSecfetch(&req, l, csp.Request{Directive: csp.MediaSrc}, w.cspPostReport) // each redirect, before it is followed
	}
	fail := func(err error) {
		w.Post("media", func() {
			if m.loadGen == gen && !started {
				failed("MEDIA_ELEMENT_ERROR: Format error")
			}
		})
		src.Finish(err)
	}
	go func() {
		defer func() {
			if r := recover(); r != nil {
				src.Finish(errors.New("media fetch failed"))
			}
		}()
		var got int64
		var first origin.Origin
		var firstTaint secfetch.Tainting
		// A small resource (its whole size known, up to one Chromium
		// media block) reaches the pipeline in one piece: Chromium's data
		// source hands the demuxer 32 KiB blocks, so such a file is
		// complete (NETWORK_IDLE) before canplaythrough, whatever the
		// socket reads were.
		var hold []byte
		holding := false
		push := func(b []byte) error {
			got += int64(len(b))
			if holding && len(hold)+len(b) <= wholeMediaBytes {
				hold = append(hold, b...)
				return nil
			}
			holding = false
			if len(hold) > 0 {
				err := src.Append(hold)
				hold = nil
				if err != nil {
					return err
				}
			}
			return src.Append(b)
		}
		flush := func() error {
			holding = false
			if len(hold) == 0 {
				return nil
			}
			err := src.Append(hold)
			hold = nil
			return err
		}
		for attempt := 0; attempt < 8; attempt++ {
			r := req
			if httpURL {
				// as Chromium, ask for a range from the start: a 206 (or
				// Accept-Ranges) tells the server can seek. (A simple
				// "bytes=N-" range is CORS-safelisted.)
				h := http.Header{}
				for k, v := range req.Header {
					h[k] = v
				}
				h.Set("Range", "bytes="+strconv.FormatInt(got, 10)+"-")
				r.Header = h
			}
			sresp, st, err := secfetch.FetchStream(ctx, ld, r)
			if err != nil || sresp == nil || sresp.Response == nil {
				if got > 0 && ctx.Err() == nil && !secfetch.IsPolicyError(err) && !errors.Is(err, errCSPBlocked) {
					continue
				}
				if got > 0 {
					break // keep what we have
				}
				fail(err)
				return
			}
			if cerr := coiCheckResponse(coep, req.Origin, r, sresp, coiReport); cerr != nil { // CORP / COEP (coi.go)
				if st != nil {
					st.Close()
				}
				if got > 0 {
					break // keep what we have
				}
				fail(cerr)
				return
			}
			resp := sresp.Response
			if cspList != nil {
				cr := cspCheckHops(cspList, csp.Request{Directive: csp.MediaSrc}, resp.URLList) // silent: the hook reported
				if !cr.Allowed {
					if st != nil {
						st.Close()
					}
					if got > 0 {
						break // keep what we have
					}
					fail(errCSPBlocked)
					return
				}
			}
			var ro origin.Origin
			if resp.URL != nil {
				ro = origin.FromURL(resp.URL)
			}
			if got > 0 {
				// a resumed range must come from the same origin with the
				// same tainting as the first response, else bytes of
				// another origin would be spliced into the resource
				// (Chromium fails a range whose redirect changes origin)
				if resp.Status != http.StatusPartialContent || sresp.Tainting != firstTaint || resp.URL == nil || !ro.SameOrigin(first) {
					if st != nil {
						st.Close()
					}
					break // keep what we have
				}
			}
			if got == 0 {
				if resp.Status < 200 || resp.Status > 299 {
					if st != nil {
						st.Close()
					}
					fail(errors.New("http status"))
					return
				}
				first, firstTaint = ro, sresp.Tainting
				// clean unless an opaque (cross-origin no-cors) response;
				// set before the player is opened on the bytes
				prov.clean.Store(sresp.Tainting != secfetch.Opaque)
				n := wholeSize(resp)
				holding = n >= 0 && n <= wholeMediaBytes
				if httpURL && resp.Status != http.StatusPartialContent && !strings.EqualFold(strings.TrimSpace(resp.Header.Get("Accept-Ranges")), "bytes") {
					w.Post("media", func() {
						if m.loadGen == gen {
							m.streaming = true
						}
					})
				}
				ct := strings.ToLower(resp.ContentType)
				if mime == "" && (strings.HasPrefix(ct, "video/") || strings.HasPrefix(ct, "audio/") || ct == "application/ogg") {
					mime = ct
				}
				w.Post("media", func() {
					if m.loadGen == gen && m.player != nil {
						started = true
						m.player.OpenProgressive(src, mime)
					}
				})
			}
			if len(resp.Body) > 0 {
				if push(resp.Body) != nil {
					if st != nil {
						st.Close()
					}
					src.Finish(pipeline.ErrSourceTooLarge)
					return
				}
			}
			if st == nil {
				if flush() != nil {
					src.Finish(pipeline.ErrSourceTooLarge)
					return
				}
				// fetchDone (NETWORK_IDLE) is queued before the pipeline can see
				// the end of the source, so it runs before the update that may
				// reach HAVE_ENOUGH_DATA (Chromium: idle at canplaythrough for
				// a resource that arrived whole)
				w.Post("media", func() {
					if m.loadGen == gen {
						m.fetchDone()
					}
				})
				src.Finish(nil)
				return
			}
			var serr error
			for {
				b, err := st.Next()
				if len(b) > 0 {
					if push(b) != nil {
						st.Close()
						src.Finish(pipeline.ErrSourceTooLarge)
						return
					}
				}
				if err != nil {
					if err != io.EOF {
						serr = err
					}
					break
				}
			}
			st.Close()
			if flush() != nil {
				src.Finish(pipeline.ErrSourceTooLarge)
				return
			}
			if serr == nil || ctx.Err() != nil {
				w.Post("media", func() {
					if m.loadGen == gen {
						m.fetchDone()
					}
				})
				src.Finish(serr)
				return
			}
			// cut short (timeout, connection reset): resume with a range
		}
		if flush() != nil {
			src.Finish(pipeline.ErrSourceTooLarge)
			return
		}
		w.Post("media", func() {
			if m.loadGen == gen {
				m.fetchDone()
			}
		})
		src.Finish(nil)
	}()
	m.scheduleProgress()
}

// wholeMediaBytes: a progressive resource up to this size is handed to
// the pipeline whole (startFetch; Chromium's media block size).
const wholeMediaBytes = 32 << 10

// wholeSize returns the full size of the resource of a first response
// (Content-Range total of a 206, else Content-Length), or -1 if unknown
// (a live stream).
func wholeSize(resp *netload.Response) int64 {
	if resp.Status == http.StatusPartialContent {
		cr := resp.Header.Get("Content-Range")
		if i := strings.LastIndexByte(cr, '/'); i >= 0 {
			if n, err := strconv.ParseInt(strings.TrimSpace(cr[i+1:]), 10, 64); err == nil && n >= 0 {
				return n
			}
		}
		return -1
	}
	if n, err := strconv.ParseInt(strings.TrimSpace(resp.Header.Get("Content-Length")), 10, 64); err == nil && n >= 0 {
		return n
	}
	return -1
}

// scheduleProgress fires progress events while the fetch runs.
func (m *mediaEl) scheduleProgress() {
	gen := m.loadGen
	m.w.addTimer(float64(progressInterval/time.Millisecond), false, func() {
		if m.loadGen != gen || m.src == nil || m.networkState != netLoading {
			return
		}
		n, complete := m.src.Size()
		if n > m.progressSeen {
			m.progressSeen = n
			m.fire("progress")
		}
		if !complete {
			m.scheduleProgress()
		}
	})
}

// fetchDone: the whole resource arrived.
func (m *mediaEl) fetchDone() {
	if m.networkState != netLoading {
		return
	}
	if m.src != nil {
		if n, _ := m.src.Size(); n > m.progressSeen {
			m.progressSeen = n
			m.fire("progress")
		}
	}
	m.networkState = netIdle
	m.fire("suspend")
	m.review()
}

// ---------------------------------------------------------------------------
// Pipeline state → element state

// update is run (as a task) when the pipeline notifies, and from the
// element's timer while playing.
func (m *mediaEl) update() {
	defer m.review()
	p := m.player
	if p == nil || m.w.closed {
		return
	}
	st := p.Update()
	if m.player != p {
		return
	}
	m.dropped, m.decoded = st.Dropped, st.Decoded
	if st.Err != nil && m.err == nil {
		e := *st.Err // (the pipeline's own value stays untouched)
		e.Msg = m.exposedErrorMessage(e.Msg)
		st.Err = &e
		if m.readyState == haveNothing && (st.Err.Code == pipeline.ErrSrcUnsupported || st.Err.Code == pipeline.ErrNetwork) {
			if m.candidate != nil || m.n.FirstChild != nil && !m.n.HasAttribute("src") && m.srcObject.IsNull() {
				// a <source> candidate failed: try the next one
				src := m.prevCandidate()
				if src != nil {
					m.teardownPlayer()
					m.queue(func() { m.w.FireEvent(src, "error", false, false) })
					m.tryCandidate()
					return
				}
			}
			m.sourceFailure(st.Err.Msg)
			return
		}
		m.fatalError(st.Err.Code, st.Err.Msg)
		return
	}
	if m.err != nil {
		return
	}
	pos := st.Position.Seconds()
	// metadata
	if st.Metadata && m.readyState == haveNothing {
		m.duration = durSeconds(st.Duration)
		if m.ms != nil {
			m.duration = m.ms.durationValue()
		}
		m.videoW, m.videoH = st.Width, st.Height
		m.readyState = haveMetadata
		m.fire("durationchange")
		if m.ms != nil {
			for i := 1; i < m.ms.preMeta; i++ {
				m.fire("durationchange")
			}
			m.ms.preMeta = 0
		}
		if m.video {
			m.fire("resize")
		}
		m.fire("loadedmetadata")
		m.repaint() // intrinsic size, controls
		if m.defStartPos > 0 {
			t := m.defStartPos
			m.defStartPos = 0
			m.seek(t, false)
		}
		if m.err != nil || m.player != p {
			return
		}
		// later ready states are reached in a later task, after the
		// metadata events (Chromium reports them separately)
		m.holdReady = true
		m.w.Post("media", func() {
			m.holdReady = false
			m.update()
		})
		return
	}
	if m.holdReady {
		return
	}
	if m.readyState >= haveMetadata {
		if d := durSeconds(st.Duration); m.ms == nil && !sameFloat(d, m.duration) {
			m.duration = d
			m.fire("durationchange")
		}
		if m.video && (st.Width != m.videoW || st.Height != m.videoH) && st.Width > 0 {
			m.videoW, m.videoH = st.Width, st.Height
			m.fire("resize")
			m.repaint()
		}
	}
	if st.FrameGen != m.frameGen {
		m.frameGen = st.FrameGen
		hwActive := st.SurfaceLayer != 0 && st.SurfaceLayer == m.hwLayerID && !m.pixelRead && !(m.showPoster && m.n.HasAttribute("poster"))
		if hwActive && m.hadHwHole {
			// Video renders directly to its own hardware Surface: skip page
			// repaint while still running requestVideoFrameCallback.
		} else {
			m.hadHwHole = hwActive
			m.repaint()
		}
		m.runRVFC(st)
	}
	// (as Chromium, once the pipeline prerolled: seeked sees HAVE_ENOUGH_DATA)
	seekDone := m.seeking && st.SeekDone >= m.seekGen && (st.Ready >= pipeline.HaveEnoughData || st.Ended)
	if !m.seeking {
		m.officialPos = pos
		m.posCached = false
	}
	// ready state, as Chromium maps buffering states: HAVE_METADATA until
	// the pipeline has enough decoded (then straight to HAVE_ENOUGH_DATA),
	// HAVE_CURRENT_DATA only on underflow; while seeking HAVE_METADATA
	// until the data at the target is decoded
	ready := m.readyState
	switch st.Ready {
	case pipeline.HaveCurrentData, pipeline.HaveFutureData:
		if m.readyState >= haveFutureData {
			ready = haveCurrentData
		}
		if seekDone {
			ready = haveCurrentData
		}
	case pipeline.HaveEnoughData:
		ready = haveEnoughData
	}
	if m.seeking && !seekDone && ready > haveMetadata {
		ready = haveMetadata
	}
	if st.Metadata && ready < haveMetadata {
		ready = haveMetadata
	}
	if seekDone && ready < haveCurrentData {
		ready = haveCurrentData
	}
	m.setReadyState(ready)
	if m.seeking && seekDone {
		// data at the target arrived without a ready state change
		m.finishSeek()
	}
	m.updateCues()
	// ending
	if st.Ended && !m.seeking && m.readyState >= haveMetadata {
		m.reachedEnd()
	} else if !st.Ended {
		m.endedFired = false
		m.ended = false
	}
	// periodic timeupdate while playing
	now := m.w.host.Now()
	if m.potentiallyPlaying() && now.Sub(m.lastTU) >= timeupdateInterval {
		m.lastTU = now
		m.fire("timeupdate")
	}
	m.schedule(st)
}

func (m *mediaEl) teardownPlayer() {
	m.holdReady = false
	if m.cancel != nil {
		m.cancel()
		m.cancel = nil
	}
	m.closePlayer()
	m.src = nil
}

// prevCandidate returns the <source> element being tried.
func (m *mediaEl) prevCandidate() *dom.Node {
	var last *dom.Node
	for c := m.n.FirstChild; c != nil; c = c.NextSibling {
		if c == m.candidate {
			break
		}
		if c.IsHTMLElement("source") {
			last = c
		}
	}
	return last
}

// schedule arms the element timer for the next update.
func (m *mediaEl) schedule(st pipeline.State) {
	if m.timer != 0 {
		m.w.clearTimer(m.timer)
		m.timer = 0
	}
	if !m.potentiallyPlaying() && !m.seeking {
		return
	}
	d := st.NextWake
	if d <= 0 || d > timeupdateInterval {
		d = timeupdateInterval
	}
	if d < 4*time.Millisecond {
		d = 4 * time.Millisecond
	}
	m.timer = m.w.addTimer(float64(d)/float64(time.Millisecond), false, func() {
		m.timer = 0
		m.update()
	})
}

func durSeconds(d time.Duration) float64 {
	if d == pipeline.DurationInf {
		return math.Inf(1)
	}
	return d.Seconds()
}

func sameFloat(a, b float64) bool { return a == b || math.IsNaN(a) && math.IsNaN(b) }

// finishSeek completes a seek (seeking false, timeupdate, seeked).
func (m *mediaEl) finishSeek() {
	m.seeking = false
	m.officialPos = m.seekTarget
	m.posCached = false
	m.fire("timeupdate")
	m.lastTU = m.w.host.Now()
	m.fire("seeked")
}

// setReadyState applies a ready state change with its events (in
// Chromium's order: seek completion first).
func (m *mediaEl) setReadyState(nr int) {
	old := m.readyState
	if nr == old {
		return
	}
	wasPlaying := !m.paused && !m.endedPlayback() && old >= haveFutureData && m.err == nil
	m.readyState = nr
	if m.seeking {
		if wasPlaying && nr < haveFutureData {
			m.fire("waiting")
		}
		if nr >= haveCurrentData {
			m.finishSeek()
		}
	} else if wasPlaying && nr < haveFutureData {
		m.fire("timeupdate")
		m.fire("waiting")
	}
	if nr <= haveCurrentData && old >= haveFutureData {
		return
	}
	if old <= haveMetadata && nr >= haveCurrentData && !m.firedData {
		m.firedData = true
		m.fire("loadeddata")
	}
	// Chromium resolves pending play() promises after canplaythrough
	// when both events come from one readyState change.
	var resolve func()
	if old < haveFutureData && nr >= haveFutureData {
		m.fire("canplay")
		if !m.paused {
			resolve = m.notifyPlayingDeferred()
		}
	}
	if nr == haveEnoughData && old < haveEnoughData {
		if m.eligibleForAutoplay() {
			if m.attrAutoplayAllowed() { // the site setting (autoplay.go)
				m.paused = false
				m.showPoster = false
				m.autoplayed = m.muted
				m.fire("play")
				m.startPlayback()
				r := m.notifyPlayingDeferred()
				if resolve == nil {
					resolve = r
				} else {
					prev := resolve
					resolve = func() { prev(); r() }
				}
			}
		}
		m.fire("canplaythrough")
	}
	if resolve != nil {
		resolve()
	}
}

func (m *mediaEl) notifyPlaying() { m.notifyPlayingDeferred()() }

// notifyPlayingDeferred fires playing and starts playback; the returned
// function queues the resolution of the pending play() promises (taken
// now), so the caller can queue other events first.
func (m *mediaEl) notifyPlayingDeferred() func() {
	m.fire("playing")
	m.startPlayback()
	ps := m.takePending()
	return func() {
		if len(ps) > 0 {
			m.queue(func() {
				for _, p := range ps {
					p.resolve(js.Undefined)
				}
			})
		}
	}
}

func (m *mediaEl) startPlayback() {
	m.liveSync()
	if m.player != nil && !m.paused {
		m.player.Play()
		m.playedFrom = m.position()
		m.lastTU = m.w.host.Now()
		gen := m.loadGen
		m.w.addTimer(0, false, func() {
			if m.loadGen == gen {
				m.update()
			}
		})
	}
}

func (m *mediaEl) eligibleForAutoplay() bool {
	return m.canAutoplay && m.paused && m.n.HasAttribute("autoplay") && !m.w.sandboxedAutomaticFeatures()
}

// autoplayAllowed implements Chromium's autoplay policy (document user
// activation required): muted media may play; unmuted media needs sticky
// user activation. The block modes of the site setting (autoplay.go)
// need a direct gesture instead: for sound, or for any playback.
func (m *mediaEl) autoplayAllowed() bool {
	p := m.w.autoplayPolicy()
	if m.streamExempt(p) {
		return true // Chromium exempts MediaStream playback (block modes: calls only)
	}
	if p == AutoplayPolicyBlockAll {
		return m.w.directGesture()
	}
	// Chromium: the muted autoplay exception is for <video> only
	if m.muted && m.video {
		return true
	}
	return m.soundAllowed()
}

// soundAllowed: playback with sound is allowed (activation), not only
// the muted exception.
func (m *mediaEl) soundAllowed() bool {
	if m.w.mediaSt().autoplayOK {
		return true
	}
	if blocksAutoplay(m.w.autoplayPolicy()) {
		return m.w.hasTransientActivation() // sticky activation does not count (autoplay.go)
	}
	if h, ok := m.w.host.(StickyActivationHost); ok && h.HasStickyActivation() {
		return true
	}
	return m.w.hasTransientActivation()
}

// AutomaticFeaturesHost is an optional Host extension reporting the
// "sandboxed automatic features browsing context flag" (an iframe
// sandbox without allow-scripts).
type AutomaticFeaturesHost interface {
	SandboxedAutomaticFeatures() bool
}

// sandboxedAutomaticFeatures: iframes sandboxed without allow-scripts
// do not process the autoplay attribute (spec "sandboxed automatic
// features browsing context flag").
func (w *Window) sandboxedAutomaticFeatures() bool {
	h, ok := w.host.(AutomaticFeaturesHost)
	return ok && h.SandboxedAutomaticFeatures()
}

func (m *mediaEl) potentiallyPlaying() bool {
	return !m.paused && !m.endedPlayback() && m.readyState >= haveFutureData && m.err == nil
}

// endedPlayback: "has ended playback" (forwards; loop not set).
func (m *mediaEl) endedPlayback() bool {
	return m.ended && !m.n.HasAttribute("loop")
}

// reachedEnd runs when playback reaches the end of the resource.
func (m *mediaEl) reachedEnd() {
	if m.endedFired {
		return
	}
	if m.n.HasAttribute("loop") && !m.paused {
		m.seek(0, false)
		return
	}
	m.ended = true
	m.endedFired = true
	m.officialPos = m.position()
	if d := m.duration; !math.IsNaN(d) && !math.IsInf(d, 0) && d > m.officialPos {
		// the current time at the end is the duration (Chromium's media
		// time once ended), also when a shorter track ended first
		m.officialPos = d
	}
	m.posCached = false
	m.fire("timeupdate")
	if !m.paused {
		m.paused = true
		m.fire("pause")
		m.rejectPending("AbortError", "The play() request was interrupted by end of playback.")
	}
	m.fire("ended")
	m.w.mediaSessionUpdate()
}

// position returns the current playback position in seconds.
func (m *mediaEl) position() float64 {
	if m.seeking {
		return m.seekTarget
	}
	if m.player != nil && !m.paused && m.readyState >= haveMetadata {
		if !m.posCached {
			m.officialPos = m.player.Position().Seconds()
			if !math.IsNaN(m.duration) && !math.IsInf(m.duration, 0) && m.officialPos > m.duration {
				m.officialPos = m.duration
			}
			m.posCached = true
			m.w.rt.EnqueueJob(func() { m.posCached = false })
		}
	}
	return m.officialPos
}

// ---------------------------------------------------------------------------
// play / pause / seek

// play implements play(): it returns the promise value.
func (m *mediaEl) play() js.Value {
	w := m.w
	p, resolve, reject := w.rt.NewPromise()
	if !m.autoplayAllowed() {
		reject(w.ErrorValue(DOMErr("NotAllowedError", "play() failed because the user didn't interact with the document first. https://goo.gl/xX8pDD")))
		return p.Value()
	}
	if m.err != nil && m.err.code == pipeline.ErrSrcUnsupported {
		reject(w.ErrorValue(DOMErr("NotSupportedError", "The element has no supported sources.")))
		return p.Value()
	}
	// allowed only because it is muted: unmuting by script without
	// activation pauses it again (Chromium's
	// AutoplayPolicy::RequestAutoplayUnmute; security review 3, M3)
	m.autoplayed = m.muted && m.video && !m.soundAllowed()
	m.pending = append(m.pending, pendingPlay{resolve, reject})
	m.internalPlay()
	return p.Value()
}

func (m *mediaEl) internalPlay() {
	if m.networkState == netEmpty {
		m.selectResource()
	}
	m.resumeDeferred()
	if m.endedPlayback() {
		m.seek(0, false)
	}
	if m.paused {
		m.paused = false
		m.showPoster = false
		m.fire("play")
		if m.readyState <= haveCurrentData {
			m.fire("waiting")
		} else {
			m.queue(func() {
				if !m.paused {
					m.notifyPlaying()
				}
			})
		}
	} else if m.readyState >= haveFutureData {
		ps := m.takePending()
		m.queue(func() {
			for _, p := range ps {
				p.resolve(js.Undefined)
			}
		})
	}
	m.canAutoplay = false
	m.w.mediaSessionUpdate()
	m.review()
}

// pause implements pause() (the internal pause steps).
func (m *mediaEl) pause() {
	if m.networkState == netEmpty {
		m.selectResource()
	}
	m.canAutoplay = false
	if !m.paused {
		m.paused = true
		pos := m.position()
		if m.player != nil {
			m.player.Pause()
		}
		m.liveSync()
		m.officialPos = pos
		m.notePlayed()
		ps := m.takePending()
		m.queue(func() {
			m.fireNow("timeupdate")
			m.fireNow("pause")
			v := m.w.ErrorValue(DOMErr("AbortError", "The play() request was interrupted by a call to pause(). https://goo.gl/LdLk22"))
			for _, p := range ps {
				p.reject(v)
			}
		})
	}
	if m.timer != 0 {
		m.w.clearTimer(m.timer)
		m.timer = 0
	}
	m.w.mediaSessionUpdate()
	m.review()
}

func (m *mediaEl) notePlayed() {
	to := m.officialPos
	if to > m.playedFrom {
		m.played = m.played.Add(secDur(m.playedFrom), secDur(to))
	}
	m.playedFrom = to
}

func secDur(s float64) time.Duration {
	if math.IsNaN(s) || s < 0 {
		return 0
	}
	if s > 1e9 {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(s * float64(time.Second))
}

// seek implements the seek algorithm.
func (m *mediaEl) seek(t float64, approximate bool) {
	if m.srcIsMediaStream() {
		return // MediaStreams are not seekable
	}
	m.showPoster = false
	if m.readyState == haveNothing {
		m.defStartPos = t
		return
	}
	m.notePlayed()
	if !math.IsNaN(m.duration) && !math.IsInf(m.duration, 0) && t > m.duration {
		t = m.duration
	}
	if t < 0 {
		t = 0
	}
	// clamp to seekable
	if sr := m.seekableRanges(); len(sr) > 0 && !sr.Contains(secDur(t)) && secDur(t) != sr.End() {
		best := sr[0].Start
		bd := math.Inf(1)
		for _, r := range sr {
			for _, e := range []time.Duration{r.Start, r.End} {
				if d := math.Abs(e.Seconds() - t); d < bd {
					bd, best = d, e
				}
			}
		}
		t = best.Seconds()
	}
	m.seeking = true
	m.seekTarget = t
	m.ended, m.endedFired = false, false
	m.playedFrom = t
	m.fire("seeking")
	if m.player != nil {
		m.seekGen = m.player.Seek(secDur(t))
	}
	if m.readyState > haveMetadata {
		m.setReadyState(haveMetadata)
	}
	m.updateCues()
	m.review()
}

func (m *mediaEl) seekableRanges() media.Ranges {
	if m.readyState == haveNothing {
		return nil
	}
	if m.ms != nil {
		return m.ms.seekable()
	}
	if math.IsInf(m.duration, 1) {
		return m.bufferedRanges()
	}
	if math.IsNaN(m.duration) {
		return nil
	}
	if m.streaming {
		// a server without range support: Chromium allows only seeks to
		// zero (looping) on such "streaming" resources
		return media.Ranges{{Start: 0, End: 0}}
	}
	return media.Ranges{{Start: 0, End: secDur(m.duration)}}
}

func (m *mediaEl) bufferedRanges() media.Ranges {
	if m.ms != nil {
		return m.ms.buffered()
	}
	if m.src == nil || m.readyState == haveNothing || math.IsNaN(m.duration) {
		return nil
	}
	n, complete := m.src.Size()
	total := m.src.Total()
	if complete && !math.IsInf(m.duration, 0) {
		// the whole resource: up to the duration, or to the end of the
		// last decoded frame past it (MP3 frames: Chromium's 1.01 for a
		// 1.00 s file)
		end := secDur(m.duration)
		if m.player != nil {
			end = max(end, min(m.player.DecodedEnd(), end+time.Second))
		}
		return media.Ranges{{Start: 0, End: end}}
	}
	if total <= 0 || math.IsInf(m.duration, 0) {
		end := secDur(m.position())
		if m.player != nil {
			end = max(end, m.player.DecodedEnd())
		}
		if !math.IsInf(m.duration, 0) {
			end = min(end, secDur(m.duration)+time.Second)
		}
		return media.Ranges{{Start: 0, End: end}}
	}
	frac := float64(n) / float64(total)
	return media.Ranges{{Start: 0, End: secDur(m.duration * frac)}}.Normalize()
}

// ---------------------------------------------------------------------------
// Lifecycle

// removed runs when the element left its document: pause (after a task,
// in case it is re-inserted).
func (m *mediaEl) removed() {
	m.w.addTimer(0, false, func() {
		if !m.n.IsConnected() && !m.paused {
			m.pause()
		}
		m.review() // idle and disconnected: held weakly from now on
	})
}

// inserted runs the insertion steps.
func (m *mediaEl) inserted() {
	m.review()
	if m.networkState == netEmpty && m.n.HasAttribute("src") {
		m.load()
	} else if m.networkState == netEmpty && m.srcObject.IsNull() {
		for c := m.n.FirstChild; c != nil; c = c.NextSibling {
			if c.IsHTMLElement("source") {
				m.load()
				break
			}
		}
	}
}

func (w *Window) mediaSrcChanged(n *dom.Node) {
	if _, ok := n.GetAttribute("src"); !ok {
		return // removing src does not load
	}
	w.mediaOf(n).load()
}

func (w *Window) mediaNodesInserted(n *dom.Node) {
	switch {
	case isMediaNode(n):
		w.mediaOf(n).inserted()
	case n.IsHTMLElement("source") && isMediaNode(n.Parent):
		w.mediaOf(n.Parent).sourceInserted(n)
	case n.IsHTMLElement("track") && isMediaNode(n.Parent):
		w.mediaOf(n.Parent).trackInserted(n)
	}
}

func (w *Window) mediaNodesRemoved(nodes []*dom.Node) {
	if !w.media.live() {
		return
	}
	for _, root := range nodes {
		root.Walk(func(n *dom.Node) bool {
			if isMediaNode(n) {
				if m, ok := n.UserData(fkMediaEl).(*mediaEl); ok && m.w == w {
					m.removed()
				}
			}
			return true
		})
	}
}

// mediaClose stops every player of the window (Window.Close).
func (w *Window) mediaClose() {
	w.closeLiveMedia()
	if w.media == nil {
		return
	}
	w.media.each(func(m *mediaEl) {
		m.loadGen++
		if m.cancel != nil {
			m.cancel()
		}
		m.closePlayer()
	})
	w.media.els, w.media.pins = nil, nil
}

// mediaVisibility applies the background policy: audio-less (or muted)
// video stops decoding while the page is hidden.
func (w *Window) mediaVisibility(hidden bool) {
	st := w.mediaSt()
	st.hidden = hidden
	st.each(func(m *mediaEl) {
		if m.player == nil || !m.video {
			return
		}
		silent := m.muted || m.volume == 0
		m.player.SetSuspended(hidden && silent)
	})
}

// mediaFreeze pauses media when the page enters the back/forward cache
// (Chromium pauses; it does not resume on restore).
func (w *Window) mediaFreeze(frozen bool) {
	st := w.mediaSt()
	st.frozen = frozen
	st.each(func(m *mediaEl) {
		if frozen && !m.paused {
			m.pause()
		}
		if m.player != nil {
			m.player.SetFrozen(frozen)
		}
	})
}

// VideoFrame returns the current frame of a <video> element (nil: none
// yet, paint the poster) and a generation that changes with it.
func (w *Window) VideoFrame(n *dom.Node) (image.Image, uint64) {
	m, ok := n.UserData(fkMediaEl).(*mediaEl)
	if ok && m.w == w {
		if img, gen, live := w.liveVideoFrame(m); live {
			return img, gen
		}
	}
	if !ok || m.w != w || m.player == nil {
		return nil, 0
	}
	if m.showPoster && m.n.HasAttribute("poster") {
		return nil, 0
	}
	f := m.player.CurrentFrame()
	if f == nil || f.Img == nil {
		return nil, 0
	}
	return f.Img, m.frameGen
}

// MediaState summarises an element for the default controls and the
// engine (fullscreen, keyboard shortcuts).
type MediaState struct {
	Paused, Ended, Muted, Seeking, Waiting bool
	Current, Duration                      float64
	Volume, Rate                           float64
	Buffered                               [][2]float64
	ReadyState, NetworkState               int
	HasVideo, HasAudio                     bool
	VideoWidth, VideoHeight                int // intrinsic size (0 before metadata)
	Error                                  bool
	Captions                               []string // labels of caption/subtitle tracks
	CaptionShowing                         int      // index into Captions, -1 none
	CueText                                []string // active cue lines to render
}

// MediaElementState returns the state of a media element (ok=false when
// script never touched it and it has no media state).
func (w *Window) MediaElementState(n *dom.Node) (MediaState, bool) {
	m, ok := n.UserData(fkMediaEl).(*mediaEl)
	if !ok || m.w != w {
		return MediaState{}, false
	}
	s := MediaState{Paused: m.paused, Ended: m.endedPlayback(), Muted: m.muted, Seeking: m.seeking,
		Current: m.position(), Duration: m.duration, Volume: m.volume, Rate: m.rate, ReadyState: m.readyState,
		NetworkState: m.networkState, Error: m.err != nil, CaptionShowing: -1, Waiting: m.readyState < haveFutureData && !m.paused}
	for _, r := range m.bufferedRanges() {
		s.Buffered = append(s.Buffered, [2]float64{r.Start.Seconds(), r.End.Seconds()})
	}
	if m.video && m.readyState >= haveMetadata {
		s.VideoWidth, s.VideoHeight = m.videoW, m.videoH
	}
	s.HasVideo = m.video && m.videoW > 0
	s.HasAudio = !m.video
	if m.textTracks != nil {
		for _, t := range m.textTracks.tracks {
			if t.kind == "subtitles" || t.kind == "captions" {
				label := t.label
				if label == "" {
					label = t.language
				}
				if label == "" {
					label = "Track " + strconv.Itoa(len(s.Captions)+1)
				}
				if t.mode == "showing" {
					s.CaptionShowing = len(s.Captions)
				}
				s.Captions = append(s.Captions, label)
			}
		}
	}
	for _, c := range m.cuesActive {
		if c.track != nil && c.track.mode == "showing" && (c.track.kind == "subtitles" || c.track.kind == "captions") {
			s.CueText = append(s.CueText, c.plainLines()...)
		}
	}
	return s, true
}

// MediaCommand performs a default-controls or keyboard action on a media
// element as a user gesture: "toggle", "play", "pause", "seek" (arg:
// seconds), "seekby" (arg: delta seconds), "volume" (arg 0..1),
// "togglemute", "rate" (arg), "captions" (arg: index, -1 off).
func (w *Window) MediaCommand(n *dom.Node, cmd string, arg float64) {
	if !isMediaNode(n) {
		return
	}
	defer w.guard("MediaCommand", w.depth)
	m := w.mediaOf(n)
	switch cmd {
	case "toggle":
		if m.paused || m.endedPlayback() {
			m.userPlay()
		} else {
			m.pause()
		}
	case "play":
		m.userPlay()
	case "pause":
		m.pause()
	case "seek":
		m.seek(arg, false)
	case "seekby":
		m.seek(m.position()+arg, false)
	case "volume":
		v := math.Max(0, math.Min(1, arg))
		if v != m.volume {
			m.volume = v
			if m.player != nil {
				m.player.SetVolume(m.volume, m.muted)
			}
			m.liveSync()
			m.fire("volumechange")
		}
	case "togglemute":
		m.setMuted(!m.muted, true)
	case "rate":
		if arg >= 0.0625 && arg <= 16 && arg != m.rate {
			m.rate = arg
			if m.player != nil {
				m.player.SetRate(arg)
			}
			m.fire("ratechange")
		}
	case "captions":
		if m.textTracks != nil {
			i := 0
			for _, t := range m.textTracks.tracks {
				if t.kind != "subtitles" && t.kind != "captions" {
					continue
				}
				mode := "disabled"
				if i == int(arg) {
					mode = "showing"
				}
				t.setMode(w, mode)
				i++
			}
		}
	}
	w.PerformMicrotaskCheckpoint()
}

// userPlay starts playback from a user gesture (controls): the autoplay
// policy allows it.
func (m *mediaEl) userPlay() {
	m.internalPlay()
}

func (m *mediaEl) setMuted(b bool, gesture bool) {
	if m.muted == b {
		return
	}
	m.muted = b
	if m.player != nil {
		m.player.SetVolume(m.volume, m.muted)
	}
	m.liveSync()
	m.fire("volumechange")
	// Chromium: unmuting autoplay-muted media without a gesture pauses it
	if !b && !gesture && m.autoplayed && !m.paused && !m.autoplayAllowed() {
		m.pause()
	}
	if !b {
		m.autoplayed = false
	}
}

// ---------------------------------------------------------------------------
// Bindings

type mediaTimeRanges struct{ r media.Ranges }

func (w *Window) newTimeRanges(r media.Ranges) js.Value {
	return w.rt.NewHostObject(w.classes["TimeRanges"].JS, &mediaTimeRanges{r: r}).Value()
}

func (w *Window) installMedia() {
	me := w.classes["HTMLMediaElement"]
	if me == nil {
		return
	}
	tr := w.DefineClass("TimeRanges", "", nil, 0)
	tr.Getter("length", func(c *Call) js.Value { return Int(len(HostAs[*mediaTimeRanges](c).r)) })
	idx := func(start bool) Fn {
		return func(c *Call) js.Value {
			c.Need(1)
			r := HostAs[*mediaTimeRanges](c).r
			i := c.ULong(0)
			if int64(i) >= int64(len(r)) {
				c.DOMError("IndexSizeError", "Failed to execute '"+map[bool]string{true: "start", false: "end"}[start]+"' on 'TimeRanges': The index provided ("+strconv.FormatUint(uint64(i), 10)+") is greater than or equal to the maximum bound ("+strconv.Itoa(len(r))+").")
			}
			if start {
				return Num(r[i].Start.Seconds())
			}
			if r[i].End == time.Duration(math.MaxInt64) {
				return Num(math.Inf(1))
			}
			return Num(r[i].End.Seconds())
		}
	}
	tr.Method("start", 1, idx(true))
	tr.Method("end", 1, idx(false))

	for _, k := range []struct {
		name string
		v    float64
	}{{"NETWORK_EMPTY", 0}, {"NETWORK_IDLE", 1}, {"NETWORK_LOADING", 2}, {"NETWORK_NO_SOURCE", 3},
		{"HAVE_NOTHING", 0}, {"HAVE_METADATA", 1}, {"HAVE_CURRENT_DATA", 2}, {"HAVE_FUTURE_DATA", 3}, {"HAVE_ENOUGH_DATA", 4}} {
		me.Const(k.name, k.v)
	}
	merr := w.DefineClass("MediaError", "", nil, 0)
	for i, k := range []string{"MEDIA_ERR_ABORTED", "MEDIA_ERR_NETWORK", "MEDIA_ERR_DECODE", "MEDIA_ERR_SRC_NOT_SUPPORTED"} {
		merr.Const(k, float64(i+1))
	}
	merr.Getter("code", func(c *Call) js.Value { return Int(HostAs[*mediaError](c).code) })
	merr.Getter("message", func(c *Call) js.Value { return Str(HostAs[*mediaError](c).message) })

	m := func(c *Call) *mediaEl { return w.mediaOf(c.Node()) }
	me.Getter("error", func(c *Call) js.Value {
		x := m(c)
		if x.err == nil {
			return js.Null
		}
		if x.errObj.IsUndefined() || x.errObj.Object() == nil {
			x.errObj = w.rt.NewHostObject(merr.JS, x.err).Value()
		}
		return x.errObj
	})
	me.Getter("currentSrc", func(c *Call) js.Value { return Str(m(c).currentSrc) })
	me.Prop("srcObject", func(c *Call) js.Value { return m(c).srcObject }, func(c *Call, v js.Value) {
		if v.IsUndefined() {
			v = js.Null
		}
		if !v.IsNull() {
			o := v.Object()
			if o == nil {
				c.TypeError("Failed to set the 'srcObject' property on 'HTMLMediaElement': The provided value is not of type '(MediaSourceHandle or MediaStream or Blob)'.")
			}
		}
		x := m(c)
		x.srcObject = v
		x.load()
	})
	me.Getter("networkState", func(c *Call) js.Value { return Int(m(c).networkState) })
	me.Getter("readyState", func(c *Call) js.Value { return Int(m(c).readyState) })
	me.Getter("seeking", func(c *Call) js.Value { return Bool(m(c).seeking) })
	me.Prop("currentTime", func(c *Call) js.Value {
		x := m(c)
		if x.readyState == haveNothing {
			return Num(x.defStartPos)
		}
		return Num(x.position())
	}, func(c *Call, v js.Value) {
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'currentTime' property on 'HTMLMediaElement': The provided double value is non-finite.")
		}
		m(c).seek(f, false)
	})
	me.Method("fastSeek", 1, func(c *Call) js.Value { m(c).seek(c.Finite(0), true); return js.Undefined })
	me.Getter("duration", func(c *Call) js.Value { return Num(m(c).duration) })
	me.Method("getStartDate", 0, func(c *Call) js.Value { return w.rt.NewDate(time.Time{}).Value() })
	me.Getter("paused", func(c *Call) js.Value { return Bool(m(c).paused) })
	me.Getter("ended", func(c *Call) js.Value { return Bool(m(c).endedPlayback()) })
	me.Prop("playbackRate", func(c *Call) js.Value { return Num(m(c).rate) }, func(c *Call, v js.Value) {
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'playbackRate' property on 'HTMLMediaElement': The provided double value is non-finite.")
		}
		if f != 0 && (f < 0.0625 || f > 16) {
			c.DOMError("NotSupportedError", "Failed to set the 'playbackRate' property on 'HTMLMediaElement': The provided playback rate ("+formsNum(f)+") is not in the supported playback range.")
		}
		x := m(c)
		if x.rate != f {
			x.rate = f
			if x.player != nil {
				x.player.SetRate(f)
			}
			x.fire("ratechange")
		}
	})
	me.Prop("defaultPlaybackRate", func(c *Call) js.Value { return Num(m(c).defRate) }, func(c *Call, v js.Value) {
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'defaultPlaybackRate' property on 'HTMLMediaElement': The provided double value is non-finite.")
		}
		x := m(c)
		if x.defRate != f {
			x.defRate = f
			x.fire("ratechange")
		}
	})
	me.Prop("preservesPitch", func(c *Call) js.Value { return Bool(m(c).preservesPitch) },
		func(c *Call, v js.Value) { m(c).preservesPitch = c.RT.ToBoolean(v) })
	me.Getter("played", func(c *Call) js.Value {
		x := m(c)
		r := x.played
		if !x.paused && x.player != nil {
			r = r.Add(secDur(x.playedFrom), secDur(x.position()))
		}
		return w.newTimeRanges(r)
	})
	me.Getter("seekable", func(c *Call) js.Value { return w.newTimeRanges(m(c).seekableRanges()) })
	me.Getter("buffered", func(c *Call) js.Value { return w.newTimeRanges(m(c).bufferedRanges()) })
	me.Prop("volume", func(c *Call) js.Value { return Num(m(c).volume) }, func(c *Call, v js.Value) {
		f := w.toNum(v)
		if math.IsNaN(f) || math.IsInf(f, 0) {
			c.TypeError("Failed to set the 'volume' property on 'HTMLMediaElement': The provided double value is non-finite.")
		}
		if f < 0 || f > 1 {
			c.DOMError("IndexSizeError", "Failed to set the 'volume' property on 'HTMLMediaElement': The volume provided ("+formsNum(f)+") is outside the range [0, 1].")
		}
		x := m(c)
		if x.volume != f {
			x.volume = f
			if x.player != nil {
				x.player.SetVolume(x.volume, x.muted)
			}
			x.liveSync()
			x.fire("volumechange")
		}
	})
	me.Prop("muted", func(c *Call) js.Value { return Bool(m(c).muted) }, func(c *Call, v js.Value) {
		m(c).setMuted(c.RT.ToBoolean(v), m(c).w.hasTransientActivation())
	})
	me.Method("load", 0, func(c *Call) js.Value {
		x := m(c)
		x.deferredFetch = nil
		x.load()
		return js.Undefined
	})
	me.Method("canPlayType", 1, func(c *Call) js.Value { c.Need(1); return Str(w.canPlayTypeHere(c.Str(0))) })
	me.PromiseMethod("play", 0, func(c *Call) js.Value { return m(c).play() })
	me.Method("pause", 0, func(c *Call) js.Value { m(c).pause(); return js.Undefined })
	me.Getter("sinkId", func(c *Call) js.Value { return Str(w.mediaSinkID(c.Node())) })
	me.PromiseMethod("setSinkId", 1, func(c *Call) js.Value {
		// device check and its limits: webaudio_sink.go
		c.Need(1)
		id, n := c.Str(0), c.Node()
		p, resolve, reject := w.NewPromise()
		w.waCheckSink(id, func(errName, msg string) {
			if errName != "" {
				reject(w.ErrorValue(DOMErr(errName, msg)))
				return
			}
			w.setMediaSinkID(n, id)
			resolve(js.Undefined)
		})
		return p.Value()
	})
	me.Prop("disableRemotePlayback", func(c *Call) js.Value { return Bool(c.Node().HasAttribute("disableremoteplayback")) },
		func(c *Call, v js.Value) { c.Node().SetBoolAttr("disableremoteplayback", c.RT.ToBoolean(v)) })
	// EME surface without key systems (requestMediaKeySystemAccess
	// always rejects, so no MediaKeys object can exist)
	me.Getter("mediaKeys", func(c *Call) js.Value { return js.Null })
	me.PromiseMethod("setMediaKeys", 1, func(c *Call) js.Value {
		c.Need(1)
		if v := c.Arg(0); v.IsNull() {
			return w.ResolvedPromise(js.Undefined)
		}
		return w.RejectedPromise(TypeErr("Failed to execute 'setMediaKeys' on 'HTMLMediaElement': parameter 1 is not of type 'MediaKeys'."))
	})
	me.Handlers("encrypted", "waitingforkey")
	w.installMediaTracks(me)

	if v := w.classes["HTMLVideoElement"]; v != nil {
		v.Getter("videoWidth", func(c *Call) js.Value { return Int(m(c).videoW) })
		v.Getter("videoHeight", func(c *Call) js.Value { return Int(m(c).videoH) })
		v.Getter("webkitDecodedFrameCount", func(c *Call) js.Value { return Int(m(c).decoded) })
		v.Getter("webkitDroppedFrameCount", func(c *Call) js.Value { return Int(m(c).dropped) })
		vpq := w.DefineClass("VideoPlaybackQuality", "", nil, 0)
		type quality struct {
			t              float64
			total, dropped int
		}
		vpq.Getter("creationTime", func(c *Call) js.Value { return Num(HostAs[*quality](c).t) })
		vpq.Getter("totalVideoFrames", func(c *Call) js.Value { return Int(HostAs[*quality](c).total) })
		vpq.Getter("droppedVideoFrames", func(c *Call) js.Value { return Int(HostAs[*quality](c).dropped) })
		vpq.Getter("corruptedVideoFrames", func(c *Call) js.Value { return Int(0) })
		v.Method("getVideoPlaybackQuality", 0, func(c *Call) js.Value {
			x := m(c)
			if x.player != nil {
				st := x.player.Update()
				x.dropped, x.decoded = st.Dropped, st.Decoded
			}
			return w.rt.NewHostObject(vpq.JS, &quality{t: w.nowMS(), total: x.decoded, dropped: x.dropped}).Value()
		})
		v.Method("requestVideoFrameCallback", 1, func(c *Call) js.Value {
			c.Need(1)
			fn := c.Arg(0)
			if !fn.IsCallable() {
				c.TypeError("Failed to execute 'requestVideoFrameCallback' on 'HTMLVideoElement': The callback provided as parameter 1 is not a function.")
			}
			x := m(c)
			x.rvfcNext++
			x.rvfc = append(x.rvfc, rvfcEntry{id: x.rvfcNext, cb: fn})
			if x.player != nil {
				x.player.SetHasRVFC(true)
			}
			return Int(x.rvfcNext)
		})
		v.Method("cancelVideoFrameCallback", 1, func(c *Call) js.Value {
			c.Need(1)
			x := m(c)
			id := int(c.Long(0))
			for i, e := range x.rvfc {
				if e.id == id {
					x.rvfc = slices.Delete(x.rvfc, i, i+1)
					break
				}
			}
			if x.player != nil {
				x.player.SetHasRVFC(len(x.rvfc) > 0)
			}
			return js.Undefined
		})
		v.PromiseMethod("requestPictureInPicture", 0, func(c *Call) js.Value {
			return w.RejectedPromise(DOMErr("NotSupportedError", "Picture-in-Picture is not supported."))
		})
		v.Prop("disablePictureInPicture", func(c *Call) js.Value { return Bool(c.Node().HasAttribute("disablepictureinpicture")) },
			func(c *Call, val js.Value) { c.Node().SetBoolAttr("disablepictureinpicture", c.RT.ToBoolean(val)) })
		v.Handlers("enterpictureinpicture", "leavepictureinpicture")
	}
	if a := w.classes["HTMLAudioElement"]; a != nil {
		w.formsNamedConstructor("Audio", a, 0, func(c *Call) js.Value {
			d := w.doc
			if d == nil {
				c.TypeError("Illegal constructor")
			}
			n := d.CreateElement("audio")
			n.SetAttribute("preload", "auto")
			if c.Has(0) {
				n.SetAttribute("src", c.Str(0))
			}
			return w.Wrap(n)
		})
	}
	w.installMediaSource()
	w.installMediaMisc()
}

// runRVFC runs requestVideoFrameCallback callbacks for a new frame.
func (m *mediaEl) runRVFC(st pipeline.State) {
	if len(m.rvfc) == 0 {
		return
	}
	cbs := m.rvfc
	m.rvfc = nil
	if m.player != nil {
		m.player.SetHasRVFC(false)
	}
	w := m.w
	now := w.nowMS()
	meta := w.rt.NewObject()
	set := func(k string, v js.Value) { _ = meta.Set(w.rt, k, v) }
	set("presentationTime", Num(now))
	set("expectedDisplayTime", Num(now))
	set("width", Int(m.videoW))
	set("height", Int(m.videoH))
	set("mediaTime", Num(st.Position.Seconds()))
	set("presentedFrames", Int(int(st.FrameGen)))
	set("processingDuration", Num(0))
	for _, e := range cbs {
		if _, err := w.rt.Call(e.cb, js.Undefined, Num(now), meta.Value()); err != nil {
			w.reportException(err)
		}
	}
}

// mediaQueryMatches evaluates a <source media> query.
func (w *Window) mediaQueryMatches(q string) bool {
	return css.ParseMediaQueryList(q).Matches(w.mediaEnv())
}
