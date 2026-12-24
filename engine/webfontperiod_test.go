package engine

import (
	"image"
	"sync"
	"testing"
	"time"

	"browser/gfx/text"
	"browser/webapi"
)

// TestWebFontBlockPeriodBusyLoop: the block period counts from the first
// use and ends on time while the event loop has a long backlog of tasks
// (the period end used to be a timer task queued behind them, and the
// load itself started only when the posted task asking for it ran: on a
// busy phone page text stayed invisible for 5-9 s instead of 3 s). The
// fallback must be painted before the backlog drains, and the fetch must
// start right away.
func TestWebFontBlockPeriodBusyLoop(t *testing.T) {
	const long = 300 * time.Millisecond
	shortDisplay(t, 80*time.Millisecond, long)
	s := newFontServer(t)
	s.font("/box.ttf", fontFile(t, "wfbox.ttf"))
	gate := s.gate("/box.ttf")
	defer close(gate)
	s.page("/p", wfHead+`@font-face{font-family:Box;src:url(/box.ttf);font-display:block}</style>
<span id=t style="font-family:Box,Go;font-size:40px;display:none">AAAA</span>`)

	var mu sync.Mutex
	var inkAt time.Time // first presented frame with ink in the text's area
	tp := newTestPage(t, false, func(c *Config) {
		c.OnFrame = func(img *image.RGBA, _ image.Rectangle) {
			n := 0
			for y := 0; y < 60 && y < img.Rect.Dy(); y++ {
				for x := 0; x < 200 && x < img.Rect.Dx(); x++ {
					if c := img.RGBAAt(x, y); c.R < 128 && c.G < 128 && c.B < 128 {
						n++
					}
				}
			}
			mu.Lock()
			if n > 0 && inkAt.IsZero() {
				inkAt = time.Now()
			}
			mu.Unlock()
		}
	})
	tp.load(s.URL + "/p") // the face is not used yet
	var wf *text.WebFace
	const backlog, each = 60, 25 * time.Millisecond
	var shown time.Time
	tp.do(func(d *Doc) {
		df := d.ds.webFonts()
		if len(df.css) != 1 || df.css[0].wf == nil {
			t.Fatalf("faces: %d", len(df.css))
		}
		wf = df.css[0].wf
		// a backlog of busy page tasks (1.5 s), queued before the text
		// needs the font
		for range backlog {
			d.ds.post("dom-manipulation", func() { time.Sleep(each) })
		}
		d.Document().GetElementByID("t").SetAttribute("style", "font-family:Box,Go;font-size:40px")
		shown = time.Now()
	})
	// the rendering step after that task lays the text out: first use
	deadline := shown.Add(backlog * each)
	for wf.Status() == text.WebFaceUnloaded && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	if !wf.Hidden() {
		t.Fatalf("text not hidden at first use (status %v)", wf.Status())
	}
	used := time.Now()
	for wf.Hidden() && time.Now().Before(deadline) {
		time.Sleep(2 * time.Millisecond)
	}
	ended := time.Now()
	if wf.Hidden() || ended.Sub(used) > long+150*time.Millisecond {
		t.Errorf("block period ended after %v (hidden=%v), want ~%v despite the task backlog", ended.Sub(used), wf.Hidden(), long)
	}
	if n := s.count("/box.ttf"); n != 1 {
		t.Errorf("font fetched %d times by the end of the block period, want 1 (fetch started at first use)", n)
	}
	for time.Now().Before(deadline) {
		mu.Lock()
		at := inkAt
		mu.Unlock()
		if !at.IsZero() {
			if d := at.Sub(used); d > long+200*time.Millisecond {
				t.Errorf("fallback painted %v after first use, want ~%v", d, long)
			}
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Errorf("fallback text not painted before the backlog drained")
}

// TestWebFontDuplicateRulePreload: an @font-face rule inserted again (as
// CSS-in-JS libraries do on re-render) makes a new, most recently
// defined face; its URL is already loaded, so its first use renders with
// the font at once instead of hiding the text until a load task runs
// (TikTok: text vanished whenever duplicates were added on a busy page).
func TestWebFontDuplicateRulePreload(t *testing.T) {
	s := newFontServer(t)
	s.font("/box.ttf", fontFile(t, "wfbox.ttf"))
	rule := `@font-face{font-family:Box;src:local("No Such Font"),url(/box.ttf) format("woff2"),url(/box.ttf);font-display:block}`
	s.page("/p", wfHead+rule+`</style>
<span id=t style="font-family:Box,Go;font-size:40px">AAAA</span><br><span id=u style="font-family:Box,Go;font-size:40px;display:none">BB</span>`)
	var mu sync.Mutex
	armed, frames, inkless := false, 0, 0
	tp := newTestPage(t, false, func(c *Config) {
		c.OnFrame = func(img *image.RGBA, _ image.Rectangle) {
			n := 0
			for y := 0; y < 40 && y < img.Rect.Dy(); y++ {
				for x := 0; x < 96 && x < img.Rect.Dx(); x++ {
					if c := img.RGBAAt(x, y); c.R < 128 && c.G < 128 && c.B < 128 {
						n++
					}
				}
			}
			mu.Lock()
			if armed {
				frames++
				if n == 0 {
					inkless++
				}
			}
			mu.Unlock()
		}
	})
	tp.load(s.URL + "/p")
	if w := tp.width("t"); !near(w, 96) {
		t.Fatalf("web font not used: width %v", w)
	}
	mu.Lock()
	armed = true
	mu.Unlock()
	tp.do(func(d *Doc) {
		doc := d.Document()
		st := doc.CreateElement("style")
		st.AppendChild(doc.CreateTextNode(rule))
		doc.Head().AppendChild(st)
		doc.GetElementByID("u").SetAttribute("style", "font-family:Box,Go;font-size:40px")
	})
	tp.waitFor("the duplicate face", func(d *Doc) bool {
		css := d.ds.webFonts().css
		return len(css) == 2 && css[1].Status() == webapi.FontFaceLoaded
	})
	tp.idle()
	tp.do(func(d *Doc) {
		for i, f := range d.ds.webFonts().css {
			if f.Status() != webapi.FontFaceLoaded || f.wf.Status() != text.WebFaceLoaded {
				t.Errorf("face %d: FontFace.status %v, database %v; want loaded", i, f.Status(), f.wf.Status())
			}
		}
	})
	for id, want := range map[string]float64{"t": 96, "u": 48} {
		if w := tp.width(id); !near(w, want) {
			t.Errorf("#%s: width %v, want %v", id, w, want)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if frames == 0 || inkless != 0 {
		t.Errorf("%d of %d frames after the duplicate rule hid the text (want none: its URL is loaded)", inkless, frames)
	}
	if n := s.count("/box.ttf"); n != 1 {
		t.Errorf("font fetched %d times, want 1", n)
	}
}

// TestWebFontLocalOnlyNoBlockPeriod: a face with only local() sources
// has no block period (Chromium resolves local fonts at once): text
// waiting for it is never invisible, even before its load task runs.
func TestWebFontLocalOnlyNoBlockPeriod(t *testing.T) {
	s := newFontServer(t)
	s.page("/p", wfHead+`@font-face{font-family:LocalFallback;src:local("No Such Font"),local("Nor This");font-display:block}</style>
<span id=t style="font-family:LocalFallback,Go;font-size:40px;display:none">AAAA</span>`)
	tp := newTestPage(t, false)
	tp.load(s.URL + "/p")
	tp.do(func(d *Doc) {
		doc := d.Document()
		doc.GetElementByID("t").SetAttribute("style", "font-family:LocalFallback,Go;font-size:40px")
		d.Layout()
		f := d.ds.webFonts().css[0]
		if f.wf.Status() != text.WebFaceLoading || f.wf.Hidden() {
			t.Errorf("local-only face at first use: status %v hidden %v, want loading and visible", f.wf.Status(), f.wf.Hidden())
		}
	})
	tp.idle()
	if ink := tp.inkIn("t"); ink == 0 {
		t.Error("fallback text invisible")
	}
}
