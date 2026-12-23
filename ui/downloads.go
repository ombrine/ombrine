package ui

import (
	"errors"
	"image"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"browser/a11y"
	"browser/download"
	"browser/engine"
	"browser/gfx"
	"browser/internal/geom"
	"browser/netload"
	"browser/platform"
	"browser/profile"
)

// Downloads in the chrome: the toolbar button (shown once a download
// started in this run, with the progress of the active ones as a ring),
// the downloads bubble under it (recent downloads with pause / resume /
// cancel / retry / keep / discard / open / show in folder, the "download
// multiple files" permission prompts and a link to about:downloads), the
// save dialog of Prefs.AskWhereToSave (a path field with a directory
// listing: there is no native file dialog) and Ctrl+J. The manager
// (package download) is shared by the windows of a profile.
//
// Opening a file goes through the OS default handler only
// (platform/shell), never for executable types, and with a confirmation
// for other dangerous types; nothing is ever opened automatically.

const (
	dlBubbleW    = 380.0
	dlRowH       = 74.0
	dlLineH      = 16.0
	dlMaxRows    = 6
	dlAutoClose  = 6 * time.Second
	dlPromptH    = 64.0
	dlHeaderH    = 38.0
	dlFooterH    = 36.0
	saveW        = 560.0
	saveListRows = 9
	saveRowH     = 22.0
	saveMaxList  = 1000
	dlMaxPrompts = 8
)

// dlShared is the download manager of one profile and its windows.
type dlShared struct {
	m    *download.Manager
	mu   sync.Mutex
	wins []*Browser
}

var dlReg struct {
	mu     sync.Mutex
	byProf map[*profile.Profile]*dlShared
}

// newDownloadManager creates the manager (tests replace it).
var newDownloadManager = download.NewManager

// window returns the window that shows prompts and dialogs (the first
// open window of the profile).
func (s *dlShared) window() *Browser {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.wins) == 0 {
		return nil
	}
	return s.wins[0]
}

func (s *dlShared) each(fn func(w *Browser), user bool) {
	s.mu.Lock()
	ws := append([]*Browser(nil), s.wins...)
	s.mu.Unlock()
	for _, w := range ws {
		w := w
		if user {
			w.postUser(func() { fn(w) })
		} else {
			w.post(func() { fn(w) })
		}
	}
}

type dlPrompt struct {
	origin string
	reply  func(bool)
}

// downloadsUI is the window's downloads state (Browser.dl).
type downloadsUI struct {
	s       *dlShared
	m       *download.Manager
	session map[int64]bool // downloads started in this run
	items   []download.Item
	open    bool
	auto    bool // opened by a download start: closes by itself
	opened  time.Time
	over    bool // the pointer is over the bubble
	hover   string
	press   string
	prompts []dlPrompt
	confirm int64 // "open anyway?" asked for this download
	msg     string
	unseen  bool // a download finished since the bubble was last open
	dirty   bool
	shown   image.Rectangle
	save    *saveDialog
	saveQ   []download.SaveRequest
	eatUp   bool
}

func init() {
	menuDownloads = func(b *Browser) { b.openInternal("about:downloads") }
	printSaved = func(b *Browser, path string, size int64) {
		if b.dl.m != nil {
			b.dl.m.AddFile(path, size, "")
		}
	}
}

// initDownloads attaches the window to its profile's download manager.
func (b *Browser) initDownloads() {
	if b.prof == nil {
		return
	}
	dlReg.mu.Lock()
	defer dlReg.mu.Unlock()
	if dlReg.byProf == nil {
		dlReg.byProf = map[*profile.Profile]*dlShared{}
	}
	s := dlReg.byProf[b.prof]
	if s == nil {
		s = &dlShared{}
		prof := b.prof
		var protected []string
		if d := prof.Dir(); d != "" {
			protected = append(protected, d)
		}
		if d, err := profile.DefaultDir(); err == nil {
			protected = append(protected, d)
		}
		s.m = newDownloadManager(download.Config{
			Loader:         b.loader,
			Dir:            func() string { return prof.Prefs().Get().DownloadDir },
			AskWhereToSave: func() bool { return prof.Prefs().Get().AskWhereToSave },
			AskSave: func(r download.SaveRequest) {
				if w := s.window(); w != nil {
					w.postUser(func() { w.queueSaveDialog(r) })
				} else {
					r.Reply("", false)
				}
			},
			AskPermission: func(origin string, reply func(bool)) {
				if w := s.window(); w != nil {
					w.postUser(func() { w.addDownloadPrompt(origin, reply) })
				} else {
					reply(false)
				}
			},
			Store:         prof.DownloadHistory(),
			Private:       prof.InMemory(),
			ProtectedDirs: protected,
			OnStart: func(it download.Item) {
				s.each(func(w *Browser) { w.downloadStarted(it, w == s.window()) }, true)
			},
		})
		s.m.Subscribe(func() { s.each(func(w *Browser) { w.downloadsChanged() }, false) })
		dlReg.byProf[prof] = s
	}
	s.mu.Lock()
	s.wins = append(s.wins, b)
	s.mu.Unlock()
	b.dl.s, b.dl.m = s, s.m
	b.dl.session = map[int64]bool{}
}

// closeDownloads detaches the window; the last window of a profile stops
// the manager (running downloads become interrupted, resumable later).
func (b *Browser) closeDownloads() {
	s := b.dl.s
	if s == nil {
		return
	}
	for _, p := range b.dl.prompts {
		p.reply(false)
	}
	b.dl.prompts = nil
	if b.dl.save != nil {
		b.dl.save.req.Reply("", false)
		b.dl.save = nil
	}
	for _, r := range b.dl.saveQ {
		r.Reply("", false)
	}
	b.dl.saveQ = nil
	dlReg.mu.Lock()
	s.mu.Lock()
	for i, w := range s.wins {
		if w == b {
			s.wins = append(s.wins[:i], s.wins[i+1:]...)
			break
		}
	}
	last := len(s.wins) == 0
	s.mu.Unlock()
	if last && dlReg.byProf[b.prof] == s {
		delete(dlReg.byProf, b.prof)
	}
	dlReg.mu.Unlock()
	if last {
		s.m.Close()
	}
}

