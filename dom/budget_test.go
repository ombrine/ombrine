package dom

import (
	"runtime"
	"strings"
	"testing"
	"time"
)

// newBudgetDoc returns a document with a fresh budget of the given limits.
func newBudgetDoc(t *testing.T, weight, nodes int64) (*Document, *Budget) {
	b := NewBudget()
	t.Cleanup(b.Close)
	b.SetLimits(weight, nodes)
	d := NewDocument()
	d.SetBudget(b)
	return d, b
}

func TestBudgetChargesAndRecount(t *testing.T) {
	d, b := newBudgetDoc(t, 1<<40, 1<<40)
	body := d.CreateElement("body")
	d.AppendChild(body)
	for i := 0; i < 1000; i++ {
		p := d.CreateElement("p")
		p.SetAttribute("class", "c")
		p.AppendChild(d.CreateTextNode(strings.Repeat("x", 100)))
		body.AppendChild(p)
	}
	w, n := b.Usage()
	if n < 2001 || w < 2001*BudgetNodeCost+100*1000 {
		t.Fatalf("charged weight %d nodes %d", w, n)
	}
	// garbage is credited back by a recount
	for body.FirstChild != nil {
		body.RemoveChild(body.FirstChild)
	}
	w2, n2 := b.Recount(true)
	if n2 != 2 || w2 >= w/100 {
		t.Fatalf("after removal and recount: weight %d nodes %d (was %d, %d)", w2, n2, w, n)
	}
	runtime.KeepAlive(d)
}

func TestBudgetCountsHeldDetachedTrees(t *testing.T) {
	d, b := newBudgetDoc(t, 1<<40, 1<<40)
	var keep []*Node
	for i := 0; i < 10; i++ {
		root := d.CreateElement("div")
		root.NoteHeld() // what webapi does for a wrapped node
		for j := 0; j < 100; j++ {
			root.AppendChild(d.CreateElement("span"))
		}
		// script holds only a descendant of the removed tree
		keep = append(keep, root.LastChild)
	}
	_, n := b.Recount(true)
	if n < 10*101 {
		t.Fatalf("held detached trees not counted: %d nodes", n)
	}
	runtime.KeepAlive(keep)
	keep = nil
	runtime.GC() // Recount(true) is rate-limited process-wide; collect dropped trees for this test
	_, n = b.Recount(false)
	if n > 10 {
		t.Fatalf("dropped trees still counted after collection: %d nodes", n)
	}
}

func TestBudgetExceededHookAndRecovery(t *testing.T) {
	d, b := newBudgetDoc(t, 1<<40, 5000)
	hooks := 0
	b.AddExceedHook(func() { hooks++ })
	body := d.CreateElement("body")
	d.AppendChild(body)
	for i := 0; i < 6000; i++ {
		body.AppendChild(d.CreateElement("div"))
	}
	if !b.Exceeded() || !d.BudgetExceeded() || hooks == 0 {
		t.Fatalf("over the node limit: exceeded %v hooks %d", b.Exceeded(), hooks)
	}
	// clones stop at a partial, well-formed tree
	c, _ := body.CloneNode(true)
	if k := len(c.ChildNodes()); k >= 6000 {
		t.Errorf("deep clone over budget copied %d children", k)
	}
	// freeing the nodes and recounting clears the state
	for body.FirstChild != nil {
		body.RemoveChild(body.FirstChild)
	}
	c = nil
	b.Recount(true)
	d.CreateElement("p") // a charge re-evaluates
	if b.Exceeded() {
		w, n := b.Usage()
		t.Fatalf("still exceeded after freeing: %d %d", w, n)
	}
}

func TestBudgetTextAndAttributeBytes(t *testing.T) {
	d, b := newBudgetDoc(t, 1<<20, 1<<40)
	body := d.CreateElement("body")
	d.AppendChild(body)
	big := strings.Repeat("y", 300<<10)
	tn := d.CreateTextNode("")
	body.AppendChild(tn)
	for i := 0; i < 5 && !b.Exceeded(); i++ {
		tn.AppendData(big)
	}
	if !b.Exceeded() {
		t.Fatalf("1.5 MB of text under a 1 MB budget not exceeded")
	}
	d2, b2 := newBudgetDoc(t, 1<<20, 1<<40)
	el := d2.CreateElement("div")
	d2.AppendChild(el)
	el.SetAttribute("data-x", strings.Repeat("z", 2<<20))
	if !b2.Exceeded() {
		t.Fatalf("2 MB attribute under a 1 MB budget not exceeded")
	}
}

