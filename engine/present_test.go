package engine

import (
	"bytes"
	"fmt"
	"image"
	"sync"
	"testing"
	"time"

	"browser/platform"
)

// presentMirror applies the dirty rectangles of the presented frames to a
// copy, as the ui does with its back buffer, and checks after each frame
// that the copy equals the frame: a frame presented by comparing only
// its damage (Page.frameDmg) must not lose a change outside it.
type presentMirror struct {
	mu     sync.Mutex
	img    *image.RGBA
	frames int
	bad    []string
}

func (m *presentMirror) onFrame(f *image.RGBA, dirty image.Rectangle) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.frames++
	if m.img == nil || m.img.Rect != f.Rect {
		if dirty != f.Rect {
			m.bad = append(m.bad, fmt.Sprintf("frame %d: first frame of size %v with dirty %v", m.frames, f.Rect, dirty))
		}
		m.img = image.NewRGBA(f.Rect)
	}
	r := dirty.Intersect(f.Rect)
	for y := r.Min.Y; y < r.Max.Y; y++ {
		o := f.PixOffset(r.Min.X, y)
		copy(m.img.Pix[o:o+4*r.Dx()], f.Pix[o:o+4*r.Dx()])
	}
	m.compare(f, fmt.Sprintf("frame %d (dirty %v)", m.frames, dirty))
}

func (m *presentMirror) compare(f *image.RGBA, what string) {
	if m.img == nil || len(m.bad) > 5 {
		return
	}
	if !bytes.Equal(m.img.Pix, f.Pix) {
		n, at := pixelDiff(m.img, f)
		m.bad = append(m.bad, fmt.Sprintf("%s: %d presented pixels stale, first at %v", what, n, at))
	}
}

// check compares the mirror with the loop's frame buffer (loop
// goroutine) and reports the mismatches seen so far.
func (m *presentMirror) check(t *testing.T, p *Page, what string) {
	t.Helper()
	m.mu.Lock()
	defer m.mu.Unlock()
	if p.frame != nil {
		m.compare(p.frame, what)
	}
	for _, b := range m.bad {
		t.Error(b)
	}
	m.bad = nil
}

// TestPartialPresent: stationary tiled frames, damage-tracked direct
// frames and animation frames present only what they changed, and what
// the ui shows always equals the frame (including compositor frames in
// between).
func TestPartialPresent(t *testing.T) {
	s := newServer(t, map[string]string{"/s": skeletonPage(), "/v": vpPage()})
	for _, direct := range []bool{false, true} {
		for _, pg := range []string{"/s", "/v"} {
			t.Run(fmt.Sprintf("direct=%v%s", direct, pg), func(t *testing.T) {
				m := &presentMirror{}
				// (reset after the page is closed: cleanups run last in, first out)
				forceDirectPaint.Store(direct)
				t.Cleanup(func() { forceDirectPaint.Store(false) })
				tp := newTestPage(t, false, func(c *Config) { c.OnFrame = m.onFrame })
				tp.load(s.URL + pg)
				var st0 compStats
				st0 = compStatsOf(tp)
				for i := 0; i < 20 && !t.Failed(); i++ {
					switch i {
					case 8:
						tp.do(func(d *Doc) { d.ds.scrollTo(0, 120) })
					case 12:
						tp.do(func(d *Doc) {
							if e := d.Document().GetElementByID("p1"); e != nil {
								e.SetAttribute("style", "color:#c00;background:#ffc")
							}
						})
					}
					time.Sleep(25 * time.Millisecond)
					tp.do(func(d *Doc) {
						d.ds.p.renderStep()
						m.check(t, d.ds.p, fmt.Sprintf("step %d", i))
					})
				}
				st := compStatsOf(tp)
				if st.partialPresents-st0.partialPresents < 5 {
					t.Errorf("%d partial presents, want >= 5", st.partialPresents-st0.partialPresents)
				}
			})
		}
	}
}

// TestPartialPresentAfterCompositorFrames: compositor frames presented
// between two loop frames make the next loop frame compare in full.
func TestPartialPresentAfterCompositorFrames(t *testing.T) {
	m := &presentMirror{}
	fl := &frameLog{}
	anim := `<style>@keyframes spin{to{transform:rotate(360deg)}}#sp{width:30px;height:30px;background:#06c;animation:spin 1s linear infinite}</style>`
	tp := newCompPage(t, stripesPage(anim, `<div style="height:60px;overflow:hidden;padding:10px"><div id=sp></div></div>`), fl,
		func(c *Config) {
			c.OnFrame = func(f *image.RGBA, r image.Rectangle) { m.onFrame(f, r); fl.onFrame(f, r) }
		})
	waitBands(t, tp, 0, 1100)
	for i := 0; i < 6; i++ {
		tp.SendInput(platform.WheelEvent{X: probeX, Y: probeY, DY: 100})
		time.Sleep(30 * time.Millisecond)
		tp.do(func(d *Doc) {
			d.ds.p.renderStep()
			m.check(t, d.ds.p, fmt.Sprintf("scroll %d", i))
		})
	}
	tp.idle()
	// at least 6 more loop frames, and on until the compositor has
	// presented frames in between (a loaded machine may run it late)
	deadline := time.Now().Add(testTimeout)
	for i := 0; ; i++ {
		time.Sleep(30 * time.Millisecond)
		tp.do(func(d *Doc) {
			d.ds.p.renderStep()
			m.check(t, d.ds.p, fmt.Sprintf("still %d", i))
		})
		if st := compStatsOf(tp); i >= 5 && (st.frames > 0 && st.partialPresents > 0 || time.Now().After(deadline)) {
			break
		}
	}
	if st := compStatsOf(tp); st.frames == 0 || st.partialPresents == 0 {
		t.Errorf("compositor frames %d, partial presents %d: want both", st.frames, st.partialPresents)
	}
}
