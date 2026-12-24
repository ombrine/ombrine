package engine

import (
	"math"

	"browser/platform"
	"browser/webapi"
)

// Screen geometry (screen.width/availWidth, outerWidth/screenX and the
// device-width media features): the UI reports the monitor showing the
// page in device pixels through Config.Screen; pages see it in CSS px,
// divided by the page's device pixel ratio (display scale × zoom, as
// devicePixelRatio), like Firefox and Chromium at page zoom.

// screenCSS converts the UI's current screen geometry to CSS px (page
// loop). ok is false when the UI reports none (headless, tests).
func (p *Page) screenCSS() (webapi.ScreenInfo, bool) {
	if p.cfg.Screen == nil {
		return webapi.ScreenInfo{}, false
	}
	si, ok := p.cfg.Screen()
	if !ok {
		return webapi.ScreenInfo{}, false
	}
	return screenToCSS(si, p.cssDPR()) // viewport.go: without the page scale
}

// screenToCSS converts device-pixel screen geometry to CSS px at dpr.
// Edges are rounded so that adjacent rectangles stay adjacent; the work
// area is clipped to the monitor and defaults to it. ok is false for an
// empty monitor.
func screenToCSS(si platform.ScreenInfo, dpr float64) (webapi.ScreenInfo, bool) {
	if si.Monitor.Empty() || si.Monitor.Dx() > 1<<20 || si.Monitor.Dy() > 1<<20 {
		return webapi.ScreenInfo{}, false
	}
	if !(dpr > 0) || dpr > 64 {
		dpr = 1
	}
	c := func(v int) int { return int(math.Round(float64(v) / dpr)) }
	m := si.Monitor
	work := si.Work.Intersect(m)
	if work.Empty() {
		work = m
	}
	out := webapi.ScreenInfo{
		Width: c(m.Max.X) - c(m.Min.X), Height: c(m.Max.Y) - c(m.Min.Y),
		AvailLeft: c(work.Min.X), AvailTop: c(work.Min.Y),
		AvailWidth: c(work.Max.X) - c(work.Min.X), AvailHeight: c(work.Max.Y) - c(work.Min.Y),
	}
	if f := si.Frame; !f.Empty() && f.Dx() <= 1<<20 && f.Dy() <= 1<<20 {
		out.HasFrame = true
		out.OuterWidth, out.OuterHeight = c(f.Dx()), c(f.Dy())
		out.ScreenX, out.ScreenY = c(f.Min.X), c(f.Min.Y)
	}
	return out, out.Width > 0 && out.Height > 0
}

// ScreenInfo implements webapi.ScreenHost.
func (h *host) ScreenInfo() (webapi.ScreenInfo, bool) { return h.ds.p.screenCSS() }

// ScreenChanged tells the page that the monitor showing it, its size or
// its work area changed (the UI calls it after a platform.ScreenEvent or
// a move to another monitor; window moves alone need no call): media
// queries are re-evaluated and screen fires "change". Goroutine-safe.
func (p *Page) ScreenChanged() {
	p.post("rendering", func() { p.screenChanged() })
}

// screenChanged applies a screen or device pixel ratio change to every
// document of the page (page loop).
func (p *Page) screenChanged() {
	for _, ds := range p.allDocs() {
		if ds.res != nil && ds.printMedia == nil {
			if env := ds.mediaEnv(); env != ds.res.Engine.Media() {
				ds.res.SetMedia(env)
				ds.tree = nil // as viewportChanged: relayout with the new styles
				p.invalidate()
			}
		}
		if sc, ok := ds.win.(interface{ ScreenChanged() }); ok {
			p.safely("screen", func() { sc.ScreenChanged() })
			ds.checkpoint()
		}
	}
}
