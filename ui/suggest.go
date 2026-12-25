package ui

import (
	"image"
	"math"
	"net/url"
	"sort"
	"strings"
	"unicode/utf8"

	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/platform"
	"browser/profile"
)

// Address-bar suggestions, like Chromium's omnibox: as the user types,
// a dropdown under the address bar lists
//
//   - the default match (row 0, selected): the top history match completed
//     inline when the input is a prefix of its URL and the URL was typed
//     before or visited repeatedly, else what was typed (a URL, or a search),
//   - history matches ranked by profile.History.Suggest (frecency: visit
//     and typed counts, recency; host prefix > word start > title),
//     bookmarks (boosted) and open tabs ("Switch to this tab"),
//   - a search row for the typed text.
//
// Up/Down select (the address bar shows the selected URL), Enter opens,
// Escape reverts, Shift+Delete removes a history row, the mouse hovers
// and clicks (× removes). Everything is local: no network suggestions.

const (
	suggRowH    = 32.0
	maxSuggRows = 8
	maxSuggTabs = 2
)

type sKind int

const (
	sURL      sKind = iota // what was typed, as an address
	sSearch                // search for the typed text
	sHistory               // history entry
	sBookmark              // bookmark (not in the history)
	sTab                   // open tab
)

type suggestItem struct {
	kind    sKind
	url     string
	title   string
	fill    string // address-bar text when the row is selected
	tab     *tab
	starred bool
	score   float64
	inline  bool
	typed   bool // the "what you typed" row (typedItem)
}

type suggestState struct {
	open     bool
	items    []suggestItem
	sel      int // selected row (0: the default match)
	hover    int // row under the pointer (-1)
	hoverX   bool
	typed    string // the user's own text
	inline   string // inline completion appended to typed (selected in the bar)
	lastText string // address-bar text the items were computed for
	tab      *tab   // tab the dropdown belongs to
}

func (b *Browser) suggestOpen() bool {
	s := &b.fx.sugg
	return s.open && len(s.items) > 0 && b.addrFocus && b.chromeShown() && s.tab == b.cur()
}

// syncSuggest closes the dropdown when the address bar lost the focus or
// the tab changed.
func (b *Browser) syncSuggest() {
	s := &b.fx.sugg
	if s.open && (!b.addrFocus || s.tab != b.cur() || !b.chromeShown()) {
		b.closeSuggest()
	}
}

func (b *Browser) closeSuggest() {
	s := &b.fx.sugg
	if !s.open && s.items == nil {
		return
	}
	*s = suggestState{}
	b.fxDirty()
}

// addrChanged runs after every address-bar key (addrKey): it refreshes
// the suggestions when the text changed.
func (b *Browser) addrChanged(e platform.KeyEvent) {
	if !b.addrFocus {
		b.closeSuggest()
		return
	}
	text := string(b.addr)
	s := &b.fx.sugg
	if s.open && text == s.lastText {
		return
	}
	s0, s1 := min(b.anchor, b.caret), max(b.anchor, b.caret)
	atEnd := s0 == s1 && s1 == len(b.addr)
	// inline completion only while typing characters at the end (not on
	// deletion or paste)
	allowInline := atEnd && e.Text != "" && !accelMods(e.Mods) && utf8.RuneCountInString(e.Text) == 1
	b.updateSuggest(text, allowInline)
}

