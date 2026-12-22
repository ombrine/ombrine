package layout

import (
	"math"
	"math/rand"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"browser/css"
	"browser/gfx/text"
	"browser/html"
	"browser/resource"
	"browser/style"
)

// layoutWithFlip lays out src with an interrupt hook that turns true after
// delay. It returns the tree, how long Layout took, and the time from the
// flip to Layout returning (negative when Layout finished first).
func layoutWithFlip(t *testing.T, src string, delay time.Duration) (*Tree, time.Duration, time.Duration) {
	t.Helper()
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	var flag atomic.Bool
	var flipAt atomic.Int64
	doc.InterruptHook = flag.Load
	timer := time.AfterFunc(delay, func() {
		flipAt.Store(time.Now().UnixNano())
		flag.Store(true)
	})
	start := time.Now()
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	end := time.Now()
	timer.Stop()
	lat := time.Duration(-1)
	if f := flipAt.Load(); f != 0 {
		lat = end.Sub(time.Unix(0, f))
	}
	return tr, end.Sub(start), lat
}

// Forced layouts of hostile documents stop soon after the script that
// forced them is interrupted, and return no tree (nothing half-built is
// cached by callers).
func TestLayoutInterrupt(t *testing.T) {
	if testing.Short() {
		t.Skip("builds large documents")
	}
	cases := []struct{ name, src string }{
		{"table", `<table>` + strings.Repeat(`<tr>`+strings.Repeat(`<td>x</td>`, 20)+`</tr>`, 3000) + `</table>`},
		{"floats", strings.Repeat(`<div style="float:left;width:1px;height:1px"></div>`, 60000)},
		{"paragraph", `<p>` + strings.Repeat(`word `, 600000) + `</p>`},
		{"pre", `<pre>` + strings.Repeat(`abcdefghij`, 400000) + `</pre>`},
		{"long-word", `<p style="width:10px;overflow-wrap:anywhere">` + strings.Repeat(`abcdefghij`, 200000) + `</p>`},
		{"inlines", `<p>` + strings.Repeat(`<span>w </span>`, 100000) + `</p>`},
		{"flex", `<div style="display:flex;flex-wrap:wrap">` + strings.Repeat(`<i style="width:3px;height:1px">x</i>`, 60000) + `</div>`},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr, took, lat := layoutWithFlip(t, c.src, 40*time.Millisecond)
			if lat < 0 {
				t.Logf("finished in %v before the interrupt", took)
				return
			}
			if tr != nil {
				t.Errorf("interrupted layout returned a tree")
			}
			if lat > 200*time.Millisecond {
				t.Errorf("stopped %v after the interrupt (took %v)", lat, took)
			}
			t.Logf("stopped %v after the interrupt", lat)
		})
	}
}

// A hook that never fires changes nothing; one that fired before layout
// started yields no tree; the finished tree never polls again.
func TestLayoutInterruptHookStates(t *testing.T) {
	src := reset + `<div id=a style="width:100px;height:20px"></div><p>` + strings.Repeat("word ", 2000) + `</p>`
	doc := html.ParseString(src, html.ParseOptions{})
	r := style.NewResolver(doc)
	var fired atomic.Bool
	doc.InterruptHook = fired.Load
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	if tr == nil || tr.err != nil {
		t.Fatalf("layout with an idle hook: tree %v", tr)
	}
	// queries after layout must not poll (a poll firing now would panic)
	fired.Store(true)
	if b, ok := tr.BorderBox(doc.GetElementByID("a")); !ok || b.W() != 100 {
		t.Errorf("box after layout = %v %v", b, ok)
	}
	tr.HitTest(10, 10)

	doc2 := html.ParseString(src, html.ParseOptions{})
	doc2.InterruptHook = func() bool { return true }
	if tr := Layout(doc2, style.NewResolver(doc2), resource.Null{}, Viewport{W: 800, H: 600, DPR: 1}); tr != nil {
		t.Errorf("layout under a fired hook returned a tree")
	}
}

// The chunked line breaking finds exactly the breaks of the whole text.
func TestLineBreaksLongMatches(t *testing.T) {
	old := lineBreakChunk
	defer func() { lineBreakChunk = old }()
	atoms := []string{"a", "b", "Z", "q", " ", " ", "\n", "\r\n", "1", "(", ")", "\"", "-", "\u00ad", ",", ".",
		"\u4e00", "\u3042", "\u0301", "\u200d", "\U0001F600", "\U0001F1E6", "\u05d0", "\u200b", "\t", "/", "%"}
	rng := rand.New(rand.NewSource(7))
	tr := &Tree{}
	opts := []text.LineBreakOptions{{}, {Anywhere: true}, {WordBreak: text.WordBreakBreakAll}, {WordBreak: text.WordBreakKeepAll}, {Strict: true}}
	for iter := 0; iter < 400; iter++ {
		var sb strings.Builder
		n := 20 + rng.Intn(300)
		for i := 0; i < n; i++ {
			if rng.Intn(3) == 0 {
				sb.WriteString(atoms[rng.Intn(4)]) // letter-heavy
			} else {
				sb.WriteString(atoms[rng.Intn(len(atoms))])
			}
		}
		s := sb.String()
		for _, o := range opts {
			lineBreakChunk = 8 + rng.Intn(40)
			want := text.LineBreaks(s, o)
			got := tr.lineBreaksLong(s, o)
			if len(got) != len(want) {
				t.Fatalf("%q %+v: %d breaks, want %d\ngot  %v\nwant %v", s, o, len(got), len(want), got, want)
			}
			for i := range got {
				if got[i] != want[i] {
					t.Fatalf("%q %+v: break %d = %+v, want %+v", s, o, i, got[i], want[i])
				}
			}
		}
	}
}

