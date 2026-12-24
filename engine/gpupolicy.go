package engine

import (
	"encoding/json"
	"errors"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"browser/profile"
)

// GPU WebGL policy (owner decision 2026-12-24): WebGL runs in software
// everywhere unless the user turns the GPU on. A WebGL context may use
// the sandboxed GPU helper (platform/gpu/client) only when this policy
// says so for its document (webapi.WebGLGPUPolicy, asked once per
// context creation); whether the helper is really available is the
// webapi side's check, and any failure falls back to software.
//
//   - Global setting (about:settings "3D graphics (GPU)", prefs extra
//     section "gpuWebGL", followed by private windows like other
//     settings): GPUModeOff (never), GPUModeAsk (the default: per site)
//     and GPUModeAll (every site). The environment variable BROWSER_GPU
//     overrides it: "0" forces Off, "1" forces All sites (a developer
//     and test switch for the conformance harness; GPUEnvOverride).
//   - Per-site permission "Use GPU for 3D graphics": allow, block ("don't
//     ask again") or unset, per registrable domain (profile.SiteKey) of
//     the top-level document, in the permission prefs (prefs extra
//     section "gpuPermissions" of Profile.PermissionPrefs: a container's
//     own; private profiles keep it in memory, so it lasts only for the
//     private session). Only allow turns the GPU on (in Ask mode).
//   - Frames: the top-level site's permission applies to the frames on
//     the same site (docState.jsSite: about:blank, srcdoc and data:
//     frames take their creator's site); a cross-site frame stays in
//     software, so an embedded third party never gets the GPU (and the
//     GPU's fingerprinting surface) through its embedder's permission.
//     In All mode every document but internal pages may use it.
//   - Internal pages, view-source and the PDF viewer never use it.
//   - Switching: a change of the setting or of a permission rechecks the
//     pages that created a WebGL context (gpuPages) and reloads those
//     whose decision for a document would change (the simplest correct
//     way to move a context between software and GPU). Reloading closes
//     their contexts; the client stops the helper after a grace period
//     when its last context closes, and turning the setting Off also
//     calls GPUHelperShutdown.

// GPUMode is the global GPU WebGL setting.
type GPUMode string

const (
	GPUModeOff GPUMode = "off" // never: software WebGL only
	GPUModeAsk GPUMode = "ask" // per site (the default)
	GPUModeAll GPUMode = "all" // every site
)

const (
	gpuModeKey        = "gpuWebGL"       // Profile.Prefs extra section (a setting)
	gpuPermKey        = "gpuPermissions" // Profile.PermissionPrefs extra section (per-site state)
	maxGPUPermSites   = 400
	maxGPUPageDecided = 64 // documents remembered per page for the switching check
)

// GPUHelperShutdown, if set, stops the GPU helper process now
// (platform/gpu/client.Shutdown, wired by the embedder); called, on its
// own goroutine, when the global setting changes to Off.
var GPUHelperShutdown func()

// GPUHelperAvailable, if set, reports whether the GPU helper can run on
// this machine (platform/gpu/client.Available). The slow-3D hint
// (gpuhint.go) is not offered when it reports false. Nil: assumed
// available.
var GPUHelperAvailable func() bool

// gpuEnv reads BROWSER_GPU (tests replace it).
var gpuEnv = func() string { return os.Getenv("BROWSER_GPU") }

// GPUEnvOverride reports the mode forced by BROWSER_GPU: "0" Off, "1"
// All sites; ok is false when the variable is unset or has another value.
func GPUEnvOverride() (m GPUMode, ok bool) {
	switch strings.TrimSpace(gpuEnv()) {
	case "0":
		return GPUModeOff, true
	case "1":
		return GPUModeAll, true
	}
	return "", false
}

func validGPUMode(m GPUMode) bool { return m == GPUModeOff || m == GPUModeAsk || m == GPUModeAll }

// gpuMem holds the GPU state of pages without a profile (process
// lifetime).
var gpuMem struct {
	mu   sync.Mutex
	mode GPUMode
	perm gpuPermData
}

type gpuModeData struct {
	Mode GPUMode `json:"mode,omitempty"`
}