// updateSuggest recomputes the rows for the typed text.
func (b *Browser) updateSuggest(typed string, allowInline bool) {
	s := &b.fx.sugg
	t := b.cur()
	trim := strings.TrimSpace(typed)
	if trim == "" || t == nil {
		b.closeSuggest()
		return
	}
	*s = suggestState{open: true, typed: typed, hover: -1, tab: t}
	s.items = b.buildSuggestions(typed)
	if len(s.items) > 0 && s.items[0].inline && allowInline {
		if comp := inlineCompletion(typed, s.items[0].url); comp != "" {
			s.inline = comp
			b.addr = []rune(typed + comp)
			b.anchor, b.caret = utf8.RuneCountInString(typed), len(b.addr)
		}
	}
	if s.inline == "" && len(s.items) > 0 && s.items[0].inline {
		// not completed inline: what was typed is the default match
		s.items = append([]suggestItem{b.typedItem(typed)}, s.items...)
		if len(s.items) > maxSuggRows {
			s.items = s.items[:maxSuggRows]
		}
		s.items = dedupeSuggest(s.items)
	}
	s.lastText = string(b.addr)
	b.fxDirty()
}

// typedItem is the "what you typed" row: an address or a search.
func (b *Browser) typedItem(typed string) suggestItem {
	c := ClassifyInput(typed)
	switch c.Kind {
	case InputURL:
		return suggestItem{kind: sURL, url: c.URL, title: "", fill: typed}
	case InputAmbiguous:
		if strings.Contains(c.Host, ".") {
			return suggestItem{kind: sURL, url: c.URL, fill: typed}
		}
	}
	return suggestItem{kind: sSearch, url: b.searchFor(c.Text), title: c.Text, fill: typed, typed: true}
}

// buildSuggestions ranks history, bookmarks and tabs for typed.
func (b *Browser) buildSuggestions(typed string) []suggestItem {
	var cands []suggestItem
	seen := map[string]int{}
	add := func(it suggestItem) {
		if i, ok := seen[it.url]; ok {
			if it.score > cands[i].score {
				cands[i].score = it.score
			}
			cands[i].starred = cands[i].starred || it.starred
			cands[i].inline = cands[i].inline || it.inline
			return
		}
		seen[it.url] = len(cands)
		cands = append(cands, it)
	}
	var bm *profile.Bookmarks
	if p := b.tabProfile(b.cur()); p != nil {
		bm = p.Bookmarks()
		for _, h := range p.History().Suggest(typed, maxSuggRows) {
			it := suggestItem{kind: sHistory, url: h.URL, title: h.Title, fill: displaySuggestURL(h.URL), score: h.Score}
			// inline completion needs a URL the user typed before or
			// visits repeatedly (Chromium: typed_count > 0)
			it.inline = h.Inline && (h.Typed > 0 || h.Visits >= 3)
			if _, ok := bm.Find(h.URL); ok {
				it.starred = true
				it.score *= 1.25
			}
			add(it)
		}
		for _, x := range bm.Search(typed, 200) {
			sc, inl, ok := profile.MatchScore(x.URL, x.Title, typed)
			if !ok {
				continue
			}
			add(suggestItem{kind: sBookmark, url: x.URL, title: x.Title, fill: displaySuggestURL(x.URL), starred: true, score: sc * 1.6, inline: inl})
		}
	}
	sort.SliceStable(cands, func(i, j int) bool { return cands[i].score > cands[j].score })
	var out []suggestItem
	typedIt := b.typedItem(typed)
	// the default match is the best inline-completable candidate, even
	// below a better-scored match that cannot be completed (Chromium: an
	// inlineable typed URL of the HistoryURL provider outranks the quick
	// provider's matches)
	best := -1
	for i, c := range cands {
		if c.inline {
			best = i
			break
		}
	}
	if best >= 0 {
		out = append(out, b.hostRootMatch(typed, cands[best]))
		cands = append(cands[:best:best], cands[best+1:]...)
	} else {
		out = append(out, typedIt)
	}
	for _, c := range cands {
		if len(out) >= maxSuggRows-1 {
			break
		}
		if c.url == out[0].url {
			continue
		}
		out = append(out, c)
	}
	// open tabs
	ntab := 0
	curPriv := b.curPrivate()
	for _, t := range b.tabs {
		if t == b.cur() || ntab >= maxSuggTabs || len(out) >= maxSuggRows-1 || t.url == "" || strings.HasPrefix(t.url, "about:") {
			continue
		}
		if b.isTabPrivate(t) != curPriv {
			continue
		}
		if _, _, ok := profile.MatchScore(t.url, t.title, typed); ok {
			out = append(out, suggestItem{kind: sTab, url: t.url, title: t.title, fill: displaySuggestURL(t.url), tab: t})
			ntab++
		}
	}
	// the search row, unless the default match is the search
	if out[0].kind != sSearch {
		c := ClassifyInput(typed)
		out = append(out, suggestItem{kind: sSearch, url: b.searchFor(c.Text), title: c.Text, fill: typed})
	}
	return dedupeSuggest(out)
}

