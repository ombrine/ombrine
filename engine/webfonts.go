package engine

import (
	"encoding/binary"
	"errors"
	"net/url"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"browser/css"
	"browser/gfx/text"
	"browser/internal/secfetch"
	"browser/netload"
	"browser/webapi"
)

// Web fonts (@font-face and the CSS Font Loading API).
//
// Every document has its own font database (text.FontDB.NewDocumentDB):
// web fonts never leak into other documents. Faces are registered with it
// as soon as their rule applies (or a script adds a FontFace to
// document.fonts) and loaded lazily, as Chromium does: the database calls
// back when text of the family needs a character in the face's
// unicode-range. Sources are tried in order (format()/tech() hints that
// name unsupported formats are skipped without fetching; local() matches
// installed faces by full or PostScript name); URL sources are fetched in
// CORS mode through secfetch with the document's origin, so a
// cross-origin font without Access-Control-Allow-Origin fails.
//
// font-display follows Chromium's timings, measured from the start of
// the load: auto/block hide waiting text for 3s and then swap; swap shows
// the fallback at once; fallback hides it for 100ms and gives up after
// 3s; optional hides it for 100ms and gives up then. Every state change
// invalidates the layout and the tile cache (fontsChanged).
//
// A font load started before the document's load event delays it. Faces
// are discovered by a layout pass when the load event would otherwise
// fire (discoverFonts, called from checkLoad).

// Display periods (variables so tests can shorten them).
var (
	fontShortLimit = 100 * time.Millisecond
	fontLongLimit  = 3 * time.Second
)

// Per-document limits.
const (
	maxDocFontBytes   = 64 << 20 // decoded font data held by a document
	maxDocFontFaces   = 1000     // CSS-connected faces
	maxDocFontFetches = 512      // distinct font URLs
)

var errFontLimit = errors.New("engine: web font limit reached")

// docFonts is the web font state of a document.
type docFonts struct {
	ds      *docState
	db      *text.FontDB
	css     []*webFace            // CSS-connected faces in document order
	fetches map[string]*fontFetch // per-URL fetches, shared by faces
	bytes   int64                 // decoded font bytes
	obs     func(webapi.FontFaceHandle)
	scripts int // faces created by script

	mu         sync.Mutex // guards needQ/needPosted (need runs under the FontDB lock)
	needQ      []*webFace
	needPosted bool

	discovered bool
	lastRules  []*css.FontFaceRule // rules of the last sync
}

func sameRules(a, b []*css.FontFaceRule) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// fontFetch is one font URL's fetch.
type fontFetch struct {
	done    bool
	raw     []byte // decoded sfnt data
	err     error
	waiters []func([]byte, bool, error)
	valid   bool // raw passed text.ValidateWebFont
	// decoded on the fetch worker (decodeFontOffLoop) before the future
	// completes: WOFF/WOFF2 decompression and sfnt validation
	dec    []byte
	decErr error
	decOK  bool
}

// webFace is one face: an @font-face rule or a FontFace made by script.
// It implements webapi.FontFaceHandle.
type webFace struct {
	df         *docFonts
	rule       *css.FontFaceRule
	ruleKey    string // faceKey(rule) (CSS-connected faces)
	cssConn    bool
	wf         *text.WebFace // registration with the document database (nil when not in the set)
	status     webapi.FontFaceStatus
	errName    string
	raw        []byte // decoded font data once loaded
	local      string // local() name that loaded
	blockEnded bool
	expired    bool // the font-display failure period started before the data arrived
	timers     []*time.Timer
	blocker    bool
	gen        int // bumped on removal to drop stale callbacks
	removed    bool
	netErr     bool
}

func (f *webFace) Rule() *css.FontFaceRule { return f.rule }
func (f *webFace) CSSConnected() bool      { return f.cssConn }
func (f *webFace) ErrorName() string       { return f.errName }

// Status reports FontFace.status; a face whose load rendering requested
// is "loading" right away (before the posted task starts the fetch).
func (f *webFace) Status() webapi.FontFaceStatus {
	if f.status == webapi.FontFaceUnloaded && f.wf != nil && f.wf.Status() == text.WebFaceLoading {
		return webapi.FontFaceLoading
	}
	return f.status
}