// downloadStarted shows the button (and the bubble in the main window).
func (b *Browser) downloadStarted(it download.Item, main bool) {
	if b.dl.session == nil {
		return
	}
	b.dl.session[it.ID] = true
	b.refreshDownloads()
	if main && b.chromeShown() && b.dl.save == nil {
		b.openDownloadsBubble(true)
	}
	b.dirtyCh = true
}

// downloadsChanged refreshes the snapshot after a manager change.
func (b *Browser) downloadsChanged() {
	before := map[int64]download.State{}
	for _, it := range b.dl.items {
		before[it.ID] = it.State
	}
	b.refreshDownloads()
	for _, it := range b.dl.items {
		if s, ok := before[it.ID]; ok && s != it.State && it.State == download.StateComplete && !b.dl.open {
			b.dl.unseen = true
		}
	}
	b.dirtyCh = true
	b.dl.dirty = true
}

// refreshDownloads takes the snapshot of this run's downloads.
func (b *Browser) refreshDownloads() {
	if b.dl.m == nil {
		return
	}
	all := b.dl.m.List()
	b.dl.items = b.dl.items[:0]
	for _, it := range all {
		if b.dl.session[it.ID] || it.State.Active() {
			b.dl.items = append(b.dl.items, it)
		}
	}
}

func (b *Browser) downloadsButtonShown() bool { return len(b.dl.items) > 0 || len(b.dl.prompts) > 0 }

// downloadsButtonW is the toolbar width the button takes (addressRect).
func (b *Browser) downloadsButtonW() float64 {
	if b.downloadsButtonShown() {
		return btnW + 2
	}
	return 0
}

func (b *Browser) downloadsButtonRect() geom.Rect {
	m := b.menuButtonRect()
	return geom.RectXYWH(m.Min.X-btnW-2, m.Min.Y, btnW, m.H())
}

// downloadsAX is the accessibility node of the toolbar button (a11y.go):
// in the Tab order (focus.go toolbarItems), Enter or Space opens the
// bubble.
func (b *Browser) downloadsAX(btn func(id a11y.NodeID, item, name string, enabled bool, r geom.Rect) a11y.Node) a11y.Node {
	name := "Downloads"
	if frac, active := b.downloadsProgress(); active && frac >= 0 {
		name = "Downloads: " + itoaUI(int(frac*100+0.5)) + "% complete"
	} else if active {
		name = "Downloads: in progress"
	}
	n := btn(axDownloads, "downloads", name, true, b.downloadsButtonRect())
	n.KeyShortcuts = accelLabel(false, "J")
	n.HasPopup = "dialog"
	n.States |= a11y.StateHasPopup
	if b.dl.open {
		n.States |= a11y.StateExpanded
	} else {
		n.States |= a11y.StateCollapsed
	}
	return n
}

// downloadsProgress is the overall progress of the active downloads
// (-1: none active, or sizes unknown).
func (b *Browser) downloadsProgress() (frac float64, active bool) {
	var got, total int64
	known := true
	for _, it := range b.dl.items {
		if it.State == download.StateInProgress || it.State == download.StatePaused {
			active = true
			if it.Total > 0 {
				got += it.Received
				total += it.Total
			} else {
				known = false
			}
		}
	}
	if !active || !known || total <= 0 {
		return -1, active
	}
	return float64(got) / float64(total), true
}

// paintDownloadsButton draws the toolbar button (paintChrome).
func (b *Browser) paintDownloadsButton(p *painter) {
	if !b.downloadsButtonShown() {
		return
	}
	r := b.downloadsButtonRect()
	if b.hoverBtn == "downloads" || b.dl.open {
		p.round(r.Inset(1, 1, 1, 1), 15, colHover)
	}
	cx, cy := r.Min.X+r.W()/2, r.Min.Y+r.H()/2
	frac, active := b.downloadsProgress()
	col := colIcon
	if active {
		col = colFocus
	}
	needs := false
	for _, it := range b.dl.items {
		if it.State == download.StateWarning || it.Warning != download.WarnNone && it.State == download.StateInProgress {
			needs = true
		}
	}
	if needs || len(b.dl.prompts) > 0 {
		col = colWarn
	}
	// arrow into a tray
	p.line(cx, cy-6, cx, cy+3, 1.8, col)
	p.line(cx-4, cy-1, cx, cy+3, 1.8, col)
	p.line(cx+4, cy-1, cx, cy+3, 1.8, col)
	p.line(cx-6, cy+7, cx+6, cy+7, 1.8, col)
	if active {
		var ring gfx.Path
		ring.Arc(cx, cy, 12, 0, 2*math.Pi, false)
		p.c.Stroke(&ring, gfx.StrokeStyle{Width: 2}, withAlpha(colFocus, 50))
		var arc gfx.Path
		if frac < 0 {
			a := math.Mod(float64(time.Now().UnixMilli())/1000*2*math.Pi, 2*math.Pi)
			arc.Arc(cx, cy, 12, a, a+math.Pi/2, false)
		} else {
			arc.Arc(cx, cy, 12, -math.Pi/2, -math.Pi/2+2*math.Pi*math.Max(0.02, frac), false)
		}
		p.c.Stroke(&arc, gfx.StrokeStyle{Width: 2, Cap: gfx.RoundCap}, colProgress)
	} else if b.dl.unseen {
		var dot gfx.Path
		dot.Arc(r.Max.X-7, r.Min.Y+7, 3.5, 0, 2*math.Pi, false)
		p.c.Fill(&dot, gfx.NonZero, colFocus)
	}
}

// downloadsTick animates the button and closes the automatic bubble
// (UI ticker).
func (b *Browser) downloadsTick() {
	if _, active := b.downloadsProgress(); active {
		b.dirtyCh = true
	}
	if b.dl.open && b.dl.auto && !b.dl.over && time.Since(b.dl.opened) > dlAutoClose && len(b.dl.prompts) == 0 {
		b.closeDownloadsBubble()
	}
}

func (b *Browser) openDownloadsBubble(auto bool) {
	if b.popupOpen() {
		b.closePopup()
	}
	if b.addrFocus && !auto {
		b.blurAddress()
	}
	if b.dl.m != nil {
		go b.dl.m.Refresh()
	}
	b.refreshDownloads()
	b.dl.open, b.dl.auto, b.dl.opened = true, auto, time.Now()
	b.dl.confirm, b.dl.msg = 0, ""
	if !auto {
		b.dl.unseen = false
	}
	b.dl.dirty, b.dirtyCh = true, true
}