// hostRootMatch returns the default match for an inline-completable
// candidate: while the input is still within the host ("wik" for
// https://www.wikipedia.org/wiki/Main_Page), Chromium's HistoryURL
// provider completes the host, not a page under it, so the candidate is
// replaced by its site root (the history entry when there is one).
func (b *Browser) hostRootMatch(typed string, c suggestItem) suggestItem {
	if strings.ContainsAny(typed, "/?# \t") {
		return c
	}
	u, err := url.Parse(c.url)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil {
		return c
	}
	if (u.Path == "" || u.Path == "/") && u.RawQuery == "" && u.Fragment == "" {
		return c
	}
	root := u.Scheme + "://" + u.Host + "/"
	if inlineCompletion(typed, root) == "" {
		return c
	}
	r := suggestItem{kind: sHistory, url: root, fill: displaySuggestURL(root), score: c.score, inline: true}
	if p := b.tabProfile(b.cur()); p != nil {
		r.title = p.History().TitleOf(root)
		if _, ok := p.Bookmarks().Find(root); ok {
			r.starred = true
		}
	}
	return r
}

// dedupeSuggest drops later rows with the URL of an earlier one (open tabs
// stay: they switch tabs).
func dedupeSuggest(items []suggestItem) []suggestItem {
	seen := map[string]bool{}
	out := items[:0]
	for _, it := range items {
		k := it.url
		if it.kind == sTab {
			k = "tab:" + k
		}
		if seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, it)
	}
	return out
}

// displaySuggestURL shows u like Chromium's dropdown: without "https://",
// "www." and a lone trailing slash.
func displaySuggestURL(u string) string {
	s := u
	for _, p := range []string{"https://", "http://"} {
		if strings.HasPrefix(s, p) {
			s = s[len(p):]
			break
		}
	}
	s = strings.TrimPrefix(s, "www.")
	if i := strings.IndexByte(s, '/'); i >= 0 && i == len(s)-1 {
		s = s[:i]
	}
	return clipRunes(s, maxAddrDisplay)
}

// inlineCompletion returns the text completing typed to u ("" if typed is
// not a prefix of u, its scheme-less or its www-less form).
func inlineCompletion(typed, u string) string {
	if strings.ContainsAny(typed, " \t") {
		return ""
	}
	var forms []string
	forms = append(forms, u)
	rest := u
	for _, p := range []string{"https://", "http://"} {
		if strings.HasPrefix(rest, p) {
			rest = rest[len(p):]
			break
		}
	}
	forms = append(forms, rest, strings.TrimPrefix(rest, "www."))
	for _, f := range forms {
		// a site root is completed without its trailing slash
		hostStart := 0
		if i := strings.Index(f, "://"); i >= 0 {
			hostStart = i + 3
		}
		if strings.IndexByte(f[hostStart:], '/') == len(f)-hostStart-1 {
			f = f[:len(f)-1]
		}
		if len(f) > len(typed) && hasPrefixFold(f, typed) {
			return clipRunes(f[len(typed):], maxAddrDisplay)
		}
	}
	return ""
}