// fontDB returns the document's font database.
func (ds *docState) fontDB() *text.FontDB {
	return ds.webFonts().db
}

func (ds *docState) webFonts() *docFonts {
	if ds.wfonts == nil {
		ds.wfonts = &docFonts{ds: ds, db: ds.p.fonts.NewDocumentDB(),
			fetches: map[string]*fontFetch{}}
	}
	return ds.wfonts
}

// maxNotedFontFamilies bounds the families fontsChanged records for the
// next layout (more: it lays out from scratch).
const maxNotedFontFamilies = 64

// fontsChanged invalidates layout and painted tiles after a web font
// state change (arrival, failure, block period end, faces added or
// removed) of the faces of families: the next layout lays out the text
// using them again and reuses the rest (layout.Tree.NoteFontsChanged).
// No family (unknown) makes it lay out from scratch. Every change of
// the document's font database must be followed by a call.
func (ds *docState) fontsChanged(families ...string) {
	if ds.res != nil && ds.res.Engine.FontUnitsUsed() {
		ds.res.InvalidateFontStyles() // the styles using ex/ch/cap/ic
	}
	if !ds.fontFamsAll {
		for _, f := range families {
			if !slices.Contains(ds.fontFams, f) {
				ds.fontFams = append(ds.fontFams, f)
			}
		}
		if len(families) == 0 || len(ds.fontFams) > maxNotedFontFamilies {
			ds.fontFamsAll, ds.fontFams = true, ds.fontFams[:0]
		}
	}
	ds.fontGen++
	ds.resGen++
	ds.loadGen++
	ds.p.dirty = true
}

// syncFontFaces registers the document's current @font-face rules and
// unregisters faces whose rules went away. Faces of unchanged rules keep
// their state (no refetch).
func (ds *docState) syncFontFaces() {
	if ds.unloaded {
		return
	}
	df := ds.webFonts()
	rules := ds.res.Engine.FontFaces()
	if sameRules(rules, df.lastRules) {
		return
	}
	df.lastRules = append(df.lastRules[:0], rules...)
	// Faces are kept for the same rule objects (looked up by pointer);
	// only rules not seen before are compared by their text with the
	// faces left over (a sheet parsed again with the same @font-face
	// rules keeps its loaded faces), so serializing every rule on each
	// sheet change is avoided.
	oldByRule := make(map[*css.FontFaceRule][]*webFace, len(df.css))
	for _, f := range df.css {
		oldByRule[f.rule] = append(oldByRule[f.rule], f)
	}
	var list []*webFace
	var changed []string // families of the faces added or dropped
	type slot struct {
		i int
		r *css.FontFaceRule
	}
	var pending []slot // rules without a face of the same rule object
	for _, r := range rules {
		if r == nil || r.Family == "" || len(r.Sources) == 0 {
			continue
		}
		if len(list) >= maxDocFontFaces {
			break
		}
		var f *webFace
		if l := oldByRule[r]; len(l) > 0 {
			f, oldByRule[r] = l[0], l[1:]
		} else {
			pending = append(pending, slot{len(list), r})
		}
		list = append(list, f)
	}
	var byKey map[string][]*webFace
	if len(pending) > 0 {
		byKey = map[string][]*webFace{}
		for _, l := range oldByRule {
			for _, f := range l {
				byKey[f.ruleKey] = append(byKey[f.ruleKey], f)
			}
		}
	}
	for _, p := range pending {
		r := p.r
		key := faceKey(r)
		var f *webFace
		if l := byKey[key]; len(l) > 0 {
			f, byKey[key] = l[0], l[1:]
			f.rule, f.ruleKey = r, key
		} else {
			f = &webFace{df: df, rule: r, cssConn: true, ruleKey: key}
			df.register(f)
			changed = append(changed, r.Family)
		}
		list[p.i] = f
	}
	drop := func(l []*webFace) {
		for _, f := range l {
			f.removed = true
			f.unregister()
			changed = append(changed, f.rule.Family)
		}
	}
	if byKey != nil {
		for _, l := range byKey {
			drop(l)
		}
	} else {
		for _, l := range oldByRule {
			drop(l)
		}
	}
	df.css = list
	if len(changed) > 0 {
		ds.fontsChanged(changed...)
	}
}

