package engine

import (
	"encoding/json"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"browser/profile"
	"browser/webapi"
)

// Notifications API (webapi/notification.go: window.Notification), as in
// Chromium for non-persistent notifications:
//
//   - The permission belongs to the document's origin, which must be the
//     top-level origin: cross-origin frames, opaque origins, insecure
//     contexts, internal pages and documents being unloaded are denied
//     (Chromium blocks notifications from cross-origin iframes). Pages
//     without a Config.Notifier (headless, tools) are denied too.
//   - Allow and Block are remembered per origin in the profile's prefs
//     ("notificationPermissions"; in memory for pages without a profile).
//     Private profiles never prompt: requestPermission resolves "denied"
//     after a short random-looking delay, as in Chromium's incognito.
//   - With no decision, Notification.requestPermission() asks the user
//     through Config.OnPermissionRequest (PermissionRequest.Notifications:
//     Block and Allow, both remembered) only while the document has
//     transient activation; without it the promise resolves with the
//     current state ("default") and nothing is shown. One prompt per page
//     at a time; three dismissed prompts embargo the origin for 7 days.
//   - Showing: the UI's Notifier (an OS notification or the browser's
//     own toast) is handed sanitized text: control and bidi override
//     characters removed, title and body clipped. Each origin has a token
//     bucket (notifBurst at once, then one per notifRefill) and at most
//     maxLivePerOrigin open notifications (the oldest is closed); a
//     notification over the rate gets an error event. A tag replaces the
//     origin's open notification with the same tag (the old one gets no
//     more events).
//   - A click focuses the tab (the UI does that) and fires click with
//     transient activation, so the page may call window.focus() or open
//     a window. Notifications of a document that goes away are closed.

const (
	notifPermKey        = "notificationPermissions"
	maxNotifPermOrigins = 400
	notificationIDBase  = 1<<62 + 1<<61 // prompt IDs apart from capture, storage access and clipboard

	maxNotifTitle    = 200  // runes
	maxNotifBody     = 1000 // runes
	maxNotifTag      = 256  // runes
	maxNotifLang     = 35
	maxLivePerOrigin = 8
	maxLiveTotal     = 64
	maxNotifBuckets  = 512
	notifBurst       = 4
	maxNotifWaiters  = 16
)

// notifRefill is the time one token of an origin's bucket takes to come
// back (tests shorten it).
var notifRefill = 2500 * time.Millisecond

// notifPrivateDelay is how long a private profile's requestPermission
// waits before resolving "denied".
var notifPrivateDelay = 1200 * time.Millisecond

// Notification is what the UI shows. Text fields are sanitized (no
// control or bidi override characters; Title has no line breaks) but
// still page-controlled: draw them as text only.
type Notification struct {
	// ID is process-unique; CloseNotification and events refer to it.
	ID uint64
	// Origin is the serialized origin of the page that shows it.
	Origin      string
	Title, Body string
	Tag         string
	Lang, Dir   string // Dir: "auto", "ltr" or "rtl"
	// Silent: no sound or vibration. RequireInteraction: stays until the
	// user acts on it (no timeout).
	Silent, RequireInteraction bool
	Timestamp                  time.Time
}

// NotificationEvent is reported by a Notifier for a shown notification.
type NotificationEvent int

const (
	// NotificationShown: it is on screen (fires "show").
	NotificationShown NotificationEvent = iota + 1
	// NotificationClicked: the user clicked it (fires "click"); the UI
	// has focused the window and selected the tab.
	NotificationClicked
	// NotificationClosed: dismissed by the user, timed out or closed by
	// the system (fires "close"). Ends the notification.
	NotificationClosed
	// NotificationFailed: it could not be shown (fires "error"). Ends
	// the notification.
	NotificationFailed
)

// Notifier shows notifications for a page (Config.Notifier). Both
// methods are called on the page goroutine and must not block. events
// may be called from any goroutine, any number of times; Closed and
// Failed end the notification (later events are ignored).
// CloseNotification is not followed by an event.
type Notifier interface {
	ShowNotification(n Notification, events func(NotificationEvent))
	CloseNotification(id uint64)
}