func (b *Browser) closeDownloadsBubble() {
	if !b.dl.open {
		return
	}
	b.dl.open, b.dl.over, b.dl.hover, b.dl.press = false, false, "", ""
	b.dl.confirm = 0
	b.dirtyCh, b.dirtyPg = true, true
}

func (b *Browser) toggleDownloadsBubble() {
	if b.dl.open && !b.dl.auto {
		b.closeDownloadsBubble()
		return
	}
	b.openDownloadsBubble(false)
}

// addDownloadPrompt asks for the "download multiple files" permission.
func (b *Browser) addDownloadPrompt(origin string, reply func(bool)) {
	if len(b.dl.prompts) >= dlMaxPrompts {
		reply(false)
		return
	}
	b.dl.prompts = append(b.dl.prompts, dlPrompt{origin: origin, reply: reply})
	b.openDownloadsBubble(false)
}

// ---------------------------------------------------------------------------
// Bubble layout

type dlHit struct {
	r  geom.Rect
	id string
}

type dlRowLayout struct {
	it      download.Item
	box     geom.Rect
	warn    []string
	acts    []dlHit
	nameHit geom.Rect
}

type dlLayout struct {
	box     geom.Rect
	prompts []geom.Rect
	pacts   []dlHit
	rows    []dlRowLayout
	all     geom.Rect
	hits    []dlHit
}

// dlActions are the actions offered for a download.
func dlActions(it download.Item) [][2]string {
	var a [][2]string
	switch it.State {
	case download.StateInProgress:
		if it.Warning != download.WarnNone {
			return [][2]string{{"keep", "Keep"}, {"discard", "Discard"}}
		}
		if it.CanPause {
			a = append(a, [2]string{"pause", "Pause"})
		}
		a = append(a, [2]string{"cancel", "Cancel"})
	case download.StatePaused:
		a = append(a, [2]string{"resume", "Resume"}, [2]string{"cancel", "Cancel"})
	case download.StateWarning:
		a = append(a, [2]string{"keep", "Keep"}, [2]string{"discard", "Discard"})
	case download.StateComplete:
		if !it.Missing {
			if !it.Executable {
				a = append(a, [2]string{"open", "Open"})
			}
			a = append(a, [2]string{"show", "Show in folder"})
		}
	case download.StateFailed:
		if it.CanResume {
			a = append(a, [2]string{"retry", "Resume"})
		} else if it.CanRetry {
			a = append(a, [2]string{"retry", "Retry"})
		}
	case download.StateCancelled:
		if it.CanRetry {
			a = append(a, [2]string{"retry", "Retry"})
		}
	}
	return a
}

func (b *Browser) dlLayout(p *painter) dlLayout {
	var l dlLayout
	w := math.Min(dlBubbleW, b.uiW()-16)
	br := b.downloadsButtonRect()
	x0 := math.Max(8, math.Min(br.Max.X-w, b.uiW()-8-w))
	y0 := float64(b.ch)/b.scale + 4
	if !b.downloadsButtonShown() {
		x0 = b.uiW() - 8 - w
	}
	y := y0 + dlHeaderH
	inner := w - 32
	for i := range b.dl.prompts {
		r := geom.RectXYWH(x0, y, w, dlPromptH)
		l.prompts = append(l.prompts, r)
		bw := 70.0
		allow := geom.RectXYWH(r.Max.X-16-bw, r.Min.Y+30, bw, 26)
		block := geom.RectXYWH(allow.Min.X-8-bw, r.Min.Y+30, bw, 26)
		l.pacts = append(l.pacts, dlHit{allow, "prompt:" + itoaUI(i) + ":allow"}, dlHit{block, "prompt:" + itoaUI(i) + ":block"})
		y += dlPromptH
	}
	n := 0
	for _, it := range b.dl.items {
		if n >= dlMaxRows {
			break
		}
		n++
		rl := dlRowLayout{it: it}
		h := dlRowH
		if wt := engine.DownloadWarning(it); wt != "" && (it.State == download.StateWarning || it.State == download.StateInProgress) {
			rl.warn = wrapDialogText(p, wt, inner-40)
			if len(rl.warn) > 3 {
				rl.warn = rl.warn[:3]
			}
			h += float64(len(rl.warn)) * dlLineH
		}
		if b.dl.confirm == it.ID {
			h += 30
		}
		rl.box = geom.RectXYWH(x0, y, w, h)
		tx := x0 + 16 + 40
		rl.nameHit = geom.RectXYWH(tx, y+8, w-16-40-16, 18)
		// actions along the bottom of the row
		ax := tx
		ay := y + h - 22
		acts := dlActions(it)
		if b.dl.confirm == it.ID {
			acts = [][2]string{{"openyes", "Open anyway"}, {"openno", "Cancel"}}
		}
		for _, a := range acts {
			aw := p.measure(a[1]) + 12
			r := geom.RectXYWH(ax-6, ay-2, aw, 20)
			rl.acts = append(rl.acts, dlHit{r, "dl:" + itoaUI(int(it.ID)) + ":" + a[0]})
			ax += aw + 6
		}
		if it.State == download.StateComplete && !it.Missing && !it.Executable {
			rl.acts = append(rl.acts, dlHit{rl.nameHit, "dl:" + itoaUI(int(it.ID)) + ":open"})
		}
		l.rows = append(l.rows, rl)
		y += h
	}
	if n == 0 && len(b.dl.prompts) == 0 {
		y += 40 // "No recent downloads"
	}
	l.all = geom.RectXYWH(x0, y, w, dlFooterH)
	y += dlFooterH
	l.box = geom.Rect{Min: geom.Pt(x0, y0), Max: geom.Pt(x0+w, y)}
	for _, r := range l.rows {
		l.hits = append(l.hits, r.acts...)
	}
	l.hits = append(l.hits, l.pacts...)
	l.hits = append(l.hits, dlHit{geom.RectXYWH(x0+16, l.all.Min.Y+8, p.measure("Show all downloads")+8, 20), "all"})
	l.hits = append(l.hits, dlHit{geom.RectXYWH(l.box.Max.X-34, y0+8, 24, 24), "close"})
	return l
}

