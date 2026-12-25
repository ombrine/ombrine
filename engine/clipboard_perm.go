package engine

import (
	"encoding/json"
	"sort"
	"sync"

	"browser/profile"
)

// Clipboard read permission (navigator.clipboard.readText/read; webapi
// ClipboardReadPermitter and ClipboardReadRequester), as in Chromium:
//
//   - The permission belongs to the top-level origin. Documents that are
//     not same origin with their top-level document (cross-origin frames:
//     Chromium needs a Permissions-Policy delegation, not supported),
//     opaque origins, insecure contexts, internal pages and documents
//     being unloaded are denied.
//   - Allow and Block are remembered per origin in the profile's prefs
//     ("clipboardPermissions"; in memory for pages without a profile and
//     in private profiles, whose prefs are not written).
//   - With no decision, a read asks the user through
//     Config.OnPermissionRequest (PermissionRequest.ClipboardRead: Block
//     and Allow); a nil hook denies. Asking needs transient activation of
//     the document (a paste button, a key), one prompt per page at a
//     time; three dismissed prompts embargo the origin for 7 days. A
//     document that goes away withdraws its prompt.

const (
	clipPermKey         = "clipboardPermissions"
	maxClipPermOrigins  = 400
	clipboardReadIDBase = 1<<62 + 1<<60 // apart from capture and storage access IDs
)

type clipPermData struct {
	Origins map[string]clipPermRecord `json:"origins,omitempty"`
}

type clipPermRecord struct {
	Read       profile.Toggle `json:"read,omitempty"`
	Dismissals int            `json:"d,omitempty"`
	Until      int64          `json:"until,omitempty"` // embargo end (Unix seconds)
	At         int64          `json:"at,omitempty"`
}

var clipPermStore struct {
	mu  sync.Mutex
	mem clipPermData // pages without a profile
}

func loadClipPermLocked(ps *profile.PrefStore) clipPermData {
	var d clipPermData
	if ps == nil {
		d = clipPermStore.mem
	} else if raw := ps.Extra(clipPermKey); len(raw) > 0 {
		_ = json.Unmarshal(raw, &d)
	}
	out := clipPermData{}
	for k, v := range d.Origins {
		if canonPermOrigin(k) != k || len(out.Origins) >= maxClipPermOrigins {
			continue
		}
		v.Read = validToggle(v.Read)
		v.Dismissals = min(max(v.Dismissals, 0), embargoDismissals)
		if v.Read == "" && v.Dismissals == 0 && v.Until == 0 {
			continue
		}
		if out.Origins == nil {
			out.Origins = map[string]clipPermRecord{}
		}
		out.Origins[k] = v
	}
	return out
}

func updateClipPerm(ps *profile.PrefStore, origin string, fn func(r *clipPermRecord)) {
	if canonPermOrigin(origin) != origin {
		return
	}
	clipPermStore.mu.Lock()
	defer clipPermStore.mu.Unlock()
	d := loadClipPermLocked(ps)
	if d.Origins == nil {
		d.Origins = map[string]clipPermRecord{}
	}
	r := d.Origins[origin]
	fn(&r)
	r.At = permNow().Unix()
	d.Origins[origin] = r
	if len(d.Origins) > maxClipPermOrigins { // evict the oldest
		keys := make([]string, 0, len(d.Origins))
		for k := range d.Origins {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool { return d.Origins[keys[i]].At < d.Origins[keys[j]].At })
		for _, k := range keys[:len(keys)-maxClipPermOrigins] {
			delete(d.Origins, k)
		}
	}
	if ps == nil {
		clipPermStore.mem = d
		return
	}
	if raw, err := json.Marshal(d); err == nil {
		_ = ps.SetExtra(clipPermKey, raw)
	}
}

// ClipboardReadDecision returns the stored clipboard-read decision of a
// top-level origin (allow, block or the default: ask).
func ClipboardReadDecision(ps *profile.PrefStore, topOrigin string) profile.Toggle {
	clipPermStore.mu.Lock()
	defer clipPermStore.mu.Unlock()
	return loadClipPermLocked(ps).Origins[topOrigin].Read
}

