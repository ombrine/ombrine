package engine

import (
	"context"
	"fmt"
	"image"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"browser/layout"
)

// TestFilterCacheChargedToPageBudget verifies that layout's filtered layer
// and backdrop caches charge their bytes to the page's image/paint budget
// and release them on TrimMemory and document unload.
func TestFilterCacheChargedToPageBudget(t *testing.T) {
	page := `<!DOCTYPE html><style>
body{margin:0;background:#111}
.b{position:absolute;left:10px;top:10px;width:240px;height:140px;background:linear-gradient(45deg,#c33,#36c);filter:blur(10px) saturate(1.5)}
.h{position:fixed;left:0;top:0;width:300px;height:60px;backdrop-filter:blur(8px);background:rgba(0,0,0,.3)}
</style><div class=b></div><div class=h></div>`
	s := newServer(t, map[string]string{"/f": page})
	tp := newTestPage(t, false, func(c *Config) {})
	tp.load(s.URL + "/f")
	var usedBefore int64
	tp.do(func(d *Doc) {
		usedBefore = d.ds.p.mem.imgBytes.Load()
		if usedBefore <= 0 {
			t.Fatalf("expected filtered/backdrop cache bytes charged to page image budget, got %d", usedBefore)
		}
		freed := layout.TrimPaintCache(d.ds.doc, -1)
		if freed <= 0 {
			t.Fatalf("expected TrimPaintCache to free cached filter bytes, freed %d", freed)
		}
		after := d.ds.p.mem.imgBytes.Load()
		if after >= usedBefore {
			t.Fatalf("page image budget did not drop after TrimPaintCache: before=%d after=%d", usedBefore, after)
		}
	})
}

// TestFilterBudgetConcurrentCloseRace exercises a page with fixed backdrop-filter
// and filtered layers under rapid repaints, scrolls, and close to verify there
// are no data races between the compositor goroutine and document teardown.
func TestFilterBudgetConcurrentCloseRace(t *testing.T) {
	page := `<!DOCTYPE html><style>
body{margin:0;height:2000px;background:linear-gradient(#c33,#36c)}
.f{position:absolute;left:10px;top:80px;width:240px;height:140px;background:#28a;filter:blur(8px) saturate(1.4)}
.h{position:fixed;left:0;top:0;width:300px;height:60px;backdrop-filter:blur(8px);background:rgba(0,0,0,.3)}
</style><div class=f></div><div class=h></div>`
	s := newServer(t, map[string]string{"/r": page})
	for i := 0; i < 3; i++ {
		p := NewPage(Config{Width: 320, Height: 480, DPR: 1, OnFrame: func(*image.RGBA, image.Rectangle) {}})
		p.Navigate(s.URL + "/r")
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		if err := p.WaitIdle(ctx); err != nil {
			cancel()
			p.Close()
			t.Fatal(err)
		}
		_ = p.Do(ctx, func(d *Doc) {
			d.ds.p.renderStep()
		})
		cancel()
		p.Close()
		if got := p.mem.imgBytes.Load(); got != 0 {
			t.Fatalf("iter %d: page image budget leaked after Close: %d", i, got)
		}
	}
}

// TestFilterFixedBackgroundScrollNoStaleCache verifies that scrolling a page
// with a filtered element using background-attachment: fixed never serves a
// stale cached layer from the previous scroll offset.
func TestFilterFixedBackgroundScrollNoStaleCache(t *testing.T) {
	for _, flt := range []string{"saturate(1.5)", "blur(4px)"} {
		t.Run(flt, func(t *testing.T) {
			page := fmt.Sprintf(`<!DOCTYPE html><style>
body{margin:0;height:1200px;background:#fff}
#box{position:absolute;left:20px;top:120px;width:200px;height:120px;
  background-image:linear-gradient(180deg,#ff0000 50%%,#0000ff 50%%);
  background-attachment:fixed;filter:%s}
</style><div id=box></div>`, flt)
			s := newServer(t, map[string]string{"/p": page})
			tp := newTestPage(t, false, func(c *Config) {
				c.Width = 400
				c.Height = 300
			})
			tp.load(s.URL + "/p")
			// Initial paint at scrollY=0.
			if _, err := tp.Snapshot(false); err != nil {
				t.Fatal(err)
			}
			// Scroll to scrollY=100 and render with warm cache.
			tp.do(func(d *Doc) {
				d.ds.scrollTo(0, 100)
			})
			warm, err := tp.Snapshot(false)
			if err != nil {
				t.Fatal(err)
			}
			// Cold repaint after evicting layout's paint cache.
			tp.do(func(d *Doc) {
				layout.TrimPaintCache(d.ds.doc, -1)
				d.ds.p.tiles.reset()
			})
			cold, err := tp.Snapshot(false)
			if err != nil {
				t.Fatal(err)
			}
			if warm.Rect != cold.Rect {
				t.Fatalf("rect mismatch: warm=%v cold=%v", warm.Rect, cold.Rect)
			}
			diffPx, maxDiff := 0, 0
			for i := 0; i < len(warm.Pix); i += 4 {
				bad := false
				for c := 0; c < 4; c++ {
					d := int(warm.Pix[i+c]) - int(cold.Pix[i+c])
					if d < 0 {
						d = -d
					}
					if d > maxDiff {
						maxDiff = d
					}
					if d > 0 {
						bad = true
					}
				}
				if bad {
					diffPx++
				}
			}
			if diffPx > 0 {
				t.Fatalf("warm vs cold scroll frame differed on %d pixels (maxDiff=%d)", diffPx, maxDiff)
			}
		})
	}
}

