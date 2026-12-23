package atspi

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"browser/a11y"
	"browser/internal/geom"
	"browser/platform/internal/dbus"
	"browser/platform/internal/dbus/dbustest"
)

type recHandler struct {
	mu   sync.Mutex
	acts []a11y.Action
}

func (h *recHandler) Do(a a11y.Action) bool {
	h.mu.Lock()
	h.acts = append(h.acts, a)
	h.mu.Unlock()
	return true
}

func (h *recHandler) last() a11y.Action {
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.acts) == 0 {
		return a11y.Action{}
	}
	return h.acts[len(h.acts)-1]
}

// fakeQuerier lays text out at 10 px per rune, 20 px lines, wrapping
// every 6 runes.
type fakeQuerier struct{}

func (fakeQuerier) CharRects(node a11y.NodeID, start, end int) []geom.Rect {
	var out []geom.Rect
	for i := start; i < end; i++ {
		out = append(out, geom.RectXYWH(float64(i%6)*10, float64(i/6)*20+float64(node)*100, 10, 20))
	}
	return out
}
func (fakeQuerier) OffsetAt(node a11y.NodeID, x, y float64) int { return -1 }

// testHub builds a chrome tree (window > web view) with a page tree
// grafted under the web view.
func testHub(t *testing.T) (*a11y.Hub, *a11y.Mirror, *a11y.Mirror, *recHandler) {
	hub := a11y.NewHub()
	chrome := hub.NewTree()
	hub.SetRoot(chrome)
	page := hub.NewTree()
	h := &recHandler{}
	page.SetHandler(h, fakeQuerier{})
	chrome.SetHandler(h, nil)
	chrome.Apply(&a11y.Update{Root: 1, Focus: 3, Nodes: []a11y.Node{
		{ID: 1, Role: a11y.RoleWindow, Name: "Browser", Children: []a11y.NodeID{2, 3}, States: a11y.StateActive,
			Bounds: geom.RectXYWH(0, 0, 800, 600)},
		{ID: 2, Parent: 1, Role: a11y.RoleButton, Name: "Back", Actions: a11y.ActDefault | a11y.ActFocus,
			States: a11y.StateFocusable, Bounds: geom.RectXYWH(0, 0, 30, 30)},
		{ID: 3, Parent: 1, Role: a11y.RoleWebView, ChildTree: page.ID(), Bounds: geom.RectXYWH(0, 40, 800, 560)},
	}})
	page.SetOrigin(0, 40, geom.RectXYWH(0, 40, 800, 560))
	page.Apply(&a11y.Update{Root: 1, Title: "Test page", URL: "http://t.test/", Caret: a11y.Position{Node: 31, Offset: 2},
		Nodes: []a11y.Node{
			{ID: 1, Role: a11y.RoleRootWebArea, Name: "Test page", Children: []a11y.NodeID{10, 20, 30, 40, 50},
				Bounds: geom.RectXYWH(0, 0, 800, 560)},
			{ID: 10, Parent: 1, Role: a11y.RoleHeading, Level: 1, Name: "Title", Children: []a11y.NodeID{11}, Tag: "h1",
				Bounds: geom.RectXYWH(0, 0, 200, 30)},
			{ID: 11, Parent: 10, Role: a11y.RoleStaticText, Name: "Title", Bounds: geom.RectXYWH(0, 0, 50, 30)},
			{ID: 20, Parent: 1, Role: a11y.RoleParagraph, Children: []a11y.NodeID{21, 22, 24}, Tag: "p",
				Bounds: geom.RectXYWH(0, 40, 400, 20)},
			{ID: 21, Parent: 20, Role: a11y.RoleStaticText, Name: "Hello "},
			{ID: 22, Parent: 20, Role: a11y.RoleLink, Name: "world", URL: "http://t.test/w", Children: []a11y.NodeID{23},
				Actions: a11y.ActDefault | a11y.ActFocus, States: a11y.StateFocusable | a11y.StateLinked,
				Bounds: geom.RectXYWH(60, 40, 50, 20)},
			{ID: 23, Parent: 22, Role: a11y.RoleStaticText, Name: "world"},
			{ID: 24, Parent: 20, Role: a11y.RoleStaticText, Name: ". The end of it."},
			{ID: 30, Parent: 1, Role: a11y.RoleTextField, Name: "Name", Value: "abcdef", Children: []a11y.NodeID{31},
				States: a11y.StateFocusable | a11y.StateEditable, Actions: a11y.ActDefault | a11y.ActSetValue,
				Bounds: geom.RectXYWH(0, 80, 200, 20)},
			{ID: 31, Parent: 30, Role: a11y.RoleStaticText, Name: "abcdef"},
			{ID: 40, Parent: 1, Role: a11y.RoleCheckBox, Name: "Agree", States: a11y.StateCheckable | a11y.StateChecked |
				a11y.StateFocusable, Actions: a11y.ActDefault, Bounds: geom.RectXYWH(0, 110, 20, 20)},
			{ID: 50, Parent: 1, Role: a11y.RoleSlider, Name: "Vol", HasRange: true, ValueMin: 0, ValueMax: 10, ValueNow: 3,
				ValueStep: 1, Actions: a11y.ActIncrement, Bounds: geom.RectXYWH(0, 140, 100, 20)},
		}})
	return hub, chrome, page, h
}