// faceKey identifies an @font-face rule by its text (and base URL), to
// keep a face across a re-parse of the same rule.
func faceKey(r *css.FontFaceRule) string {
	return r.Family + "\x00" + r.BaseURL + "\x00" + r.CSSText()
}

// register adds f to the document database, carrying its load state over.
func (df *docFonts) register(f *webFace) {
	if f.wf != nil || f.status == webapi.FontFaceError {
		return
	}
	need := func() { df.queueNeed(f) }
	wf, err := df.db.AddPendingWebFont(f.rule.Family, webapi.FontDescriptor(f.rule), need)
	if err != nil {
		return
	}
	f.wf = wf
	switch f.status {
	case webapi.FontFaceLoaded:
		switch {
		case f.expired:
			wf.SetFailed()
		case f.local != "":
			if wf.SetLocal(f.local) != nil {
				wf.SetFailed()
			}
		default:
			if wf.SetData(f.raw) != nil {
				wf.SetFailed()
			}
		}
	case webapi.FontFaceLoading:
		wf.MarkLoading()
		if f.expired {
			wf.SetFailed()
		} else if f.blockEnded {
			wf.EndBlock()
		}
	}
}

// unregister removes f from the database and cancels its timers.
func (f *webFace) unregister() {
	f.gen++
	for _, t := range f.timers {
		t.Stop()
	}
	f.timers = nil
	if f.wf != nil {
		f.wf.Remove()
		f.wf = nil
	}
	f.releaseBlocker()
}

func (f *webFace) releaseBlocker() {
	if f.blocker {
		f.blocker = false
		f.df.ds.removeBlocker()
	}
}

// queueNeed is the database's need callback: it may run on any goroutine
// with the database locked, so it only queues.
func (df *docFonts) queueNeed(f *webFace) {
	df.mu.Lock()
	df.needQ = append(df.needQ, f)
	post := !df.needPosted
	df.needPosted = true
	df.mu.Unlock()
	if post {
		df.ds.post("networking", df.drainNeeds)
	}
}

// drainNeeds starts the loads rendering asked for.
func (df *docFonts) drainNeeds() {
	df.mu.Lock()
	q := df.needQ
	df.needQ, df.needPosted = nil, false
	df.mu.Unlock()
	for _, f := range q {
		if !f.removed && !df.ds.unloaded {
			f.startLoad(true)
		}
	}
}

func (df *docFonts) notify(f *webFace) {
	if df.obs != nil && !df.ds.unloaded {
		obs := df.obs
		df.ds.p.safely("fontface", func() { obs(f) })
		df.ds.checkpoint()
	}
}

// startLoad begins loading f (font-display timers, sources in order).
// fromRender tells that the database already moved the face to loading.
func (f *webFace) startLoad(fromRender bool) {
	if f.status != webapi.FontFaceUnloaded {
		return
	}
	df := f.df
	ds := df.ds
	f.status = webapi.FontFaceLoading
	if !fromRender && f.wf != nil && f.wf.MarkLoading() {
		ds.fontsChanged(f.rule.Family)
	}
	g := f.gen
	after := func(d time.Duration, fn func()) {
		f.timers = append(f.timers, time.AfterFunc(d, func() {
			ds.post("timer", func() {
				if f.gen == g && f.status == webapi.FontFaceLoading {
					fn()
				}
			})
		}))
	}
	switch f.rule.Display {
	case "swap":
	case "fallback":
		after(fontShortLimit, f.endBlock)
		after(fontLongLimit, f.expire)
	case "optional":
		after(fontShortLimit, f.expire)
	default: // auto, block
		after(fontLongLimit, f.endBlock)
	}
	if !ds.loadFired {
		ds.addBlocker()
		f.blocker = true
	}
	df.notify(f)
	f.trySource(0)
}

// endBlock ends the block period: waiting text shows the fallback.
func (f *webFace) endBlock() {
	f.blockEnded = true
	if f.wf != nil {
		f.wf.EndBlock()
		f.df.ds.fontsChanged(f.rule.Family)
	}
}

// expire starts the failure period: the face is not used for rendering
// in this document even if it arrives later.
func (f *webFace) expire() {
	f.expired = true
	if f.wf != nil {
		f.wf.SetFailed()
		f.df.ds.fontsChanged(f.rule.Family)
	}
}