// hasPrefixFold reports whether s starts with p ignoring ASCII case (byte
// lengths must agree, so only ASCII letters fold).
func hasPrefixFold(s, p string) bool {
	if len(p) > len(s) {
		return false
	}
	for i := 0; i < len(p); i++ {
		a, c := s[i], p[i]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}
		if a != c {
			return false
		}
	}
	return true
}

// suggestKey handles keys in the address bar ahead of the shortcuts: the
// dropdown's navigation and Enter. True if consumed.
func (b *Browser) suggestKey(e platform.KeyEvent) bool {
	s := &b.fx.sugg
	open := b.suggestOpen()
	switch {
	case e.Key == "Enter":
		t := b.cur()
		if t == nil {
			return false
		}
		if open && s.sel >= 0 && s.sel < len(s.items) {
			it := s.items[s.sel]
			newTab := e.Mods.Alt()
			b.closeSuggest()
			b.acceptSuggestion(it, newTab)
			return true
		}
		// no dropdown: navigate what was typed, counting it as typed
		b.markTypedInput(t, string(b.addr))
		b.closeSuggest()
		return false // addrKey navigates
	case !open:
		if (e.Key == "ArrowDown" || e.Key == "ArrowUp") && strings.TrimSpace(string(b.addr)) != "" && !e.Mods.Alt() {
			b.updateSuggest(string(b.addr), false)
			return true
		}
		return false
	case e.Key == "ArrowDown" || e.Key == "ArrowUp" || e.Key == "PageDown" || e.Key == "PageUp" || e.Key == "Tab" && !e.Mods.Ctrl():
		dir := 1
		if e.Key == "ArrowUp" || e.Key == "PageUp" || e.Key == "Tab" && e.Mods.Shift() {
			dir = -1
		}
		n := len(s.items)
		switch e.Key {
		case "PageDown":
			s.sel = n - 1
		case "PageUp":
			s.sel = 0
		default:
			s.sel = (s.sel + dir + n) % n
		}
		b.showSelected()
		return true
	case e.Key == "Escape":
		if s.sel != 0 {
			s.sel = 0
			b.showSelected()
			return true
		}
		// close the dropdown and restore the page's URL (focus stays)
		b.closeSuggest()
		if t := b.cur(); t != nil {
			b.addr = addrText(t.url)
			b.anchor, b.caret = 0, len(b.addr)
			b.dirtyCh = true
		}
		return true
	case e.Key == "Delete" && e.Mods.Shift():
		if s.sel >= 0 && s.sel < len(s.items) && s.items[s.sel].kind == sHistory {
			b.removeSuggestion(s.sel)
			return true
		}
		return false
	case e.Key == "ArrowRight" && s.inline != "" && b.caret == len(b.addr):
		// accept the inline completion as typed text
		s.typed, s.inline = string(b.addr), ""
		b.anchor = b.caret
		s.lastText = string(b.addr)
		b.dirtyCh = true
		return true
	}
	return false
}

// showSelected shows the selected row's text in the address bar.
func (b *Browser) showSelected() {
	s := &b.fx.sugg
	if s.sel == 0 {
		b.addr = []rune(s.typed + s.inline)
		b.anchor, b.caret = utf8.RuneCountInString(s.typed), len(b.addr)
		if s.inline == "" {
			b.anchor = b.caret
		}
	} else if s.sel > 0 && s.sel < len(s.items) {
		b.addr = []rune(s.items[s.sel].fill)
		b.anchor, b.caret = len(b.addr), len(b.addr)
	}
	s.lastText = string(b.addr)
	b.dirtyCh = true
	b.fxDirty()
}

// removeSuggestion deletes row i's history entry (Shift+Delete, ×).
func (b *Browser) removeSuggestion(i int) {
	s := &b.fx.sugg
	p := b.tabProfile(b.cur())
	if p == nil || i < 0 || i >= len(s.items) || s.items[i].kind != sHistory {
		return
	}
	p.History().Delete(s.items[i].url)
	typed := s.typed
	b.addr = []rune(typed)
	b.anchor, b.caret = len(b.addr), len(b.addr)
	b.updateSuggest(typed, false)
	if s.open && i < len(s.items) {
		s.sel = i
		b.showSelected()
	}
}

