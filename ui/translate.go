package ui

import (
	"context"
	"errors"
	"net/url"
	"sync"
	"time"

	"browser/a11y"
	"browser/assistant"
	"browser/engine"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/netload"
	"browser/platform"
)

// In-page translation with the AI assistant's model (only when the
// assistant is configured; nothing changes otherwise).
//
//   - The engine (engine/translate.go) collects the page's text in blocks,
//     writes translations back as plain text and keeps the originals; the
//     assistant package (assistant/translate.go) makes one model call per
//     batch, without tools, the page text wrapped as untrusted data.
//   - A translate button in the address bar shows when the page's
//     language (lang attribute, Content-Language or a detector) is not one
//     of the user's languages (the browser's languages and the assistant's
//     "Translate pages to"); a click translates the page in place (and
//     later toggles the original). The bar under the toolbar
//     (translate_bar.go) shows progress and the tokens used, and offers
//     "Show original", "Always translate <language>" and "Never translate
//     this site". "Translate selection" in the page context menu shows the
//     translation in a small popup (translate_pop.go).
//   - Page text is only sent after an explicit action: a click, or
//     "Always translate <language>", which the user turns on with a notice
//     saying page text goes to the provider. Private windows never
//     translate on their own. Browser pages, local files, frames and
//     password fields are never translated.
//   - A run translates what is in or near the viewport first, then the
//     rest in the background and content the page adds later (the
//     engine's watch, debounced), within a budget per page: source
//     characters, batches and time.

// Bounds of a page's translation.
const (
	xlBatchBlocks  = 40
	xlFirstChars   = 3000 // the first batch (the viewport) is small: quick
	xlBatchChars   = 6000
	xlPageChars    = 200000 // source characters sent per page
	xlMaxBatches   = 120
	xlMaxRunTime   = 20 * time.Minute
	xlBatchTimeout = 2 * time.Minute
	xlEngineWait   = 20 * time.Second
)

// xlTab is a tab's translation state (UI goroutine; a run's progress is
// under xlRun.mu).
type xlTab struct {
	info    engine.TranslatePageInfo // the engine's facts on the current document
	run     *xlRun                   // the translation of info.Doc (nil: none)
	autoDoc uint64                   // the document already considered for automatic translation
	polls   int                      // refreshes while the document loads
	src     string                   // the page language the user chose for info.Doc ("": detected)
}

// xlRun is the translation of one document.
type xlRun struct {
	doc      uint64
	page     *engine.Page
	lang     string // the page's language tag
	from, to string // English language names ("" from: unknown)
	auto     bool
	provider string // display name
	host     string
	started  time.Time
	cancel   context.CancelFunc
	exited   chan struct{} // closed when the run's goroutine returns
	wake     chan struct{}
	hidden   bool // the bar was closed (UI goroutine)

	mu       sync.Mutex
	done     int
	pending  int
	failed   int
	usage    assistant.Usage
	err      string
	busy     bool // a batch is with the model
	finished bool // the run ended (error, budget, page gone)
	limit    bool // the page's budget is used up
	original bool
}

func (r *xlRun) wakeUp() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// xlView is a snapshot of a run for painting.
type xlView struct {
	done, pending, failed int
	usage                 assistant.Usage
	err                   string
	busy, finished, limit bool
	original              bool
}

func (r *xlRun) view() xlView {
	r.mu.Lock()
	defer r.mu.Unlock()
	return xlView{done: r.done, pending: r.pending, failed: r.failed, usage: r.usage, err: r.err,
		busy: r.busy, finished: r.finished, limit: r.limit, original: r.original}
}

