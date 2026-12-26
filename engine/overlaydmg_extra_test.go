package engine

import (
	"fmt"
	"testing"
	"time"

	"browser/platform"
)

const costlyPopupAndSpellPage = `<!DOCTYPE html><body style="margin:0;font:16px sans-serif">
<div style="position:absolute;left:-600px;top:0;width:2400px;height:700px;background:radial-gradient(50% 60% at 50% 40%,#e50914,#300 60%,#000),radial-gradient(circle at 20% 80%,rgba(0,80,255,.5),transparent 40%)"></div>
<div style="position:relative;padding:60px">
<div id=ce contenteditable spellcheck="true" style="width:300px;color:#fff;padding:4px">teh wrold ok</div>
<select id=sel style="display:block;margin-top:20px;width:200px">
  <option>Alpha</option>
  <option>Beta</option>
  <option>Gamma</option>
  <option>Delta</option>
</select>
</div>
<div id=far style="position:absolute;left:420px;top:330px;width:20px;height:20px;background:#0f0"></div>
<div style="height:2000px"></div></body>`

// TestOverlayDamageCESpellingAndPopup checks that contenteditable spelling
// markers and open select popups stay damage-tracked (do not fall back to
// repainting the whole viewport) and match a full paint pixel-for-pixel in
// both direct and tiled modes.
func TestOverlayDamageCESpellingAndPopup(t *testing.T) {
	s := newServer(t, map[string]string{"/p": costlyPopupAndSpellPage})
	for _, tiledMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("tiled=%v", tiledMode), func(t *testing.T) {
			sp := newFakeSpell()
			tp := newTestPage(t, false, func(c *Config) { c.Spell = sp })
			forceDirectPaint.Store(!tiledMode)
			defer forceDirectPaint.Store(false)
			tp.load(s.URL + "/p")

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
			vp := 0
			tp.do(func(d *Doc) { vp = d.ds.p.devW * d.ds.p.devH })
			stepWith("loaded", 0, nil)

			// 1) contenteditable with active spelling markers
			x, y := tp.center("ce")
			tp.clickAt(x, y)
			tp.waitFor("ce spelling", func(d *Doc) bool {
				ce := d.Document().GetElementByID("ce")
				f := d.ds.spell.fields[ce]
				return f != nil && f.ce && len(f.ranges) > 0
			})
			stepWith("ce spell baseline", 0, nil)
			if dmg, px := stepWith("ce spell blink", 1, nil); !dmg || px > vp/4 {
				t.Errorf("ce spell blink: damaged=%v px=%d of %d", dmg, px, vp)
			}
			if dmg, px := stepWith("ce spell far change", 1, func(d *Doc) {
				d.Document().GetElementByID("far").SetAttribute("style", "position:absolute;left:420px;top:330px;width:20px;height:20px;background:#f00")
			}); !dmg || px > 4000 {
				t.Errorf("ce spell far change: damaged=%v px=%d", dmg, px)
			}

			// 2) open <select> popup
			tp.do(func(d *Doc) {
				sel := d.Document().GetElementByID("sel")
				d.ds.focus(sel, true)
				d.ds.openSelectPopup(sel)
				if d.ds.in.popup == nil {
					t.Fatal("popup did not open")
				}
			})
			stepWith("popup open baseline", 0, nil)
			if dmg, px := stepWith("popup arrow down", 0, func(d *Doc) {
				d.ds.p.handleInput(platform.KeyEvent{Key: "ArrowDown", Down: true})
			}); !dmg || px > vp/4 {
				t.Errorf("popup arrow down: damaged=%v px=%d of %d", dmg, px, vp)
			}
			if dmg, px := stepWith("popup far change", 0, func(d *Doc) {
				d.Document().GetElementByID("far").SetAttribute("style", "position:absolute;left:420px;top:330px;width:20px;height:20px;background:#00f")
			}); !dmg || px > 4000 {
				t.Errorf("popup far change: damaged=%v px=%d", dmg, px)
			}
			// closing the popup erases it cleanly (pixel-equal with full paint)
			if dmg, px := stepWith("popup close", 0, func(d *Doc) {
				d.ds.p.handleInput(platform.KeyEvent{Key: "Escape", Down: true})
			}); !dmg || px > vp/4 {
				t.Errorf("popup close: damaged=%v px=%d of %d", dmg, px, vp)
			}
		})
	}
}