// ---------------------------------------------------------------------------
// Stored decisions

type notifPermData struct {
	Origins map[string]notifPermRecord `json:"origins,omitempty"`
}

type notifPermRecord struct {
	Value      profile.Toggle `json:"v,omitempty"`
	Dismissals int            `json:"d,omitempty"`
	Until      int64          `json:"until,omitempty"` // embargo end (Unix seconds)
	At         int64          `json:"at,omitempty"`
}

var notifPermStore struct {
	mu  sync.Mutex
	mem notifPermData // pages without a profile
}

func loadNotifPermLocked(ps *profile.PrefStore) notifPermData {
	var d notifPermData
	if ps == nil {
		d = notifPermStore.mem
	} else if raw := ps.Extra(notifPermKey); len(raw) > 0 {
		_ = json.Unmarshal(raw, &d)
	}
	out := notifPermData{}
	for k, v := range d.Origins {
		if canonPermOrigin(k) != k || len(out.Origins) >= maxNotifPermOrigins {
			continue
		}
		v.Value = validToggle(v.Value)
		v.Dismissals = min(max(v.Dismissals, 0), embargoDismissals)
		if v.Value == "" && v.Dismissals == 0 && v.Until == 0 {
			continue
		}
		if out.Origins == nil {
			out.Origins = map[string]notifPermRecord{}
		}
		out.Origins[k] = v
	}
	return out
}

func saveNotifPermLocked(ps *profile.PrefStore, d notifPermData) error {
	if len(d.Origins) > maxNotifPermOrigins { // evict the oldest
		keys := make([]string, 0, len(d.Origins))
		for k := range d.Origins {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if a, b := d.Origins[keys[i]].At, d.Origins[keys[j]].At; a != b {
				return a < b
			}
			return keys[i] < keys[j]
		})
		for _, k := range keys[:len(keys)-maxNotifPermOrigins] {
			delete(d.Origins, k)
		}
	}
	if ps == nil {
		notifPermStore.mem = d
		return nil
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	return ps.SetExtra(notifPermKey, raw)
}

func updateNotifPerm(ps *profile.PrefStore, origin string, fn func(r *notifPermRecord)) error {
	if origin == "" || canonPermOrigin(origin) != origin {
		return errInvalidOrigin
	}
	notifPermStore.mu.Lock()
	defer notifPermStore.mu.Unlock()
	d := loadNotifPermLocked(ps)
	if d.Origins == nil {
		d.Origins = map[string]notifPermRecord{}
	}
	r := d.Origins[origin]
	fn(&r)
	r.At = permNow().Unix()
	if r.Value == "" && r.Dismissals == 0 && r.Until == 0 {
		delete(d.Origins, origin)
	} else {
		d.Origins[origin] = r
	}
	return saveNotifPermLocked(ps, d)
}

type notifError string

func (e notifError) Error() string { return string(e) }

const errInvalidOrigin = notifError("engine: invalid origin")

func readNotifPerm(ps *profile.PrefStore, origin string) notifPermRecord {
	notifPermStore.mu.Lock()
	defer notifPermStore.mu.Unlock()
	return loadNotifPermLocked(ps).Origins[origin]
}

// NotificationPermission returns the stored notifications decision of
// an origin (serialized): allow, block or the default (ask). ps nil: the
// in-memory store of pages without a profile.
func NotificationPermission(ps *profile.PrefStore, origin string) profile.Toggle {
	o := canonPermOrigin(origin)
	if o == "" {
		return profile.ToggleDefault
	}
	return readNotifPerm(ps, o).Value
}

// SetNotificationPermission stores a decision ("" = ask again); it
// lifts an embargo of the origin.
func SetNotificationPermission(ps *profile.PrefStore, origin string, v profile.Toggle) error {
	return updateNotifPerm(ps, canonPermOrigin(origin), func(r *notifPermRecord) {
		*r = notifPermRecord{Value: validToggle(v)}
	})
}