// xlConfigure follows t's documents (newEnginePage): the page's facts are
// read again when the URL changes and when a load ends.
func (b *Browser) xlConfigure(t *tab, cfg *engine.Config) {
	onURL, onLoading := cfg.OnURL, cfg.OnLoading
	cfg.OnURL = func(s string) {
		if onURL != nil {
			onURL(s)
		}
		t.postUser(func(b *Browser) { b.xlRefresh(t) })
	}
	cfg.OnLoading = func(l bool) {
		if onLoading != nil {
			onLoading(l)
		}
		if !l {
			t.postUser(func(b *Browser) { b.xlRefresh(t) })
		}
	}
}

// xlRefresh asks the engine for t's document facts.
func (b *Browser) xlRefresh(t *tab) {
	if t == nil || t.page == nil {
		return
	}
	if ok, _ := b.assistEnabledFor(t); !ok && t.xl == nil {
		return // the assistant is off for this tab: nothing to show
	}
	page := t.page
	page.TranslateInfo(func(info engine.TranslatePageInfo) {
		t.postUser(func(b *Browser) {
			if t.page == page {
				b.xlGotInfo(t, info)
			}
		})
	})
}

// xlGotInfo applies the engine's facts on t's document.
func (b *Browser) xlGotInfo(t *tab, info engine.TranslatePageInfo) {
	if !b.hasTab(t) {
		return
	}
	if t.xl == nil {
		t.xl = &xlTab{}
	}
	st := t.xl
	if info.Doc != st.info.Doc {
		st.polls, st.src = 0, ""
	}
	if r := st.run; r != nil && r.doc != info.Doc {
		r.cancel()
		st.run = nil
		if b.xl.confirm == t {
			b.xl.confirm = nil
		}
	}
	st.info = info
	if info.Allowed && !info.Loaded && st.polls < 40 {
		// still loading: look again (the language may come later)
		st.polls++
		time.AfterFunc(500*time.Millisecond, func() { t.postUser(func(b *Browser) { b.xlRefresh(t) }) })
	}
	if st.run == nil && info.Loaded && st.autoDoc != info.Doc {
		st.autoDoc = info.Doc
		if b.xlAutoOK(t) {
			b.xlStart(t, true, nil, nil)
		}
	}
	b.dirtyCh = true
	b.fxDirty()
}

// xlUserLangs are the primary subtags of the user's languages.
func (b *Browser) xlUserLangs() map[string]bool {
	m := map[string]bool{}
	for _, l := range netload.SystemLanguages() {
		if base := assistant.LanguageBase(l); base != "" {
			m[base] = true
		}
	}
	if x := b.assistApp(); x != nil {
		if base := assistant.LanguageBase(x.settings().TranslateTo); base != "" {
			m[base] = true
		}
	}
	if len(m) == 0 {
		m["en"] = true
	}
	return m
}

// xlForeign reports whether t's page is in a known language that is not
// the user's.
func (b *Browser) xlForeign(t *tab) bool {
	st := t.xl
	if st == nil || !st.info.Allowed || st.info.Lang == "" || assistant.LanguageName(st.info.Lang) == "" {
		return false
	}
	return !b.xlUserLangs()[assistant.LanguageBase(st.info.Lang)]
}

// xlSite is the "Never translate this site" key of t's page.
func xlSite(u string) string {
	p, err := url.Parse(u)
	if err != nil {
		return ""
	}
	return assistant.TranslateSite(p.Host)
}

// xlPrivate reports whether tab t is in a private browsing session
// (never automatic translation, never persists site exclusions).
func (b *Browser) xlPrivate(t *tab) bool { return b.isTabPrivate(t) }

// xlAutoOK reports whether t's page is translated without a click: the
// user chose "Always translate" its language (and acknowledged what it
// sends), not in a private window or tab, not a site they excluded.
func (b *Browser) xlAutoOK(t *tab) bool {
	if b.xlPrivate(t) || !b.xlForeign(t) {
		return false
	}
	if ok, _ := b.assistEnabledFor(t); !ok {
		return false
	}
	s := b.assistApp().settings()
	return s.TranslateAutoOK && s.AlwaysTranslates(t.xl.info.Lang) && !s.NeverTranslates(xlSite(t.xl.info.URL))
}

