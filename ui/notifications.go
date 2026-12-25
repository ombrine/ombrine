package ui

import (
	"context"
	"net/url"
	"strings"
	"sync"
	"time"

	"browser/engine"
	"browser/internal/brand"
	"browser/internal/geom"
	"browser/platform"
	"browser/platform/notify"
)

// Web notifications (engine/notifications.go). Each tab's page gets a
// Notifier that shows a notification through the operating system
// (platform/notify: Windows toast, macOS UNUserNotificationCenter,
// org.freedesktop.Notifications) and falls back to the browser's own
// toast, drawn in the top right corner of the window under the toolbar,
// when there is no system service or it refuses. A click on either
// selects the tab, raises the window (platform.Raiser) and fires the
// page's click event; the browser toast then closes. Browser toasts
// close after notifToastLife unless the page asked for
// requireInteraction; at most notifMaxToasts are shown (the oldest
// closes). The text is page-controlled (sanitized by the engine) and is
// drawn as plain text under an attribution line with the site's host,
// so a page cannot pass a notification off as the browser's.

const (
	notifToastW    = 340.0
	notifToastH    = 96.0
	notifMaxToasts = 4
	notifOSTimeout = 2 * time.Minute // the first macOS notification waits for the authorization prompt
)

var notifToastLife = 8 * time.Second

// osNotifier is the process's system backend (nil: browser toasts only).
var osNotifier = sync.OnceValue(func() notify.Backend { return notify.System() })

// notifUI is a window's notification toasts.
type notifUI struct {
	toasts []*notifToast
}

type notifToast struct {
	id     uint64
	tab    *tab
	source string
	title  string
	body   []string // at most two wrapped lines
	bodyS  string
	until  time.Time // zero: until the user acts
	events func(engine.NotificationEvent)
	rect   geom.Rect
	hover  string // "close", "body" or ""
	press  string
}

// tabNotifier is a tab's engine.Notifier.
type tabNotifier struct {
	t      *tab
	mu     sync.Mutex
	osOpen map[uint64]func() // shown by the system: close functions
	gone   map[uint64]bool   // closed by the page before the system answered
}

// notifConfigure installs t's Notifier.
func (b *Browser) notifConfigure(t *tab, cfg *engine.Config) {
	cfg.Notifier = &tabNotifier{t: t, osOpen: map[uint64]func(){}, gone: map[uint64]bool{}}
}

// notifSource is the attribution line: the origin's host (and a
// non-default port), as the address bar shows it.
func notifSource(origin string) string {
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return asciiOnly(origin)
	}
	return asciiOnly(strings.ToLower(u.Host))
}

// ShowNotification implements engine.Notifier (page goroutine).
func (n *tabNotifier) ShowNotification(nt engine.Notification, events func(engine.NotificationEvent)) {
	t := n.t
	be := osNotifier()
	if be == nil {
		t.postUser(func(b *Browser) { b.notifAddToast(t, nt, events) })
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), notifOSTimeout)
		defer cancel()
		fallback := func() { t.postUser(func(b *Browser) { b.notifAddToast(t, nt, events) }) }
		closeFn, err := be.Show(ctx, notify.Notification{
			AppName: brand.Name, Title: nt.Title, Body: nt.Body, Source: notifSource(nt.Origin),
			Silent: nt.Silent, Persistent: nt.RequireInteraction,
		}, func(e notify.Event) {
			switch e {
			case notify.Clicked:
				t.postUser(func(b *Browser) {
					b.notifFocusTab(t)
					events(engine.NotificationClicked)
				})
			case notify.Closed:
				if f := n.take(nt.ID); f != nil {
					f() // frees the system's resources (no event follows)
				}
				events(engine.NotificationClosed)
			case notify.Failed:
				if f := n.take(nt.ID); f != nil {
					f()
					fallback()
				}
			}
		})
		if err != nil {
			fallback()
			return
		}
		n.mu.Lock()
		if n.gone[nt.ID] {
			delete(n.gone, nt.ID)
			n.mu.Unlock()
			closeFn()
			return
		}
		if len(n.osOpen) >= 256 { // bound: the engine caps open notifications far lower
			n.mu.Unlock()
			closeFn()
			events(engine.NotificationClosed)
			return
		}
		n.osOpen[nt.ID] = closeFn
		n.mu.Unlock()
		events(engine.NotificationShown)
	}()
}

