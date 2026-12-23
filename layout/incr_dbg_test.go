package layout

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
	"testing"
	"unsafe"

	"browser/dom"
	"browser/html"
)

func dumpBox(b *Box, ind string) {
	fmt.Printf("%s%s %p X=%v Y=%v W=%v H=%v lc=%v fl=%v abs=%v cs=%v\n", ind, boxName(b), b, b.X, b.Y, b.W, b.H, b.lc != nil && b.lc.valid, b.float, b.abspos, b.cellShift())
	for _, k := range b.Kids {
		dumpBox(k, ind+"  ")
	}
}

// incrCase replays one FuzzIncremental input.
func incrCase(t *testing.T, names []string, pages map[string]string, seed uint64, page uint16) string {
	name := names[int(page)%len(names)]
	w := float64(200 + seed%700)
	if d := runIncremental(pages[name], int64(seed), 6, Viewport{W: w, H: 300, DPR: 1}, seed%5 == 0, nil); d != "" {
		return fmt.Sprintf("%s (w=%v): %s", name, w, d)
	}
	return ""
}

func incrNames(pages map[string]string) []string {
	names := make([]string, 0, len(pages))
	for n := range pages {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// TestIncrDbg replays a FuzzIncremental input (LAYOUT_DBG_SEED,
// LAYOUT_DBG_PAGE) and dumps the trees at LAYOUT_DBG_STEP.
func TestIncrDbg(t *testing.T) {
	ps := os.Getenv("LAYOUT_DBG_PAGE")
	if ps == "" {
		t.Skip("debugging aid")
	}
	seed, _ := strconv.ParseUint(os.Getenv("LAYOUT_DBG_SEED"), 10, 64)
	page, _ := strconv.Atoi(ps)
	stop, _ := strconv.Atoi(os.Getenv("LAYOUT_DBG_STEP"))
	pages := incrPages(t)
	names := incrNames(pages)
	incrTrace = func(s int, doc *dom.Document, prev, ntr, oracle *Tree) {
		if s != stop {
			return
		}
		if ntr == nil {
			dbgOn = true
			fmt.Println(html.Serialize(doc.DocumentElement()))
			fmt.Println("=== before")
			dumpBox(prev.Root, "")
			return
		}
		dbgOn = false
		if id := os.Getenv("LAYOUT_DBG_ID"); id != "" {
			for _, tr := range []*Tree{prev, ntr, oracle} {
				if n := doc.GetElementByID(id); n != nil {
					if b := tr.boxOf[n]; b != nil {
						fmt.Printf("ID %s: clear=%v bfc=%v display=%v pos=%v style=%p lc=%+v\n", id, b.Style.Clear, b.establishesBFC(), b.Style.Display, b.Style.Position, b.Style, b.lc)
					}
				}
			}
		}
		if os.Getenv("LAYOUT_DBG_DL") != "" {
			for _, tr := range []*Tree{ntr, oracle} {
				fmt.Println("=== lines")
				var walk func(b *Box)
				walk = func(b *Box) {
					for i, ln := range b.lines {
						for _, fr := range ln.frags {
							fmt.Printf("  %s line %d: frag kind=%d box=%s %p par=%s x=%v w=%v owner=%s sc=%v\n", boxName(b), i, fr.kind, boxName(fr.box), fr.box, boxName(fr.box.Parent), fr.x, fr.w, boxName(fragOwner(fr, b)), fr.box.sc)
						}
					}
					if b.ifcRoot != nil {
						fmt.Printf("  %s %p ifcRoot=%s %p (in tree: %v)\n", boxName(b), b, boxName(b.ifcRoot), b.ifcRoot, tr.boxOf[nodeOf(b.ifcRoot)] == b.ifcRoot)
					}
					for _, c := range b.Kids {
						walk(c)
					}
				}
				walk(tr.Root)
				fmt.Println("=== dl")
				for i := range tr.displayList().items {
					it := &tr.dl.items[i]
					fmt.Printf("  %d kind=%d rect=%v box=%s\n", i, it.kind, it.rect, boxName(it.box))
				}
			}
		}
		fmt.Println("=== incremental")
		dumpBox(ntr.Root, "")
		fmt.Println("=== oracle")
		dumpBox(oracle.Root, "")
	}
	defer func() { incrTrace, dbgOn = nil, false }()
	if nm := os.Getenv("LAYOUT_DBG_NAME"); nm != "" {
		// a TestIncrementalDifferential page
		base, _ := strconv.ParseInt(os.Getenv("LAYOUT_INCR_SEED"), 10, 64)
		for i, n := range names {
			if n == nm {
				fmt.Println(runIncremental(pages[n], base+int64(i)+1, stop+1, Viewport{W: 400, H: 300, DPR: 1}, false, nil))
			}
		}
		return
	}
	if pn := os.Getenv("LAYOUT_DBG_PNAME"); pn != "" {
		for i, n := range names {
			if n == pn {
				page = i
			}
		}
	}
	fmt.Println(incrCase(t, names, pages, seed, uint16(page)))
}

var dbgOn bool

// TestIncrCases replays the inputs listed in LAYOUT_DBG_CASES ("seed page" lines).
func TestIncrCases(t *testing.T) {
	f := os.Getenv("LAYOUT_DBG_CASES")
	if f == "" {
		t.Skip("debugging aid")
	}
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	pages := incrPages(t)
	names := incrNames(pages)
	for _, ln := range strings.Split(string(b), "\n") {
		var seed uint64
		var page uint16
		if _, err := fmt.Sscan(ln, &seed, &page); err != nil {
			continue
		}
		if d := incrCase(t, names, pages, seed, page); d != "" {
			t.Errorf("%d %d: %s", seed, page, firstLine(d))
		}
	}
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// TestIncrDiffCases replays TestIncrementalDifferential failures listed in
// LAYOUT_DBG_DIFFCASES ("seedbase page step" lines).
func TestIncrDiffCases(t *testing.T) {
	f := os.Getenv("LAYOUT_DBG_DIFFCASES")
	if f == "" {
		t.Skip("debugging aid")
	}
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	pages := incrPages(t)
	names := incrNames(pages)
	idx := map[string]int{}
	for i, n := range names {
		idx[n] = i
	}
	for _, ln := range strings.Split(string(b), "\n") {
		var base int64
		var name string
		var step int
		if _, err := fmt.Sscan(ln, &base, &name, &step); err != nil {
			continue
		}
		i, ok := idx[name]
		if !ok {
			t.Errorf("%s: no such page", name)
			continue
		}
		if os.Getenv("LAYOUT_DBG_EMIT") != "" {
			np := 0
			if os.Getenv("LAYOUT_INCR_NOPAINT") != "" {
				np = 1
			}
			fl := 0
			if i%3 == 0 {
				fl = 1
			}
			fmt.Printf("EMIT %d %d %s %d 400 %d\n", np, base+int64(i)+1, name, step+1, fl)
		}
		if d := runIncremental(pages[name], base+int64(i)+1, step+1, Viewport{W: 400, H: 300, DPR: 1}, i%3 == 0, nil); d != "" {
			t.Errorf("%d %s: %s", base, name, d)
		}
	}
}

// TestIncrNamedCases replays FuzzIncremental inputs listed by page name in
// LAYOUT_DBG_NCASES ("seed page" lines).
func TestIncrNamedCases(t *testing.T) {
	f := os.Getenv("LAYOUT_DBG_NCASES")
	if f == "" {
		t.Skip("debugging aid")
	}
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	pages := incrPages(t)
	for _, ln := range strings.Split(string(b), "\n") {
		var seed uint64
		var name string
		if _, err := fmt.Sscan(ln, &seed, &name); err != nil {
			continue
		}
		w := float64(200 + seed%700)
		if os.Getenv("LAYOUT_DBG_EMIT") != "" {
			np := 0
			if os.Getenv("LAYOUT_INCR_NOPAINT") != "" {
				np = 1
			}
			fl := 0
			if seed%5 == 0 {
				fl = 1
			}
			fmt.Printf("EMIT %d %d %s 6 %v %d\n", np, seed, name, w, fl)
		}
		if d := runIncremental(pages[name], int64(seed), 6, Viewport{W: w, H: 300, DPR: 1}, seed%5 == 0, nil); d != "" {
			t.Errorf("%d %s (w=%v): %s", seed, name, w, d)
		}
	}
}

func TestIncrBoxSize(t *testing.T) {
	if os.Getenv("LAYOUT_DBG_SIZE") == "" {
		t.Skip("debugging aid")
	}
	t.Logf("Box %d bytes, layoutCacheEntry %d", unsafe.Sizeof(Box{}), unsafe.Sizeof(layoutCacheEntry{}))
}