// trySource loads the face from its i-th source onward.
func (f *webFace) trySource(i int) {
	df := f.df
	ds := df.ds
	g := f.gen
	for ; i < len(f.rule.Sources); i++ {
		s := f.rule.Sources[i]
		if s.Local != "" {
			if f.wf != nil {
				if f.wf.SetLocal(s.Local) == nil {
					f.local = s.Local
					f.succeed()
					return
				}
			} else if df.db.HasLocalFont(s.Local) {
				f.local = s.Local
				f.succeed()
				return
			}
			continue
		}
		if s.URL == "" || !webapi.FontFormatSupported(s.Format, s.Tech) {
			continue
		}
		base := ds.baseURL()
		if f.rule.BaseURL != "" {
			if b, err := netload.ParseURL(f.rule.BaseURL); err == nil {
				base = b
			}
		}
		u, err := netload.Resolve(base, s.URL)
		if err != nil {
			continue
		}
		next := i + 1
		df.fetch(u, func(raw []byte, valid bool, err error) {
			if f.gen != g || f.status != webapi.FontFaceLoading {
				return
			}
			if err == nil && !valid {
				err = text.ValidateWebFont(raw)
			}
			if err == nil && f.wf != nil && !f.expired {
				err = f.wf.SetData(raw)
			}
			if err != nil {
				f.netErr = true
				if !errors.Is(err, errFontLimit) {
					ds.p.console("warn", "Failed to load font: "+redactURL(u)+" ("+err.Error()+")")
				}
				f.trySource(next)
				return
			}
			f.raw = raw
			f.succeed()
		})
		return
	}
	f.status = webapi.FontFaceError
	f.errName = "NetworkError"
	if !f.netErr && f.raw == nil {
		f.errName = "SyntaxError"
		for _, s := range f.rule.Sources {
			if s.URL != "" || s.Local != "" {
				f.errName = "NetworkError"
			}
		}
	}
	if f.wf != nil {
		f.wf.SetFailed()
	}
	f.finish()
}

func (f *webFace) succeed() {
	f.status = webapi.FontFaceLoaded
	f.finish()
}

func (f *webFace) finish() {
	for _, t := range f.timers {
		t.Stop()
	}
	f.timers = nil
	f.df.ds.fontsChanged(f.rule.Family)
	f.df.notify(f)
	f.releaseBlocker()
}

// fetch fetches a font URL once per document (CORS mode) and hands the
// decoded data to cb on the event loop.
func (df *docFonts) fetch(u *url.URL, cb func([]byte, bool, error)) {
	ds := df.ds
	key := u.String()
	ff := df.fetches[key]
	if ff == nil {
		if len(df.fetches) >= maxDocFontFetches {
			cb(nil, false, errFontLimit)
			return
		}
		ff = &fontFetch{}
		df.fetches[key] = ff
		prov := &fetchProv{}
		fut := decodeFontOffLoop(ds, ff, prov, ds.fetchCORS(u, netload.DestFont, webapi.CORSAnonymous, prov))
		ds.onDone(fut, "networking", func() { df.completeFetch(ff, fut, prov) })
	}
	if ff.done {
		cb(ff.raw, ff.valid, ff.err)
		return
	}
	ff.waiters = append(ff.waiters, cb)
}

// fontDecodeSem bounds the web font decodes (WOFF/WOFF2 inflation and
// sfnt validation, up to woff.MaxDecodedSize each plus the validator's
// tables) running at once on worker goroutines, process-wide.
var fontDecodeSem = make(chan struct{}, 2)

// fontDecodes counts the web font decodes (inflations) started and
// running, and the most that ran at once: tests check that data past the
// budget is never inflated and that decodes stay few at a time without
// relying on process heap figures.
var fontDecodes struct{ started, running, peak atomic.Int64 }

// declaredFontSize is the decoded size font data announces before it is
// decoded: the totalSfntSize of a WOFF or WOFF2 header, the length of
// anything else (sfnt data decodes to itself).
func declaredFontSize(b []byte) int64 {
	if len(b) >= 20 {
		switch binary.BigEndian.Uint32(b) {
		case 0x774F4646, 0x774F4632: // 'wOFF', 'wOF2'
			return max(int64(binary.BigEndian.Uint32(b[16:])), 1)
		}
	}
	return int64(len(b))
}