// SetClipboardReadDecision stores a decision ("" = ask again; lifts an
// embargo).
func SetClipboardReadDecision(ps *profile.PrefStore, topOrigin string, v profile.Toggle) {
	updateClipPerm(ps, topOrigin, func(r *clipPermRecord) {
		*r = clipPermRecord{Read: validToggle(v)}
	})
}

// clipboardReadOrigin returns the origin the permission of ds belongs
// to, "" if ds may never read.
func (ds *docState) clipboardReadOrigin() string {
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

// clipboardReadState is the permission state for ds.
func (ds *docState) clipboardReadState() string {
	o := ds.clipboardReadOrigin()
	if o == "" {
		return "denied"
	}
	clipPermStore.mu.Lock()
	r := loadClipPermLocked(ds.p.prefStore()).Origins[o]
	clipPermStore.mu.Unlock()
	switch r.Read {
	case profile.ToggleAllow:
		return "granted"
	case profile.ToggleBlock:
		return "denied"
	}
	if r.Until > permNow().Unix() {
		return "denied"
	}
	return "prompt"
}

// ClipboardReadPermission implements webapi.ClipboardReadPermitter.
func (h webHost) ClipboardReadPermission() string { return h.ds.clipboardReadState() }

// clipReadState is a page's pending clipboard-read prompt.
type clipReadState struct {
	pending *clipReadPrompt
	nextID  uint64
}

type clipReadPrompt struct {
	ds     *docState
	origin string
	cancel chan struct{}
	done   []func(bool)
	over   bool
}

func (cp *clipReadPrompt) finish(ok bool) {
	if cp.over {
		return
	}
	cp.over = true
	close(cp.cancel)
	for _, f := range cp.done {
		f(ok)
	}
}

// maxClipReadWaiters bounds the reads waiting on one prompt.
const maxClipReadWaiters = 16

// RequestClipboardRead implements webapi.ClipboardReadRequester: done
// runs on the page loop with the user's answer (true: read now).
func (h webHost) RequestClipboardRead(done func(granted bool)) {
	ds := h.ds
	p := ds.p
	switch ds.clipboardReadState() {
	case "granted":
		done(true)
		return
	case "denied":
		done(false)
		return
	}
	if cp := p.cbr.pending; cp != nil {
		// another read of the same document shares the open prompt
		if cp.ds == ds && len(cp.done) < maxClipReadWaiters {
			cp.done = append(cp.done, done)
			return
		}
		done(false)
		return
	}
	if p.hidden || !ds.hasTransientActivation() || p.cfg.OnPermissionRequest == nil {
		done(false)
		return
	}
	p.cbr.nextID++
	cp := &clipReadPrompt{ds: ds, origin: ds.clipboardReadOrigin(), cancel: make(chan struct{}), done: []func(bool){done}}
	p.cbr.pending = cp
	req := PermissionRequest{
		ID:            clipboardReadIDBase + p.cbr.nextID,
		Origin:        ds.org.Serialize(),
		TopOrigin:     ds.topOrigin(),
		ClipboardRead: true, // Block and Allow, both remembered
		Cancel:        cp.cancel,
	}
	var once sync.Once
	decide := func(d PermissionDecision) {
		once.Do(func() { p.post("permission", func() { p.clipboardReadDecided(cp, d) }) })
	}
	hook := p.cfg.OnPermissionRequest
	p.safely("clipboard read prompt", func() { hook(req, decide) })
}

// clipboardReadDecided applies the user's answer on the page loop.
func (p *Page) clipboardReadDecided(cp *clipReadPrompt, d PermissionDecision) {
	if cp.over {
		return
	}
	if p.cbr.pending == cp {
		p.cbr.pending = nil
	}
	ps := p.prefStore()
	switch {
	case d.Dismissed:
		updateClipPerm(ps, cp.origin, func(r *clipPermRecord) {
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
		SetClipboardReadDecision(ps, cp.origin, profile.ToggleAllow)
	default:
		SetClipboardReadDecision(ps, cp.origin, profile.ToggleBlock)
	}
	cp.finish(d.Allow && !d.Dismissed && !cp.ds.unloaded && cp.ds.current())
}

// clipboardReadDocGone withdraws ds's prompt (doc.go destroy).
func (p *Page) clipboardReadDocGone(ds *docState) {
	if cp := p.cbr.pending; cp != nil && cp.ds == ds {
		p.cbr.pending = nil
		cp.over = true
		close(cp.cancel)
	}
}