// ClearNotificationPermissions forgets the decision and embargo of
// origin ("" = of every origin).
func ClearNotificationPermissions(ps *profile.PrefStore, origin string) error {
	if origin == "" {
		notifPermStore.mu.Lock()
		defer notifPermStore.mu.Unlock()
		return saveNotifPermLocked(ps, notifPermData{})
	}
	return SetNotificationPermission(ps, origin, profile.ToggleDefault)
}

// NotificationSiteSetting is one origin's stored notifications
// permission.
type NotificationSiteSetting struct {
	Origin string
	Value  profile.Toggle
	// EmbargoUntil: denied without asking until then (three dismissed
	// prompts); zero if not embargoed.
	EmbargoUntil time.Time
}

// NotificationPermissionSites lists the origins with a stored decision
// or an active embargo, sorted by origin.
func NotificationPermissionSites(ps *profile.PrefStore) []NotificationSiteSetting {
	notifPermStore.mu.Lock()
	d := loadNotifPermLocked(ps)
	notifPermStore.mu.Unlock()
	now := permNow().Unix()
	out := make([]NotificationSiteSetting, 0, len(d.Origins))
	for o, r := range d.Origins {
		s := NotificationSiteSetting{Origin: o, Value: r.Value}
		if r.Until > now {
			s.EmbargoUntil = time.Unix(r.Until, 0)
		}
		if s.Value == "" && s.EmbargoUntil.IsZero() {
			continue
		}
		out = append(out, s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Origin < out[j].Origin })
	return out
}

// ---------------------------------------------------------------------------
// Per-document state

// notificationOrigin returns the origin the permission of ds belongs
// to, "" if ds may never show notifications.
func (ds *docState) notificationOrigin() string {
	switch {
	case ds == nil || !ds.current() || ds.unloading || ds.unloaded:
		return ""
	case ds.org.IsOpaque() || !ds.secureContextChain():
		return ""
	case ds.viewSource || ds.ipage != nil || ds.pdf != nil:
		return ""
	}
	t := ds.top()
	if t == nil || !ds.org.SameOrigin(t.org) {
		return ""
	}
	return ds.topOrigin()
}

// notificationState is Notification.permission for ds: "granted",
// "denied" or "default".
func (ds *docState) notificationState() string {
	o := ds.notificationOrigin()
	if o == "" || ds.p.cfg.Notifier == nil {
		return "denied"
	}
	r := readNotifPerm(ds.p.prefStore(), o)
	switch r.Value {
	case profile.ToggleAllow:
		return "granted"
	case profile.ToggleBlock:
		return "denied"
	}
	if r.Until > permNow().Unix() {
		return "denied"
	}
	return "default"
}

// NotificationPermission implements webapi.NotificationHost.
func (h webHost) NotificationPermission() string { return h.ds.notificationState() }

// notifPromptState is a page's pending notifications prompt.
type notifPromptState struct {
	pending *notifPrompt
	nextID  uint64
}

type notifPrompt struct {
	ds     *docState
	origin string
	cancel chan struct{}
	done   []func(string)
	over   bool
}

func (np *notifPrompt) finish(state string) {
	if np.over {
		return
	}
	np.over = true
	close(np.cancel)
	for _, f := range np.done {
		f(state)
	}
}

