package agent

import (
	"context"
	"fmt"
	"math"
	"sync"

	"browser/download"
	"browser/engine"
	"browser/gfx/text"
	"browser/platform"
	"browser/profile"
)

// HeadlessConfig configures the windowless browser of `browser -mcp`.
type HeadlessConfig struct {
	Profile       *profile.Profile // required (in-memory for the isolated default)
	Width, Height int              // viewport CSS px (default 1280x800)
	DPR           float64          // default 1
	Scripting     bool
	UserAgent     string
	// Downloads, if set, receives download responses (nil: downloads
	// show a "cannot display" page).
	Downloads *download.Manager
	// MaxTabs bounds the number of tabs (default 16): pages opening
	// popups in a loop cannot exhaust memory.
	MaxTabs int
}

// Headless is a Host without windows: engine pages rendered in memory.
type Headless struct {
	cfg   HeadlessConfig
	fonts *text.FontDB
	mu    sync.Mutex
	tabs  []*htab
	next  int
	act   string
	quit  bool
}

type htab struct {
	id         string
	page       *engine.Page
	rec        *Recorder
	ua         string
	w, h       int // CSS px
	title, url string
}

// NewHeadless returns a headless browser with one blank tab.
func NewHeadless(cfg HeadlessConfig) *Headless {
	if cfg.Width <= 0 {
		cfg.Width = 1280
	}
	if cfg.Height <= 0 {
		cfg.Height = 800
	}
	if cfg.DPR <= 0 {
		cfg.DPR = 1
	}
	if cfg.MaxTabs <= 0 {
		cfg.MaxTabs = 16
	}
	h := &Headless{cfg: cfg, fonts: text.NewFontDB()}
	t := h.newTab(cfg.UserAgent, cfg.Width, cfg.Height)
	h.mu.Lock()
	h.tabs = append(h.tabs, t)
	h.act = t.id
	h.mu.Unlock()
	return h
}

func (h *Headless) newTab(ua string, w, ht int) *htab {
	h.mu.Lock()
	h.next++
	t := &htab{id: fmt.Sprintf("t%d", h.next), rec: NewRecorder(), ua: ua, w: w, h: ht, url: "about:blank"}
	h.mu.Unlock()
	t.rec.SetDriven(true)
	t.page = h.newPage(t)
	t.rec.Attach(t.page)
	return t
}

func (h *Headless) newPage(t *htab) *engine.Page {
	l := h.cfg.Profile.NewLoader()
	if t.ua != "" {
		l.UserAgent = t.ua
	}
	WrapLoader(l)
	dpr := h.cfg.DPR
	cfg := engine.Config{
		Width: int(math.Round(float64(t.w) * dpr)), Height: int(math.Round(float64(t.h) * dpr)), DPR: dpr,
		Loader: l, Profile: h.cfg.Profile, Fonts: h.fonts, ScriptingEnabled: h.cfg.Scripting, UserAgent: t.ua,
		NoSmoothScroll: true, Tracer: t.rec.Tracer(), Downloads: h.cfg.Downloads,
		OnConsole: func(level, msg string) {}, // the recorder gets them through the agent observer
		OnTitle: func(title string) {
			h.mu.Lock()
			t.title = title
			h.mu.Unlock()
		},
		OnURL: func(u string) {
			h.mu.Lock()
			t.url = u
			h.mu.Unlock()
		},
		OnNewTab: func(r engine.NewTabRequest) { h.popup(r) },
	}
	return engine.NewPage(cfg)
}

// popup opens a tab requested by a page (target=_blank, window.open).
func (h *Headless) popup(r engine.NewTabRequest) {
	h.mu.Lock()
	full := len(h.tabs) >= h.cfg.MaxTabs || h.quit
	h.mu.Unlock()
	if full || r.Sandbox.On {
		return // sandboxed popups are refused here (no Config.Sandbox plumbing for agent tabs)
	}
	t := h.newTab(h.cfg.UserAgent, h.cfg.Width, h.cfg.Height)
	h.mu.Lock()
	h.tabs = append(h.tabs, t)
	h.act = t.id
	h.mu.Unlock()
	t.page.NavigateFrom(r.URL, r.Initiator)
}