func TestBudgetProcessLimit(t *testing.T) {
	old := ProcessBudgetLimit()
	defer SetProcessBudgetLimit(old)
	runtime.GC() // budgets of other tests leave the total (cleanups)
	runtime.GC()
	time.Sleep(50 * time.Millisecond)
	base := ProcessBudgetUsage()
	SetProcessBudgetLimit(base + 2000*BudgetNodeCost)
	d1, b1 := newBudgetDoc(t, 1<<40, 1<<40)
	d2, b2 := newBudgetDoc(t, 1<<40, 1<<40)
	r1 := d1.CreateElement("html")
	d1.AppendChild(r1)
	for i := 0; i < 1500; i++ {
		r1.AppendChild(d1.CreateElement("div"))
	}
	b1.Recount(false)
	r2 := d2.CreateElement("html")
	d2.AppendChild(r2)
	for i := 0; i < 1500; i++ {
		r2.AppendChild(d2.CreateElement("div"))
	}
	if !b2.Exceeded() {
		t.Fatalf("two pages over the process limit: second not exceeded (process %d)", ProcessBudgetUsage())
	}
	// the foreground page has extra headroom
	b2.SetForeground(true)
	r2.AppendChild(d2.CreateElement("div"))
	if b2.Exceeded() {
		t.Errorf("foreground page refused within its reserve")
	}
	// closing a page returns its share
	b1.Close()
	b2.SetForeground(false)
	b2.Recount(false)
	r2.AppendChild(d2.CreateElement("div"))
	if b2.Exceeded() {
		t.Errorf("still exceeded after the other page closed")
	}
	b2.Close()
	if u := ProcessBudgetUsage(); u != base {
		t.Errorf("process usage %d after both closed, want %d", u, base)
	}
}

func TestBudgetTemplateAndShadowCounted(t *testing.T) {
	d, b := newBudgetDoc(t, 1<<40, 1<<40)
	html := d.CreateElement("html")
	d.AppendChild(html)
	tpl := d.CreateElement("template")
	html.AppendChild(tpl)
	for i := 0; i < 50; i++ {
		tpl.TemplateContent.AppendChild(tpl.TemplateContent.OwnerDocument.CreateElement("i"))
	}
	host := d.CreateElement("div")
	html.AppendChild(host)
	sr, err := host.AttachShadow(ShadowRootInit{Mode: ShadowOpen})
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50; i++ {
		sr.AppendChild(d.CreateElement("b"))
	}
	if _, n := b.Recount(false); n < 100 {
		t.Fatalf("template contents and shadow trees not counted: %d nodes", n)
	}
}

// TestBudgetAbandonAndRestart: Abandon stops host work polling through
// the document (Poller, Interrupted, BudgetExceeded); Restart forgets the
// old trees and clears both states.
func TestBudgetAbandonAndRestart(t *testing.T) {
	d, b := newBudgetDoc(t, 0, 100)
	d.InterruptHook = func() bool { return false }
	for i := 0; i < 200; i++ {
		d.AppendChild(d.CreateElement("p"))
	}
	if !b.Exceeded() {
		t.Fatal("not exceeded at 200 nodes over a limit of 100")
	}
	b.Abandon()
	p := NewPoller(d)
	if !p.Tick() || !d.Interrupted() || !d.BudgetExceeded() {
		t.Error("abandoned work does not stop")
	}
	b.Restart()
	if b.Exceeded() || b.Abandoned() || d.Interrupted() {
		t.Errorf("after Restart: exceeded %v, abandoned %v", b.Exceeded(), b.Abandoned())
	}
	if _, n := b.Usage(); n != 0 {
		t.Errorf("after Restart: %d nodes counted", n)
	}
	nd := NewDocument()
	nd.SetBudget(b)
	nd.AppendChild(nd.CreateElement("html"))
	if b.Exceeded() {
		t.Error("the new document is over the limit")
	}
	runtime.KeepAlive(d)
}