func itoaUI(i int) string {
	if i == 0 {
		return "0"
	}
	neg := i < 0
	if neg {
		i = -i
	}
	var buf [20]byte
	n := len(buf)
	for i > 0 {
		n--
		buf[n] = byte('0' + i%10)
		i /= 10
	}
	if neg {
		n--
		buf[n] = '-'
	}
	return string(buf[n:])
}

// paintDownloads draws the bubble or the save dialog over the page
// (render) and returns the window area it changed.
func (b *Browser) paintDownloads(dirty image.Rectangle) image.Rectangle {
	if b.dl.save != nil {
		if !b.dl.dirty && dirty.Empty() {
			return image.Rectangle{}
		}
		b.dl.dirty = false
		b.paintPage()
		b.paintSaveDialog()
		return image.Rect(0, b.ch, b.w, b.h)
	}
	if !b.dl.open {
		if !b.dl.shown.Empty() {
			r := b.dl.shown
			b.dl.shown = image.Rectangle{}
			b.paintPage()
			return r.Union(image.Rect(0, b.ch, b.w, b.h))
		}
		return image.Rectangle{}
	}
	if !b.chromeShown() || b.popupOpen() {
		// a menu opened over it (or the chrome is hidden): it closes
		b.closeDownloadsBubble()
		b.dl.shown = image.Rectangle{}
		return image.Rectangle{}
	}
	p := b.painter(b.buf)
	l := b.dlLayout(p)
	r := l.box
	dev := image.Rect(int(math.Floor((r.Min.X-6)*b.scale)), int(math.Floor((r.Min.Y-6)*b.scale)),
		int(math.Ceil((r.Max.X+6)*b.scale)), int(math.Ceil((r.Max.Y+8)*b.scale))).Intersect(image.Rect(0, 0, b.w, b.h))
	if !b.dl.dirty && !dirty.Overlaps(dev) {
		return image.Rectangle{}
	}
	under := dev.Union(b.dl.shown)
	b.dl.dirty = false
	b.dl.shown = dev
	drawn := under
	if pg := under.Intersect(image.Rect(0, b.ch, b.w, b.h)); !pg.Empty() {
		drawn = drawn.Union(b.paintPageRect(pg.Sub(image.Pt(0, b.ch))))
	}
	if under.Min.Y < b.ch+int(3*b.scale)+1 && b.chromeShown() {
		b.paintChrome() // the shadow reaches the toolbar's edge
		drawn = drawn.Union(image.Rect(0, 0, b.w, b.ch+int(3*b.scale)+1))
	}
	for i := 1.0; i <= 4; i++ {
		p.round(r.Inset(-i, -i+1.5, -i, -i-1.5), popRadius+i, colShadow)
	}
	p.round(r, popRadius, colPopup)
	p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), popRadius, 1, colPopupLine)
	x0 := r.Min.X + 16
	inner := r.W() - 32
	p.text("Recent downloads", x0, p.baseline(r.Min.Y+4, dlHeaderH-8), inner-40, colText)
	// close button
	cr := geom.RectXYWH(r.Max.X-34, r.Min.Y+8, 24, 24)
	if b.dl.hover == "close" {
		p.round(cr, 12, colHover)
	}
	p.cross(cr.Min.X+12, cr.Min.Y+12, 4, 1.4, colTextDim)
	if b.dl.msg != "" {
		p.text(b.dl.msg, x0, p.baseline(r.Min.Y+dlHeaderH-14, 14), inner, colWarn)
	}
	link := func(h dlHit, label string, col gfx.Paint) {
		if b.dl.hover == h.id {
			p.round(h.r, 4, colHover)
		}
		p.text(label, h.r.Min.X+6, p.baseline(h.r.Min.Y, h.r.H()), 0, col)
	}
	button := func(h dlHit, label string, primary bool) {
		bg, fg := colField, colFocus
		if primary {
			bg, fg = colFocus, colField
		}
		p.round(h.r, 4, bg)
		if !primary {
			p.strokeRound(h.r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		if b.dl.hover == h.id {
			p.round(h.r, 4, colHover)
		}
		lw := p.measure(label)
		p.text(label, h.r.Min.X+(h.r.W()-lw)/2, p.baseline(h.r.Min.Y, h.r.H()), h.r.W(), fg)
	}
	for i, pr := range b.dl.prompts {
		box := l.prompts[i]
		p.rect(geom.RectXYWH(box.Min.X, box.Min.Y, box.W(), 1), colPopupLine)
		who := noticeHost(pr.origin)
		if who == "" {
			// data:/about:blank top levels have no host to name (the
			// permission is then kept for this tab only).
			who = "This page"
		}
		p.text(who+" wants to download multiple files", x0, p.baseline(box.Min.Y+6, 20), inner, colText)
		button(l.pacts[2*i], "Allow", true)
		button(l.pacts[2*i+1], "Block", false)
	}
	for _, rl := range l.rows {
		it := rl.it
		box := rl.box
		p.rect(geom.RectXYWH(box.Min.X, box.Min.Y, box.W(), 1), colPopupLine)
		// file icon with the extension
		ic := geom.RectXYWH(x0, box.Min.Y+10, 30, 38)
		p.round(ic, 3, colSurface)
		p.strokeRound(ic.Inset(0.5, 0.5, 0.5, 0.5), 3, 1, colBorder)
		ext := strings.ToUpper(strings.TrimPrefix(filepath.Ext(it.Name), "."))
		if ext == "" || len(ext) > 4 {
			ext = ""
		}
		if ext != "" {
			old := p.size
			p.size = 9
			ew := p.measure(ext)
			p.text(ext, ic.Min.X+(ic.W()-ew)/2, ic.Min.Y+ic.H()-8, ic.W()-2, colTextDim)
			p.size = old
		}
		name := it.Name
		if name == "" {
			name = it.URL
		}
		nameCol := colText
		off := it.State == download.StateCancelled || it.State == download.StateFailed || it.Missing
		if off {
			nameCol = colTextDim
		}
		p.text(name, rl.nameHit.Min.X, p.baseline(rl.nameHit.Min.Y, rl.nameHit.H()), rl.nameHit.W(), nameCol)
		if off {
			nw := math.Min(p.measure(name), rl.nameHit.W())
			p.rect(geom.RectXYWH(rl.nameHit.Min.X, rl.nameHit.Min.Y+rl.nameHit.H()/2, nw, 1), colTextDim)
		}
		status := engine.DownloadStatus(it)
		stCol := colTextDim
		if it.State == download.StateFailed {
			stCol = colWarn
		}
		sy := rl.nameHit.Max.Y
		p.text(status, rl.nameHit.Min.X, p.baseline(sy, dlLineH), rl.nameHit.W(), stCol)
		sy += dlLineH
		if (it.State == download.StateInProgress || it.State == download.StatePaused) && it.Waiting == "" && it.Warning == download.WarnNone {
			bar := geom.RectXYWH(rl.nameHit.Min.X, sy+1, rl.nameHit.W(), 3)
			p.round(bar, 1.5, colTrack)
			if it.Total > 0 {
				f := math.Min(1, float64(it.Received)/float64(it.Total))
				p.round(geom.RectXYWH(bar.Min.X, bar.Min.Y, bar.W()*f, 3), 1.5, colProgress)
			}
		}
		for _, wl := range rl.warn {
			p.text(wl, rl.nameHit.Min.X, p.baseline(sy, dlLineH), rl.nameHit.W(), colWarn)
			sy += dlLineH
		}
		if b.dl.confirm == it.ID {
			p.text("This type of file can harm your computer.", rl.nameHit.Min.X, p.baseline(box.Max.Y-52, dlLineH), rl.nameHit.W(), colWarn)
		}
		for _, h := range rl.acts {
			if h.r == rl.nameHit {
				continue
			}
			parts := strings.SplitN(h.id, ":", 3)
			label := map[string]string{"pause": "Pause", "resume": "Resume", "cancel": "Cancel", "keep": "Keep", "discard": "Discard",
				"open": "Open", "show": "Show in folder", "retry": "Retry", "openyes": "Open anyway", "openno": "Cancel"}[parts[2]]
			if parts[2] == "retry" && it.CanResume && it.State == download.StateFailed {
				label = "Resume"
			}
			col := gfx.Paint(colFocus)
			if parts[2] == "discard" || parts[2] == "cancel" && it.Warning != download.WarnNone {
				col = colWarn
			}
			link(h, label, col)
		}
	}
	if len(l.rows) == 0 && len(b.dl.prompts) == 0 {
		p.text("No recent downloads", x0, p.baseline(r.Min.Y+dlHeaderH, 40), inner, colTextDim)
	}
	p.rect(geom.RectXYWH(r.Min.X, l.all.Min.Y, r.W(), 1), colPopupLine)
	for _, h := range l.hits {
		if h.id == "all" {
			link(h, "Show all downloads", colFocus)
		}
	}
	return drawn
}

// ---------------------------------------------------------------------------
// Bubble input

// downloadsMouse handles the pointer while the bubble or the save dialog
// is open; true if consumed.
func (b *Browser) downloadsMouse(e platform.MouseEvent) bool {
	if b.dl.save != nil {
		b.saveDialogMouse(e)
		return true
	}
	if b.dl.eatUp && !b.dl.open {
		if e.Kind == platform.MouseUp {
			b.dl.eatUp = false
			b.pressBtn = ""
			return true
		}
		if e.Kind == platform.MouseDown {
			b.dl.eatUp = false
		}
		return false
	}
	if !b.dl.open {
		return false
	}
	pt := geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)
	l := b.dlLayout(b.painter(nil))
	inside := l.box.Contains(pt)
	if inside != b.dl.over {
		b.dl.over = inside
		if inside {
			b.dl.auto = false // the user looks at it: no automatic close
		}
	}
	hit := ""
	if inside {
		for _, h := range l.hits {
			if h.r.Contains(pt) {
				hit = h.id
			}
		}
	}
	if hit != b.dl.hover {
		b.dl.hover = hit
		b.dl.dirty = true
	}
	switch e.Kind {
	case platform.MouseDown:
		if !inside {
			if b.downloadsButtonShown() && b.downloadsButtonRect().Contains(pt) {
				b.closeDownloadsBubble() // the button toggles
				b.dl.eatUp = true
				return true
			}
			if b.dl.auto {
				b.closeDownloadsBubble()
				return false // an automatic bubble does not take the click
			}
			b.closeDownloadsBubble()
			b.dl.eatUp = true
			return true
		}
		b.dl.press = hit
	case platform.MouseUp:
		pressed := b.dl.press
		b.dl.press = ""
		if inside && pressed != "" && pressed == hit && e.Button == platform.ButtonLeft {
			b.downloadsAction(hit)
		}
	case platform.MouseLeave:
		b.dl.over = false
		return false
	}
	return inside
}

