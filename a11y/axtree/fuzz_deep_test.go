package axtree

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"browser/a11y"
	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/internal/fuzzcheck"
	"browser/layout"
	"browser/resource"
	"browser/style"
)

// verifyTreeInvariants checks that both the internal axtree.Tree and the
// published a11y.Mirror form a valid, acyclic tree where every node is
// reachable from Root exactly once and parent/child links are symmetric.
func verifyTreeInvariants(t *testing.T, tr *Tree, m *a11y.Mirror, maxNodes int) {
	t.Helper()
	rootID := tr.Root()
	if rootID == 0 {
		t.Fatal("Root() is 0 after Update")
	}

	// 1. Check axtree.Tree internal structure (via entry pointers / public API).
	if tr.Len() > maxNodes+128 {
		t.Fatalf("tree Len()=%d exceeds MaxNodes=%d", tr.Len(), maxNodes)
	}
	visited := make(map[a11y.NodeID]bool, tr.Len())
	inStack := make(map[a11y.NodeID]bool)
	var dfsTree func(id, expectedParent a11y.NodeID, depth int)
	dfsTree = func(id, expectedParent a11y.NodeID, depth int) {
		if depth > 4096 {
			t.Fatalf("axtree depth > 4096 (likely cycle) at node %d", id)
		}
		if inStack[id] {
			t.Fatalf("cycle detected in axtree at node %d", id)
		}
		if visited[id] {
			t.Fatalf("node %d reachable more than once in axtree (duplicate child or multi-parent)", id)
		}
		nd, ok := tr.Node(id)
		if !ok {
			t.Fatalf("child ID %d referenced by parent %d does not exist in axtree", id, expectedParent)
		}
		if nd.Parent != expectedParent {
			t.Fatalf("node %d has Parent=%d, want %d", id, nd.Parent, expectedParent)
		}
		visited[id] = true
		inStack[id] = true
		seenChild := make(map[a11y.NodeID]bool, len(nd.Children))
		for _, cid := range nd.Children {
			if seenChild[cid] {
				t.Fatalf("node %d has duplicate child ID %d in Children", id, cid)
			}
			seenChild[cid] = true
			dfsTree(cid, id, depth+1)
		}
		delete(inStack, id)
	}
	dfsTree(rootID, 0, 0)
	if len(visited) != tr.Len() {
		t.Fatalf("axtree unreachable/orphaned nodes: reachable=%d, tr.Len()=%d", len(visited), tr.Len())
	}

	// 2. Check published a11y.Mirror invariants.
	m.Read(func(v a11y.View) {
		doc := v.Doc()
		if doc.Root != rootID {
			t.Fatalf("mirror Root=%d != axtree Root=%d", doc.Root, rootID)
		}
		mVisited := make(map[a11y.NodeID]bool, m.Len())
		mStack := make(map[a11y.NodeID]bool)
		var dfsMirror func(id, expectedParent a11y.NodeID, depth int)
		dfsMirror = func(id, expectedParent a11y.NodeID, depth int) {
			if depth > 4096 {
				t.Fatalf("mirror depth > 4096 at node %d", id)
			}
			if mStack[id] {
				t.Fatalf("cycle in mirror at node %d", id)
			}
			if mVisited[id] {
				t.Fatalf("node %d reachable more than once in mirror", id)
			}
			nd := v.Node(id)
			if nd == nil {
				t.Fatalf("dangling child ID %d in mirror under parent %d", id, expectedParent)
			}
			if nd.Parent != expectedParent {
				t.Fatalf("mirror node %d Parent=%d != expected %d", id, nd.Parent, expectedParent)
			}
			mVisited[id] = true
			mStack[id] = true
			for _, cid := range nd.Children {
				dfsMirror(cid, id, depth+1)
			}
			delete(mStack, id)
		}
		dfsMirror(doc.Root, 0, 0)
		if len(mVisited) != m.Len() {
			var orphans []string
			for id := a11y.NodeID(1); id <= a11y.NodeID(m.Len()+50); id++ {
				if nd := v.Node(id); nd != nil && !mVisited[id] {
					orphans = append(orphans, fmt.Sprintf("id=%d(role=%s,parent=%d,children=%v)", nd.ID, nd.Role, nd.Parent, nd.Children))
				}
			}
			t.Fatalf("mirror unreachable/orphaned nodes: reachable=%d, m.Len()=%d, root=%d, orphans=%v", len(mVisited), m.Len(), doc.Root, orphans)
		}
	})
}

