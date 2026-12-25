package dom

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// D-01: Range.ExtractContents / CloneContents must not panic when
// InterruptHook triggers on the first iteration of the end-side loop.
func TestSecRangeExtractInterruptNoPanic(t *testing.T) {
	d := NewDocument()
	root := d.CreateElement("div")
	d.AppendChild(root)
	// Add PollInterval contained siblings so the 2nd poll lands right on
	// the end-side j==0 iteration (eachSibling calls poll.Tick once per sibling).
	for i := 0; i < PollInterval; i++ {
		root.AppendChild(d.CreateElement("i"))
	}
	right := d.CreateElement("p")
	rightChild := d.CreateElement("span")
	rightText := d.CreateTextNode("right")
	rightChild.AppendChild(rightText)
	right.AppendChild(rightChild)
	root.AppendChild(right)

	r := d.CreateRange()
	if err := r.SetStart(root, 0); err != nil {
		t.Fatal(err)
	}
	if err := r.SetEnd(rightText, 2); err != nil {
		t.Fatal(err)
	}

	// Sweep fireAt=1..4; on fireAt=2 the 1st poll succeeds and the 2nd
	// poll fires on end-side j==0 while clones is empty.
	for fireAt := 1; fireAt <= 4; fireAt++ {
		calls := 0
		d.InterruptHook = func() bool {
			calls++
			return calls >= fireAt
		}
		func() {
			defer func() {
				if rec := recover(); rec != nil {
					t.Errorf("fireAt=%d: CloneContents panicked: %v", fireAt, rec)
				}
			}()
			_, _ = r.CloneContents()
		}()
	}
	d.InterruptHook = nil
}

// D-02: Attaching shadow roots to detached elements and composing them
// past MaxShadowDepth must not break ShadowIncludingRoot / Retarget and
// leak nodes inside a closed shadow root.
func TestSecShadowDepthBypassRetarget(t *testing.T) {
	d := NewDocument()
	body := d.CreateElement("body")
	d.AppendChild(body)

	const depth = MaxShadowDepth + 10
	hosts := make([]*Node, depth)
	roots := make([]*Node, depth)
	for i := 0; i < depth; i++ {
		h := d.CreateElement("div")
		sr, err := h.AttachShadow(ShadowRootInit{Mode: ShadowClosed})
		if err != nil {
			t.Fatalf("AttachShadow %d: %v", i, err)
		}
		hosts[i] = h
		roots[i] = sr
	}

	// Composing detached shadow trees past MaxShadowDepth must either be
	// rejected on insertion OR preserve Retarget / ShadowIncludingRoot.
	rejected := false
	for i := 0; i < depth-1; i++ {
		if err := roots[i].AppendChild(hosts[i+1]); err != nil {
			rejected = true
			break
		}
	}
	if !rejected {
		if err := body.AppendChild(hosts[0]); err != nil {
			rejected = true
		}
	}
	if !rejected {
		leaf := d.CreateElement("span")
		roots[depth-1].AppendChild(leaf)
		got := Retarget(leaf, body)
		if got != hosts[0] {
			t.Errorf("Retarget leaked inner closed shadow node: got %v, want outermost host %v", got, hosts[0])
		}
		if sr := leaf.ShadowIncludingRoot(); sr != &d.Node {
			t.Errorf("ShadowIncludingRoot truncated at depth %d: got %v, want document", depth, sr)
		}
	}
}