// downloadsAction runs a bubble action.
func (b *Browser) downloadsAction(hit string) {
	m := b.dl.m
	b.dl.dirty, b.dirtyCh = true, true
	switch {
	case hit == "close":
		b.closeDownloadsBubble()
		return
	case hit == "all":
		b.closeDownloadsBubble()
		b.openInternal("about:downloads")
		return
	case strings.HasPrefix(hit, "prompt:"):
		parts := strings.Split(hit, ":")
		i := atoiUI(parts[1])
		if i < 0 || i >= len(b.dl.prompts) {
			return
		}
		pr := b.dl.prompts[i]
		b.dl.prompts = append(b.dl.prompts[:i], b.dl.prompts[i+1:]...)
		pr.reply(parts[2] == "allow")
		if len(b.dl.prompts) == 0 && len(b.dl.items) == 0 {
			b.closeDownloadsBubble()
		}
		return
	}
	parts := strings.SplitN(hit, ":", 3)
	if len(parts) != 3 || parts[0] != "dl" || m == nil {
		return
	}
	id := int64(atoiUI(parts[1]))
	var err error
	switch parts[2] {
	case "pause":
		err = m.Pause(id)
	case "resume":
		err = m.Resume(id)
	case "retry":
		err = m.Retry(id)
	case "cancel":
		err = m.Cancel(id)
	case "keep":
		err = m.Keep(id)
	case "discard":
		err = m.Discard(id)
	case "show":
		b.showInFolder(m, id)
	case "open":
		it, ok := m.Get(id)
		if !ok {
			return
		}
		if download.DangerOf(it.Name) != download.DangerNone {
			b.dl.confirm = id // "Open anyway?"
			return
		}
		b.downloadShell(func() error { return m.Open(id, false) })
	case "openyes":
		b.dl.confirm = 0
		b.downloadShell(func() error { return m.Open(id, true) })
	case "openno":
		b.dl.confirm = 0
	}
	if err != nil && !errors.Is(err, download.ErrBusy) {
		b.dl.msg = shortDownloadErr(err)
	}
	b.refreshDownloads()
}

