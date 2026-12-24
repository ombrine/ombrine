package webapi

// The storage event (HTML "Web storage": broadcast). A change made
// through one document's Storage object (setItem, removeItem, clear,
// named properties) is delivered as a StorageEvent to every other
// document using the same storage area: for localStorage, the
// same-origin documents of the same profile and partition in every tab
// and frame; for sessionStorage, those of the same tab. The changing
// document itself never gets it.
//
// The engine owns the areas and their sharing: a window subscribes
// through the optional StorageEventHost extension when it first uses an
// area, or adds a "storage" listener or onstorage handler to the window
// (Chromium also opens the areas then, so a document that only listens
// still gets the events). Delivery runs on the changing document's
// goroutine and only queues a task on the target window's loop:
//
//   - a window in the back/forward cache (frozen) gets nothing, as in
//     Chromium (the change is not replayed when it is restored);
//   - at most maxQueuedStorageEvents events wait per window; more are
//     dropped (nothing is coalesced), so a page writing in a loop cannot
//     flood the others' queues.

import (
	"sync/atomic"

	"browser/js"
)

// StorageSwapper is an optional Storage extension (profile.Storage):
// changes that return the previous value atomically (the event's
// oldValue). An area implementing it enforces the Web Storage quota
// itself (StorageQuota code units); Swap's error then means
// QuotaExceededError.
type StorageSwapper interface {
	Swap(key, value string) (old string, had bool, err error)
	Take(key string) (old string, had bool)
	ClearAll() bool
}

// StorageChange is one change of a storage area as a StorageEvent
// reports it (null attributes: KeyNull, OldNull, NewNull).
type StorageChange struct {
	Key, OldValue, NewValue   string
	KeyNull, OldNull, NewNull bool
	URL                       string // the changing document's URL
}

// StorageEventHost is an optional Host extension: the storage areas a
// document shares with others. WatchStorage subscribes the window to
// the changes other documents make to its localStorage (session false)
// or sessionStorage area. deliver runs on any goroutine and must not
// block; publish reports a change of this window's to the other
// subscribers (never back to deliver); cancel ends the subscription.
// ok is false when the document has no storage area.
type StorageEventHost interface {
	WatchStorage(session bool, deliver func(StorageChange)) (publish func(StorageChange), cancel func(), ok bool)
}

// maxQueuedStorageEvents bounds the storage events waiting in one
// window's task queue; beyond it new ones are dropped.
const maxQueuedStorageEvents = 1000

// storageEvents is a window's storage event state.
type storageEvents struct {
	queued  atomic.Int32 // events queued on the loop, both areas
	dropped atomic.Int64 // events dropped at the cap (tests)
	watch   [2]storageWatch
}

type storageWatch struct {
	started bool // WatchStorage was asked (loop goroutine)
	publish func(StorageChange)
	cancel  func()
}

// watchStorage subscribes the window to its local or session storage
// area's changes (once; loop goroutine).
func (w *Window) watchStorage(session bool) {
	if w.closed || w.wk != nil {
		return
	}
	sw := &w.storageEv.watch[b2i(session)]
	if sw.started {
		return
	}
	sh, ok := w.host.(StorageEventHost)
	if !ok {
		return
	}
	if o := w.effOrigin(); o.IsOpaque() && !o.IsFile() {
		return
	}
	sw.started = true
	pub, cancel, ok := sh.WatchStorage(session, func(ch StorageChange) { w.queueStorageEvent(session, ch) })
	if ok {
		sw.publish, sw.cancel = pub, cancel
	}
}

// watchStorageListener is called when a "storage" listener or handler
// is added to t: the window then gets the events of both areas.
func (w *Window) watchStorageListener(t any, typ string) {
	if typ != "storage" {
		return
	}
	if tw, ok := t.(*Window); ok { // also when added from a frame's realm
		tw.watchStorage(false)
		tw.watchStorage(true)
	}
}

// publishStorage reports a change made through this window's Storage
// object to the other documents of the area.
func (w *Window) publishStorage(session bool, ch StorageChange) {
	sw := &w.storageEv.watch[b2i(session)]
	if sw.publish == nil {
		return
	}
	if w.doc != nil {
		ch.URL = w.doc.URL
	}
	sw.publish(ch)
}

// queueStorageEvent is the delivery callback (any goroutine).
func (w *Window) queueStorageEvent(session bool, ch StorageChange) {
	if w.frozenNow() {
		return // Chromium fires no storage event in a back/forward cached page
	}
	se := &w.storageEv
	if se.queued.Add(1) > maxQueuedStorageEvents {
		se.queued.Add(-1)
		se.dropped.Add(1)
		return
	}
	w.Post("storage", func() {
		se.queued.Add(-1)
		w.fireStorageEvent(session, ch)
	})
}

// fireStorageEvent fires a StorageEvent at the window (loop goroutine).
func (w *Window) fireStorageEvent(session bool, ch StorageChange) {
	if w.closed {
		return
	}
	area := w.storageObject(session)
	if area == nil {
		return
	}
	d := &EventData{NewURL: ch.URL}
	d.setValue("key", StrOrNull(ch.Key, !ch.KeyNull))
	d.setValue("oldValue", StrOrNull(ch.OldValue, !ch.OldNull))
	d.setValue("newValue", StrOrNull(ch.NewValue, !ch.NewNull))
	d.setValue("storageArea", area.Value())
	w.FireEventData(w, "storage", "StorageEvent", false, false, d)
}

// closeStorage ends the window's storage subscriptions (Close).
func (w *Window) closeStorage() {
	for i := range w.storageEv.watch {
		sw := &w.storageEv.watch[i]
		if sw.cancel != nil {
			sw.cancel()
		}
		sw.publish, sw.cancel = nil, nil
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// isStorageObject reports whether v is a Storage object (of any window).
func isStorageObject(v js.Value) bool {
	o := v.Object()
	if o == nil {
		return false
	}
	_, ok := o.Host().(*storageHost)
	return ok
}
