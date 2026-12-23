package engine

import (
	"fmt"
	"testing"
	"time"

	"browser/platform"
)

// costlyFieldPage puts text fields and an editing host over a large
// radial-gradient background (the netflix.com sign-up hero): typing used
// to repaint the whole viewport in direct mode.
const costlyFieldPage = `<!DOCTYPE html><body style="margin:0;font:16px sans-serif">
<div style="position:absolute;left:-600px;top:0;width:2400px;height:700px;background:radial-gradient(50% 60% at 50% 40%,#e50914,#300 60%,#000),radial-gradient(circle at 20% 80%,rgba(0,80,255,.5),transparent 40%)"></div>
<div style="position:relative;padding:60px">
<input id=f style="width:300px;padding:10px;background:rgba(0,0,0,.4);color:#fff;border:1px solid #888;font:18px sans-serif">
<textarea id=ta style="display:block;margin-top:20px;width:300px;height:60px">line</textarea>
<div id=ce contenteditable style="margin-top:20px;width:300px;color:#fff;padding:4px">editable</div>
</div><div id=far style="position:absolute;left:420px;top:330px;width:20px;height:20px;background:#0f0"></div>
<div style="height:2000px"></div></body>`

// TestOverlayDamage: with a focused text field, direct frames and tiled
// frames (vpcache.go) repaint the field (and what changed), not the
// viewport, and every frame matches a full paint, caret on and off.
func TestOverlayDamage(t *testing.T) {
	s := newServer(t, map[string]string{"/p": costlyFieldPage})
	for _, tiledMode := range []bool{false, true} {
		for _, dpr := range []float64{1, 1.5} {
			t.Run(fmt.Sprint(dpr, tiledMode), func(t *testing.T) {
				tp := newTestPage(t, false, func(c *Config) { c.DPR = dpr })
				forceDirectPaint = !tiledMode
				defer func() { forceDirectPaint = false }()
				tp.load(s.URL + "/p")
				// damage of the last frame: direct (damage.go) or tiled
				// recomposited in place (vpcache.go)
				type dmgSnap struct{ damaged, px int }
				snap := func(p *Page) dmgSnap {
					if !tiledMode {
						return dmgSnap{p.tiles.stats.damaged, p.tiles.stats.regionPixels}
					}
					return dmgSnap{p.tiles.stats.vpRegions + p.tiles.stats.vpSkipped, 0}
				}
				since := func(p *Page, a dmgSnap) (bool, int) {
					b := snap(p)
					if !tiledMode {
						return b.damaged > a.damaged, b.px - a.px
					}
					if b.damaged == a.damaged {
						return false, 0
					}
					return true, p.frameDmg.Dx() * p.frameDmg.Dy()
				}
				// step applies act and paints a frame in one task (the page's
				// own frames cannot interleave)
				stepWith := func(what string, phase int, act func(d *Doc)) (damaged bool, px int) {
					tp.do(func(d *Doc) {
						ds := d.ds
						if act != nil {
							act(d)
						}
						ds.in.winFocused = true
						ds.in.blinkStart = time.Now().Add(-time.Duration(phase) * caretBlink)
						st := snap(ds.p)
						tileStep(t, d, what, tiledMode)
						damaged, px = since(ds.p, st)
					})
					return
				}
				step := func(what string, phase int) (bool, int) { return stepWith(what, phase, nil) }
				key := func(k string, mods platform.Mods) func(d *Doc) {
					return func(d *Doc) {
						d.ds.p.handleInput(platform.KeyEvent{Key: k, Text: k, Mods: mods, Down: true})
						d.ds.p.handleInput(platform.KeyEvent{Key: k, Mods: mods, Down: false})
					}
				}
				step("loaded", 0)
				vp := 0
				tp.do(func(d *Doc) { vp = d.ds.p.devW * d.ds.p.devH })
				for _, id := range []string{"f", "ta", "ce"} {
					x, y := tp.center(id) // (CSS px; input is in device px)
					tp.clickAt(int(float64(x)*dpr), int(float64(y)*dpr))
					tp.waitFor(id+" focus", func(d *Doc) bool {
						f := d.Document().Focused()
						return f != nil && f.ID() == id
					})
					text := func(d *Doc) string {
						n := d.Document().GetElementByID(id)
						if id == "ce" {
							return n.TextContent()
						}
						return n.Value()
					}
					var before string
					tp.do(func(d *Doc) { before = text(d) })
					step(id+" focused", 0)
					step(id+" focused again", 0)
					for i, k := range "abc" {
						dmg, px := stepWith(fmt.Sprintf("%s key %d", id, i), 0, key(string(k), 0))
						tp.do(func(d *Doc) {
							if got := text(d); len(got) != len(before)+i+1 {
								t.Fatalf("%s: text %q after key %d", id, got, i)
							}
						})
						if !dmg || px > vp/4 {
							t.Errorf("%s key %d: damaged %v, %d of %d pixels repainted", id, i, dmg, px, vp)
						}
						// a frame with no change (an animation frame loop)
						// repaints nothing for the caret
						tp.do(func(d *Doc) {
							p := d.ds.p
							before := snap(p)
							p.renderStep()
							if _, px := since(p, before); px != 0 {
								t.Errorf("%s key %d: unchanged frame repainted %d pixels", id, i, px)
							}
						})
						// a change elsewhere (an animation) repaints it, not the
						// field
						far := func(d *Doc) {
							d.Document().GetElementByID("far").SetAttribute("style", fmt.Sprintf("position:absolute;left:420px;top:330px;width:20px;height:20px;background:#%x00", 9-i))
						}
						if dmg, px := stepWith(fmt.Sprintf("%s key %d far change", id, i), 0, far); !dmg || px > 4000 {
							t.Errorf("%s key %d: a 20 px change repainted %d pixels (damaged %v)", id, i, px, dmg)
						}
						if dmg, _ := step(fmt.Sprintf("%s key %d caret off", id, i), 1); !dmg {
							t.Errorf("%s key %d: blink repainted the whole frame", id, i)
						}
					}
					stepWith(id+" selection", 0, func(d *Doc) {
						d.ds.p.handleInput(platform.KeyEvent{Key: "ArrowLeft", Mods: platform.ModShift, Down: true})
					})
					stepWith(id+" collapsed", 0, func(d *Doc) { d.ds.p.handleInput(platform.KeyEvent{Key: "ArrowLeft", Down: true}) })
				}
				// scrolled with a focused field (scrollBlit keeps doc coordinates)
				tp.do(func(d *Doc) { d.ds.scrollTo(0, 40) })
				step("scrolled", 0)
				tp.do(func(d *Doc) { d.ds.scrollTo(0, 0) })
				step("scrolled back", 1)
				// blur: the old overlay is erased
				tp.do(func(d *Doc) { d.ds.focus(nil, false) })
				step("blurred", 0)
			})
		}
	}
}