// downloadShell runs an OS file-manager call off the UI goroutine.
func (b *Browser) downloadShell(fn func() error) {
	b.dl.msg = ""
	go func() {
		if err := fn(); err != nil {
			b.postUser(func() {
				b.dl.msg = shortDownloadErr(err)
				b.dl.dirty = true
			})
		}
	}()
}

// showInFolder reveals download id in the OS file manager. When none
// can be reached (no FileManager1 service, no desktop portal) the folder's
// file: listing opens in a new tab and a notice says why, rather than a
// silent console warning.
func (b *Browser) showInFolder(m *download.Manager, id int64) {
	b.dl.msg = ""
	go func() {
		err := m.ShowInFolder(id)
		if err == nil {
			return
		}
		it, ok := m.Get(id)
		b.postUser(func() {
			if !ok || it.Path == "" || errors.Is(err, download.ErrMissing) || errors.Is(err, download.ErrBusy) {
				b.dl.msg = shortDownloadErr(err)
				b.dl.dirty = true
				return
			}
			dir := filepath.Dir(it.Path)
			b.closeDownloadsBubble() // it would cover the notice
			if t := b.newTab(""); t != nil {
				u := netload.FilePathToURL(dir)
				b.addrFocus = false
				b.setAddrOptimistic(t, u)
				b.userAction(t).Navigate(u)
			}
			b.showToast("No file manager could be opened, so the folder is shown in a new tab.")
		})
	}()
}

func shortDownloadErr(err error) string {
	s := strings.TrimPrefix(err.Error(), "download: ")
	s = strings.TrimPrefix(s, "shell: ")
	if len(s) > 120 {
		s = s[:120] + "…"
	}
	if s != "" {
		s = strings.ToUpper(s[:1]) + s[1:]
	}
	return s
}

func atoiUI(s string) int {
	n := 0
	if len(s) == 0 || len(s) > 18 {
		return -1
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return -1
		}
		n = n*10 + int(s[i]-'0')
	}
	return n
}

// downloadsKey handles keys while the bubble or the save dialog is open.
func (b *Browser) downloadsKey(e platform.KeyEvent) bool {
	if b.dl.save != nil {
		if accelMods(e.Mods) && strings.ToLower(e.Key) == "q" {
			return false // quitting still works (the request is refused at exit)
		}
		if e.Down {
			b.saveDialogKey(e)
		}
		return true
	}
	if b.dl.open && e.Down && e.Key == "Escape" {
		b.closeDownloadsBubble()
		return true
	}
	return false
}

// ---------------------------------------------------------------------------
// Save dialog (Prefs.AskWhereToSave)

type saveEntry struct {
	name string
	dir  bool
}

type saveDialog struct {
	req      download.SaveRequest
	field    []rune
	caret    int
	listDir  string
	entries  []saveEntry
	more     bool // the listing was cut at saveMaxList
	scroll   int
	err      string
	replace  string // path confirmed for replacement on the next Save
	hover    string
	press    string
	lastPick string
	pickedAt time.Time
}

func (b *Browser) queueSaveDialog(r download.SaveRequest) {
	if b.dl.save != nil {
		if len(b.dl.saveQ) >= 16 {
			r.Reply("", false)
			return
		}
		b.dl.saveQ = append(b.dl.saveQ, r)
		return
	}
	b.openSaveDialog(r)
}

func (b *Browser) openSaveDialog(r download.SaveRequest) {
	b.closeDownloadsBubble()
	if b.popupOpen() {
		b.closePopup()
	}
	if b.addrFocus {
		b.blurAddress()
	}
	dir := r.Dir
	if dir == "" {
		dir = download.DefaultDir()
	}
	d := &saveDialog{req: r}
	d.setField(filepath.Join(dir, r.Name))
	b.dl.save = d
	d.refreshList()
	b.dl.dirty, b.dirtyPg = true, true
}

func (d *saveDialog) setField(s string) {
	d.field = []rune(clipRunes(s, 4096))
	d.caret = len(d.field)
	d.err, d.replace = "", ""
}

// refreshList lists the directory of the field's path (bounded).
func (d *saveDialog) refreshList() {
	path := string(d.field)
	dir := path
	if !strings.HasSuffix(path, string(filepath.Separator)) {
		dir = filepath.Dir(path)
	}
	if dir == d.listDir && d.entries != nil {
		return
	}
	d.listDir, d.entries, d.more, d.scroll = dir, []saveEntry{}, false, 0
	if !filepath.IsAbs(dir) {
		return
	}
	f, err := os.Open(dir)
	if err != nil {
		return
	}
	defer f.Close()
	es, _ := f.ReadDir(saveMaxList + 1)
	if len(es) > saveMaxList {
		es, d.more = es[:saveMaxList], true
	}
	for _, e := range es {
		name := e.Name()
		if strings.HasPrefix(name, ".") {
			continue // hidden files, as file dialogs do by default
		}
		isDir := e.IsDir()
		if e.Type()&os.ModeSymlink != 0 {
			if fi, err := os.Stat(filepath.Join(dir, name)); err == nil {
				isDir = fi.IsDir()
			}
		}
		d.entries = append(d.entries, saveEntry{name: name, dir: isDir})
	}
	sort.Slice(d.entries, func(i, j int) bool {
		a, c := d.entries[i], d.entries[j]
		if a.dir != c.dir {
			return a.dir
		}
		return strings.ToLower(a.name) < strings.ToLower(c.name)
	})
	if filepath.Dir(dir) != dir {
		d.entries = append([]saveEntry{{name: "..", dir: true}}, d.entries...)
	}
}