// acceptSuggestion opens a row.
func (b *Browser) acceptSuggestion(it suggestItem, newTab bool) {
	t := b.cur()
	if t == nil {
		return
	}
	defer b.updateTextInputRect() // the address bar lost the focus: soft keyboards close
	if it.kind == sTab && it.tab != nil && b.hasTab(it.tab) {
		b.blurAddress()
		for i, x := range b.tabs {
			if x == it.tab {
				b.switchTab(i)
			}
		}
		return
	}
	if newTab {
		// Alt+Enter, middle click: the current tab keeps its page and
		// its URL (unfocus first, so switching tabs saves no typed text)
		b.addrFocus = false
		t.editing = false
		b.addr = addrText(t.url)
		var nt *tab
		if t.priv {
			b.withPrivateTab(func() { nt = b.newTab("") })
		} else {
			nt = b.newTab("")
		}
		if nt == nil {
			return
		}
		t = nt
	}
	if it.kind == sURL {
		b.addrFocus = false
		t.editing = false
		b.markTypedInput(t, it.fill)
		b.navigateInput(t, addrInput(t, it.fill))
		return
	}
	if it.typed && it.kind == sSearch && ClassifyInput(it.fill).Kind == InputAmbiguous {
		// the typed row for a single word ("intranet", "foo"): like
		// Enter without the dropdown, a short DNS lookup decides between
		// the host and a search (navigateInput); the explicit "search"
		// row still searches
		b.addrFocus = false
		t.editing = false
		b.navigateInput(t, addrInput(t, it.fill))
		return
	}
	b.addrFocus = false
	t.editing = false
	if it.kind != sSearch {
		if p := b.tabProfile(t); p != nil && (!b.isTabPrivate(t) || p.Private()) {
			p.History().MarkTyped(it.url)
		}
	}
	b.setAddrOptimistic(t, displayURL(it.url))
	b.userAction(t).Navigate(it.url)
	b.dirtyCh = true
}

// markTypedInput counts a typed address in the history (search terms are
// not addresses).
func (b *Browser) markTypedInput(t *tab, text string) {
	p := b.tabProfile(t)
	if p == nil || (b.isTabPrivate(t) && !p.Private()) {
		return
	}
	c := ClassifyInput(text)
	if c.Kind != InputURL && !(c.Kind == InputAmbiguous && strings.Contains(c.Host, ".")) {
		return
	}
	u, err := url.Parse(c.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "file") {
		return
	}
	if u.Path == "" && u.Host != "" {
		u.Path = "/"
	}
	p.History().MarkTyped(u.String())
}

// --- geometry, painting, mouse ---

func (b *Browser) suggestRect() (geom.Rect, bool) {
	if !b.suggestOpen() {
		return geom.Rect{}, false
	}
	ar := b.addressRect()
	n := len(b.fx.sugg.items)
	if b.phoneLayout() {
		return b.phoneSuggestRect(n), true // phone_layout.go: full-width rows
	}
	h := float64(n)*suggRowH + 2*lmPad
	return geom.RectXYWH(ar.Min.X, ar.Max.Y+4, ar.W(), h), true
}

func (b *Browser) suggestRow(i int) geom.Rect {
	r, _ := b.suggestRect()
	rh := b.suggRowHeight() // phone_layout.go
	return geom.RectXYWH(r.Min.X, r.Min.Y+lmPad+float64(i)*rh, r.W(), rh)
}

func (b *Browser) suggestXRect(i int) geom.Rect {
	row := b.suggestRow(i)
	return geom.RectXYWH(row.Max.X-34, row.Min.Y+(row.H()-24)/2, 24, 24)
}