// RequestNotificationPermission implements webapi.NotificationHost:
// done runs once on the page loop with the resulting permission.
func (h webHost) RequestNotificationPermission(done func(state string)) {
	ds := h.ds
	p := ds.p
	st := ds.notificationState()
	if st != "default" {
		done(st)
		return
	}
	if prof := p.cfg.Profile; prof != nil && prof.Private() {
		// incognito: never asks, answers like a quick refusal
		time.AfterFunc(notifPrivateDelay, func() {
			p.post("permission", func() { done("denied") })
		})
		return
	}
	if np := p.ntf.pending; np != nil {
		if np.ds == ds && len(np.done) < maxNotifWaiters {
			np.done = append(np.done, done)
			return
		}
		done("default")
		return
	}
	if p.hidden || !ds.hasTransientActivation() {
		done("default") // Chromium's quiet answer: no prompt without a gesture or while hidden
		return
	}
	if p.cfg.OnPermissionRequest == nil {
		done("denied")
		return
	}
	p.ntf.nextID++
	np := &notifPrompt{ds: ds, origin: ds.notificationOrigin(), cancel: make(chan struct{}), done: []func(string){done}}
	p.ntf.pending = np
	req := PermissionRequest{
		ID:            notificationIDBase + p.ntf.nextID,
		Origin:        ds.org.Serialize(),
		TopOrigin:     ds.topOrigin(),
		Notifications: true, // Block and Allow, both remembered
		Cancel:        np.cancel,
	}
	var once sync.Once
	decide := func(d PermissionDecision) {
		once.Do(func() { p.post("permission", func() { p.notificationDecided(np, d) }) })
	}
	hook := p.cfg.OnPermissionRequest
	p.safely("notification prompt", func() { hook(req, decide) })
}

// notificationDecided applies the user's answer on the page loop.
func (p *Page) notificationDecided(np *notifPrompt, d PermissionDecision) {
	if np.over {
		return
	}
	if p.ntf.pending == np {
		p.ntf.pending = nil
	}
	ps := p.prefStore()
	switch {
	case d.Dismissed:
		_ = updateNotifPerm(ps, np.origin, func(r *notifPermRecord) {
			now := permNow()
			if r.Until != 0 && r.Until <= now.Unix() {
				r.Dismissals, r.Until = 0, 0 // an expired embargo starts over
			}
			r.Dismissals++
			if r.Dismissals >= embargoDismissals {
				r.Dismissals = embargoDismissals
				r.Until = now.Add(embargoDuration).Unix()
			}
		})
	case d.Allow:
		_ = SetNotificationPermission(ps, np.origin, profile.ToggleAllow)
	default:
		_ = SetNotificationPermission(ps, np.origin, profile.ToggleBlock)
	}
	if np.ds.unloaded || !np.ds.current() {
		np.finish("default")
		return
	}
	np.finish(np.ds.notificationState())
}

// ---------------------------------------------------------------------------
// Showing

// liveNotif is an open notification (process-wide registry).
type liveNotif struct {
	id       uint64
	origin   string
	key      string // notifKey: the profile namespace and the origin
	tag      string
	page     *Page
	ds       *docState
	notifier Notifier
	events   func(kind string) // page loop
}

var notifReg struct {
	mu      sync.Mutex
	nextID  uint64
	live    map[uint64]*liveNotif
	order   []uint64 // open ids, oldest first
	buckets map[string]*notifBucket
}

type notifBucket struct {
	tokens float64
	last   time.Time
}

// notifKey keys the registry's tag replacement, per-origin cap and rate
// bucket: the origin within the page's profile, so that a container or a
// private window cannot replace, evict or starve another one's
// notifications of the same origin.
func notifKey(p *Page, origin string) string {
	ns := ""
	if prof := p.cfg.Profile; prof != nil {
		ns = prof.Namespace()
	}
	return ns + "\x00" + origin
}