type saveLayout struct {
	box, field, list, save, cancel geom.Rect
	rows                           []geom.Rect
}

func (b *Browser) saveLayout() saveLayout {
	var l saveLayout
	w := math.Min(saveW, b.uiW()-24)
	x0 := (b.uiW() - w) / 2
	y0 := float64(b.ch)/b.scale + 16
	inner := w - 2*dialogPad
	y := y0 + dialogPad + dialogLineH + 10
	l.field = geom.RectXYWH(x0+dialogPad, y, inner, 28)
	y += 28 + 10
	rows := saveListRows
	if avail := b.uiH() - y - 120; avail < float64(rows)*saveRowH {
		rows = max(3, int(avail/saveRowH))
	}
	l.list = geom.RectXYWH(x0+dialogPad, y, inner, float64(rows)*saveRowH+4)
	for i := 0; i < rows; i++ {
		l.rows = append(l.rows, geom.RectXYWH(l.list.Min.X+2, l.list.Min.Y+2+float64(i)*saveRowH, inner-4, saveRowH))
	}
	y += l.list.H() + 8 + dlLineH + 12
	right := x0 + w - dialogPad
	l.save = geom.RectXYWH(right-dialogBtnW, y, dialogBtnW, dialogBtnH)
	l.cancel = geom.RectXYWH(right-2*dialogBtnW-10, y, dialogBtnW, dialogBtnH)
	y += dialogBtnH + dialogPad
	l.box = geom.Rect{Min: geom.Pt(x0, y0), Max: geom.Pt(x0+w, y)}
	return l
}

func (b *Browser) paintSaveDialog() {
	d := b.dl.save
	p := b.painter(b.buf)
	area := geom.Rect{Min: geom.Pt(0, float64(b.ch)/b.scale), Max: geom.Pt(b.uiW(), b.uiH())}
	p.rect(area, colScrim)
	l := b.saveLayout()
	p.round(l.box.Inset(-1, -1, -1, -1), 9, colDialogShadow)
	p.round(l.box, 8, colField)
	x := l.box.Min.X + dialogPad
	inner := l.box.W() - 2*dialogPad
	p.text("Save file", x, p.baseline(l.box.Min.Y+dialogPad, dialogLineH), inner, colText)
	// path field
	p.round(l.field, 4, colField)
	p.strokeRound(l.field.Inset(1, 1, 1, 1), 4, 2, colFocus)
	p.c.Save()
	p.c.ClipRect(l.field.Inset(4, 2, 4, 2))
	cx := p.measure(string(d.field[:d.caret]))
	off := math.Max(0, cx-(l.field.W()-20))
	tx := l.field.Min.X + 8 - off
	base := p.baseline(l.field.Min.Y, l.field.H())
	p.text(string(d.field), tx, base, 0, colText)
	p.rect(geom.RectXYWH(tx+cx, l.field.Min.Y+6, 1.2, l.field.H()-12), colText)
	p.c.Restore()
	// listing
	p.strokeRound(l.list.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
	p.c.Save()
	p.c.ClipRect(l.list.Inset(1, 1, 1, 1))
	for i, rr := range l.rows {
		k := d.scroll + i
		if k >= len(d.entries) {
			break
		}
		e := d.entries[k]
		if d.hover == "row:"+itoaUI(k) {
			p.rect(rr, colHover)
		}
		ix, iy := rr.Min.X+8, rr.Min.Y+5
		if e.dir {
			// folder glyph
			p.round(geom.RectXYWH(ix, iy+2, 14, 10), 1.5, colFolder)
			p.round(geom.RectXYWH(ix, iy, 6, 4), 1, colFolder)
		} else {
			p.strokeRound(geom.RectXYWH(ix+2, iy, 10, 13), 1, 1, colTextDim)
		}
		col := colText
		if !e.dir {
			col = colTextDim
		}
		name := e.name
		if e.dir && name != ".." {
			name += string(filepath.Separator)
		}
		p.text(name, ix+22, p.baseline(rr.Min.Y, rr.H()), rr.W()-34, col)
	}
	if len(d.entries) == 0 {
		p.text("(no such folder)", l.list.Min.X+10, p.baseline(l.list.Min.Y+2, saveRowH), inner-20, colTextDim)
	}
	p.c.Restore()
	msg, col := "Folder: "+d.listDir, colTextDim
	if d.more {
		msg += " (first 1000 entries)"
	}
	if d.err != "" {
		msg, col = d.err, colWarn
	}
	p.text(msg, x, p.baseline(l.list.Max.Y+6, dlLineH), inner, col)
	button := func(r geom.Rect, label string, primary bool, id string) {
		bg, fg := colField, colFocus
		if primary {
			bg, fg = colFocus, colField
		}
		p.round(r, 4, bg)
		if !primary {
			p.strokeRound(r.Inset(0.5, 0.5, 0.5, 0.5), 4, 1, colBorder)
		}
		if d.hover == id {
			p.round(r, 4, colHover)
		}
		lw := p.measure(label)
		p.text(label, r.Min.X+(r.W()-lw)/2, p.baseline(r.Min.Y, r.H()), r.W(), fg)
	}
	label := "Save"
	if d.replace != "" {
		label = "Replace"
	}
	button(l.save, label, true, "save")
	button(l.cancel, "Cancel", false, "cancel")
}

func (b *Browser) saveDialogMouse(e platform.MouseEvent) {
	d := b.dl.save
	l := b.saveLayout()
	pt := geom.Pt(float64(e.X)/b.scale, float64(e.Y)/b.scale)
	hit := ""
	switch {
	case l.save.Contains(pt):
		hit = "save"
	case l.cancel.Contains(pt):
		hit = "cancel"
	default:
		for i, rr := range l.rows {
			if rr.Contains(pt) && d.scroll+i < len(d.entries) {
				hit = "row:" + itoaUI(d.scroll+i)
			}
		}
	}
	if hit != d.hover {
		d.hover = hit
		b.dl.dirty = true
	}
	switch e.Kind {
	case platform.MouseDown:
		if e.Button == platform.ButtonLeft {
			d.press = hit
		}
	case platform.MouseUp:
		pressed := d.press
		d.press = ""
		if e.Button != platform.ButtonLeft || pressed == "" || pressed != hit {
			return
		}
		switch {
		case hit == "save":
			b.saveDialogAccept()
		case hit == "cancel":
			b.saveDialogDone("", false)
		case strings.HasPrefix(hit, "row:"):
			k := atoiUI(hit[4:])
			if k >= 0 && k < len(d.entries) {
				b.saveDialogPick(d.entries[k])
			}
		}
	}
}

// saveDialogWheel scrolls the listing.
func (b *Browser) saveDialogWheel(e platform.WheelEvent) bool {
	d := b.dl.save
	if d == nil {
		return false
	}
	l := b.saveLayout()
	step := 1
	if e.DY < 0 {
		step = -1
	} else if e.DY == 0 {
		return true
	}
	d.scroll = max(0, min(d.scroll+3*step, len(d.entries)-len(l.rows)))
	b.dl.dirty = true
	return true
}

// saveDialogPick handles a click on a listing entry: a folder opens, a
// file takes its name (a double click on a file saves).
func (b *Browser) saveDialogPick(e saveEntry) {
	d := b.dl.save
	name := filepath.Base(string(d.field))
	if strings.HasSuffix(string(d.field), string(filepath.Separator)) {
		name = d.req.Name
	}
	switch {
	case e.name == "..":
		d.setField(filepath.Join(filepath.Dir(d.listDir), name))
	case e.dir:
		d.setField(filepath.Join(d.listDir, e.name, name))
	default:
		double := d.lastPick == e.name && time.Since(d.pickedAt) < 500*time.Millisecond
		d.setField(filepath.Join(d.listDir, e.name))
		d.lastPick, d.pickedAt = e.name, time.Now()
		if double {
			b.saveDialogAccept()
			return
		}
	}
	d.refreshList()
	b.dl.dirty = true
}

// saveDialogAccept validates the path and answers the request.
func (b *Browser) saveDialogAccept() {
	d := b.dl.save
	p := strings.TrimSpace(string(d.field))
	if strings.HasPrefix(p, "~"+string(filepath.Separator)) {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[2:])
		}
	}
	b.dl.dirty = true
	if !filepath.IsAbs(p) {
		d.err = "Enter a full path, such as " + filepath.Join(download.DefaultDir(), d.req.Name)
		return
	}
	p = filepath.Clean(p)
	if fi, err := os.Stat(p); err == nil && fi.IsDir() {
		d.setField(filepath.Join(p, d.req.Name)) // a folder: open it
		d.refreshList()
		return
	}
	dir, base := filepath.Split(p)
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		d.err = "The folder " + filepath.Clean(dir) + " does not exist."
		return
	}
	if s := download.SanitizeFilename(base); s != base {
		if s == "" {
			d.err = "This file name cannot be used."
			return
		}
		d.setField(filepath.Join(dir, s))
		d.err = "The name was changed to a safe one; press Save again."
		return
	}
	if _, err := os.Lstat(p); err == nil && d.replace != p {
		d.replace = p
		d.err = base + " already exists. Do you want to replace it?"
		return
	}
	b.saveDialogDone(p, true)
}