// xlChipShown reports whether the translate button shows in the address
// bar.
func (b *Browser) xlChipShown() bool {
	if !b.chromeShown() || b.addrFocus {
		return false
	}
	t := b.cur()
	if t == nil || t.xl == nil || !assistPageAllowed(t.url) || tabPending(t) {
		return false // tabPending: the committed document's language (siteinfo.go)
	}
	if t.xl.run != nil {
		return true
	}
	if ok, _ := b.assistEnabled(); !ok || !b.xlForeign(t) {
		return false
	}
	s := b.assistApp().settings()
	return !s.NeverTranslates(xlSite(t.xl.info.URL))
}

// xlChipRect is the translate button, left of the reader button.
func (b *Browser) xlChipRect() geom.Rect {
	r := b.readerRect()
	x := r.Min.X
	if b.readerShown() {
		x -= 30
	}
	return geom.RectXYWH(x, r.Min.Y, 28, r.H())
}

// xlChipClick translates the page, or toggles its original.
func (b *Browser) xlChipClick() {
	t := b.cur()
	if t == nil || t.xl == nil {
		return
	}
	if r := t.xl.run; r != nil {
		r.hidden = false
		b.xlShowOriginal(t, !r.view().original)
		return
	}
	b.xlStart(t, false, nil, nil)
}

// xlStart translates t's current document (a click, or automatic). When
// it replaces a run (after), it first waits for that run's goroutine to
// end, then calls prep: engine calls the old run had started are then
// queued before prep's and the new run's.
func (b *Browser) xlStart(t *tab, auto bool, after *xlRun, prep func()) {
	st := t.xl
	if st == nil || st.run != nil || !st.info.Allowed || t.page == nil {
		return
	}
	if auto && b.xlPrivate(t) {
		return
	}
	if ok, _ := b.assistEnabledFor(t); !ok {
		return
	}
	c, have := b.currentChoice()
	if !have {
		return
	}
	x := b.assistApp()
	s := x.settings()
	pc, ok := s.Provider(c.provider)
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	lang := st.info.Lang
	if st.src != "" {
		lang = st.src
	}
	r := &xlRun{doc: st.info.Doc, page: t.page, lang: lang, from: assistant.LanguageName(lang),
		to: b.assistTranslateLang(), auto: auto, provider: pc.DisplayName(), host: providerHost(s, pc.ID),
		started: time.Now(), cancel: cancel, exited: make(chan struct{}), wake: make(chan struct{}, 1)}
	r.busy = true
	st.run = r
	origin := ""
	if u, err := url.Parse(st.info.URL); err == nil {
		origin = u.Scheme + "://" + u.Host
	}
	model := c.model
	go func() {
		defer close(r.exited)
		defer cancel()
		if after != nil {
			select {
			case <-after.exited:
			case <-ctx.Done():
				r.end("", false)
				return
			}
		}
		if prep != nil {
			prep()
		}
		key := x.key(pc.ID)
		prov, err := assistant.NewProviderSession(x.withHeaders(pc), key, model, assistant.NewSessionID())
		if err != nil {
			r.end(assistErrText(err, pc.DisplayName(), r.host), false)
			t.post(func(b *Browser) { b.fxDirty() })
			return
		}
		b.xlRunLoop(ctx, t, r, prov, model, assistant.TranslateOptions{Target: r.to, Source: r.from, Origin: origin})
	}()
	b.dirtyCh = true
	b.fxDirty()
}

// end finishes a run (err "" when it simply stopped).
func (r *xlRun) end(err string, limit bool) {
	r.mu.Lock()
	r.finished, r.busy = true, false
	if err != "" && r.err == "" {
		r.err = err
	}
	r.limit = r.limit || limit
	r.mu.Unlock()
}