// decodeFontBudgeted decodes web font data (and validates it if
// validate), charging the decoded size to the document's font budget
// (maxDocFontBytes, then page and process: imagebudget.go) before
// decoding: data whose header announces more than the budget has room
// for is not inflated at all. A decoder output larger than announced must
// fit as well. On success the document holds a reservation of exactly
// len(raw), which the caller keeps (df.bytes) or releases; on failure
// nothing stays reserved. Goroutine-safe.
func decodeFontBudgeted(ds *docState, body []byte, validate bool) (raw []byte, err error) {
	held := declaredFontSize(body)
	if held > maxDocFontBytes || !ds.reserveFontBytes(held) {
		return nil, errFontLimit
	}
	defer func() {
		if r := recover(); r != nil {
			raw, err = nil, errors.New("font decoder failed")
		}
		if err != nil {
			ds.releaseFontBytes(held)
			raw = nil
		}
	}()
	fontDecodes.started.Add(1)
	for n, p := fontDecodes.running.Add(1), fontDecodes.peak.Load(); n > p && !fontDecodes.peak.CompareAndSwap(p, n); p = fontDecodes.peak.Load() {
	}
	raw, err = func() ([]byte, error) {
		defer fontDecodes.running.Add(-1)
		return text.DecodeWebFont(body)
	}()
	if err == nil && raw == nil {
		err = errors.New("font decoder failed")
	}
	if err == nil && validate {
		err = text.ValidateWebFont(raw)
	}
	if err != nil {
		return nil, err
	}
	switch n := int64(len(raw)); {
	case n > held:
		if !ds.reserveFontBytes(n - held) {
			return nil, errFontLimit
		}
		held = n
	case n < held:
		ds.releaseFontBytes(held - n)
		held = n
	}
	return raw, nil
}

// decodeFontOffLoop returns a future that completes like fut after the
// font data was decoded (WOFF/WOFF2 to sfnt) and validated on a worker
// goroutine (ff.dec), so the event loop only registers it. Both steps are
// pure and bounded by the decoder's own limits; a panic is a decode
// failure. The decoded size is charged to the document before decoding
// (decodeFontBudgeted), and fontDecodeSem keeps the number of decodes in
// flight small: a document naming hundreds of fonts that inflate to tens
// of MiB each used to inflate them all at once.
func decodeFontOffLoop(ds *docState, ff *fontFetch, prov *fetchProv, fut *future) *future {
	return ds.decodeAfter(fut, func(f *future) {
		r := f.resp
		if f.err != nil || r == nil || !r.OK() || len(r.Body) == 0 || prov.tainting == secfetch.Opaque {
			return // completeFetch reports the error
		}
		select {
		case fontDecodeSem <- struct{}{}:
		case <-ds.ctx.Done():
			return
		}
		defer func() { <-fontDecodeSem }()
		ff.dec, ff.decErr = decodeFontBudgeted(ds, r.Body, true)
		ff.decOK = true
	})
}

func (df *docFonts) completeFetch(ff *fontFetch, fut *future, prov *fetchProv) {
	if ff.done {
		return
	}
	ff.done = true
	r, err := fut.resp, fut.err
	switch {
	case err != nil:
	case r == nil || !r.OK() || len(r.Body) == 0:
		err = errors.New("bad response")
	case prov.tainting == secfetch.Opaque:
		err = errors.New("CORS check failed")
	}
	if err == nil {
		df.ds.accountBytes(r)
		// decoded (WOFF/WOFF2-decompressed) font data is charged to the
		// per-document, page and process budgets before decoding
		// (decodeFontBudgeted): a successful decode holds its bytes
		var raw []byte
		if ff.decOK {
			raw, err = ff.dec, ff.decErr
			ff.dec = nil
			ff.valid = err == nil
		} else {
			err = errors.New("font decoder failed")
			df.ds.p.safely("font", func() { raw, err = decodeFontBudgeted(df.ds, r.Body, false) })
		}
		if err == nil {
			df.bytes += int64(len(raw))
			ff.raw = raw
		}
	}
	ff.err = err
	ws := ff.waiters
	ff.waiters = nil
	for _, cb := range ws {
		cb(ff.raw, ff.valid, ff.err)
	}
}