// Shaping long runs in pieces keeps every glyph, in cluster order.
func TestShapeLongPieces(t *testing.T) {
	doc := html.ParseString(reset+`<p id=p>x</p>`, html.ParseOptions{})
	r := style.NewResolver(doc)
	tr := Layout(doc, r, resource.Null{}, Viewport{W: 800, H: 600, DPR: 1})
	l := tr.lc
	f := l.font(r.Style(doc.GetElementByID("p")))
	if f.face == nil {
		t.Skip("no font")
	}
	s := strings.Repeat("hello world ", 6000) + strings.Repeat("x", 70000)
	whole := shapeWith(f, s, text.ShapeOptions{}, capsNone)
	got := l.shapeLong(f, s, text.ShapeOptions{}, capsNone, false)
	if len(got) != len(whole) {
		t.Fatalf("%d glyphs, want %d", len(got), len(whole))
	}
	var wa, ga float64
	for i := range got {
		if i > 0 && got[i].Cluster < got[i-1].Cluster {
			t.Fatalf("cluster order broken at %d", i)
		}
		if got[i].Cluster != whole[i].Cluster {
			t.Fatalf("glyph %d cluster %d, want %d", i, got[i].Cluster, whole[i].Cluster)
		}
		wa += whole[i].Advance
		ga += got[i].Advance
	}
	if d := wa - ga; d > 50 || d < -50 {
		t.Errorf("advance sum %v, want about %v", ga, wa)
	}
}

// Superlinear paths found by the interrupt probes stay fast.
func TestLayoutHostileScaling(t *testing.T) {
	if testing.Short() {
		t.Skip("builds large documents")
	}
	cases := []struct {
		name  string
		src   string
		limit time.Duration
	}{
		// 100k words: 2+ minutes before (sliceGlyphs rescanned the item)
		{"paragraph", `<p>` + strings.Repeat(`word `, 100000) + `</p>`, 5 * time.Second},
		// 30k-letter word broken anywhere: ~30s before (re-segmented the rest per line)
		{"long-word", `<p style="width:10px;overflow-wrap:anywhere">` + strings.Repeat(`abcdefghij`, 3000) + `</p>`, 5 * time.Second},
		// 40k floats: O(n²) band scans before
		{"floats", strings.Repeat(`<div style="float:left;width:1px;height:1px"></div>`, 40000), 6 * time.Second},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			tr, took, _ := layoutWithFlip(t, c.src, time.Hour)
			if tr == nil {
				t.Fatal("no tree")
			}
			if took > c.limit {
				t.Errorf("took %v (limit %v)", took, c.limit)
			}
			t.Logf("took %v", took)
		})
	}
}

// Floats keep their placement with the pruned float list: a float wider
// than the space left goes below the earlier floats, clear works, and a
// layout retry (truncate) forgets the floats it dropped.
func TestFloatsPrunedPlacement(t *testing.T) {
	f := &bfc{}
	for i := 0; i < 500; i++ {
		x, y := f.place(10, 5, true, 0, 0, 100)
		if want := float64(i%10) * 10; x != want {
			t.Fatalf("float %d x = %v, want %v", i, x, want)
		}
		if want := float64(i/10) * 5; y != want {
			t.Fatalf("float %d y = %v, want %v", i, y, want)
		}
	}
	if b := f.bottom(css.ClearLeft); b != 250 {
		t.Errorf("clear left bottom = %v, want 250", b)
	}
	if b := f.bottom(css.ClearRight); !math.IsInf(b, -1) {
		t.Errorf("clear right bottom = %v, want -Inf", b)
	}
	if !f.hasFloatsBelow(249) || f.hasFloatsBelow(250) {
		t.Errorf("hasFloatsBelow wrong")
	}
	if l, r := f.band(10, 1, 0, 100); l != 100 || r != 100 {
		t.Errorf("band above the pruned line = %v,%v (want full)", l, r)
	}
	f.truncate(5)
	if l, _ := f.band(0, 1, 0, 100); l != 50 {
		t.Errorf("after truncate band left = %v, want 50", l)
	}
	if f.hasFloatsBelow(5) {
		t.Errorf("truncated floats still below")
	}
	x, y := f.place(10, 5, false, 0, 0, 100)
	if x != 90 || y != 0 {
		t.Errorf("right float after truncate at %v,%v", x, y)
	}
}