// xlWait runs an engine call and waits for its callback (false when the
// page doesn't answer in time or ctx ends).
func xlWait[T any](ctx context.Context, start func(func(T))) (T, bool) {
	ch := make(chan T, 1)
	start(func(v T) {
		select {
		case ch <- v:
		default:
		}
	})
	tm := time.NewTimer(xlEngineWait)
	defer tm.Stop()
	select {
	case v := <-ch:
		return v, true
	case <-ctx.Done():
	case <-tm.C:
	}
	var zero T
	return zero, false
}

// xlRunLoop translates the document batch by batch (its own goroutine).
func (b *Browser) xlRunLoop(ctx context.Context, t *tab, r *xlRun, prov assistant.Provider, model string, o assistant.TranslateOptions) {
	page := r.page
	repaint := func() { t.post(func(b *Browser) { b.dirtyCh = true; b.fxDirty() }) }
	defer repaint()
	page.TranslateWatch(r.doc, r.wakeUp)
	sent, batches := 0, 0
	for ctx.Err() == nil {
		r.mu.Lock()
		orig := r.original
		r.mu.Unlock()
		if orig {
			r.setBusy(false)
			repaint()
			select {
			case <-r.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		chars := xlBatchChars
		if batches == 0 {
			chars = xlFirstChars
		}
		chars = min(chars, xlPageChars-sent)
		if chars < 200 || batches >= xlMaxBatches || time.Since(r.started) > xlMaxRunTime {
			r.mu.Lock()
			more := r.pending > 0
			r.mu.Unlock()
			if more {
				r.end("", true)
				page.TranslateWatch(r.doc, nil)
				return
			}
			// nothing left: only new content would need more
			r.setBusy(false)
			repaint()
			select {
			case <-r.wake:
				r.end("", true)
				page.TranslateWatch(r.doc, nil)
			case <-ctx.Done():
			}
			return
		}
		bt, ok := xlWait(ctx, func(f func(engine.TranslateBatch)) { page.TranslateNext(r.doc, xlBatchBlocks, chars, f) })
		if !ok {
			if ctx.Err() == nil {
				r.end(i18n.T("translate.no_response", "The page did not respond."), false)
			}
			return
		}
		if bt.Err != "" {
			r.mu.Lock()
			first := r.done == 0
			r.mu.Unlock()
			msg := ""
			if first {
				msg = i18n.T("translate.cannot_translate", "This page can’t be translated: {reason}.", "reason", bt.Err)
			}
			r.end(msg, false)
			return
		}
		r.progress(bt, len(bt.Blocks))
		if len(bt.Blocks) == 0 {
			r.setBusy(false)
			repaint()
			select {
			case <-r.wake:
				continue
			case <-ctx.Done():
				return
			}
		}
		r.setBusy(true)
		repaint()
		items := make([]assistant.TranslateItem, len(bt.Blocks))
		for i, bl := range bt.Blocks {
			items[i] = assistant.TranslateItem{ID: bl.ID, Text: bl.Text}
			sent += len(bl.Text)
		}
		batches++
		res, err := b.xlTranslate(ctx, r, prov, model, o, items)
		var failed []int
		for _, it := range items {
			if _, ok := res[it.ID]; !ok {
				failed = append(failed, it.ID)
			}
		}
		ab, ok := xlWait(ctx, func(f func(engine.TranslateBatch)) { page.TranslateApply(r.doc, res, failed, f) })
		if ok {
			r.progress(ab, 0)
		}
		if err != nil {
			if ctx.Err() == nil {
				r.end(assistErrText(err, r.provider, r.host), false)
			}
			return
		}
		repaint()
	}
}

// xlTranslate sends a batch, then once more the items the reply left
// out (a reply cut short); the usage is added to the run.
func (b *Browser) xlTranslate(ctx context.Context, r *xlRun, prov assistant.Provider, model string, o assistant.TranslateOptions, items []assistant.TranslateItem) (map[int]string, error) {
	res := map[int]string{}
	for round := 0; round < 2 && len(items) > 0; round++ {
		bctx, cancel := context.WithTimeout(ctx, xlBatchTimeout)
		out, u, err := assistant.TranslateItems(bctx, prov, model, o, items)
		cancel()
		r.mu.Lock()
		r.usage.Add(u)
		r.mu.Unlock()
		if err != nil {
			if errors.Is(err, assistant.ErrTranslateRefused) && len(res) > 0 {
				return res, nil
			}
			return res, err
		}
		var missing []assistant.TranslateItem
		for _, it := range items {
			if t, ok := out[it.ID]; ok {
				res[it.ID] = t
			} else {
				missing = append(missing, it)
			}
		}
		if len(missing) == len(items) {
			break // nothing usable: don't ask again
		}
		items = missing
	}
	return res, nil
}

func (r *xlRun) setBusy(on bool) {
	r.mu.Lock()
	r.busy = on
	r.mu.Unlock()
}

// progress records the engine's counts (flying: blocks with the model).
func (r *xlRun) progress(bt engine.TranslateBatch, flying int) {
	r.mu.Lock()
	r.done, r.pending, r.failed = bt.Done, bt.Pending+flying, bt.Failed
	r.mu.Unlock()
}

// xlShowOriginal shows t's original text (on) or the translation.
func (b *Browser) xlShowOriginal(t *tab, on bool) {
	r := t.xl.run
	if r == nil {
		return
	}
	r.mu.Lock()
	r.original = on
	r.mu.Unlock()
	r.page.TranslateShow(r.doc, on)
	if !on {
		r.wakeUp()
	}
	b.dirtyCh = true
	b.fxDirty()
}

// xlRetry restarts a run that stopped on an error.
func (b *Browser) xlRetry(t *tab) {
	st := t.xl
	if st == nil || st.run == nil {
		return
	}
	old := st.run
	old.cancel()
	st.run = nil
	b.xlStart(t, old.auto, old, func() { old.page.TranslateRetry(old.doc) })
}

// xlRestart translates t's document again from the original text (the
// user chose another language): the current translation is dropped.
func (b *Browser) xlRestart(t *tab) {
	st := t.xl
	if st == nil {
		return
	}
	old := st.run
	if old == nil {
		b.xlStart(t, false, nil, nil)
		return
	}
	old.cancel()
	st.run = nil
	if b.xl.confirm == t {
		b.xl.confirm = nil
	}
	b.xlStart(t, false, old, func() { old.page.TranslateStop(old.doc) })
	if st.run == nil {
		// no provider any more: at least put the original back
		old.page.TranslateStop(old.doc)
	}
}

// xlSetTarget translates t's page into tag, which becomes the default
// ("Translate pages to") and a recent choice.
func (b *Browser) xlSetTarget(t *tab, tag string) {
	x := b.assistApp()
	if x == nil || assistant.LanguageTag(tag) == "" {
		return
	}
	s := x.settings()
	s.SetTranslateTarget(tag)
	_ = writeAssistSettings(x.prof.Prefs(), s)
	b.xlRestart(t)
}

// xlSetSource corrects the language of t's page and translates it again.
func (b *Browser) xlSetSource(t *tab, tag string) {
	if t.xl == nil || assistant.LanguageTag(tag) == "" {
		return
	}
	t.xl.src = assistant.LanguageTag(tag)
	b.xlRestart(t)
}

// xlTargets are the languages offered first as targets: the browser's
// languages, then the recent choices (newest first), then the current
// one, at most 8.
func (b *Browser) xlTargets() []string {
	var out []string
	seen := map[string]bool{}
	add := func(tag string) {
		if t := assistant.LanguageTag(tag); t != "" && !seen[t] && len(out) < 8 {
			seen[t] = true
			out = append(out, t)
		}
	}
	for _, l := range netload.SystemLanguages() {
		add(l)
	}
	if x := b.assistApp(); x != nil {
		s := x.settings()
		for i := len(s.TranslateRecent) - 1; i >= 0; i-- {
			add(s.TranslateRecent[i])
		}
		add(s.TranslateTo)
	}
	add("en")
	return out
}

// xlStop ends t's translation and puts the original back.
func (b *Browser) xlStop(t *tab) {
	st := t.xl
	if st == nil || st.run == nil {
		return
	}
	r := st.run
	r.cancel()
	r.page.TranslateStop(r.doc)
	st.run = nil
	if b.xl.confirm == t {
		b.xl.confirm = nil
	}
	b.dirtyCh = true
	b.fxDirty()
}

// paintXLChip draws the translate button (paintChrome): "A" over a
// second, filled square, highlighted while a translation is shown.
func (b *Browser) paintXLChip(p *painter) {
	if !b.xlChipShown() {
		return
	}
	r := b.xlChipRect()
	t := b.cur()
	active := t.xl.run != nil && !t.xl.run.view().original
	p.round(r, r.H()/2, colField)
	if b.hoverBtn == "xlchip" {
		p.round(r, r.H()/2, colHover)
	}
	col := colIcon
	if active {
		col = colFocus
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	back := geom.RectXYWH(cx-8, cy-7.5, 10, 10)
	front := geom.RectXYWH(cx-1.5, cy-2, 10, 10)
	p.strokeRound(back.Inset(0.6, 0.6, 0.6, 0.6), 2, 1.2, col)
	ps := *p
	ps.size = 8.5
	ps.text("A", back.Min.X+2.2, back.Min.Y+8, 0, col)
	p.round(front, 2, col)
	ps.text("a", front.Min.X+2.6, front.Min.Y+7.6, 0, colOnAccent)
}

// xlChipMouse handles the translate button (browseMouse). True if
// consumed.
func (b *Browser) xlChipMouse(e platform.MouseEvent) bool {
	pt := b.devPt(e.X, e.Y)
	on := b.xlChipShown() && b.xlChipRect().Contains(pt)
	if !on {
		if b.hoverBtn == "xlchip" {
			b.hoverBtn = ""
			b.dirtyCh = true
		}
		return false
	}
	if b.hoverBtn != "xlchip" {
		b.hoverBtn = "xlchip"
		b.dirtyCh = true
	}
	if e.Kind == platform.MouseDown && e.Button == platform.ButtonLeft {
		b.xlChipClick()
	}
	return true
}

// xlChipName is the translate button's accessible name.
func (b *Browser) xlChipName() string {
	t := b.cur()
	if t != nil && t.xl != nil && t.xl.run != nil {
		if t.xl.run.view().original {
			return i18n.T("translate_bar.show_translation", "Show translation")
		}
		return i18n.T("translate_bar.show_original", "Show original")
	}
	if t != nil && t.xl != nil {
		if n := langName(t.xl.info.Lang); n != "" {
			return i18n.T("translate.translate_page_lang", "Translate this page ({lang})", "lang", n)
		}
	}
	return i18n.T("translate.translate_page", "Translate this page")
}

// axXLChip is the translate button's accessibility node id.
const axXLChip a11y.NodeID = 35

// xlChipAX is the translate button's accessibility node (a toggle).
func (b *Browser) xlChipAX(btn axBtnFunc) a11y.Node {
	n := btn(axXLChip, "xlchip", b.xlChipName(), true, b.xlChipRect())
	n.Role = a11y.RoleToggleButton
	n.States |= a11y.StatePressable
	if t := b.cur(); t != nil && t.xl != nil && t.xl.run != nil && !t.xl.run.view().original {
		n.States |= a11y.StatePressed
	}
	return n
}

// xlLangName names a language tag for the bar ("this language" if
// unknown).
func xlLangName(tag string) string {
	if n := langName(tag); n != "" {
		return n
	}
	return i18n.T("translate.page_language", "the page’s language")
}