func startTest(t *testing.T) (*Bridge, *dbustest.Peer, *a11y.Hub, *a11y.Mirror, *recHandler) {
	bus := dbustest.New(t)
	bus.Handle("org.a11y.atspi.Socket", "Embed", func(p *dbustest.Peer, call *dbus.Message) {
		p.Reply(call, "(so)", dbus.Struct{":1.0", dbus.ObjectPath("/org/a11y/atspi/accessible/root")})
	})
	bus.Handle("org.a11y.atspi.Socket", "Unembed", func(p *dbustest.Peer, call *dbus.Message) { p.Reply(call, "") })
	hub, _, page, h := testHub(t)
	type res struct {
		b   *Bridge
		err error
	}
	ch := make(chan res, 1)
	go func() {
		b, err := Start(hub, Options{AppName: "browser-test", BusAddress: bus.Addr})
		ch <- res{b, err}
	}()
	peer, err := bus.WaitPeer(5 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	r := <-ch
	if r.err != nil {
		t.Fatal(r.err)
	}
	t.Cleanup(r.b.Stop)
	return r.b, peer, hub, page, h
}

func call(t *testing.T, p *dbustest.Peer, path dbus.ObjectPath, iface, member string, sig dbus.Signature, args ...any) *dbus.Message {
	t.Helper()
	m, err := p.Call(path, iface, member, sig, args...)
	if err != nil {
		t.Fatalf("%s %s.%s: %v", path, iface, member, err)
	}
	return m
}

func prop(t *testing.T, p *dbustest.Peer, path dbus.ObjectPath, iface, name string) any {
	t.Helper()
	m := call(t, p, path, ifProps, "Get", "ss", iface, name)
	if m.Type == dbus.TypeError {
		t.Fatalf("Get %s.%s on %s: %v", iface, name, path, m.Body)
	}
	return m.Body[0].(dbus.Variant).Value
}

// walk is a minimal AT-SPI client: it prints the tree the way a screen
// reader reads it (role, name, text of text objects).
func walk(t *testing.T, p *dbustest.Peer, path dbus.ObjectPath, depth int, sb *strings.Builder) {
	t.Helper()
	if depth > 20 {
		t.Fatal("too deep")
	}
	role := call(t, p, path, ifAccessible, "GetRoleName", "").Body[0].(string)
	name := prop(t, p, path, ifAccessible, "Name").(string)
	fmt.Fprintf(sb, "%s%s %q", strings.Repeat("  ", depth), role, name)
	ifs := call(t, p, path, ifAccessible, "GetInterfaces", "").Body[0].([]any)
	for _, i := range ifs {
		if i.(string) == ifText {
			txt := call(t, p, path, ifText, "GetText", "ii", int32(0), int32(-1)).Body[0].(string)
			fmt.Fprintf(sb, " text=%q", strings.ReplaceAll(txt, "\uFFFC", "*"))
		}
	}
	sb.WriteString("\n")
	kids := call(t, p, path, ifAccessible, "GetChildren", "").Body[0].([]any)
	for i, k := range kids {
		ref := k.(dbus.Struct)
		kp := ref[1].(dbus.ObjectPath)
		// parent and index agree with the child list
		par := prop(t, p, kp, ifAccessible, "Parent").(dbus.Struct)
		if par[1].(dbus.ObjectPath) != path {
			t.Errorf("parent of %s is %v, want %s", kp, par[1], path)
		}
		if idx := call(t, p, kp, ifAccessible, "GetIndexInParent", "").Body[0].(int32); int(idx) != i {
			t.Errorf("index of %s = %d, want %d", kp, idx, i)
		}
		walk(t, p, kp, depth+1, sb)
	}
}

func TestWalkTree(t *testing.T) {
	_, peer, hub, _, _ := startTest(t)
	var sb strings.Builder
	walk(t, peer, rootPath, 0, &sb)
	want := `application "browser-test"
  frame "Browser"
    push button "Back"
    filler ""
      document web "Test page" text="*****"
`
	got := sb.String()
	if !strings.HasPrefix(got, want) {
		t.Errorf("tree:\n%s\nwant prefix:\n%s", got, want)
	}
	for _, s := range []string{`heading "Title" text="Title"`, `paragraph "" text="Hello *. The end of it."`,
		`link "world" text="world"`, `entry "Name" text="abcdef"`, `check box "Agree"`, `slider "Vol"`} {
		if !strings.Contains(got, s) {
			t.Errorf("missing %s in\n%s", s, got)
		}
	}
	// a request activates tree building
	time.Sleep(50 * time.Millisecond)
	if !hub.Active() {
		t.Error("hub not activated by a request")
	}
}

func TestInterfaces(t *testing.T) {
	_, peer, _, page, h := startTest(t)
	pid := page.ID()
	path := func(n int) dbus.ObjectPath { return dbus.ObjectPath(fmt.Sprintf("%s/%d_%d", pathPrefix, pid, n)) }

	// states
	st := call(t, peer, path(40), ifAccessible, "GetState", "").Body[0].([]any)
	w0 := st[0].(uint32)
	if w0&(1<<stChecked) == 0 || w0&(1<<stFocusable) == 0 || w0&(1<<stEnabled) == 0 {
		t.Errorf("checkbox states %b", w0)
	}
	// attributes
	attrs := call(t, peer, path(10), ifAccessible, "GetAttributes", "").Body[0].([]dbus.DictEntry)
	found := false
	for _, e := range attrs {
		if e.Key == "level" && e.Value == "1" {
			found = true
		}
	}
	if !found {
		t.Errorf("heading attributes %v", attrs)
	}
	// text: caret in the field, words, lines from geometry
	if c := prop(t, peer, path(30), ifText, "CaretOffset").(int32); c != 2 {
		t.Errorf("caret %d", c)
	}
	r := call(t, peer, path(20), ifText, "GetTextAtOffset", "iu", int32(1), uint32(tbWordStart))
	if r.Body[0].(string) != "Hello " {
		t.Errorf("word %q", r.Body[0])
	}
	r = call(t, peer, path(20), ifText, "GetStringAtOffset", "iu", int32(8), uint32(granLine))
	if s := r.Body[0].(string); s != "The end " && !strings.HasPrefix(s, ".") {
		t.Logf("line at 8: %q %v %v", s, r.Body[1], r.Body[2])
	}
	// hypertext / hyperlink
	if n := call(t, peer, path(20), ifHypertext, "GetNLinks", "").Body[0].(int32); n != 1 {
		t.Errorf("links %d", n)
	}
	if s := prop(t, peer, path(22), ifHyperlink, "StartIndex").(int32); s != 6 {
		t.Errorf("link start %d", s)
	}
	if u := call(t, peer, path(22), ifHyperlink, "GetURI", "i", int32(0)).Body[0].(string); u != "http://t.test/w" {
		t.Errorf("uri %q", u)
	}
	// value
	if v := prop(t, peer, path(50), ifValue, "CurrentValue").(float64); v != 3 {
		t.Errorf("value %v", v)
	}
	call(t, peer, path(50), ifProps, "Set", "ssv", ifValue, "CurrentValue", dbus.MakeVariant(7.0))
	if a := h.last(); a.Kind != a11y.DoSetValue || a.Number != 7 {
		t.Errorf("set value action %+v", a)
	}
	// actions
	if n := call(t, peer, path(22), ifAction, "GetName", "i", int32(0)).Body[0].(string); n != "jump" {
		t.Errorf("action name %q", n)
	}
	call(t, peer, path(22), ifAction, "DoAction", "i", int32(0))
	if a := h.last(); a.Kind != a11y.DoDefault || a.Node != 22 {
		t.Errorf("do action %+v", a)
	}
	// editable text
	call(t, peer, path(30), ifEditableText, "InsertText", "isi", int32(3), "XY", int32(2))
	if a := h.last(); a.Kind != a11y.DoReplaceText || a.Start != 3 || a.End != 3 || a.Str != "XY" {
		t.Errorf("insert %+v", a)
	}
	call(t, peer, path(20), ifText, "SetCaretOffset", "i", int32(8))
	if a := h.last(); a.Kind != a11y.DoSetCaret || a.Node != 24 || a.Start != 1 {
		t.Errorf("caret action %+v", a)
	}
	// extents: page origin is 40 px down
	ext := call(t, peer, path(10), ifComponent, "GetExtents", "u", uint32(1)).Body[0].(dbus.Struct)
	if ext[1].(int32) != 40 || ext[2].(int32) != 200 {
		t.Errorf("extents %v", ext)
	}
	if m := call(t, peer, pathPrefix+"/7_x", ifAccessible, "GetRole", ""); m.Type != dbus.TypeError {
		t.Errorf("bad path served")
	}
	chromeRoot := dbus.ObjectPath(fmt.Sprintf("%s/%d_%d", pathPrefix, 1, 1))
	at := call(t, peer, chromeRoot, ifComponent, "GetAccessibleAtPoint", "iiu", int32(70), int32(85), uint32(1)).Body[0].(dbus.Struct)
	if at[1].(dbus.ObjectPath) != path(22) {
		t.Errorf("hit test %v, want %s", at[1], path(22))
	}
	// hyperlinks have paths of their own (libatspi caches proxies by path)
	lk := call(t, peer, path(20), ifHypertext, "GetLink", "i", int32(0)).Body[0].(dbus.Struct)
	if lk[1].(dbus.ObjectPath) != path(22)+"_h" {
		t.Errorf("link path %v", lk[1])
	}
	lo := call(t, peer, path(22)+"_h", ifHyperlink, "GetObject", "i", int32(0)).Body[0].(dbus.Struct)
	if lo[1].(dbus.ObjectPath) != path(22) {
		t.Errorf("link object %v", lo[1])
	}
	if m := call(t, peer, path(22)+"_h", ifAccessible, "GetRole", ""); m.Type != dbus.TypeError {
		t.Error("hyperlink path serves Accessible")
	}
	// collection: headings and links from the document, in order
	rule := func(role uint32) dbus.Struct {
		roles := []int32{0, 0, 0, 0}
		roles[role/32] |= 1 << (role % 32)
		return dbus.Struct{[]int32{0, 0}, int32(matchAll), map[string]string{}, int32(matchAll), roles, int32(matchAny),
			[]string{}, int32(matchAll), false}
	}
	ms := call(t, peer, path(1), ifCollection, "GetMatches", "(aiia{ss}iaiiasib)uib", rule(roleHeading), uint32(sortCanonical),
		int32(0), true).Body[0].([]any)
	if len(ms) != 1 || ms[0].(dbus.Struct)[1].(dbus.ObjectPath) != path(10) {
		t.Errorf("headings %v", ms)
	}
	ms = call(t, peer, path(1), ifCollection, "GetMatchesFrom", "o(aiia{ss}iaiiasib)uuib", path(10), rule(roleLink),
		uint32(sortCanonical), uint32(treeInorder), int32(1), true).Body[0].([]any)
	if len(ms) != 1 || ms[0].(dbus.Struct)[1].(dbus.ObjectPath) != path(22) {
		t.Errorf("next link %v", ms)
	}
	ms = call(t, peer, path(1), ifCollection, "GetMatchesTo", "o(aiia{ss}iaiiasib)uubib", path(40), rule(roleEntry),
		uint32(sortReverseCanonical), uint32(treeInorder), false, int32(1), true).Body[0].([]any)
	if len(ms) != 1 || ms[0].(dbus.Struct)[1].(dbus.ObjectPath) != path(30) {
		t.Errorf("previous entry %v", ms)
	}
	// document
	attrs = call(t, peer, path(1), ifDocument, "GetAttributes", "").Body[0].([]dbus.DictEntry)
	if len(attrs) == 0 {
		t.Error("no document attributes")
	}
}

// TestHostile sends malformed and out-of-range requests: every one gets
// a reply, nothing panics or hangs.
func TestHostile(t *testing.T) {
	_, peer, _, page, _ := startTest(t)
	pid := page.ID()
	p := dbus.ObjectPath(fmt.Sprintf("%s/%d_%d", pathPrefix, pid, 20))
	cases := []struct {
		path   dbus.ObjectPath
		iface  string
		member string
		sig    dbus.Signature
		args   []any
	}{
		{pathPrefix + "/99_1", ifAccessible, "GetRole", "", nil},
		{pathPrefix + "/1_99999999999999999999", ifAccessible, "GetRole", "", nil},
		{pathPrefix + "/0_0", ifAccessible, "GetRole", "", nil},
		{pathPrefix + "/abc", ifAccessible, "GetRole", "", nil},
		{p, ifAccessible, "GetChildAtIndex", "i", []any{int32(-5)}},
		{p, ifAccessible, "GetChildAtIndex", "i", []any{int32(1 << 30)}},
		{p, ifAccessible, "GetChildAtIndex", "s", []any{"x"}},
		{p, ifText, "GetText", "ii", []any{int32(-100), int32(1 << 30)}},
		{p, ifText, "GetText", "ii", []any{int32(50), int32(2)}},
		{p, ifText, "GetTextAtOffset", "iu", []any{int32(-1), uint32(99)}},
		{p, ifText, "GetTextBeforeOffset", "iu", []any{int32(1 << 30), uint32(tbLineStart)}},
		{p, ifText, "GetTextAfterOffset", "iu", []any{int32(1 << 30), uint32(tbWordStart)}},
		{p, ifText, "GetCharacterExtents", "iu", []any{int32(-3), uint32(0)}},
		{p, ifText, "GetRangeExtents", "iiu", []any{int32(5), int32(-9), uint32(7)}},
		{p, ifText, "SetSelection", "iii", []any{int32(0), int32(-4), int32(1 << 30)}},
		{p, ifText, "GetCharacterAtOffset", "i", []any{int32(1 << 30)}},
		{p, ifText, "NoSuchMethod", "", nil},
		{p, ifEditableText, "InsertText", "isi", []any{int32(-1), strings.Repeat("x", 1<<16), int32(-1)}},
		{p, ifHypertext, "GetLink", "i", []any{int32(-1)}},
		{p, ifSelection, "SelectChild", "i", []any{int32(1 << 30)}},
		{p, ifProps, "Get", "ss", []any{ifAccessible, "NoSuch"}},
		{p, ifProps, "Get", "", nil},
		{p, ifProps, "GetAll", "s", []any{"x.y"}},
		{p, ifProps, "Set", "ssv", []any{ifValue, "CurrentValue", dbus.MakeVariant("nan")}},
		{p, ifComponent, "GetAccessibleAtPoint", "iiu", []any{int32(-1 << 30), int32(1 << 30), uint32(0)}},
		{p, ifAction, "DoAction", "i", []any{int32(99)}},
		{rootPath, ifAccessible, "GetChildAtIndex", "i", []any{int32(7)}},
		{rootPath, ifProps, "Set", "ssv", []any{ifApplication, "Id", dbus.MakeVariant("str")}},
		{p, ifCollection, "GetMatches", "(aiia{ss}iaiiasib)uib", []any{dbus.Struct{[]int32{-1, -1, -1}, int32(99),
			map[string]string{"a": strings.Repeat("x:", 600)}, int32(-1), []int32{-1, -1, -1, -1, -1, -1, -1, -1, -1}, int32(7),
			[]string{"x"}, int32(3), true}, uint32(99), int32(-1), false}},
		{p, ifCollection, "GetMatches", "s", []any{"x"}},
		{p, ifCollection, "GetMatchesFrom", "s", []any{"x"}},
		{p + "_h", ifHyperlink, "GetObject", "i", []any{int32(5)}},
		{rootPath + "_h", ifHyperlink, "GetObject", "i", []any{int32(0)}},
	}
	for _, c := range cases {
		done := make(chan struct{})
		go func() {
			defer close(done)
			if _, err := peer.Call(c.path, c.iface, c.member, c.sig, c.args...); err != nil {
				t.Errorf("%s %s.%s: %v", c.path, c.iface, c.member, err)
			}
		}()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s %s.%s: no reply", c.path, c.iface, c.member)
		}
	}
}