func (b *Browser) saveDialogDone(path string, ok bool) {
	d := b.dl.save
	b.dl.save = nil
	b.dirtyPg, b.dirtyCh = true, true
	d.req.Reply(path, ok)
	if len(b.dl.saveQ) > 0 {
		next := b.dl.saveQ[0]
		b.dl.saveQ = b.dl.saveQ[1:]
		b.openSaveDialog(next)
	}
}

func (b *Browser) saveDialogKey(e platform.KeyEvent) {
	d := b.dl.save
	b.dl.dirty = true
	ctrl := accelMods(e.Mods)
	edit := func(r []rune, caret int) {
		if len(r) > 4096 {
			return
		}
		d.field, d.caret = r, caret
		d.err, d.replace = "", ""
		d.refreshList()
	}
	switch {
	case e.Key == "Enter":
		b.saveDialogAccept()
	case e.Key == "Escape":
		b.saveDialogDone("", false)
	case e.Key == "Backspace":
		if d.caret > 0 {
			r := append(append([]rune{}, d.field[:d.caret-1]...), d.field[d.caret:]...)
			edit(r, d.caret-1)
		}
	case e.Key == "Delete":
		if d.caret < len(d.field) {
			r := append(append([]rune{}, d.field[:d.caret]...), d.field[d.caret+1:]...)
			edit(r, d.caret)
		}
	case e.Key == "ArrowLeft":
		d.caret = max(0, d.caret-1)
	case e.Key == "ArrowRight":
		d.caret = min(len(d.field), d.caret+1)
	case e.Key == "Home":
		d.caret = 0
	case e.Key == "End":
		d.caret = len(d.field)
	case ctrl && strings.ToLower(e.Key) == "v" && b.clip != nil:
		if s, err := b.clip.ReadClipboard(); err == nil {
			s = cleanDialogText(s, true)
			r := append(append(append([]rune{}, d.field[:d.caret]...), []rune(s)...), d.field[d.caret:]...)
			edit(r, d.caret+len([]rune(s)))
		}
	case ctrl || e.Mods.Alt():
	case e.Text != "":
		s := cleanDialogText(e.Text, true)
		if s == "" {
			return
		}
		r := append(append(append([]rune{}, d.field[:d.caret]...), []rune(s)...), d.field[d.caret:]...)
		edit(r, d.caret+len([]rune(s)))
	}
}

// dlConfigure gives a tab's engine page the download manager.
func (b *Browser) dlConfigure(t *tab, cfg *engine.Config) {
	if b.dl.m == nil {
		return
	}
	cfg.Downloads = b.dl.m
	// a tab a page opened only for a download closes, as in Chromium
	cfg.OnDownloadInEmptyTab = func() {
		t.post(func(b *Browser) {
			if i := b.tabIndex(t); i >= 0 && len(b.tabs) > 1 {
				b.closeTab(i)
				b.dirtyCh, b.dirtyPg = true, true
			}
		})
	}
}

// dlTabClosed drops the automatic-download state of a closed tab.
func (b *Browser) dlTabClosed(t *tab) {
	if b.dl.m != nil && t.page != nil {
		b.dl.m.ForgetTab(t.page)
	}
}