// D-03: orderedSetParse and Range.SurroundContents must not suffer
// uninterruptible O(N^2) / O(N*depth) blowups on large inputs.
func TestSecOrderedSetAndSurroundLinear(t *testing.T) {
	var b strings.Builder
	for i := 0; i < 20000; i++ {
		if i > 0 {
			b.WriteByte(' ')
		}
		fmt.Fprintf(&b, "c%d", i)
	}
	start := time.Now()
	toks := orderedSetParse(b.String())
	elapsed := time.Since(start)
	if len(toks) != 20000 {
		t.Fatalf("got %d tokens, want 20000", len(toks))
	}
	if elapsed > 200*time.Millisecond {
		t.Errorf("orderedSetParse(20000 unique classes) took %v (>200ms; quadratic)", elapsed)
	}

	// SurroundContents on a tree with many siblings and deep start/end
	d := NewDocument()
	root := d.CreateElement("div")
	d.AppendChild(root)
	cur := root
	for i := 0; i < 2000; i++ {
		p := d.CreateElement("div")
		cur.AppendChild(p)
		cur = p
	}
	// Add 2000 leaf siblings under root alongside the deep chain.
	for i := 0; i < 2000; i++ {
		root.AppendChild(d.CreateElement("span"))
	}
	txt := d.CreateTextNode("hi")
	cur.AppendChild(txt)
	r := d.CreateRange()
	_ = r.SetStart(txt, 0)
	_ = r.SetEnd(txt, 2)
	start = time.Now()
	wrap := d.CreateElement("b")
	if err := r.SurroundContents(wrap); err != nil {
		t.Fatalf("SurroundContents: %v", err)
	}
	if dur := time.Since(start); dur > 200*time.Millisecond {
		t.Errorf("SurroundContents on deep/wide tree took %v (>200ms)", dur)
	}
}

// Review finding 11: setHostsFocus must walk past MaxShadowDepth on composed
// detached shadow trees, and cloneShadowInto must bound recursion depth even
// when cloned hosts are not yet attached to a document.
func TestSecShadowHostFocusAndCloneDepth(t *testing.T) {
	t.Run("setHostsFocus", func(t *testing.T) {
		d := NewDocument()
		body := d.CreateElement("body")
		d.AppendChild(body)

		const depth = MaxShadowDepth + 10
		hosts := make([]*Node, depth)
		roots := make([]*Node, depth)
		for i := 0; i < depth; i++ {
			h := d.CreateElement("div")
			sr, err := h.AttachShadow(ShadowRootInit{Mode: ShadowClosed})
			if err != nil {
				t.Fatalf("AttachShadow %d: %v", i, err)
			}
			hosts[i], roots[i] = h, sr
		}
		for i := 0; i < depth-1; i++ {
			if err := roots[i].AppendChild(hosts[i+1]); err != nil {
				t.Fatalf("AppendChild %d: %v", i, err)
			}
		}
		if err := body.AppendChild(hosts[0]); err != nil {
			t.Fatalf("body.AppendChild: %v", err)
		}
		leaf := d.CreateElement("input")
		roots[depth-1].AppendChild(leaf)

		d.SetFocus(leaf, false)
		if !hosts[0].HasState(StateFocus) {
			t.Errorf("outermost shadow host missing :focus at shadow depth %d", depth)
		}
		d.SetFocus(nil, false)
		if hosts[0].HasState(StateFocus) {
			t.Errorf("outermost shadow host kept :focus after clearing focus")
		}
	})

	t.Run("cloneShadowIntoDepthBound", func(t *testing.T) {
		d := NewDocument()
		const depth = MaxShadowDepth + 40
		hosts := make([]*Node, depth)
		roots := make([]*Node, depth)
		for i := 0; i < depth; i++ {
			h := d.CreateElement("div")
			sr, err := h.AttachShadow(ShadowRootInit{Mode: ShadowOpen, Clonable: true})
			if err != nil {
				t.Fatalf("AttachShadow %d: %v", i, err)
			}
			hosts[i], roots[i] = h, sr
		}
		for i := 0; i < depth-1; i++ {
			if err := roots[i].AppendChild(hosts[i+1]); err != nil {
				t.Fatalf("AppendChild %d: %v", i, err)
			}
		}

		cloned, err := hosts[0].CloneNode(true)
		if err != nil {
			t.Fatalf("CloneNode: %v", err)
		}
		// Count cloned shadow nesting depth; must be bounded at MaxShadowDepth.
		n := 0
		cur := cloned
		for cur != nil {
			sr := cur.ShadowRoot()
			if sr == nil {
				break
			}
			n++
			cur = sr.FirstChild
		}
		if n > MaxShadowDepth {
			t.Errorf("CloneNode cloned %d nested shadow roots (> MaxShadowDepth=%d)", n, MaxShadowDepth)
		}
		if n < MaxShadowDepth {
			t.Errorf("CloneNode cloned only %d nested shadow roots (expected %d)", n, MaxShadowDepth)
		}
	})
}