// notifAllow takes a token of origin's bucket (notifReg.mu held).
func notifAllowLocked(origin string, now time.Time) bool {
	if notifReg.buckets == nil {
		notifReg.buckets = map[string]*notifBucket{}
	}
	b := notifReg.buckets[origin]
	if b == nil {
		if len(notifReg.buckets) >= maxNotifBuckets {
			// drop the full (idle) buckets; a full map of busy ones resets
			for k, v := range notifReg.buckets {
				if now.Sub(v.last) > notifBurst*notifRefill {
					delete(notifReg.buckets, k)
				}
			}
			if len(notifReg.buckets) >= maxNotifBuckets {
				clear(notifReg.buckets)
			}
		}
		b = &notifBucket{tokens: notifBurst, last: now}
		notifReg.buckets[origin] = b
	}
	if dt := now.Sub(b.last); dt > 0 {
		b.tokens = min(float64(notifBurst), b.tokens+float64(dt)/float64(notifRefill))
	}
	b.last = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

// unregisterLocked removes id from the registry (notifReg.mu held).
func unregisterNotifLocked(id uint64) *liveNotif {
	ln := notifReg.live[id]
	if ln == nil {
		return nil
	}
	delete(notifReg.live, id)
	for i, x := range notifReg.order {
		if x == id {
			notifReg.order = append(notifReg.order[:i], notifReg.order[i+1:]...)
			break
		}
	}
	return ln
}

// ShowNotification implements webapi.NotificationHost: it returns the
// notification's id (0 if it was refused; the error event is then
// queued). events runs on the page loop with "show", "click", "close"
// or "error".
func (h webHost) ShowNotification(nd webapi.NotificationData, events func(kind string)) uint64 {
	ds := h.ds
	p := ds.p
	fail := func() uint64 {
		p.post("notification", func() { events("error") })
		return 0
	}
	if ds.notificationState() != "granted" {
		return fail()
	}
	origin := ds.notificationOrigin()
	nf := p.cfg.Notifier
	n := Notification{
		Origin:             origin,
		Title:              sanitizeNotifText(nd.Title, maxNotifTitle, false),
		Body:               sanitizeNotifText(nd.Body, maxNotifBody, true),
		Tag:                sanitizeNotifText(nd.Tag, maxNotifTag, false),
		Lang:               sanitizeNotifText(nd.Lang, maxNotifLang, false),
		Dir:                nd.Dir,
		Silent:             nd.Silent,
		RequireInteraction: nd.RequireInteraction,
		Timestamp:          nd.Timestamp,
	}
	if n.Dir != "ltr" && n.Dir != "rtl" {
		n.Dir = "auto"
	}
	var evict []*liveNotif // closed by the system: fire close
	var replaced *liveNotif
	key := notifKey(p, origin)
	notifReg.mu.Lock()
	if !notifAllowLocked(key, time.Now()) {
		notifReg.mu.Unlock()
		p.post("notification", func() {
			events("error")
		})
		if c := p.cfg.OnConsole; c != nil {
			c("warn", "Notification was not shown: too many notifications from "+origin+" in a short time.")
		}
		return 0
	}
	if notifReg.live == nil {
		notifReg.live = map[uint64]*liveNotif{}
	}
	if n.Tag != "" {
		for _, id := range notifReg.order {
			if x := notifReg.live[id]; x != nil && x.key == key && x.tag == n.Tag {
				replaced = unregisterNotifLocked(id)
				break
			}
		}
	}
	// the origin's oldest beyond its cap, then the oldest of all
	var mine []uint64
	for _, id := range notifReg.order {
		if notifReg.live[id].key == key {
			mine = append(mine, id)
		}
	}
	for i := 0; len(mine)-i >= maxLivePerOrigin; i++ {
		evict = append(evict, unregisterNotifLocked(mine[i]))
	}
	for len(notifReg.order) >= maxLiveTotal {
		evict = append(evict, unregisterNotifLocked(notifReg.order[0]))
	}
	notifReg.nextID++
	id := notifReg.nextID
	n.ID = id
	ln := &liveNotif{id: id, origin: origin, key: key, tag: n.Tag, page: p, ds: ds, notifier: nf, events: events}
	notifReg.live[id] = ln
	notifReg.order = append(notifReg.order, id)
	notifReg.mu.Unlock()

	if replaced != nil {
		replaced.closeQuiet()
	}
	for _, x := range evict {
		x.closeQuiet()
		x.page.post("notification", func() {
			if !x.ds.unloaded {
				x.events("close")
			}
		})
	}
	cb := func(ev NotificationEvent) {
		var kind string
		end := false
		switch ev {
		case NotificationShown:
			kind = "show"
		case NotificationClicked:
			kind = "click"
		case NotificationClosed:
			kind, end = "close", true
		case NotificationFailed:
			kind, end = "error", true
		default:
			return
		}
		notifReg.mu.Lock()
		if notifReg.live[id] != ln {
			notifReg.mu.Unlock()
			return // closed, replaced or ended
		}
		if end {
			unregisterNotifLocked(id)
		}
		notifReg.mu.Unlock()
		p.post("notification", func() {
			if ds.unloaded || !ds.current() {
				return
			}
			if kind == "click" {
				ds.notifyActivation() // the click is a user gesture
			}
			events(kind)
		})
	}
	p.safely("show notification", func() { nf.ShowNotification(n, cb) })
	return id
}

// closeQuiet asks the notifier to close ln (no event).
func (ln *liveNotif) closeQuiet() {
	nf := ln.notifier
	id := ln.id
	ln.page.safely("close notification", func() { nf.CloseNotification(id) })
}

// CloseNotification implements webapi.NotificationHost (close()): no
// event follows from the engine; webapi fires close itself.
func (h webHost) CloseNotification(id uint64) {
	notifReg.mu.Lock()
	ln := notifReg.live[id]
	if ln == nil || ln.ds != h.ds {
		notifReg.mu.Unlock()
		return
	}
	unregisterNotifLocked(id)
	notifReg.mu.Unlock()
	ln.closeQuiet()
}

// notificationsDocGone closes ds's notifications and withdraws its
// prompt (doc.go destroy).
func (p *Page) notificationsDocGone(ds *docState) {
	if np := p.ntf.pending; np != nil && np.ds == ds {
		p.ntf.pending = nil
		np.over = true
		close(np.cancel)
	}
	p.closeNotifications(func(ln *liveNotif) bool { return ln.ds == ds })
}

// notificationsPageClosed closes the page's notifications (Page.Close).
func (p *Page) notificationsPageClosed() {
	p.closeNotifications(func(ln *liveNotif) bool { return ln.page == p })
}

func (p *Page) closeNotifications(match func(*liveNotif) bool) {
	var gone []*liveNotif
	notifReg.mu.Lock()
	for i := 0; i < len(notifReg.order); {
		ln := notifReg.live[notifReg.order[i]]
		if ln != nil && match(ln) {
			gone = append(gone, unregisterNotifLocked(ln.id))
			continue
		}
		i++
	}
	notifReg.mu.Unlock()
	for _, ln := range gone {
		ln.closeQuiet()
	}
}

// sanitizeNotifText removes control characters (keeping line breaks
// when multiline, else turning them into spaces), bidi embedding,
// override and isolate controls and other invisible formatting that can
// spoof the text, and clips to max runes ("…" appended).
func sanitizeNotifText(s string, max int, multiline bool) string {
	if len(s) > 4*max+16 {
		s = s[:4*max+16] // bound the work; clipping below is by runes
	}
	var b strings.Builder
	n := 0
	lastSpace := false
	for _, r := range s {
		if r == utf8.RuneError {
			continue
		}
		switch {
		case r == '\n' || r == '\r':
			if multiline {
				if r == '\r' {
					continue
				}
			} else {
				r = ' '
			}
		case r == '\t':
			r = ' '
		case r < 0x20 || (r >= 0x7f && r < 0xa0):
			continue
		case r >= 0x202a && r <= 0x202e, r >= 0x2066 && r <= 0x2069, r == 0x200e, r == 0x200f,
			r == 0x061c, r == 0xfeff, r >= 0xfff9 && r <= 0xfffb:
			continue
		}
		if r == ' ' {
			if lastSpace {
				continue
			}
			lastSpace = true
		} else {
			lastSpace = false
		}
		if n >= max {
			b.WriteString("…")
			break
		}
		b.WriteRune(r)
		n++
	}
	return strings.TrimSpace(b.String())
}