// take removes and returns the close function of a system notification.
func (n *tabNotifier) take(id uint64) func() {
	n.mu.Lock()
	defer n.mu.Unlock()
	f := n.osOpen[id]
	delete(n.osOpen, id)
	return f
}

// CloseNotification implements engine.Notifier (page goroutine).
func (n *tabNotifier) CloseNotification(id uint64) {
	n.mu.Lock()
	f, ok := n.osOpen[id]
	delete(n.osOpen, id)
	if !ok && osNotifier() != nil && len(n.gone) < 256 {
		n.gone[id] = true // may still be on its way to the system
	}
	n.mu.Unlock()
	if f != nil {
		go f()
		return
	}
	n.t.postUser(func(b *Browser) { b.notifRemoveToast(id, false) })
}

// notifFocusTab selects t and brings its window to the front.
func (b *Browser) notifFocusTab(t *tab) {
	i := b.tabIndex(t)
	if i < 0 {
		return
	}
	if b.cur() != t {
		b.switchTab(i)
		b.dirtyCh, b.dirtyPg = true, true
	}
	if r, ok := b.win.(platform.Raiser); ok {
		r.Raise()
	}
}

// notifAddToast shows a browser toast for nt (UI goroutine).
func (b *Browser) notifAddToast(t *tab, nt engine.Notification, events func(engine.NotificationEvent)) {
	if !b.hasTab(t) {
		events(engine.NotificationFailed)
		return
	}
	nt2 := &notifToast{id: nt.ID, tab: t, source: notifSource(nt.Origin), title: nt.Title, bodyS: nt.Body, events: events}
	if !nt.RequireInteraction {
		nt2.until = time.Now().Add(notifToastLife)
	}
	for len(b.ntf.toasts) >= notifMaxToasts {
		old := b.ntf.toasts[0]
		b.ntf.toasts = b.ntf.toasts[1:]
		old.events(engine.NotificationClosed)
	}
	b.ntf.toasts = append(b.ntf.toasts, nt2)
	b.fxDirty()
	events(engine.NotificationShown)
}

// notifRemoveToast removes a toast; fire reports Closed to the page.
func (b *Browser) notifRemoveToast(id uint64, fire bool) {
	for i, x := range b.ntf.toasts {
		if x.id == id {
			b.ntf.toasts = append(b.ntf.toasts[:i:i], b.ntf.toasts[i+1:]...)
			b.fxDirty()
			if fire {
				x.events(engine.NotificationClosed)
			}
			return
		}
	}
}

// notifTick expires toasts and drops those of closed tabs (UI ticker).
func (b *Browser) notifTick() {
	if len(b.ntf.toasts) == 0 {
		return
	}
	now := time.Now()
	keep := b.ntf.toasts[:0]
	for _, x := range b.ntf.toasts {
		switch {
		case !b.hasTab(x.tab):
			b.fxDirty()
		case !x.until.IsZero() && now.After(x.until) && x.hover == "":
			x.events(engine.NotificationClosed)
			b.fxDirty()
		default:
			keep = append(keep, x)
		}
	}
	clear(b.ntf.toasts[len(keep):])
	b.ntf.toasts = keep
}

// notifLayout positions the toasts, newest at the top.
func (b *Browser) notifLayout() {
	y := 8.0
	if b.chromeShown() {
		y = chromeH + 8
	}
	x := b.uiW() - notifToastW - 12
	if x < 4 {
		x = 4
	}
	for i := len(b.ntf.toasts) - 1; i >= 0; i-- {
		b.ntf.toasts[i].rect = geom.RectXYWH(x, y, notifToastW, notifToastH)
		y += notifToastH + 8
	}
}