// GPUModeOf returns the stored global setting of ps (GPUModeAsk unless
// the user chose another), ignoring BROWSER_GPU. ps nil: the in-memory
// setting of pages without a profile.
func GPUModeOf(ps *profile.PrefStore) GPUMode {
	var m GPUMode
	if ps == nil {
		gpuMem.mu.Lock()
		m = gpuMem.mode
		gpuMem.mu.Unlock()
	} else if raw := ps.Extra(gpuModeKey); len(raw) > 0 {
		var d gpuModeData
		if json.Unmarshal(raw, &d) == nil {
			m = d.Mode
		}
	}
	if !validGPUMode(m) {
		return GPUModeAsk
	}
	return m
}

// EffectiveGPUMode is the mode in force for ps: BROWSER_GPU, else the
// stored setting.
func EffectiveGPUMode(ps *profile.PrefStore) GPUMode {
	if m, ok := GPUEnvOverride(); ok {
		return m
	}
	return GPUModeOf(ps)
}

// SetGPUMode stores the global setting. A change reloads the pages
// whose WebGL contexts would switch between software and GPU; Off also
// stops the GPU helper (GPUHelperShutdown).
func SetGPUMode(ps *profile.PrefStore, m GPUMode) error {
	if !validGPUMode(m) {
		return errors.New("engine: invalid GPU mode")
	}
	old := GPUModeOf(ps)
	if ps == nil {
		gpuMem.mu.Lock()
		gpuMem.mode = m
		gpuMem.mu.Unlock()
	} else {
		var raw json.RawMessage
		if m != GPUModeAsk {
			raw, _ = json.Marshal(gpuModeData{Mode: m})
		}
		if err := ps.SetExtra(gpuModeKey, raw); err != nil {
			return err
		}
	}
	if old != m {
		gpuPolicyChanged()
		if m == GPUModeOff {
			if f := GPUHelperShutdown; f != nil {
				go f()
			}
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Per-site permission

type gpuPermData struct {
	Sites map[string]gpuPermRecord `json:"sites,omitempty"`
}

type gpuPermRecord struct {
	Value profile.Toggle `json:"v,omitempty"`  // allow, block ("don't ask again")
	At    int64          `json:"at,omitempty"` // last change (Unix seconds), for eviction
}

// canonGPUSite returns the site key of s (a site key or host as stored;
// "" if invalid).
func canonGPUSite(s string) string {
	if s == "" || len(s) > 1024 {
		return ""
	}
	return profile.NormalizeSite(s)
}

func loadGPUPermLocked(ps *profile.PrefStore) gpuPermData {
	var d gpuPermData
	if ps == nil {
		d = gpuMem.perm
	} else if raw := ps.Extra(gpuPermKey); len(raw) > 0 {
		_ = json.Unmarshal(raw, &d)
	}
	out := gpuPermData{}
	for k, v := range d.Sites {
		v.Value = validToggle(v.Value)
		if v.Value == "" || canonGPUSite(k) != k || len(out.Sites) >= maxGPUPermSites {
			continue
		}
		if out.Sites == nil {
			out.Sites = map[string]gpuPermRecord{}
		}
		out.Sites[k] = v
	}
	return out
}

// gpuPermMu serializes read-modify-write of the per-site stores.
var gpuPermMu sync.Mutex

func readGPUPerm(ps *profile.PrefStore) gpuPermData {
	gpuPermMu.Lock()
	defer gpuPermMu.Unlock()
	if ps == nil {
		gpuMem.mu.Lock()
		defer gpuMem.mu.Unlock()
	}
	return loadGPUPermLocked(ps)
}

// GPUPermission returns the stored "Use GPU for 3D graphics" decision
// of a site (a profile.SiteKey): allow, block or the default (unset).
// ps nil: the in-memory store of pages without a profile.
func GPUPermission(ps *profile.PrefStore, site string) profile.Toggle {
	s := canonGPUSite(site)
	if s == "" {
		return profile.ToggleDefault
	}
	return readGPUPerm(ps).Sites[s].Value
}

// SetGPUPermission stores a site's decision ("" forgets it). A change
// reloads the site's pages whose WebGL contexts would switch.
func SetGPUPermission(ps *profile.PrefStore, site string, v profile.Toggle) error {
	s := canonGPUSite(site)
	if s == "" {
		return errors.New("engine: invalid site")
	}
	v = validToggle(v)
	changed := false
	err := func() error {
		gpuPermMu.Lock()
		defer gpuPermMu.Unlock()
		if ps == nil {
			gpuMem.mu.Lock()
			defer gpuMem.mu.Unlock()
		}
		d := loadGPUPermLocked(ps)
		changed = d.Sites[s].Value != v
		if !changed {
			return nil
		}
		if v == "" {
			delete(d.Sites, s)
		} else {
			if d.Sites == nil {
				d.Sites = map[string]gpuPermRecord{}
			}
			d.Sites[s] = gpuPermRecord{Value: v, At: permNow().Unix()}
		}
		return saveGPUPermLocked(ps, d)
	}()
	if err == nil && changed {
		gpuPolicyChanged()
	}
	return err
}

func saveGPUPermLocked(ps *profile.PrefStore, d gpuPermData) error {
	if len(d.Sites) > maxGPUPermSites { // evict the oldest
		keys := make([]string, 0, len(d.Sites))
		for k := range d.Sites {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if a, b := d.Sites[keys[i]].At, d.Sites[keys[j]].At; a != b {
				return a < b
			}
			return keys[i] < keys[j]
		})
		for _, k := range keys[:len(keys)-maxGPUPermSites] {
			delete(d.Sites, k)
		}
	}
	if ps == nil {
		gpuMem.perm = d
		return nil
	}
	var raw json.RawMessage
	if len(d.Sites) > 0 {
		var err error
		if raw, err = json.Marshal(d); err != nil {
			return err
		}
	}
	return ps.SetExtra(gpuPermKey, raw)
}

// ClearGPUPermissions forgets the decision of site ("" = of every site).
func ClearGPUPermissions(ps *profile.PrefStore, site string) error {
	if site != "" {
		return SetGPUPermission(ps, site, profile.ToggleDefault)
	}
	gpuPermMu.Lock()
	if ps == nil {
		gpuMem.mu.Lock()
	}
	had := len(loadGPUPermLocked(ps).Sites) > 0
	err := saveGPUPermLocked(ps, gpuPermData{})
	if ps == nil {
		gpuMem.mu.Unlock()
	}
	gpuPermMu.Unlock()
	if err == nil && had {
		gpuPolicyChanged()
	}
	return err
}

// GPUSiteSetting is one site's stored GPU permission.
type GPUSiteSetting struct {
	Site  string
	Value profile.Toggle // allow or block ("don't ask again")
}

// GPUPermissionSites lists the sites with a stored decision, sorted.
func GPUPermissionSites(ps *profile.PrefStore) []GPUSiteSetting {
	d := readGPUPerm(ps)
	out := make([]GPUSiteSetting, 0, len(d.Sites))
	for s, r := range d.Sites {
		out = append(out, GPUSiteSetting{Site: s, Value: r.Value})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Site < out[j].Site })
	return out
}

// ---------------------------------------------------------------------------
// Decision for a document

// gpuDecide is the policy: may a document whose site is docSite, in a
// page whose top-level site is topSite, use the GPU under mode with the
// top-level site's permission perm? internal: internal page,
// view-source or PDF viewer.
func gpuDecide(mode GPUMode, perm profile.Toggle, topSite, docSite string, internal bool) bool {
	if internal {
		return false
	}
	switch mode {
	case GPUModeAll:
		return true
	case GPUModeAsk:
		return perm == profile.ToggleAllow && gpuSiteOK(topSite) && docSite == topSite
	}
	return false
}

// gpuSiteOK reports whether s is a site the permission can belong to
// (http(s) registrable domains; not "file:" or "").
func gpuSiteOK(s string) bool { return s != "" && s != "file:" }

// gpuGlobalPrefs is the store of the global setting for p: the
// profile's own prefs (a private profile follows its regular profile's
// settings, profile/privatelink.go), nil without a profile.
func (p *Page) gpuGlobalPrefs() *profile.PrefStore {
	if p.cfg.Profile == nil {
		return nil
	}
	return p.cfg.Profile.Prefs()
}

// gpuAllowed decides for ds (loop goroutine).
func (ds *docState) gpuAllowed() bool {
	if ds == nil || ds.p == nil {
		return false
	}
	internal := ds.ipage != nil || ds.viewSource || ds.pdf != nil
	mode := EffectiveGPUMode(ds.p.gpuGlobalPrefs())
	if internal || mode == GPUModeOff {
		return false
	}
	top := ds.topDoc()
	if top.ipage != nil || top.viewSource || top.pdf != nil {
		internal = true
	}
	perm := profile.ToggleDefault
	if mode == GPUModeAsk && gpuSiteOK(top.jsSite) {
		perm = GPUPermission(ds.p.prefStore(), top.jsSite)
	}
	return gpuDecide(mode, perm, top.jsSite, ds.jsSite, internal)
}

// WebGLUseGPU implements webapi.WebGLGPUPolicy: whether a new WebGL
// context of this document may use the GPU helper. The answer is
// remembered for the switching check (gpuRecheck).
func (h webHost) WebGLUseGPU() bool {
	ds := h.ds
	v := ds.gpuAllowed()
	ds.p.gpuNoteDecision(ds, v)
	return v
}

// pageGPU is a page's GPU WebGL state (loop goroutine unless noted).
type pageGPU struct {
	decided map[*docState]bool // documents that created a WebGL context, and the decision
	tracked bool               // in gpuPages
	// webglTop: the top-level document of the last WebGL context made in
	// the page (any goroutine; Page.UsesWebGL)
	webglTop atomic.Pointer[docState]
	hint     gpuHintState // the slow-3D hint (gpuhint.go)
}

// gpuPages are the pages to recheck when the GPU policy changes: those
// that created a WebGL context.
var gpuPages struct {
	mu sync.Mutex
	m  map[*Page]struct{}
}

// gpuNoteDecision remembers ds's decision (loop goroutine).
func (p *Page) gpuNoteDecision(ds *docState, v bool) {
	g := &p.gpu
	if g.decided == nil {
		g.decided = map[*docState]bool{}
	}
	if len(g.decided) >= maxGPUPageDecided {
		for d := range g.decided {
			if !d.current() {
				delete(g.decided, d)
			}
		}
	}
	if _, ok := g.decided[ds]; ok || len(g.decided) < maxGPUPageDecided {
		g.decided[ds] = v
	}
	g.webglTop.Store(ds.topDoc())
	if !g.tracked {
		g.tracked = true
		gpuPages.mu.Lock()
		if gpuPages.m == nil {
			gpuPages.m = map[*Page]struct{}{}
		}
		gpuPages.m[p] = struct{}{}
		gpuPages.mu.Unlock()
	}
}

// gpuDocGone forgets a destroyed document (doc.go destroy). The
// decision map and the pointer otherwise keep it reachable, with its
// DOM, style and script heap, until 64 later documents of the page
// created a context (or for as long as the page lives): every site
// that probes WebGL stayed in memory after the tab left it.
func (p *Page) gpuDocGone(ds *docState) {
	delete(p.gpu.decided, ds)
	p.gpu.webglTop.CompareAndSwap(ds, nil)
}

// untrackGPUPage forgets p (Close).
func untrackGPUPage(p *Page) {
	gpuPages.mu.Lock()
	delete(gpuPages.m, p)
	gpuPages.mu.Unlock()
}

// gpuPolicyChanged rechecks every page that created a WebGL context.
func gpuPolicyChanged() {
	gpuPages.mu.Lock()
	pages := make([]*Page, 0, len(gpuPages.m))
	for p := range gpuPages.m {
		pages = append(pages, p)
	}
	gpuPages.mu.Unlock()
	for _, p := range pages {
		if !p.post("gpu", p.gpuRecheck) {
			untrackGPUPage(p) // closed
		}
	}
}

// gpuReload reloads the page (tests replace it).
var gpuReload = func(p *Page) { p.reload() }

// gpuRecheck reloads p when a current document's decision changed (loop
// goroutine).
func (p *Page) gpuRecheck() {
	g := &p.gpu
	reload := false
	for ds, v := range g.decided {
		if !ds.current() {
			delete(g.decided, ds)
			continue
		}
		if ds.gpuAllowed() != v {
			reload = true
		}
	}
	if reload {
		clear(g.decided)
		gpuReload(p)
	}
}

// UsesWebGL reports whether the page's current top-level document (or
// one of its frames) created a WebGL context (any goroutine; the
// site-info popup shows the GPU permission then).
func (p *Page) UsesWebGL() bool {
	t := p.gpu.webglTop.Load()
	return t != nil && t == p.running.Load()
}