func (b *Browser) paintSuggest(p *painter) {
	r, ok := b.suggestRect()
	if !ok {
		return
	}
	s := &b.fx.sugg
	paintPanel(p, r)
	for i, it := range s.items {
		row := b.suggestRow(i)
		if i == s.sel {
			p.rect(row, colPopHover)
		} else if i == s.hover {
			p.rect(row, colHover)
		}
		x := row.Min.X + 14
		cy := row.Min.Y + row.H()/2
		var ic image.Image
		g := glyphPage
		switch it.kind {
		case sSearch:
			g = glyphSearch
		case sTab:
			g = glyphTab
		case sHistory, sURL, sBookmark:
			ic = b.iconFor(it.url)
			if it.kind == sHistory && ic == nil {
				g = glyphHistory
			}
		}
		b.paintIcon(p, ic, g, x, cy-8)
		x += 28
		right := row.Max.X - 14
		if it.starred {
			p.star(right-6, cy, 6, true, colFocus)
			right -= 18
		}
		if it.kind == sHistory && i == s.hover {
			xr := b.suggestXRect(i)
			if s.hoverX {
				p.round(xr, 12, colHover)
			}
			p.cross(xr.Min.X+12, xr.Min.Y+12, 4, 1.4, colTextDim)
			right = math.Min(right, xr.Min.X-6)
		}
		base := p.baseline(row.Min.Y, row.H())
		var main, sec string
		secCol := colLink
		switch it.kind {
		case sSearch:
			main, sec, secCol = it.title, " – "+i18n.T("suggest.search", "Search"), colTextDim
		case sURL:
			main = displaySuggestURL(it.url)
		case sTab:
			main, sec, secCol = clipRunes(titleOr(it.title, it.fill), 200), " – "+i18n.T("suggest.switch_tab", "Switch to this tab"), colTextDim
		default:
			if it.title != "" {
				main, sec = clipRunes(it.title, 200), " – "+it.fill
			} else {
				main = it.fill
			}
		}
		mw := math.Min(p.measure(main), (right-x)*0.65)
		if sec == "" {
			mw = right - x
		}
		p.text(main, x, base, mw, colText)
		if sec != "" {
			x += math.Min(p.measure(main), mw)
			p.text(sec, x, base, right-x, secCol)
		}
	}
}

func titleOr(t, u string) string {
	if strings.TrimSpace(t) == "" {
		return u
	}
	return t
}

// suggestMouse handles the mouse over the dropdown. True if consumed.
func (b *Browser) suggestMouse(e platform.MouseEvent) bool {
	r, ok := b.suggestRect()
	if !ok {
		return false
	}
	s := &b.fx.sugg
	pt := b.devPt(e.X, e.Y)
	hit := -1
	if r.Contains(pt) {
		hit = int((pt.Y - r.Min.Y - lmPad) / b.suggRowHeight())
		if hit < 0 || hit >= len(s.items) {
			hit = -1
		}
	}
	hx := hit >= 0 && s.items[hit].kind == sHistory && b.suggestXRect(hit).Contains(pt)
	if hit != s.hover || hx != s.hoverX {
		s.hover, s.hoverX = hit, hx
		b.fxDirty()
	}
	if !r.Contains(pt) {
		if e.Kind == platform.MouseDown && !b.inAddressBar(e.X, e.Y) {
			b.closeSuggest() // the click goes on (blurs the address bar)
		}
		return false
	}
	switch e.Kind {
	case platform.MouseDown:
		b.pressBtn = "suggest"
	case platform.MouseUp:
		if b.pressBtn != "suggest" {
			return true
		}
		b.pressBtn = ""
		if hit < 0 {
			return true
		}
		if hx {
			b.removeSuggestion(hit)
			return true
		}
		it := s.items[hit]
		b.closeSuggest()
		b.acceptSuggestion(it, e.Button == platform.ButtonMiddle)
	}
	return true
}