// Tabs implements Host.
func (h *Headless) Tabs() []Tab {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]Tab, 0, len(h.tabs))
	for _, t := range h.tabs {
		out = append(out, Tab{ID: t.id, Page: t.page, Rec: t.rec, Title: t.title, URL: t.url, Active: t.id == h.act, AgentOwned: true})
	}
	return out
}

func (h *Headless) find(id string) *htab {
	for _, t := range h.tabs {
		if t.id == id {
			return t
		}
	}
	return nil
}

// NewTab implements Host.
func (h *Headless) NewTab(ctx context.Context, u string) (Tab, error) {
	h.mu.Lock()
	if len(h.tabs) >= h.cfg.MaxTabs {
		h.mu.Unlock()
		return Tab{}, userErr("too many tabs (max %d): close one first", h.cfg.MaxTabs)
	}
	h.mu.Unlock()
	t := h.newTab(h.cfg.UserAgent, h.cfg.Width, h.cfg.Height)
	h.mu.Lock()
	h.tabs = append(h.tabs, t)
	h.act = t.id
	h.mu.Unlock()
	if u != "" && u != "about:blank" {
		t.page.Navigate(u)
	}
	return Tab{ID: t.id, Page: t.page, Rec: t.rec, Title: t.title, URL: u, Active: true, AgentOwned: true}, nil
}

// SelectTab implements Host.
func (h *Headless) SelectTab(id string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.find(id) == nil {
		return userErr("no tab %q", id)
	}
	h.act = id
	return nil
}

// CloseTab implements Host.
func (h *Headless) CloseTab(id string) error {
	h.mu.Lock()
	var t *htab
	for i, x := range h.tabs {
		if x.id == id {
			t = x
			h.tabs = append(h.tabs[:i], h.tabs[i+1:]...)
			break
		}
	}
	if t != nil && h.act == id {
		h.act = ""
		if len(h.tabs) > 0 {
			h.act = h.tabs[len(h.tabs)-1].id
		}
	}
	h.mu.Unlock()
	if t == nil {
		return userErr("no tab %q", id)
	}
	t.rec.Detach()
	go t.page.Close()
	return nil
}

// Profile implements Host.
func (h *Headless) Profile() *profile.Profile { return h.cfg.Profile }

// Downloads implements Host.
func (h *Headless) Downloads() *download.Manager { return h.cfg.Downloads }

// SetViewport implements Host.
func (h *Headless) SetViewport(id string, w, ht int) error {
	h.mu.Lock()
	t := h.find(id)
	if t != nil {
		t.w, t.h = w, ht
	}
	h.mu.Unlock()
	if t == nil {
		return userErr("no tab %q", id)
	}
	var zoom float64
	_ = t.page.Do(context.Background(), func(d *engine.Doc) { zoom = d.AgentInfo().Zoom })
	if zoom <= 0 {
		zoom = h.cfg.DPR
	}
	t.page.SendInput(platform.ResizeEvent{W: int(math.Round(float64(w) * zoom)), H: int(math.Round(float64(ht) * zoom))})
	return nil
}

// SetUserAgent implements Host: the tab gets a new page whose loader
// sends ua, and reloads its URL (page state is lost).
func (h *Headless) SetUserAgent(id, ua string) error {
	h.mu.Lock()
	t := h.find(id)
	h.mu.Unlock()
	if t == nil {
		return userErr("no tab %q", id)
	}
	h.mu.Lock()
	u := t.url
	old := t.page
	t.ua = ua
	h.mu.Unlock()
	t.rec.Detach()
	np := h.newPage(t)
	h.mu.Lock()
	t.page = np
	h.mu.Unlock()
	t.rec.Attach(np)
	t.rec.SetDriven(true)
	go old.Close()
	if u != "" && u != "about:blank" {
		np.Navigate(u)
	}
	return nil
}

// Close closes every tab.
func (h *Headless) Close() {
	h.mu.Lock()
	h.quit = true
	tabs := h.tabs
	h.tabs = nil
	h.mu.Unlock()
	var wg sync.WaitGroup
	for _, t := range tabs {
		t.rec.Detach()
		wg.Add(1)
		go func(p *engine.Page) {
			defer wg.Done()
			p.Close()
		}(t.page)
	}
	wg.Wait()
}