func TestEvents(t *testing.T) {
	b, _, hub, page, _ := startTest(t)
	hub.SetActive(true)
	page.Apply(&a11y.Update{Root: 1, Focus: 22, Nodes: []a11y.Node{
		{ID: 1, Role: a11y.RoleRootWebArea, Children: []a11y.NodeID{20}},
		{ID: 20, Parent: 1, Role: a11y.RoleParagraph, Children: []a11y.NodeID{21, 22}},
		{ID: 21, Parent: 20, Role: a11y.RoleStaticText, Name: "Hello "},
		{ID: 22, Parent: 20, Role: a11y.RoleLink, Name: "world"},
	}})
	var last obj
	have := false
	sigs := b.convert(evBatch{page.ID(), []a11y.Event{
		{Kind: a11y.EventFocus, Node: 22},
		{Kind: a11y.EventTextInserted, Node: 21, Offset: 2, Text: "XY"},
		{Kind: a11y.EventCaretMoved, Node: 21, Offset: 3},
		{Kind: a11y.EventStateChanged, Node: 22, State: a11y.StateDisabled, On: true},
		{Kind: a11y.EventLiveRegionChanged, Node: 20, Text: "Saved", Str: "assertive"},
		{Kind: a11y.EventLoadComplete, Node: 1},
		{Kind: a11y.EventNameChanged, Node: 9999},
	}}, &last, &have)
	var got []string
	for _, s := range sigs {
		got = append(got, fmt.Sprintf("%s:%s:%s:%d:%d", s.path[len(pathPrefix):], s.member, s.detail, s.d1, s.d2))
	}
	pid := page.ID()
	want := []string{
		fmt.Sprintf("/%d_22:StateChanged:focused:1:0", pid),
		fmt.Sprintf("/%d_20:TextChanged:insert:2:2", pid),
		fmt.Sprintf("/%d_20:TextCaretMoved::3:0", pid),
		fmt.Sprintf("/%d_22:StateChanged:enabled:0:0", pid),
		fmt.Sprintf("/%d_22:StateChanged:sensitive:0:0", pid),
		fmt.Sprintf("/%d_20:Announcement::2:0", pid),
		fmt.Sprintf("/%d_1:StateChanged:busy:0:0", pid),
		fmt.Sprintf("/%d_1:LoadComplete::0:0", pid),
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("signals:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// the queue never blocks the source
	for i := 0; i < 10000; i++ {
		b.enqueue(page.ID(), []a11y.Event{{Kind: a11y.EventFocus, Node: 22}})
	}
}

func TestMaps(t *testing.T) {
	for r := a11y.Role(0); r < 400; r++ {
		n := &a11y.Node{Role: r}
		if roleName(atspiRole(n)) == "unknown" && atspiRole(n) != roleUnknown {
			t.Errorf("role %v maps to unnamed %d", r, atspiRole(n))
		}
	}
	for _, p := range []string{"/org/a11y/atspi/accessible/1_2", "/org/a11y/atspi/accessible/root"} {
		if _, ok := parsePath(dbus.ObjectPath(p)); !ok {
			t.Errorf("parse %s", p)
		}
	}
	for _, p := range []string{"/org/a11y/atspi/accessible/1", "/org/a11y/atspi/accessible/1_", "/org/a11y/atspi/accessible/-1_2",
		"/org/a11y/atspi/accessible/1_2_3", "/x"} {
		if _, ok := parsePath(dbus.ObjectPath(p)); ok {
			t.Errorf("parsed %s", p)
		}
	}
}