// discoverFonts runs when the load event is about to fire: it brings the
// @font-face registrations up to date and lays the document out once so
// that the faces its text needs start loading (and delay the load event,
// as in Chromium). It reports whether loads are now pending.
func (ds *docState) discoverFonts() bool {
	if ds.unloaded || ds.layoutBusy {
		return false
	}
	df := ds.webFonts()
	if df.discovered {
		return false
	}
	df.discovered = true
	ds.res.Sheets()
	if len(ds.res.Engine.FontFaces()) == 0 && df.scripts == 0 {
		return false
	}
	ds.syncFontFaces()
	unloaded := false
	for _, f := range df.css {
		if f.status == webapi.FontFaceUnloaded {
			unloaded = true
			break
		}
	}
	if !unloaded && df.scripts == 0 {
		return false
	}
	ds.layoutTree()
	df.drainNeeds()
	return ds.loadBlockers > 0
}

// ---- webapi.FontHost ----

// CSSFontFaces implements webapi.FontHost.
func (h *host) CSSFontFaces() []webapi.FontFaceHandle {
	ds := h.ds
	ds.res.Sheets()
	ds.syncFontFaces()
	df := ds.webFonts()
	out := make([]webapi.FontFaceHandle, len(df.css))
	for i, f := range df.css {
		out[i] = f
	}
	return out
}

// NewFontFace implements webapi.FontHost.
func (h *host) NewFontFace(rule *css.FontFaceRule, data []byte, hasData bool) webapi.FontFaceHandle {
	df := h.ds.webFonts()
	df.scripts++
	f := &webFace{df: df, rule: rule}
	switch {
	case hasData:
		raw, err := decodeFontBudgeted(h.ds, data, true)
		if err != nil {
			f.status, f.errName = webapi.FontFaceError, "SyntaxError"
		} else {
			df.bytes += int64(len(raw))
			f.raw = raw
			f.status = webapi.FontFaceLoaded
		}
	case len(rule.Sources) == 0:
		f.status, f.errName = webapi.FontFaceError, "SyntaxError"
	}
	return f
}

// SetFontFaceDescriptor implements webapi.FontHost.
func (h *host) SetFontFaceDescriptor(fh webapi.FontFaceHandle, name, value string) bool {
	f, ok := fh.(*webFace)
	if !ok {
		return false
	}
	r := f.rule.Clone()
	if !css.SetFontFaceDescriptor(r, name, value) {
		return false
	}
	old := f.rule.Family
	f.rule = r
	if f.wf != nil {
		f.wf.Remove()
		f.wf = nil
		f.df.register(f)
		h.ds.fontsChanged(old, r.Family)
	}
	return true
}

// LoadFontFace implements webapi.FontHost.
func (h *host) LoadFontFace(fh webapi.FontFaceHandle) {
	if f, ok := fh.(*webFace); ok && !f.removed {
		f.startLoad(false)
	}
}

// SetFontFaceInSet implements webapi.FontHost.
func (h *host) SetFontFaceInSet(fh webapi.FontFaceHandle, in bool) {
	f, ok := fh.(*webFace)
	if !ok || f.cssConn {
		return
	}
	if in {
		if f.wf == nil {
			f.df.register(f)
			h.ds.fontsChanged(f.rule.Family)
		}
		return
	}
	if f.wf != nil {
		f.wf.Remove()
		f.wf = nil
		h.ds.fontsChanged(f.rule.Family)
	}
}

// SetFontFaceObserver implements webapi.FontHost.
func (h *host) SetFontFaceObserver(fn func(webapi.FontFaceHandle)) {
	h.ds.webFonts().obs = fn
}

// fontFormatOK reports whether a src format() hint names a supported
// format.
func fontFormatOK(f string) bool { return webapi.FontFormatSupported(f, nil) }

// fontsEnvironmentReady tells document.fonts that the document finished
// loading, so it is no longer "pending on the environment" (CSS Font
// Loading §2.5): fonts.ready may resolve.
func (ds *docState) fontsEnvironmentReady() {
	if df := ds.wfonts; df != nil && df.obs != nil && !ds.unloaded {
		obs := df.obs
		ds.p.safely("fontface", func() { obs(nil) })
	}
}

// FontsPendingOnEnvironment implements webapi.FontEnvironment.
func (h *host) FontsPendingOnEnvironment() bool { return !h.ds.loadFired }