// FuzzAXTreeARIA builds structured HTML+ARIA+CSS documents from fuzz bytes
// specifically stressing aria-owns (cycles, self-owns, duplicate IDs,
// ancestor/descendant owns, hidden/ignored owners), deep aria-labelledby /
// aria-describedby reference chains & cycles, aria-activedescendant, <label>,
// <select>, <table>, <details>, <svg>, and incremental DOM mutations.
func FuzzAXTreeARIA(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19})
	f.Add([]byte{0xFF, 0x01, 0x02, 0x03, 0x04, 0x05, 0x06, 0x07, 0x08, 0x09, 0x0A, 0x0B})
	f.Add([]byte{5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5, 5})
	f.Add([]byte{1, 16, 32, 48, 64, 80, 96, 112, 128, 144, 160, 176})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 4 || len(data) > 2048 {
			return
		}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  1 * time.Second,
			Alloc: 128 << 20,
			Hang:  10 * time.Second,
		}, func() {
			src := buildARIADoc(data)
			doc, err := html.Parse(strings.NewReader(src), html.ParseOptions{URL: "http://example.test/"})
			if err != nil {
				return
			}
			res := style.NewResolver(doc)
			res.SetMedia(css.MediaEnv{Width: 800, Height: 600, DPR: 1})
			lt := layout.Layout(doc, res, resource.Null{}, layout.Viewport{W: 800, H: 600, DPR: 1})

			const maxNodes = 4000
			tr := New(Options{MaxNodes: maxNodes, Budget: 20000, MaxDepth: 128})
			doc.AddObserver(func(r dom.MutationRecord) {
				tr.NoteMutation(r)
				res.NoteMutation(r)
			})
			doc.AddStateObserver(func(n *dom.Node, c dom.ElementState) {
				tr.NoteState(n, c)
				res.NoteState(n, c)
			})

			hub := a11y.NewHub()
			mirror := hub.NewTree()

			d := &Doc{Doc: doc, Res: res, Layout: lt, LayoutGen: 1}
			focusNode := doc.GetElementByID(fmt.Sprintf("n%d", int(data[0])%12))
			env := &Env{
				Top:         d,
				Focus:       focusNode,
				Scale:       1,
				ViewW:       800,
				ViewH:       600,
				PageFocused: true,
			}
			u1 := tr.Update(env)
			mirror.Apply(u1)
			verifyTreeInvariants(t, tr, mirror, maxNodes)

			// Apply a few fuzzed incremental DOM mutations and verify invariants hold.
			mutateARIADoc(doc, data)
			res.Settle()
			d.Layout = layout.Layout(doc, res, resource.Null{}, layout.Viewport{W: 800, H: 600, DPR: 1})
			d.LayoutGen = 2
			tr.NoteValues()
			u2 := tr.Update(env)
			mirror.Apply(u2)
			verifyTreeInvariants(t, tr, mirror, maxNodes)
		}, data)
	})
}

