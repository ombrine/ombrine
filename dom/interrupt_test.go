package dom

import (
	"fmt"
	"math/rand"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ---------------------------------------------------------------------------
// Range rewrite: differential test against the reference algorithms

func label(n *Node) string {
	switch n.Type {
	case ElementNode:
		id, _ := n.GetAttribute("id")
		return n.LocalName + "#" + id
	case TextNode:
		return "'" + n.Data + "'"
	case CommentNode:
		return "<!" + n.Data + ">"
	case DocumentFragmentNode:
		return "#frag"
	case DocumentNode:
		return "#doc"
	}
	return fmt.Sprint(n.Type)
}

func dumpTree(n *Node) string {
	var sb strings.Builder
	var rec func(x *Node)
	rec = func(x *Node) {
		sb.WriteString(label(x))
		if x.FirstChild != nil {
			sb.WriteByte('(')
			for c := x.FirstChild; c != nil; c = c.NextSibling {
				rec(c)
				sb.WriteByte(' ')
			}
			sb.WriteByte(')')
		}
	}
	rec(n)
	return sb.String()
}

func pathTo(n *Node) []int {
	var p []int
	for ; n.Parent != nil; n = n.Parent {
		p = append([]int{n.Index()}, p...)
	}
	return p
}

func nodeAtPath(root *Node, p []int) *Node {
	n := root
	for _, i := range p {
		n = n.ChildAt(i)
	}
	return n
}

// randomDoc builds the same random tree for the same seed.
func randomDoc(seed int64, size int) (*Document, []*Node) {
	rng := rand.New(rand.NewSource(seed))
	d := NewDocument()
	root := d.CreateElement("html")
	d.AppendChild(root)
	elems := []*Node{root}
	all := []*Node{&d.Node, root}
	for i := 0; i < size; i++ {
		p := elems[rng.Intn(len(elems))]
		var c *Node
		switch rng.Intn(4) {
		case 0, 1:
			c = d.CreateElement([]string{"a", "b", "c"}[rng.Intn(3)])
			c.SetAttribute("id", fmt.Sprint(i))
			elems = append(elems, c)
		case 2:
			c = d.CreateTextNode(fmt.Sprintf("t%dx%d", i, rng.Intn(100)))
		default:
			c = d.CreateComment(fmt.Sprintf("c%d", i))
		}
		p.AppendChild(c)
		all = append(all, c)
	}
	return d, all
}

type bp struct {
	path []int
	off  int
}

func randomRange(seed int64, all []*Node) (bp, bp) {
	rng := rand.New(rand.NewSource(seed))
	pick := func() (*Node, int) {
		n := all[rng.Intn(len(all))]
		return n, rng.Intn(n.Length() + 1)
	}
	a, ao := pick()
	b, bo := pick()
	if compareBP(a, ao, b, bo) > 0 {
		a, ao, b, bo = b, bo, a, ao
	}
	return bp{pathTo(a), ao}, bp{pathTo(b), bo}
}

func rangeOn(d *Document, s, e bp) *Range {
	r := d.CreateRange()
	if err := r.SetStart(nodeAtPath(&d.Node, s.path), s.off); err != nil {
		panic(err)
	}
	if err := r.SetEnd(nodeAtPath(&d.Node, e.path), e.off); err != nil {
		panic(err)
	}
	return r
}

// recordLog logs the mutation records whose target was in the original tree.
func recordLog(d *Document, orig []*Node) (*[]string, func()) {
	in := map[*Node]bool{}
	for _, n := range orig {
		in[n] = true
	}
	var log []string
	rm := d.AddObserver(func(rec MutationRecord) {
		if !in[rec.Target] {
			return
		}
		s := fmt.Sprint(rec.Type, " ", label(rec.Target), " ", rec.OldValue)
		for _, n := range rec.AddedNodes {
			s += " +" + label(n)
		}
		for _, n := range rec.RemovedNodes {
			s += " -" + label(n)
		}
		log = append(log, s)
	})
	return &log, rm
}

func rangeState(r *Range) string {
	return fmt.Sprint(pathTo(r.startNode), r.startOffset, pathTo(r.endNode), r.endOffset)
}

func TestRangeRewriteMatchesReference(t *testing.T) {
	for seed := int64(0); seed < 1500; seed++ {
		size := 5 + int(seed%40)
		d1, all1 := randomDoc(seed, size)
		s, e := randomRange(seed*7+1, all1)
		ctx := fmt.Sprintf("seed %d tree %s range %v-%v", seed, dumpTree(&d1.Node), s, e)

		r1 := rangeOn(d1, s, e)
		if got, want := r1.String(), r1.refString(); got != want {
			t.Fatalf("%s: toString %q, want %q", ctx, got, want)
		}
		f1, err1 := r1.CloneContents()
		f2, err2 := r1.refExtractOrClone(false, 0)
		if (err1 == nil) != (err2 == nil) {
			t.Fatalf("%s: clone err %v vs %v", ctx, err1, err2)
		}
		if err1 == nil && dumpTree(f1) != dumpTree(f2) {
			t.Fatalf("%s: clone\n got %s\nwant %s", ctx, dumpTree(f1), dumpTree(f2))
		}

		for _, op := range []string{"extract", "delete"} {
			da, alla := randomDoc(seed, size)
			db, allb := randomDoc(seed, size)
			ra, rb := rangeOn(da, s, e), rangeOn(db, s, e)
			la, rma := recordLog(da, alla)
			lb, rmb := recordLog(db, allb)
			var fa, fb *Node
			var ea, eb error
			if op == "extract" {
				fa, ea = ra.ExtractContents()
				fb, eb = rb.refExtractOrClone(true, 0)
			} else {
				ea = ra.DeleteContents()
				eb = rb.refDeleteContents()
			}
			rma()
			rmb()
			if (ea == nil) != (eb == nil) {
				t.Fatalf("%s: %s err %v vs %v", ctx, op, ea, eb)
			}
			if fa != nil && dumpTree(fa) != dumpTree(fb) {
				t.Fatalf("%s: %s fragment\n got %s\nwant %s", ctx, op, dumpTree(fa), dumpTree(fb))
			}
			if dumpTree(&da.Node) != dumpTree(&db.Node) {
				t.Fatalf("%s: %s tree\n got %s\nwant %s", ctx, op, dumpTree(&da.Node), dumpTree(&db.Node))
			}
			if rangeState(ra) != rangeState(rb) {
				t.Fatalf("%s: %s range %s, want %s", ctx, op, rangeState(ra), rangeState(rb))
			}
			if strings.Join(*la, "\n") != strings.Join(*lb, "\n") {
				t.Fatalf("%s: %s records\n got %s\nwant %s", ctx, op, strings.Join(*la, "\n"), strings.Join(*lb, "\n"))
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Large inputs: fast, or interruptible

// deepChain returns a document with a chain of depth divs under <html> and
// the deepest one.
func deepChain(depth int) (*Document, *Node) {
	d := NewDocument()
	root := d.CreateElement("html")
	d.AppendChild(root)
	c := root
	for i := 0; i < depth; i++ {
		n := d.CreateElement("div")
		c.AppendChild(n)
		c = n
	}
	return d, c
}

func wideDoc(n int) (*Document, *Node) {
	d := NewDocument()
	root := d.CreateElement("html")
	d.AppendChild(root)
	for i := 0; i < n; i++ {
		e := d.CreateElement("div")
		e.AppendChild(d.CreateTextNode("x"))
		root.AppendChild(e)
	}
	return d, root
}

func within(t *testing.T, name string, limit time.Duration, f func()) {
	t.Helper()
	start := time.Now()
	f()
	if d := time.Since(start); d > limit {
		t.Errorf("%s took %v (limit %v)", name, d, limit)
	}
}

func TestRangeLargeIsLinear(t *testing.T) {
	d, leaf := deepChain(200000)
	within(t, "deep cloneContents", 3*time.Second, func() {
		r := d.CreateRange()
		r.SetStart(d.DocumentElement(), 0)
		r.SetEnd(leaf, 0)
		if f, _ := r.CloneContents(); f.FirstChild == nil {
			t.Error("empty clone")
		}
		_ = r.String()
	})
	within(t, "deep extractContents", 3*time.Second, func() {
		r := d.CreateRange()
		r.SetStart(d.DocumentElement(), 0)
		r.SetEnd(leaf, 0)
		r.ExtractContents()
	})
	w, root := wideDoc(200000)
	within(t, "wide range ops", 3*time.Second, func() {
		r := w.CreateRange()
		r.SelectNodeContents(root)
		if s := r.String(); len(s) != 200000 {
			t.Errorf("toString length %d", len(s))
		}
		if f, _ := r.CloneContents(); f.ChildCount() != 200000 {
			t.Errorf("clone children %d", f.ChildCount())
		}
		r.DeleteContents()
		if root.FirstChild != nil {
			t.Error("delete left children")
		}
	})
}

func TestNormalizeManyTextNodes(t *testing.T) {
	d := NewDocument()
	root := d.CreateElement("div")
	d.AppendChild(root)
	for i := 0; i < 300000; i++ {
		root.AppendChild(d.CreateTextNode("ab"))
	}
	within(t, "normalize", 3*time.Second, root.Normalize)
	if root.FirstChild == nil || root.FirstChild != root.LastChild || len(root.FirstChild.Data) != 600000 {
		t.Fatalf("normalize result wrong")
	}
}

// interruptAfter installs an InterruptHook on d that turns true after
// delay, and returns a function reporting the time from the flip to now.
func interruptAfter(d *Document, delay time.Duration) func() time.Duration {
	var flipped atomic.Int64
	time.AfterFunc(delay, func() { flipped.Store(time.Now().UnixNano()) })
	d.InterruptHook = func() bool { return flipped.Load() != 0 }
	return func() time.Duration {
		f := flipped.Load()
		if f == 0 {
			return -1
		}
		return time.Since(time.Unix(0, f))
	}
}

func TestHostWorkStopsOnInterrupt(t *testing.T) {
	big := func() (*Document, *Node) {
		d := NewDocument()
		root := d.CreateElement("html")
		d.AppendChild(root)
		// 4M nodes: each operation below takes well over 100 ms
		for i := 0; i < 2000; i++ {
			e := d.CreateElement("div")
			for j := 0; j < 1000; j++ {
				s := d.CreateElement("span")
				s.AppendChild(d.CreateTextNode("x"))
				e.AppendChild(s)
			}
			root.AppendChild(e)
		}
		return d, root
	}
	d, root := big()
	cases := []struct {
		name string
		op   func()
	}{
		{"cloneNode", func() { root.Clone(true) }},
		{"cloneContents", func() {
			r := d.CreateRange()
			r.SelectNodeContents(root)
			r.CloneContents()
		}},
		{"toString", func() {
			r := d.CreateRange()
			r.SelectNodeContents(root)
			_ = r.String()
		}},
		{"querySelectorAll", func() { root.QuerySelectorAllFunc(func(n *Node) bool { time.Sleep(time.Microsecond); return false }) }},
	}
	for _, c := range cases {
		since := interruptAfter(d, 50*time.Millisecond)
		c.op()
		lat := since()
		if lat < 0 {
			t.Logf("%s finished before the interrupt", c.name)
			continue
		}
		if lat > 200*time.Millisecond {
			t.Errorf("%s: stopped %v after the interrupt", c.name, lat)
		}
	}
	d.InterruptHook = nil
}