// notifRects returns the toasts' rectangles (overlayRects).
func (b *Browser) notifRects() []geom.Rect {
	if len(b.ntf.toasts) == 0 {
		return nil
	}
	b.notifLayout()
	rs := make([]geom.Rect, 0, len(b.ntf.toasts))
	for _, x := range b.ntf.toasts {
		rs = append(rs, x.rect)
	}
	return rs
}

func (x *notifToast) closeRect() geom.Rect {
	return geom.RectXYWH(x.rect.Max.X-32, x.rect.Min.Y+6, 26, 26)
}

func (x *notifToast) hit(pt geom.Point) string {
	switch {
	case x.closeRect().Contains(pt):
		return "close"
	case x.rect.Contains(pt):
		return "body"
	}
	return ""
}

// notifMouse handles the mouse over the toasts. True if consumed.
func (b *Browser) notifMouse(e platform.MouseEvent) bool {
	if len(b.ntf.toasts) == 0 {
		return false
	}
	b.notifLayout()
	pt := b.devPt(e.X, e.Y)
	var over *notifToast
	for _, x := range b.ntf.toasts {
		h := x.hit(pt)
		if h != x.hover {
			x.hover = h
			b.fxDirty()
		}
		if h != "" {
			over = x
		}
	}
	if over == nil {
		return false
	}
	switch e.Kind {
	case platform.MouseDown:
		over.press = over.hover
	case platform.MouseUp:
		pressed := over.press
		over.press = ""
		if pressed == "" || pressed != over.hover || e.Button != platform.ButtonLeft {
			return true
		}
		b.notifRemoveToast(over.id, false)
		if pressed == "body" {
			b.notifFocusTab(over.tab)
			over.events(engine.NotificationClicked)
		}
		over.events(engine.NotificationClosed)
	}
	return true
}

// paintNotifs draws the toasts (paintBrowse).
func (b *Browser) paintNotifs(p *painter) {
	if len(b.ntf.toasts) == 0 {
		return
	}
	b.notifLayout()
	for _, x := range b.ntf.toasts {
		r := x.rect
		paintPanel(p, r)
		if x.hover == "body" {
			p.round(r.Inset(1, 1, 1, 1), 8, colHover)
		}
		cr := x.closeRect()
		if x.hover == "close" {
			p.round(cr, 6, colHover)
		}
		p.cross(cr.Min.X+cr.W()/2, cr.Min.Y+cr.H()/2, 4.5, 1.5, colTextDim)
		tx := r.Min.X + 16
		w := r.W() - 32 - 26
		p.text(elideHostLeft(p, x.source, w), tx, r.Min.Y+24, w, colTextDim)
		p.boldText(x.title, tx, r.Min.Y+46, r.W()-32, colText)
		if x.body == nil && x.bodyS != "" {
			x.body = wrapNotifBody(p, x.bodyS, r.W()-32)
		}
		for i, ln := range x.body {
			p.text(ln, tx, r.Min.Y+66+float64(i)*18, r.W()-32, colText)
		}
	}
}

// wrapNotifBody breaks s into at most two lines of width w (painter.text
// ends a line that is still too wide with an ellipsis; the rest of a
// longer body is not shown).
func wrapNotifBody(p *painter, s string, w float64) []string {
	s = clipRunes(s, 600)
	var lines []string
	for _, para := range strings.Split(s, "\n") {
		cur := ""
		for _, word := range strings.Fields(para) {
			try := word
			if cur != "" {
				try = cur + " " + word
			}
			if cur != "" && p.measure(try) > w {
				lines = append(lines, cur)
				cur = word
				if len(lines) == 2 {
					break
				}
				continue
			}
			cur = try
		}
		if len(lines) < 2 && cur != "" {
			lines = append(lines, cur)
		}
		if len(lines) >= 2 {
			break
		}
	}
	if len(lines) > 2 {
		lines = lines[:2]
	}
	return lines
}