// FuzzAXTreeRawHTML parses arbitrary fuzzed HTML into an accessibility tree
// and verifies termination, boundedness, and tree invariants.
func FuzzAXTreeRawHTML(f *testing.F) {
	f.Add(`<!doctype html><body><div id=a aria-owns="b">A</div><div id=b aria-owns="a">B</div></body>`, int8(2))
	f.Add(`<!doctype html><body><span id=a aria-labelledby="b">x</span><span id=b aria-labelledby="c">y</span><span id=c aria-labelledby="a">z</span></body>`, int8(3))
	f.Add(`<!doctype html><body><label for=i>L<input id=i aria-labelledby="i"></label><select><optgroup label=g><option>1</optgroup></select></body>`, int8(4))
	f.Add(`<!doctype html><body><div style="display:none" aria-owns="x"></div><button id=x>orphan?</button></body>`, int8(5))

	f.Fuzz(func(t *testing.T, src string, focusIdx int8) {
		if len(src) > 16384 {
			return
		}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  1 * time.Second,
			Alloc: 128 << 20,
			Hang:  10 * time.Second,
		}, func() {
			doc, err := html.Parse(strings.NewReader(src), html.ParseOptions{URL: "http://example.test/"})
			if err != nil {
				return
			}
			res := style.NewResolver(doc)
			res.SetMedia(css.MediaEnv{Width: 800, Height: 600, DPR: 1})
			lt := layout.Layout(doc, res, resource.Null{}, layout.Viewport{W: 800, H: 600, DPR: 1})

			const maxNodes = 4000
			tr := New(Options{MaxNodes: maxNodes, Budget: 20000, MaxDepth: 128})
			hub := a11y.NewHub()
			mirror := hub.NewTree()

			var focus, caret *dom.Node
			idx := 0
			want := int(focusIdx)
			if want < 0 {
				want = -want
			}
			doc.Node.Walk(func(n *dom.Node) bool {
				if idx == want {
					if n.IsElement() {
						focus = n
					} else if n.Type == dom.TextNode {
						caret = n
					}
					return false
				}
				idx++
				return idx < 500
			})

			d := &Doc{Doc: doc, Res: res, Layout: lt, LayoutGen: 1}
			u := tr.Update(&Env{
				Top:         d,
				Focus:       focus,
				Caret:       caret,
				CaretOf:     want,
				Scale:       1,
				ViewW:       800,
				ViewH:       600,
				PageFocused: true,
			})
			mirror.Apply(u)
			verifyTreeInvariants(t, tr, mirror, maxNodes)
		}, src, focusIdx)
	})
}

func buildARIADoc(data []byte) string {
	i := 0
	next := func() byte {
		v := data[i%len(data)]
		i++
		return v
	}
	tags := []string{"div", "span", "button", "a", "p", "input", "label", "select", "table", "ul", "li", "details", "section", "nav", "h2"}
	roles := []string{"", "button", "link", "group", "region", "dialog", "presentation", "none", "textbox", "combobox", "listbox", "option", "slider", "checkbox", "tab", "treeitem", "alert", "status"}
	styles := []string{"", "display:none", "display:contents", "visibility:hidden", "display:inline", "display:block", "display:list-item"}

	nNodes := int(next()%12) + 3
	var sb strings.Builder
	sb.WriteString("<!doctype html><title>Fuzz</title><body>")

	refList := func() string {
		cnt := int(next()%3) + 1
		var parts []string
		for k := 0; k < cnt; k++ {
			parts = append(parts, fmt.Sprintf("n%d", int(next())%nNodes))
		}
		return strings.Join(parts, " ")
	}

	open := 0
	for id := 0; id < nNodes; id++ {
		tag := tags[int(next())%len(tags)]
		fmt.Fprintf(&sb, `<%s id="n%d"`, tag, id)
		if r := roles[int(next())%len(roles)]; r != "" {
			fmt.Fprintf(&sb, ` role="%s"`, r)
		}
		if st := styles[int(next())%len(styles)]; st != "" {
			fmt.Fprintf(&sb, ` style="%s"`, st)
		}
		flags := next()
		if flags&1 != 0 {
			fmt.Fprintf(&sb, ` aria-owns="%s"`, refList())
		}
		if flags&2 != 0 {
			fmt.Fprintf(&sb, ` aria-labelledby="%s"`, refList())
		}
		if flags&4 != 0 {
			fmt.Fprintf(&sb, ` aria-describedby="%s"`, refList())
		}
		if flags&8 != 0 {
			fmt.Fprintf(&sb, ` aria-activedescendant="n%d"`, int(next())%nNodes)
		}
		if flags&16 != 0 {
			sb.WriteString(` aria-hidden="true"`)
		}
		if flags&32 != 0 {
			sb.WriteString(` tabindex="0"`)
		}
		if flags&64 != 0 {
			fmt.Fprintf(&sb, ` aria-label="lbl%d"`, id)
		}
		if tag == "a" {
			sb.WriteString(` href="#x"`)
		} else if tag == "label" {
			fmt.Fprintf(&sb, ` for="n%d"`, int(next())%nNodes)
		} else if tag == "input" {
			types := []string{"text", "checkbox", "radio", "range", "password", "submit"}
			fmt.Fprintf(&sb, ` type="%s" value="v%d"`, types[int(next())%len(types)], id)
		}
		sb.WriteByte('>')
		switch tag {
		case "select":
			sb.WriteString("<option>o1</option><option selected>o2</option></select>")
		case "table":
			sb.WriteString("<caption>C</caption><tr><th>H</th><td>D</td></tr></table>")
		case "details":
			sb.WriteString("<summary>S</summary>body</details>")
		case "input":
			// void element
		default:
			fmt.Fprintf(&sb, "txt%d ", id)
			if next()%3 == 0 && open < 6 {
				open++
			} else {
				fmt.Fprintf(&sb, "</%s>", tag)
			}
		}
	}
	sb.WriteString("</body>")
	return sb.String()
}

