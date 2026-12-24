package engine

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"os"
	"path/filepath"
	"testing"
	"time"

	"browser/imagecodec"
)

// Animations decoded on demand (animdec.go): memory held, frames shown,
// release when away from the viewport, hidden or finished.

// indexedGIF encodes a w×h GIF of n frames; frame i is a solid color that
// tells i (indexedGIFFrame), over a transparent corner so that frames are
// composed and not just replaced.
func indexedGIF(t testing.TB, w, h, n, delay10ms, loop int) []byte {
	t.Helper()
	g := &gif.GIF{LoopCount: loop}
	for i := 0; i < n; i++ {
		pal := color.Palette{color.RGBA{}, indexedGIFColor(i)}
		f := image.NewPaletted(image.Rect(0, 0, w, h), pal)
		for j := range f.Pix {
			f.Pix[j] = 1
		}
		if i > 0 {
			f.Pix[0] = 0 // transparent: the first frame shows through
		}
		g.Image = append(g.Image, f)
		g.Delay = append(g.Delay, delay10ms)
	}
	var b bytes.Buffer
	if err := gif.EncodeAll(&b, g); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func indexedGIFColor(i int) color.RGBA {
	return color.RGBA{uint8(40 + i%200), uint8(10 + (i/200)*50), 200, 255}
}

// indexedGIFFrame returns the frame index a pixel of indexedGIF shows.
func indexedGIFFrame(c color.RGBA) int {
	return int(c.R) - 40 + (int(c.G)-10)/50*200
}

// animOf returns the only animation of the document (nil if none).
func animOf(d *Doc) (*imgEntry, *animState) {
	for _, e := range d.ds.images {
		if e.anim != nil {
			return e, e.anim
		}
	}
	return nil, nil
}

func setAnimKeep(t *testing.T, n int64) {
	old := animKeepBytes.Load()
	animKeepBytes.Store(n)
	t.Cleanup(func() { animKeepBytes.Store(old) })
}

func setAnimIdle(t *testing.T, d time.Duration) {
	old := animIdle.Load()
	animIdle.Store(int64(d))
	t.Cleanup(func() { animIdle.Store(old) })
}

// TestAnimOnDemandMemory: a 100-frame animation is charged its display
// buffer and its decoder's canvas, not its frames; the frames show in
// order and are the right ones.
func TestAnimOnDemandMemory(t *testing.T) {
	const w, h, n = 96, 64, 100
	size := int64(w * h * 4)
	if int64(n)*size <= animKeepBytes.Load() {
		t.Fatalf("test animation too small: %d bytes of frames", int64(n)*size)
	}
	s := animServer(t, map[string][]byte{"/a.gif": indexedGIF(t, w, h, n, 2, 0)},
		`<body style="margin:0"><img id=a src="/a.gif"></body>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/")
	tp.waitFor("animation", func(d *Doc) bool { return len(d.ds.anims) == 1 })
	seen := map[int]bool{}
	var last, backwards int
	check := func(d *Doc) {
		_, a := animOf(d)
		if a == nil || a.dec == nil || a.frames != nil {
			t.Fatalf("animation not decoded on demand: %+v", a)
		}
		if a.n != n {
			t.Fatalf("%d frames, want %d", a.n, n)
		}
		// regression guard: two frames, whatever the frame count
		pg, _, _ := d.ds.p.imageBudgetStats()
		if pg > 2*size {
			t.Fatalf("image budget charged %d bytes, want at most 2 frames (%d)", pg, 2*size)
		}
		// the display buffer holds the frame recorded as shown
		c := a.buf.RGBAAt(w/2, h/2)
		if got := indexedGIFFrame(c); got != a.shown {
			t.Fatalf("display buffer shows frame %d (%v), shown = %d, cur = %d", got, c, a.shown, a.cur)
		}
		if a.shown > 0 && a.buf.RGBAAt(0, 0) != indexedGIFColor(0) {
			t.Fatalf("frame %d not composed over the first: corner %v", a.shown, a.buf.RGBAAt(0, 0))
		}
		if a.shown < last && a.plays == 0 {
			backwards++
		}
		last = a.shown
		seen[a.shown] = true
	}
	deadline := time.Now().Add(testTimeout)
	for done := false; !done; {
		if time.Now().After(deadline) {
			t.Fatalf("timeout: frames seen %d", len(seen))
		}
		tp.do(func(d *Doc) {
			check(d)
			_, a := animOf(d)
			done = a.plays >= 2
		})
		time.Sleep(3 * time.Millisecond)
	}
	if backwards > 0 {
		t.Errorf("frames went backwards %d times in the first iteration", backwards)
	}
	// (how many of the frames a sample catches depends on the machine:
	// TestAnimOnDemandMatchesFrames checks every frame)
	if len(seen) < 10 {
		t.Errorf("only %d of %d frames seen", len(seen), n)
	}
	// what is painted is the display buffer
	img, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	if got := indexedGIFFrame(img.RGBAAt(w/2, h/2)); got < 0 || got >= n {
		t.Errorf("painted pixel %v is no frame", img.RGBAAt(w/2, h/2))
	}
}

// TestAnimSmallKeepsFrames: a small animation keeps its frames (no
// decoder), up to the document's allowance.
func TestAnimSmallKeepsFrames(t *testing.T) {
	s := animServer(t, map[string][]byte{"/a.gif": indexedGIF(t, 20, 20, 5, 2, 0)},
		`<body style="margin:0"><img id=a src="/a.gif"></body>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/")
	tp.waitFor("animation", func(d *Doc) bool { return len(d.ds.anims) == 1 })
	tp.do(func(d *Doc) {
		_, a := animOf(d)
		if a.dec != nil || len(a.frames) != 5 || a.n != 5 {
			t.Errorf("small animation: dec %v, %d frames, n %d", a.dec != nil, len(a.frames), a.n)
		}
		if pg, _, _ := d.ds.p.imageBudgetStats(); pg != 6*20*20*4 {
			t.Errorf("charged %d bytes, want %d", pg, 6*20*20*4)
		}
		if got := d.ds.mem.animKept.Load(); got != 5*20*20*4 {
			t.Errorf("animKept %d", got)
		}
	})
}

// TestAnimOnDemandMatchesFrames: the frames an on-demand animation shows
// are the frames of the all-at-once decoder, for animated files of every
// format (disposal and blend modes included), one frame after the other
// over more than one iteration. The test moves the timeline itself (the
// image arrives in a hidden page, whose animations do not advance, and
// its delays are made long before the page shows), so every frame is
// checked and none depends on how fast the machine is.
func TestAnimOnDemandMatchesFrames(t *testing.T) {
	setAnimKeep(t, 0)
	for _, name := range []string{
		"gif/pil_disp0.gif", "gif/pil_disp1.gif", "gif/pil_disp2.gif", "gif/pil_disp3.gif",
		"png/apng/anim_dispose_prev.png", "png/apng/anim_blend_over.png", "png/apng/anim_mixed.png",
		"webp/anim_blend_dispose.webp", "webp/anim_lossy.webp", "webp/anim_subframes.webp",
	} {
		t.Run(filepath.Base(name), func(t *testing.T) {
			b, err := os.ReadFile(filepath.Join("..", "imagecodec", "testdata", name))
			if err != nil {
				t.Skip(err)
			}
			want, _, err := imagecodec.DecodeAllBytes(b, imagecodec.Options{})
			if err != nil || len(want.Frames) < 2 {
				t.Fatalf("reference decode: %v", err)
			}
			n := len(want.Frames)
			s := animServer(t, map[string][]byte{"/a": b}, `<body style="margin:0"><img id=a src="/a"></body>`)
			tp := newTestPage(t, false)
			tp.SetVisible(false)
			tp.waitFor("hidden", func(*Doc) bool { return tp.hidden })
			tp.load(s.URL + "/")
			tp.waitFor("animation", func(d *Doc) bool { _, a := animOf(d); return a != nil && len(d.ds.anims) == 1 })
			// the first frame, and the animation as the eager decoder
			// describes it
			tp.do(func(d *Doc) {
				_, a := animOf(d)
				if a.n != n || a.frames != nil || a.dec == nil {
					t.Fatalf("animation: %d frames (want %d), kept %v, decoder %v", a.n, n, a.frames != nil, a.dec != nil)
				}
				if a.loops != want.LoopCount {
					t.Fatalf("loops %d, want %d", a.loops, want.LoopCount)
				}
				for i, dl := range a.delays {
					if dl != frameDelay(want.Delays[i]) {
						t.Fatalf("delay %d: %v, want %v", i, dl, frameDelay(want.Delays[i]))
					}
				}
				if a.cur != 0 || a.shown != 0 || !bytes.Equal(a.buf.Pix, want.Frames[0].Pix) {
					t.Fatalf("hidden page: cur %d, shown %d, first frame in the buffer: %v", a.cur, a.shown, bytes.Equal(a.buf.Pix, want.Frames[0].Pix))
				}
				if a.dec.charged != 0 {
					t.Errorf("hidden page: decoder canvas charged %d", a.dec.charged)
				}
				for i := range a.delays {
					a.delays[i] = time.Hour // the test makes each frame due
				}
			})
			tp.SetVisible(true)
			tp.waitFor("visible", func(*Doc) bool { return !tp.hidden })
			// the frames in order: two iterations of a looping animation,
			// the one iteration of one that plays once
			steps := 2*n + 1
			if want.LoopCount != 0 {
				steps = n*max(want.LoopCount, 1) - 1
			}
			at := 0
			for k := 0; k < steps; k++ {
				at = (at + 1) % n
				tp.do(func(d *Doc) {
					_, a := animOf(d)
					if a.done {
						t.Fatalf("step %d: animation done at frame %d", k, a.cur)
					}
					a.next = time.Now()
				})
				frame := at
				tp.waitFor("frame shown", func(d *Doc) bool {
					_, a := animOf(d)
					return a.cur == frame && a.shown == frame
				})
				tp.do(func(d *Doc) {
					_, a := animOf(d)
					if !bytes.Equal(a.buf.Pix, want.Frames[frame].Pix) {
						t.Fatalf("step %d: the display buffer is not frame %d", k, frame)
					}
				})
			}
			if want.LoopCount != 0 {
				// the last frame is the end
				tp.do(func(d *Doc) { _, a := animOf(d); a.next = time.Now() })
				tp.waitFor("done", func(d *Doc) bool { _, a := animOf(d); return a.done && a.cur == a.shown })
				tp.do(func(d *Doc) {
					_, a := animOf(d)
					if a.cur != n-1 || !bytes.Equal(a.buf.Pix, want.Frames[n-1].Pix) {
						t.Errorf("finished on frame %d, want the last (%d), buffer ok: %v", a.cur, n-1, bytes.Equal(a.buf.Pix, want.Frames[n-1].Pix))
					}
				})
			}
		})
	}
}

// TestAnimOnDemandPlaysOnce: a finite animation ends on its last frame
// and gives its decoder back.
func TestAnimOnDemandPlaysOnce(t *testing.T) {
	setAnimKeep(t, 0)
	const n = 6
	s := animServer(t, map[string][]byte{"/a.gif": indexedGIF(t, 30, 30, n, 2, -1)},
		`<body style="margin:0"><img id=a src="/a.gif"></body>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/")
	tp.waitFor("animation finished and shown", func(d *Doc) bool {
		_, a := animOf(d)
		return a != nil && a.done && a.cur == a.shown && len(d.ds.anims) == 0
	})
	tp.do(func(d *Doc) {
		e, a := animOf(d)
		if a.cur != n-1 || indexedGIFFrame(a.buf.RGBAAt(15, 15)) != n-1 {
			t.Errorf("last frame: cur %d, buffer shows %d", a.cur, indexedGIFFrame(a.buf.RGBAAt(15, 15)))
		}
		if a.dec != nil {
			t.Errorf("finished animation keeps its decoder")
		}
		if pg, _, _ := d.ds.p.imageBudgetStats(); pg != 30*30*4 || e.cost != 30*30*4 {
			t.Errorf("finished animation charged %d bytes (entry %d), want one frame (%d)", pg, e.cost, 30*30*4)
		}
	})
	img, err := tp.Snapshot(false)
	if err != nil {
		t.Fatal(err)
	}
	if got := indexedGIFFrame(img.RGBAAt(15, 15)); got != n-1 {
		t.Errorf("painted frame %d, want %d", got, n-1)
	}
}

// TestAnimOnDemandOffscreen: an animation far from the viewport gives its
// decoder's canvas back and costs no decoding while its timeline goes on;
// scrolled into view it shows the frame of the timeline again.
func TestAnimOnDemandOffscreen(t *testing.T) {
	setAnimKeep(t, 0)
	setAnimIdle(t, 30*time.Millisecond)
	const w, h, n = 40, 40, 50
	size := int64(w * h * 4)
	s := animServer(t, map[string][]byte{"/a.gif": indexedGIF(t, w, h, n, 2, 0)},
		`<body style="margin:0"><div style="height:6000px"></div><img id=a src="/a.gif" style="display:block"><div style="height:2000px"></div></body>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/")
	tp.waitFor("canvas given back", func(d *Doc) bool {
		_, a := animOf(d)
		pg, _, _ := d.ds.p.imageBudgetStats()
		return a != nil && a.dec != nil && a.dec.charged == 0 && pg == size
	})
	// the timeline runs, nothing is decoded
	var plays0, shown0 int
	tp.do(func(d *Doc) {
		_, a := animOf(d)
		plays0, shown0 = a.plays*n+a.cur, a.shown
	})
	time.Sleep(300 * time.Millisecond)
	tp.do(func(d *Doc) {
		_, a := animOf(d)
		if a.plays*n+a.cur <= plays0 {
			t.Errorf("timeline stopped off screen: %d -> %d", plays0, a.plays*n+a.cur)
		}
		if a.shown != shown0 || a.dec.charged != 0 {
			t.Errorf("decoded off screen: shown %d -> %d, charged %d", shown0, a.shown, a.dec.charged)
		}
		a.dec.mu.Lock()
		if a.dec.busy || a.dec.canvas != nil {
			t.Errorf("decoder at work off screen")
		}
		a.dec.mu.Unlock()
	})
	// into view: frames show again, in step with the timeline
	tp.do(func(d *Doc) { d.ds.scrollTo(0, 5800) })
	tp.waitFor("frames after scrolling", func(d *Doc) bool {
		_, a := animOf(d)
		return a.dec.charged == size && a.shown == a.cur && a.shown != shown0 && indexedGIFFrame(a.buf.RGBAAt(w/2, h/2)) == a.shown
	})
	// the frames keep coming, and the buffer always holds the one
	// recorded as shown
	distinct := map[int]bool{}
	deadline := time.Now().Add(testTimeout)
	for len(distinct) < 10 {
		if time.Now().After(deadline) {
			t.Fatalf("frames shown after scrolling: %v", distinct)
		}
		tp.do(func(d *Doc) {
			_, a := animOf(d)
			distinct[a.shown] = true
			if got := indexedGIFFrame(a.buf.RGBAAt(w/2, h/2)); got != a.shown {
				t.Fatalf("buffer shows %d, shown %d", got, a.shown)
			}
			if pg, _, _ := d.ds.p.imageBudgetStats(); pg > 2*size {
				t.Fatalf("charged %d bytes", pg)
			}
		})
		time.Sleep(5 * time.Millisecond)
	}
	// and away again
	tp.do(func(d *Doc) { d.ds.scrollTo(0, 0) })
	tp.waitFor("canvas given back again", func(d *Doc) bool {
		_, a := animOf(d)
		pg, _, _ := d.ds.p.imageBudgetStats()
		return a.dec.charged == 0 && pg == size
	})
}

// TestAnimOnDemandScriptUse: an animation away from the viewport that
// script draws (canvas drawImage) plays on, as one whose frames are all
// kept does: its display buffer follows the timeline at every paint. It
// goes idle again when script stops reading it.
func TestAnimOnDemandScriptUse(t *testing.T) {
	setAnimKeep(t, 0)
	setAnimIdle(t, 60*time.Millisecond)
	const w, h, n = 40, 40, 50
	size := int64(w * h * 4)
	s := animServer(t, map[string][]byte{"/a.gif": indexedGIF(t, w, h, n, 2, 0)},
		`<body style="margin:0"><div style="height:6000px"></div><img id=a src="/a.gif" style="display:block"></body>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/")
	idle := func(d *Doc) bool {
		_, a := animOf(d)
		pg, _, _ := d.ds.p.imageBudgetStats()
		return a != nil && a.dec != nil && a.dec.charged == 0 && pg == size
	}
	tp.waitFor("canvas given back", idle)
	seen := map[int]bool{}
	deadline := time.Now().Add(testTimeout)
	for len(seen) < 10 {
		if time.Now().After(deadline) || t.Failed() {
			t.Fatalf("frames read by script: %d", len(seen))
		}
		tp.do(func(d *Doc) {
			m, _ := d.ds.imageFor(d.Document().GetElementByID("a")).(*image.RGBA)
			_, a := animOf(d)
			if m == nil || a == nil {
				t.Error("no image for script")
				return
			}
			if got := indexedGIFFrame(m.RGBAAt(w/2, h/2)); got != a.shown {
				t.Errorf("script read frame %d, shown is %d", got, a.shown)
			}
			seen[a.shown] = true
			d.ds.p.dirty = true // (a page that draws paints)
		})
		time.Sleep(5 * time.Millisecond)
	}
	tp.waitFor("idle again", idle)
}

// TestAnimOnDemandHidden: a hidden page keeps one frame per animation;
// shown again, the animation goes on with the right frames.
func TestAnimOnDemandHidden(t *testing.T) {
	setAnimKeep(t, 0)
	const w, h, n = 40, 40, 30
	size := int64(w * h * 4)
	s := animServer(t, map[string][]byte{"/a.gif": indexedGIF(t, w, h, n, 2, 0)},
		`<body style="margin:0"><img id=a src="/a.gif"></body>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/")
	tp.waitFor("playing", func(d *Doc) bool { _, a := animOf(d); return a != nil && a.plays >= 1 })
	tp.SetVisible(false)
	tp.waitFor("one frame while hidden", func(d *Doc) bool {
		_, a := animOf(d)
		pg, _, _ := d.ds.p.imageBudgetStats()
		return d.ds.p.hidden && a.dec.charged == 0 && pg == size
	})
	var cur int
	tp.do(func(d *Doc) { _, a := animOf(d); cur = a.plays*n + a.cur })
	time.Sleep(150 * time.Millisecond)
	tp.do(func(d *Doc) {
		_, a := animOf(d)
		if a.plays*n+a.cur != cur || a.dec.charged != 0 {
			t.Errorf("hidden animation advanced or decoded: %d -> %d, charged %d", cur, a.plays*n+a.cur, a.dec.charged)
		}
	})
	tp.SetVisible(true)
	tp.waitFor("playing again", func(d *Doc) bool {
		_, a := animOf(d)
		return a.plays*n+a.cur > cur+n && a.shown == a.cur && indexedGIFFrame(a.buf.RGBAAt(w/2, h/2)) == a.shown
	})
}

// TestAnimOnDemandNoRoom: without room for the decoder's canvas the
// animation stays on the frame it shows (and the budget holds); it goes
// on when there is room again.
func TestAnimOnDemandNoRoom(t *testing.T) {
	setAnimKeep(t, 0)
	const w, h, n = 40, 40, 30
	size := int64(w * h * 4)
	s := animServer(t, map[string][]byte{"/a.gif": indexedGIF(t, w, h, n, 2, 0)},
		`<body style="margin:0"><img id=a src="/a.gif"></body>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/")
	tp.waitFor("playing", func(d *Doc) bool { _, a := animOf(d); return a != nil && a.plays >= 1 })
	old := pageImageBudget.Load()
	defer pageImageBudget.Store(old)
	tp.SetVisible(false)
	tp.waitFor("hidden", func(d *Doc) bool { _, a := animOf(d); return d.ds.p.hidden && a.dec.charged == 0 })
	pageImageBudget.Store(size + 100) // room for the display buffer only
	tp.SetVisible(true)
	var shown int
	tp.do(func(d *Doc) { _, a := animOf(d); shown = a.shown })
	time.Sleep(200 * time.Millisecond)
	tp.do(func(d *Doc) {
		_, a := animOf(d)
		pg, _, _ := d.ds.p.imageBudgetStats()
		if pg > size+100 {
			t.Errorf("budget exceeded: %d", pg)
		}
		if a.shown != shown || a.dec.charged != 0 {
			t.Errorf("decoded without room: shown %d -> %d, charged %d", shown, a.shown, a.dec.charged)
		}
	})
	pageImageBudget.Store(old)
	tp.waitFor("playing with room", func(d *Doc) bool {
		_, a := animOf(d)
		return a.shown != shown && a.shown == a.cur && indexedGIFFrame(a.buf.RGBAAt(w/2, h/2)) == a.shown
	})
}

// TestAnimOnDemandNavigate: a document left behind (back/forward cache or
// destroyed) keeps no decoder canvas; coming back, its animations go on.
func TestAnimOnDemandNavigate(t *testing.T) {
	setAnimKeep(t, 0)
	const w, h, n = 64, 64, 40
	size := int64(w * h * 4)
	s := animServer(t, map[string][]byte{"/a.gif": indexedGIF(t, w, h, n, 2, 0)},
		`<body style="margin:0"><img id=a src="/a.gif"><img src="/a.gif?2"></body>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/")
	tp.waitFor("playing", func(d *Doc) bool {
		_, a := animOf(d)
		return len(d.ds.anims) == 2 && a.plays >= 1
	})
	tp.load("about:blank")
	deadline := time.Now().Add(testTimeout)
	for {
		// nothing (destroyed), or the two display buffers (cached)
		pg, _, _ := tp.imageBudgetStats()
		if pg == 0 || pg == 2*size {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("bytes charged after leaving the document: %d (one frame is %d)", pg, size)
		}
		time.Sleep(10 * time.Millisecond)
	}
	tp.Back()
	tp.waitFor("playing after coming back", func(d *Doc) bool {
		_, a := animOf(d)
		return a != nil && len(d.ds.anims) == 2 && a.shown == a.cur && a.dec != nil && a.dec.charged == size &&
			indexedGIFFrame(a.buf.RGBAAt(w/2, h/2)) == a.shown
	})
	var at int
	tp.do(func(d *Doc) { _, a := animOf(d); at = a.plays*n + a.cur })
	tp.waitFor("frames go on", func(d *Doc) bool {
		_, a := animOf(d)
		return a.plays*n+a.cur > at+5 && indexedGIFFrame(a.buf.RGBAAt(w/2, h/2)) == a.shown
	})
}