// TestTrimPaintCachesZeroNeedEvictsLayoutCache verifies that trimPaintCaches(0)
// evicts from layout's paint cache when the page is already over pageImageBudget.
func TestTrimPaintCachesZeroNeedEvictsLayoutCache(t *testing.T) {
	page := `<!DOCTYPE html><style>
body{margin:0;background:#111}
.b{position:absolute;left:10px;top:10px;width:240px;height:140px;background:linear-gradient(45deg,#c33,#36c);filter:blur(10px) saturate(1.5)}
</style><div class=b></div>`
	s := newServer(t, map[string]string{"/z": page})
	tp := newTestPage(t, false, func(c *Config) {})
	tp.load(s.URL + "/z")
	tp.do(func(d *Doc) {
		used := d.ds.p.mem.imgBytes.Load()
		if used <= 0 {
			t.Fatalf("expected cached filter bytes > 0, got %d", used)
		}
		oldBudget := pageImageBudget.Swap(used / 2)
		defer pageImageBudget.Store(oldBudget)
		if !d.ds.p.trimPaintCaches(0) {
			t.Fatalf("trimPaintCaches(0) returned false while over budget (used=%d budget=%d)", used, used/2)
		}
		if after := d.ds.p.mem.imgBytes.Load(); after > used/2 {
			t.Fatalf("trimPaintCaches(0) did not bring usage within budget: after=%d budget=%d", after, used/2)
		}
	})
}

// BenchmarkYouTubeFilterRepaintEngine measures steady-state engine repaints
// of a local YouTube-like mobile page (ambient blur, backdrop-filter header,
// drop-shadowed SVG icons, brightness/contrast cards) while a progress bar
// animates outside the filtered layers.
func BenchmarkYouTubeFilterRepaintEngine(b *testing.B) {
	var sb strings.Builder
	sb.WriteString(`<!DOCTYPE html><style>
body{margin:0;background:#0f0f0f;color:#fff;font:14px sans-serif}
#ambient{position:absolute;left:0;top:0;width:390px;height:260px;overflow:hidden}
#ambient .glow{width:100%;height:100%;background:linear-gradient(135deg,#e43,#36e,#2b8);filter:blur(28px) saturate(1.6) brightness(0.75)}
#player{position:absolute;left:0;top:48px;width:390px;height:220px;background:#111}
#controls{position:absolute;left:10px;top:210px;width:370px;height:44px;display:flex;gap:12px}
.ico{width:36px;height:36px;filter:drop-shadow(0 1px 3px rgba(0,0,0,0.85))}
#hdr{position:fixed;left:0;top:0;width:390px;height:48px;background:rgba(15,15,15,0.65);backdrop-filter:blur(14px) saturate(1.8);z-index:10}
#prog{position:absolute;left:0;top:264px;width:10px;height:4px;background:#f00}
.feed{position:absolute;left:0;top:280px;width:390px}
.card{position:relative;margin:10px 12px;height:110px;border-radius:8px;background:linear-gradient(#262626,#181818);filter:brightness(0.96) contrast(1.04)}
</style>
<div id=ambient><div class=glow></div></div>
<div id=player></div>
<div id=controls>`)
	for i := 0; i < 6; i++ {
		sb.WriteString(`<div class=ico><svg viewBox="0 0 24 24" width="28" height="28"><circle cx="12" cy="12" r="10" fill="#fff"/></svg></div>`)
	}
	sb.WriteString(`</div><div id=prog></div><div id=hdr>YouTube Mobile</div><div class=feed>`)
	for i := 0; i < 5; i++ {
		fmt.Fprintf(&sb, `<div class=card>Video %d</div>`, i)
	}
	sb.WriteString(`</div>`)

	pageHTML := sb.String()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(pageHTML))
	}))
	defer srv.Close()

	p := NewPage(Config{Width: 390, Height: 844, DPR: 2, OnFrame: func(*image.RGBA, image.Rectangle) {}})
	defer p.Close()
	p.Navigate(srv.URL)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := p.WaitIdle(ctx); err != nil {
		b.Fatal(err)
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		w := 10 + (i % 370)
		_ = p.Do(ctx, func(d *Doc) {
			d.Document().GetElementByID("prog").SetAttribute("style", fmt.Sprintf("width:%dpx", w))
			d.ds.p.renderStep()
		})
	}
}