// FuzzAXTreeMirrorIncremental focuses on deep incremental DOM/style/state
// mutations and a11y.Mirror consistency (cycle-free, single-parent, no
// dangling children, no orphans, no panics/hangs), checking Mirror directly
// after multiple mutation rounds.
func FuzzAXTreeMirrorIncremental(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12})
	f.Add([]byte{10, 20, 30, 40, 50, 60, 70, 80, 90, 100})
	f.Add([]byte{0x44, 0x33, 0x22, 0x11, 0x00, 0x12, 0x34, 0x56})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 6 || len(data) > 2048 {
			return
		}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  1 * time.Second,
			Alloc: 128 << 20,
			Hang:  10 * time.Second,
		}, func() {
			src := buildARIADocNoOwns(data)
			doc, err := html.Parse(strings.NewReader(src), html.ParseOptions{URL: "http://example.test/"})
			if err != nil {
				return
			}
			res := style.NewResolver(doc)
			res.SetMedia(css.MediaEnv{Width: 800, Height: 600, DPR: 1})
			lt := layout.Layout(doc, res, resource.Null{}, layout.Viewport{W: 800, H: 600, DPR: 1})

			const maxNodes = 4000
			tr := New(Options{MaxNodes: maxNodes, Budget: 20000, MaxDepth: 128})
			doc.AddObserver(func(r dom.MutationRecord) {
				tr.NoteMutation(r)
				res.NoteMutation(r)
			})
			doc.AddStateObserver(func(n *dom.Node, c dom.ElementState) {
				tr.NoteState(n, c)
				res.NoteState(n, c)
			})

			hub := a11y.NewHub()
			mirror := hub.NewTree()
			d := &Doc{Doc: doc, Res: res, Layout: lt, LayoutGen: 1}
			env := &Env{Top: d, Scale: 1, ViewW: 800, ViewH: 600, PageFocused: true}
			mirror.Apply(tr.Update(env))
			verifyMirrorOnly(t, mirror, maxNodes)

			// 3 rounds of incremental mutations + relayouts.
			for round := 0; round < 3; round++ {
				off := (round * 3) % len(data)
				mutateNoOwns(doc, data[off:])
				res.Settle()
				d.Layout = layout.Layout(doc, res, resource.Null{}, layout.Viewport{W: 800, H: 600, DPR: 1})
				d.LayoutGen++
				tr.NoteValues()
				env.Focus = doc.GetElementByID(fmt.Sprintf("n%d", int(data[(off+1)%len(data)])%12))
				mirror.Apply(tr.Update(env))
				verifyMirrorOnly(t, mirror, maxNodes)
			}
		}, data)
	})
}

func verifyMirrorOnly(t *testing.T, m *a11y.Mirror, maxNodes int) {
	t.Helper()
	if m.Len() > maxNodes+128 {
		t.Fatalf("mirror Len()=%d > maxNodes=%d", m.Len(), maxNodes)
	}
	m.Read(func(v a11y.View) {
		doc := v.Doc()
		if doc.Root == 0 {
			t.Fatal("mirror Root is 0")
		}
		mVisited := make(map[a11y.NodeID]bool, m.Len())
		mStack := make(map[a11y.NodeID]bool)
		var dfs func(id, expectedParent a11y.NodeID, depth int)
		dfs = func(id, expectedParent a11y.NodeID, depth int) {
			if depth > 4096 {
				t.Fatalf("mirror depth > 4096 at node %d", id)
			}
			if mStack[id] {
				t.Fatalf("cycle in mirror at node %d", id)
			}
			if mVisited[id] {
				t.Fatalf("node %d reachable more than once in mirror", id)
			}
			nd := v.Node(id)
			if nd == nil {
				t.Fatalf("dangling child ID %d in mirror under parent %d", id, expectedParent)
			}
			if nd.Parent != expectedParent {
				t.Fatalf("mirror node %d Parent=%d != expected %d", id, nd.Parent, expectedParent)
			}
			mVisited[id] = true
			mStack[id] = true
			for _, cid := range nd.Children {
				dfs(cid, id, depth+1)
			}
			delete(mStack, id)
		}
		dfs(doc.Root, 0, 0)
		if len(mVisited) != m.Len() {
			var orphans []string
			for id := a11y.NodeID(1); id <= a11y.NodeID(m.Len()+50); id++ {
				if nd := v.Node(id); nd != nil && !mVisited[id] {
					orphans = append(orphans, fmt.Sprintf("id=%d(role=%s,parent=%d,children=%v)", nd.ID, nd.Role, nd.Parent, nd.Children))
				}
			}
			t.Fatalf("mirror unreachable/orphaned nodes: reachable=%d, m.Len()=%d, root=%d, orphans=%v", len(mVisited), m.Len(), doc.Root, orphans)
		}
	})
}

func buildARIADocNoOwns(data []byte) string {
	i := 0
	next := func() byte {
		v := data[i%len(data)]
		i++
		return v
	}
	tags := []string{"div", "span", "button", "a", "p", "input", "label", "select", "table", "ul", "li", "details", "section", "nav", "h2"}
	roles := []string{"", "button", "link", "group", "region", "dialog", "presentation", "none", "textbox", "combobox", "listbox", "option", "slider", "checkbox", "tab", "treeitem", "alert", "status"}
	styles := []string{"", "display:none", "display:contents", "visibility:hidden", "display:inline", "display:block", "display:list-item"}

	nNodes := int(next()%12) + 3
	var sb strings.Builder
	sb.WriteString("<!doctype html><title>Fuzz</title><body>")
	refList := func() string {
		cnt := int(next()%3) + 1
		var parts []string
		for k := 0; k < cnt; k++ {
			parts = append(parts, fmt.Sprintf("n%d", int(next())%nNodes))
		}
		return strings.Join(parts, " ")
	}
	open := 0
	for id := 0; id < nNodes; id++ {
		tag := tags[int(next())%len(tags)]
		fmt.Fprintf(&sb, `<%s id="n%d"`, tag, id)
		if r := roles[int(next())%len(roles)]; r != "" {
			fmt.Fprintf(&sb, ` role="%s"`, r)
		}
		if st := styles[int(next())%len(styles)]; st != "" {
			fmt.Fprintf(&sb, ` style="%s"`, st)
		}
		flags := next()
		if flags&2 != 0 {
			fmt.Fprintf(&sb, ` aria-labelledby="%s"`, refList())
		}
		if flags&4 != 0 {
			fmt.Fprintf(&sb, ` aria-describedby="%s"`, refList())
		}
		if flags&8 != 0 {
			fmt.Fprintf(&sb, ` aria-activedescendant="n%d"`, int(next())%nNodes)
		}
		if flags&16 != 0 {
			sb.WriteString(` aria-hidden="true"`)
		}
		if flags&32 != 0 {
			sb.WriteString(` tabindex="0"`)
		}
		if flags&64 != 0 {
			fmt.Fprintf(&sb, ` aria-live="polite"`)
		}
		if tag == "a" {
			sb.WriteString(` href="#x"`)
		} else if tag == "label" {
			fmt.Fprintf(&sb, ` for="n%d"`, int(next())%nNodes)
		} else if tag == "input" {
			types := []string{"text", "checkbox", "radio", "range", "password", "submit"}
			fmt.Fprintf(&sb, ` type="%s" value="v%d"`, types[int(next())%len(types)], id)
		}
		sb.WriteByte('>')
		switch tag {
		case "select":
			sb.WriteString("<option>o1</option><option selected>o2</option></select>")
		case "table":
			sb.WriteString("<caption>C</caption><tr><th>H</th><td>D</td></tr></table>")
		case "details":
			sb.WriteString("<summary>S</summary>body</details>")
		case "input":
		default:
			fmt.Fprintf(&sb, "txt%d ", id)
			if next()%3 == 0 && open < 6 {
				open++
			} else {
				fmt.Fprintf(&sb, "</%s>", tag)
			}
		}
	}
	sb.WriteString("</body>")
	return sb.String()
}

func mutateNoOwns(doc *dom.Document, data []byte) {
	if len(data) < 3 {
		return
	}
	target := doc.GetElementByID(fmt.Sprintf("n%d", int(data[0])%12))
	if target == nil {
		return
	}
	switch data[1] % 6 {
	case 0:
		target.SetAttribute("aria-hidden", "true")
	case 1:
		target.RemoveAttribute("aria-hidden")
		target.SetAttribute("style", "display:block")
	case 2:
		target.SetAttribute("style", "display:none")
	case 3:
		target.SetAttribute("aria-labelledby", fmt.Sprintf("n%d", int(data[2])%12))
	case 4:
		target.AppendChild(doc.CreateTextNode("mutated"))
	case 5:
		if target.Parent != nil && target.LocalName != "body" && target.LocalName != "html" {
			target.Remove()
		}
	}
}

// FuzzAXTreeFullBuild fuzzes full accessibility tree construction across rich
// DOM/ARIA/table/select/details/SVG/label/aria-labelledby-cycle structures
// (without triggering the already-confirmed aria-owns duplicate-child or
// incremental refreshBounds bugs) to uncover panics, hangs, cycles, or
// structural corruption deeper in axtree.
func FuzzAXTreeFullBuild(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15})
	f.Add([]byte{0xFF, 0x80, 0x40, 0x20, 0x10, 0x08, 0x04, 0x02, 0x01})
	f.Add([]byte{7, 13, 29, 43, 61, 79, 97, 113, 131, 149, 167, 181})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) < 4 || len(data) > 2048 {
			return
		}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  1 * time.Second,
			Alloc: 128 << 20,
			Hang:  10 * time.Second,
		}, func() {
			src := buildARIADocNoOwns(data)
			doc, err := html.Parse(strings.NewReader(src), html.ParseOptions{URL: "http://example.test/"})
			if err != nil {
				return
			}
			res := style.NewResolver(doc)
			res.SetMedia(css.MediaEnv{Width: 800, Height: 600, DPR: 1})
			lt := layout.Layout(doc, res, resource.Null{}, layout.Viewport{W: 800, H: 600, DPR: 1})

			const maxNodes = 4000
			tr := New(Options{MaxNodes: maxNodes, Budget: 20000, MaxDepth: 128})
			hub := a11y.NewHub()
			mirror := hub.NewTree()
			d := &Doc{Doc: doc, Res: res, Layout: lt, LayoutGen: 1}
			focusNode := doc.GetElementByID(fmt.Sprintf("n%d", int(data[0])%12))
			u := tr.Update(&Env{
				Top:         d,
				Focus:       focusNode,
				Scale:       1,
				ViewW:       800,
				ViewH:       600,
				PageFocused: true,
			})
			mirror.Apply(u)
			verifyTreeInvariants(t, tr, mirror, maxNodes)
		}, data)
	})
}

func mutateARIADoc(doc *dom.Document, data []byte) {
	if len(data) < 3 {
		return
	}
	target := doc.GetElementByID(fmt.Sprintf("n%d", int(data[1])%12))
	if target == nil {
		return
	}
	switch data[2] % 6 {
	case 0:
		target.SetAttribute("aria-owns", fmt.Sprintf("n%d n%d", int(data[0])%12, int(data[len(data)-1])%12))
	case 1:
		target.SetAttribute("aria-hidden", "true")
	case 2:
		target.RemoveAttribute("aria-hidden")
		target.SetAttribute("style", "display:block")
	case 3:
		target.SetAttribute("aria-labelledby", fmt.Sprintf("n%d", int(data[0])%12))
	case 4:
		target.AppendChild(doc.CreateTextNode("mutated"))
	case 5:
		if target.Parent != nil && target.LocalName != "body" && target.LocalName != "html" {
			target.Remove()
		}
	}
}
