//go:build darwin && !ios

package darwin

// NSAccessibility bridge: exposes an a11y.Hub (the browser chrome tree
// plus one tree per tab document) to VoiceOver and other AX clients.
//
// Every exposed a11y node is a BrowserGoAXElement (an
// NSAccessibilityElement subclass created at runtime) implementing the
// NSAccessibility protocol getters in Go; the content view
// (BrowserGoView) returns the top elements as its accessibilityChildren
// and answers hit tests and focus queries. Elements are cached per
// a11y.NodeRef (+1 retained) and released when their node leaves the
// tree. Hub events (delivered on page loops) are queued and turned into
// NSAccessibilityPostNotification calls on the main thread.
//
// Which nodes are exposed, their roles, values and notifications are
// decided by the portable code in a11y_map.go.

import (
	"fmt"
	"os"
	"strconv"
	"sync"

	"github.com/ebitengine/purego"

	"browser/a11y"
)

const (
	axClassName   = "BrowserGoAXElement"
	axMaxElements = 200000 // cached elements per window
	axMaxQueued   = 4096   // event batches waiting for the main thread
)

var (
	axLoadOnce sync.Once
	axLoadErr  error

	nsAXPostNotification         func(element, name uintptr)
	nsAXPostNotificationUserInfo func(element, name, info uintptr)
	nsAXRoleDescription          func(role, subrole uintptr) uintptr
	nsAXUnignoredAncestor        func(element uintptr) uintptr

	axMu      sync.Mutex
	axBridges = map[*Window]*axBridge{}
	axInfo    = map[uintptr]axElemInfo{} // element object -> owner (main thread writes)
)

type axElemInfo struct {
	b   *axBridge
	ref a11y.NodeRef
}

// axBridge is the accessibility state of one window.
type axBridge struct {
	w       *Window
	hub     *a11y.Hub
	webArea bool
	unsub   func()

	// main thread only
	elems     map[a11y.NodeRef]uintptr
	activated bool
	stopped   bool

	qmu      sync.Mutex
	queue    []axBatch
	queued   bool
	overflow bool
}

type axBatch struct {
	tree a11y.TreeID
	evs  []a11y.Event
}

func axLoad() error {
	axLoadOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				axLoadErr = fmt.Errorf("darwin: binding NSAccessibility: %v", r)
			}
		}()
		if err := load(); err != nil {
			axLoadErr = err
			return
		}
		h, err := purego.Dlopen(fwAppKit, purego.RTLD_NOW|purego.RTLD_GLOBAL)
		if err != nil {
			axLoadErr = err
			return
		}
		for _, f := range []struct {
			p    any
			name string
		}{
			{&nsAXPostNotification, "NSAccessibilityPostNotification"},
			{&nsAXPostNotificationUserInfo, "NSAccessibilityPostNotificationWithUserInfo"},
			{&nsAXRoleDescription, "NSAccessibilityRoleDescription"},
			{&nsAXUnignoredAncestor, "NSAccessibilityUnignoredAncestor"},
		} {
			s, err := purego.Dlsym(h, f.name)
			if err != nil || s == 0 {
				axLoadErr = fmt.Errorf("darwin: missing symbol %s", f.name)
				return
			}
			purego.RegisterFunc(f.p, s)
		}
		if _, err := defineClass(axClassName, "NSAccessibilityElement", nil, axElementMethods()); err != nil {
			axLoadErr = err
		}
	})
	return axLoadErr
}

// SetAccessibility exposes hub to VoiceOver for this window
// (platform.Accessible). The hub becomes Active when an AX client first
// asks the window for its contents. stop detaches it (idempotent).
func (w *Window) SetAccessibility(hub *a11y.Hub, appName string) (stop func(), err error) {
	if hub == nil {
		return func() {}, fmt.Errorf("darwin: nil accessibility hub")
	}
	if err := axLoad(); err != nil {
		return func() {}, err
	}
	b := &axBridge{w: w, hub: hub, elems: map[a11y.NodeRef]uintptr{},
		webArea: os.Getenv("BROWSER_DARWIN_AX_WEBAREA") != "0"}
	if err := mainSync(func() {
		axMu.Lock()
		old := axBridges[w]
		axBridges[w] = b
		axMu.Unlock()
		if old != nil {
			old.shutdown()
		}
	}); err != nil {
		return func() {}, err
	}
	b.unsub = hub.Subscribe(b.enqueue)
	var once sync.Once
	return func() {
		once.Do(func() {
			b.unsub()
			_ = mainSync(func() {
				axMu.Lock()
				if axBridges[w] == b {
					delete(axBridges, w)
				}
				axMu.Unlock()
				b.shutdown()
				if w.view != 0 {
					nsAXPostNotification(w.view, nsString(axNoteLayout))
				}
			})
		})
	}, nil
}

func axBridgeFor(w *Window) *axBridge {
	if w == nil {
		return nil
	}
	axMu.Lock()
	defer axMu.Unlock()
	return axBridges[w]
}

// shutdown releases every element (main thread).
func (b *axBridge) shutdown() {
	b.stopped = true
	axMu.Lock()
	for ref, obj := range b.elems {
		delete(axInfo, obj)
		delete(b.elems, ref)
		release(obj)
	}
	axMu.Unlock()
}

// activate marks the hub active on the first AX client request.
func (b *axBridge) activate() {
	if b.activated || b.stopped {
		return
	}
	b.activated = true
	b.hub.SetActive(true)
}

// element returns the (cached) element of ref; 0 when the cache is full.
func (b *axBridge) element(ref a11y.NodeRef) uintptr {
	if obj := b.elems[ref]; obj != 0 {
		return obj
	}
	if len(b.elems) >= axMaxElements {
		b.sweep()
		if len(b.elems) >= axMaxElements {
			return 0
		}
	}
	obj := allocInit(axClassName)
	if obj == 0 {
		return 0
	}
	b.elems[ref] = obj
	axMu.Lock()
	axInfo[obj] = axElemInfo{b, ref}
	axMu.Unlock()
	return obj
}

// sweep releases the elements of nodes that left the hub (main thread).
func (b *axBridge) sweep() {
	for ref, obj := range b.elems {
		if m := b.hub.Tree(ref.Tree); m != nil && m.Has(ref.Node) {
			continue
		}
		nsAXPostNotification(obj, nsString(axNoteDestroyed))
		delete(b.elems, ref)
		axMu.Lock()
		delete(axInfo, obj)
		axMu.Unlock()
		release(obj)
	}
}

// array returns an autoreleased NSArray of the elements of refs.
func (b *axBridge) array(refs []a11y.NodeRef) uintptr {
	arr := msg(class("NSMutableArray"), "arrayWithCapacity:", uint64(len(refs)))
	if arr == 0 {
		return 0
	}
	for _, r := range refs {
		if obj := b.element(r); obj != 0 {
			msg(arr, "addObject:", obj)
		}
	}
	return arr
}

// screenRect converts window device pixels to screen points (main
// thread).
func (b *axBridge) screenRect(x0, y0, x1, y1 float64) nsRect {
	w := b.w
	if w.view == 0 || w.nswin == 0 {
		return nsRect{}
	}
	w.mu.Lock()
	s := w.scale
	w.mu.Unlock()
	if s <= 0 {
		s = 1
	}
	p := nsRect{x0 / s, y0 / s, (x1 - x0) / s, (y1 - y0) / s}
	wr := sendRect(w.view, sel("convertRect:toView:"), p, uintptr(0))
	return sendRect(w.nswin, sel("convertRectToScreen:"), wr)
}

// windowPoint converts a screen point to window device pixels (main
// thread).
func (b *axBridge) windowPoint(p nsPoint) (float64, float64, bool) {
	w := b.w
	if w.view == 0 || w.nswin == 0 || !msgBool(w.nswin, "respondsToSelector:", sel("convertPointFromScreen:")) {
		return 0, 0, false
	}
	wp := sendPoint(w.nswin, sel("convertPointFromScreen:"), p)
	vp := sendPoint(w.view, sel("convertPoint:fromView:"), wp, uintptr(0))
	w.mu.Lock()
	s := w.scale
	w.mu.Unlock()
	if s <= 0 {
		s = 1
	}
	return vp.X * s, vp.Y * s, true
}

// --- events ----------------------------------------------------------------

// enqueue receives hub events on the source's goroutine (never blocks).
func (b *axBridge) enqueue(t a11y.TreeID, evs []a11y.Event) {
	b.qmu.Lock()
	if len(b.queue) < axMaxQueued {
		b.queue = append(b.queue, axBatch{t, append([]a11y.Event(nil), evs...)})
	} else {
		b.overflow = true
	}
	post := !b.queued
	b.queued = true
	b.qmu.Unlock()
	if post {
		mainAsync(b.drain)
	}
}

// drain posts the queued notifications (main thread).
func (b *axBridge) drain() {
	b.qmu.Lock()
	q, over := b.queue, b.overflow
	b.queue, b.overflow, b.queued = nil, false, false
	b.qmu.Unlock()
	if b.stopped || !b.activated {
		return
	}
	sweep := over
	layout := over
	for _, batch := range q {
		for _, n := range axNotes(batch.evs) {
			if n.Sweep {
				sweep = true
			}
			if n.Name == axNoteLayout && n.Window {
				layout = true
				continue
			}
			b.post(batch.tree, n)
		}
	}
	if sweep {
		b.sweep()
	}
	if layout && b.w.view != 0 {
		nsAXPostNotification(b.w.view, nsString(axNoteLayout))
	}
}

func (b *axBridge) post(tree a11y.TreeID, n axNote) {
	if n.Announcement != "" {
		target := b.w.nswin
		if target == 0 {
			return
		}
		info := msg(class("NSMutableDictionary"), "dictionary")
		if info == 0 {
			return
		}
		msg(info, "setObject:forKey:", nsString(truncateUTF8(n.Announcement, 4096)), nsString("AXAnnouncementKey"))
		msg(info, "setObject:forKey:", msg(class("NSNumber"), "numberWithLongLong:", int64(n.Priority)), nsString("AXPriorityKey"))
		nsAXPostNotificationUserInfo(target, nsString(n.Name), info)
		return
	}
	if n.Window {
		if b.w.view != 0 {
			nsAXPostNotification(b.w.view, nsString(n.Name))
		}
		return
	}
	ref := a11y.NodeRef{Tree: tree, Node: n.Node}
	ref, ok := axExposedSelfOrAncestor(b.hub, ref)
	if !ok {
		return
	}
	obj := b.elems[ref]
	if obj == 0 && n.Name == axNoteFocus {
		obj = b.element(ref)
	}
	if obj == 0 {
		return // never vended: the AX client does not know it
	}
	nsAXPostNotification(obj, nsString(n.Name))
}

// --- content view overrides --------------------------------------------------

func axViewMethods() []method {
	return []method{
		{"accessibilityChildren", viewAXChildren, "@@:"},
		{"accessibilityHitTest:", viewAXHitTest, "@@:" + encPoint},
		{"accessibilityFocusedUIElement", viewAXFocused, "@@:"},
	}
}

func viewSuper(self uintptr) *objcSuper {
	return &objcSuper{receiver: self, superClass: class("NSView")}
}

func viewAXChildren(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityChildren")
	b := axBridgeFor(windowFor(self))
	if b == nil || b.stopped {
		return sendSuper(viewSuper(self), sel("accessibilityChildren"))
	}
	b.activate()
	return b.array(axRoots(b.hub))
}

func viewAXHitTest(self, cmd uintptr, p nsPoint) uintptr {
	defer recoverCallback("accessibilityHitTest:")
	b := axBridgeFor(windowFor(self))
	if b == nil || b.stopped {
		return sendSuper(viewSuper(self), sel("accessibilityHitTest:"), p)
	}
	b.activate()
	return b.hitTest(p, self)
}

func viewAXFocused(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityFocusedUIElement")
	b := axBridgeFor(windowFor(self))
	if b == nil || b.stopped {
		return sendSuper(viewSuper(self), sel("accessibilityFocusedUIElement"))
	}
	b.activate()
	return b.focused(self)
}

func (b *axBridge) hitTest(p nsPoint, fallback uintptr) uintptr {
	x, y, ok := b.windowPoint(p)
	if !ok {
		return fallback
	}
	ref, ok := axHitTest(b.hub, x, y)
	if !ok {
		return fallback
	}
	if obj := b.element(ref); obj != 0 {
		return obj
	}
	return fallback
}

func (b *axBridge) focused(fallback uintptr) uintptr {
	ref, ok := axFocus(b.hub)
	if !ok {
		return fallback
	}
	if obj := b.element(ref); obj != 0 {
		return obj
	}
	return fallback
}

// --- element class -----------------------------------------------------------

func axElementMethods() []method {
	obj := "@@:"
	bl := "B@:"
	return []method{
		{"accessibilityRole", axRoleCB, obj},
		{"accessibilitySubrole", axSubroleCB, obj},
		{"accessibilityRoleDescription", axRoleDescCB, obj},
		{"accessibilityLabel", axLabelCB, obj},
		{"accessibilityValue", axValueCB, obj},
		{"accessibilityHelp", axHelpCB, obj},
		{"accessibilityPlaceholderValue", axPlaceholderCB, obj},
		{"accessibilityURL", axURLCB, obj},
		{"accessibilityMinValue", axMinCB, obj},
		{"accessibilityMaxValue", axMaxCB, obj},
		{"accessibilityFrame", axFrameCB, encRect + "@:"},
		{"accessibilityParent", axParentCB, obj},
		{"accessibilityChildren", axChildrenCB, obj},
		{"accessibilityWindow", axWindowCB, obj},
		{"accessibilityTopLevelUIElement", axWindowCB, obj},
		{"accessibilityHitTest:", axElemHitTestCB, "@@:" + encPoint},
		{"accessibilityFocusedUIElement", axElemFocusedCB, obj},
		{"isAccessibilityElement", axIsElementCB, bl},
		{"isAccessibilityEnabled", axStateCB(func(n *a11y.Node) bool { return !n.States.Has(a11y.StateDisabled) }), bl},
		{"isAccessibilityFocused", axIsFocusedCB, bl},
		{"isAccessibilitySelected", axStateCB(func(n *a11y.Node) bool { return n.States.Has(a11y.StateSelected) }), bl},
		{"isAccessibilityExpanded", axStateCB(func(n *a11y.Node) bool { return n.States.Has(a11y.StateExpanded) }), bl},
		{"isAccessibilityRequired", axStateCB(func(n *a11y.Node) bool { return n.States.Has(a11y.StateRequired) }), bl},
		{"isAccessibilitySelectorAllowed:", axSelectorAllowedCB, "B@::"},
		{"setAccessibilityFocused:", axSetFocusedCB, "v@:B"},
		{"setAccessibilityValue:", axSetValueCB, "v@:@"},
		{"accessibilityPerformPress", axActionCB(a11y.DoDefault), bl},
		{"accessibilityPerformIncrement", axActionCB(a11y.DoIncrement), bl},
		{"accessibilityPerformDecrement", axActionCB(a11y.DoDecrement), bl},
		{"accessibilityPerformShowMenu", axActionCB(a11y.DoShowContextMenu), bl},
		{"accessibilityNumberOfCharacters", axNumCharsCB, "q@:"},
		{"accessibilitySelectedTextRange", axSelRangeCB, encRange + "@:"},
		{"setAccessibilitySelectedTextRange:", axSetSelRangeCB, "v@:" + encRange},
		{"accessibilitySelectedText", axSelTextCB, obj},
		{"accessibilityStringForRange:", axStringForRangeCB, "@@:" + encRange},
		{"accessibilityVisibleCharacterRange", axVisibleRangeCB, encRange + "@:"},
		{"accessibilityInsertionPointLineNumber", axLineCB, "q@:"},
	}
}

// axLookup resolves an element object to its bridge and node.
func axLookup(self uintptr) (*axBridge, a11y.NodeRef, a11y.Node, bool) {
	axMu.Lock()
	info, ok := axInfo[self]
	axMu.Unlock()
	if !ok || info.b.stopped {
		return nil, a11y.NodeRef{}, a11y.Node{}, false
	}
	_, n, ok := axNode(info.b.hub, info.ref)
	if !ok {
		return nil, a11y.NodeRef{}, a11y.Node{}, false
	}
	return info.b, info.ref, n, true
}

func axStr(s string) uintptr {
	if s == "" {
		return 0
	}
	return nsString(truncateUTF8(s, 1<<20))
}

func axRoleCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityRole")
	b, _, n, ok := axLookup(self)
	if !ok {
		return nsString("AXUnknown")
	}
	r, _ := axRole(&n, b.webArea)
	return nsString(r)
}

func axSubroleCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilitySubrole")
	b, _, n, ok := axLookup(self)
	if !ok {
		return 0
	}
	_, s := axRole(&n, b.webArea)
	return axStr(s)
}

func axRoleDescCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityRoleDescription")
	b, _, n, ok := axLookup(self)
	if !ok {
		return 0
	}
	r, s := axRole(&n, b.webArea)
	if d := axRoleDescription(&n, r, s); d != "" {
		return nsString(d)
	}
	sub := uintptr(0)
	if s != "" {
		sub = nsString(s)
	}
	return nsAXRoleDescription(nsString(r), sub)
}

func axLabelCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityLabel")
	_, _, n, ok := axLookup(self)
	if !ok {
		return 0
	}
	return axStr(axLabel(&n))
}

func axHelpCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityHelp")
	_, _, n, ok := axLookup(self)
	if !ok {
		return 0
	}
	return axStr(n.Description)
}

func axPlaceholderCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityPlaceholderValue")
	_, _, n, ok := axLookup(self)
	if !ok {
		return 0
	}
	return axStr(n.Placeholder)
}

func axURLCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityURL")
	_, _, n, ok := axLookup(self)
	if !ok || n.URL == "" || (n.Role != a11y.RoleLink && n.Role != a11y.RoleRootWebArea) {
		return 0
	}
	return msg(class("NSURL"), "URLWithString:", nsString(truncateUTF8(n.URL, 1<<16)))
}

func axNumber(v axValue) uintptr {
	switch v.Kind {
	case axValueInt:
		return msg(class("NSNumber"), "numberWithLongLong:", v.I)
	case axValueFloat:
		return msg(class("NSNumber"), "numberWithDouble:", v.F)
	case axValueString:
		return nsString(truncateUTF8(v.S, 1<<20))
	}
	return 0
}

func axValueCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityValue")
	_, _, n, ok := axLookup(self)
	if !ok {
		return 0
	}
	return axNumber(axValueOf(&n))
}

func axMinCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityMinValue")
	_, _, n, ok := axLookup(self)
	if !ok || !n.HasRange {
		return 0
	}
	return axNumber(axValue{Kind: axValueFloat, F: n.ValueMin})
}

func axMaxCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityMaxValue")
	_, _, n, ok := axLookup(self)
	if !ok || !n.HasRange {
		return 0
	}
	return axNumber(axValue{Kind: axValueFloat, F: n.ValueMax})
}

func axFrameCB(self, cmd uintptr) (r nsRect) {
	defer recoverCallback("accessibilityFrame")
	b, ref, _, ok := axLookup(self)
	if !ok {
		return r
	}
	x0, y0, x1, y1, ok := axWindowRect(b.hub, ref)
	if !ok {
		return r
	}
	return b.screenRect(x0, y0, x1, y1)
}

func axParentCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityParent")
	b, ref, _, ok := axLookup(self)
	if !ok {
		return 0
	}
	if p, ok := axParent(b.hub, ref); ok {
		if obj := b.element(p); obj != 0 {
			return obj
		}
	}
	if b.w.view == 0 {
		return 0
	}
	return nsAXUnignoredAncestor(b.w.view)
}

func axChildrenCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityChildren")
	b, ref, _, ok := axLookup(self)
	if !ok {
		return msg(class("NSArray"), "array")
	}
	return b.array(axChildren(b.hub, ref))
}

func axWindowCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityWindow")
	b, _, _, ok := axLookup(self)
	if !ok {
		return 0
	}
	return b.w.nswin
}

func axElemHitTestCB(self, cmd uintptr, p nsPoint) uintptr {
	defer recoverCallback("accessibilityHitTest:")
	b, _, _, ok := axLookup(self)
	if !ok {
		return self
	}
	return b.hitTest(p, self)
}

func axElemFocusedCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilityFocusedUIElement")
	b, _, _, ok := axLookup(self)
	if !ok {
		return self
	}
	return b.focused(self)
}

func axIsElementCB(self, cmd uintptr) bool {
	defer recoverCallback("isAccessibilityElement")
	_, _, _, ok := axLookup(self)
	return ok
}

func axStateCB(f func(n *a11y.Node) bool) func(self, cmd uintptr) bool {
	return func(self, cmd uintptr) (v bool) {
		defer recoverCallback("isAccessibility*")
		_, _, n, ok := axLookup(self)
		return ok && f(&n)
	}
}

func axIsFocusedCB(self, cmd uintptr) bool {
	defer recoverCallback("isAccessibilityFocused")
	b, ref, _, ok := axLookup(self)
	if !ok {
		return false
	}
	f, ok := axFocus(b.hub)
	return ok && f == ref
}

func axSelectorAllowedCB(self, cmd, selector uintptr) bool {
	defer recoverCallback("isAccessibilitySelectorAllowed:")
	_, _, n, ok := axLookup(self)
	if !ok {
		return false
	}
	return axSelectorAllowed(&n, selName(selector))
}

func axSetFocusedCB(self, cmd uintptr, on bool) {
	defer recoverCallback("setAccessibilityFocused:")
	b, ref, _, ok := axLookup(self)
	if !ok || !on {
		return
	}
	if m := b.hub.Tree(ref.Tree); m != nil {
		m.Do(a11y.Action{Kind: a11y.DoFocus, Node: ref.Node})
	}
}

func axSetValueCB(self, cmd, value uintptr) {
	defer recoverCallback("setAccessibilityValue:")
	b, ref, n, ok := axLookup(self)
	if !ok || value == 0 {
		return
	}
	s := truncateUTF8(goString(msg(value, "description")), 1<<20)
	a := a11y.Action{Kind: a11y.DoSetValue, Node: ref.Node, Str: s}
	if n.HasRange {
		if f, err := strconv.ParseFloat(s, 64); err == nil {
			a.Number = f
		}
	}
	if m := b.hub.Tree(ref.Tree); m != nil {
		m.Do(a)
	}
}

func axActionCB(kind a11y.ActionKind) func(self, cmd uintptr) bool {
	return func(self, cmd uintptr) bool {
		defer recoverCallback("accessibilityPerform*")
		b, ref, _, ok := axLookup(self)
		if !ok {
			return false
		}
		m := b.hub.Tree(ref.Tree)
		return m != nil && m.Do(a11y.Action{Kind: kind, Node: ref.Node})
	}
}

func axTextOf(self uintptr) (*axBridge, a11y.NodeRef, a11y.Node, string, bool) {
	b, ref, n, ok := axLookup(self)
	if !ok || !axIsText(&n) {
		return nil, ref, n, "", false
	}
	return b, ref, n, axText(&n), true
}

func axNumCharsCB(self, cmd uintptr) int64 {
	defer recoverCallback("accessibilityNumberOfCharacters")
	_, _, _, s, ok := axTextOf(self)
	if !ok {
		return 0
	}
	return int64(axUTF16Len(s))
}

func axSelRangeCB(self, cmd uintptr) (r nsRange) {
	defer recoverCallback("accessibilitySelectedTextRange")
	b, ref, n, s, ok := axTextOf(self)
	if !ok {
		return r
	}
	m := b.hub.Tree(ref.Tree)
	if m == nil {
		return r
	}
	start, length := axSelection(&n, m.Doc())
	u0 := axRunesToUTF16(s, start)
	u1 := axRunesToUTF16(s, start+length)
	return nsRange{uint64(u0), uint64(u1 - u0)}
}

func axSetSelRangeCB(self, cmd uintptr, r nsRange) {
	defer recoverCallback("setAccessibilitySelectedTextRange:")
	b, ref, n, s, ok := axTextOf(self)
	if !ok || n.Role == a11y.RoleStaticText {
		return
	}
	const lim = 1 << 30
	loc, l := r.Loc, r.Len
	if loc > lim || l > lim {
		return
	}
	start := axUTF16ToRunes(s, int(loc))
	end := axUTF16ToRunes(s, int(loc+l))
	if m := b.hub.Tree(ref.Tree); m != nil {
		m.Do(a11y.Action{Kind: a11y.DoSetSelection, Node: ref.Node, Start: start, End: end})
	}
}

func axSelTextCB(self, cmd uintptr) uintptr {
	defer recoverCallback("accessibilitySelectedText")
	b, ref, n, s, ok := axTextOf(self)
	if !ok {
		return 0
	}
	m := b.hub.Tree(ref.Tree)
	if m == nil {
		return 0
	}
	start, length := axSelection(&n, m.Doc())
	r := []rune(s)
	if start > len(r) {
		start = len(r)
	}
	end := min(start+length, len(r))
	return nsString(string(r[start:end]))
}

func axStringForRangeCB(self, cmd uintptr, r nsRange) uintptr {
	defer recoverCallback("accessibilityStringForRange:")
	_, _, _, s, ok := axTextOf(self)
	if !ok {
		return 0
	}
	return nsString(axSubstringUTF16(s, r.Loc, r.Len))
}

func axVisibleRangeCB(self, cmd uintptr) (r nsRange) {
	defer recoverCallback("accessibilityVisibleCharacterRange")
	_, _, _, s, ok := axTextOf(self)
	if !ok {
		return r
	}
	return nsRange{0, uint64(axUTF16Len(s))}
}

func axLineCB(self, cmd uintptr) int64 {
	defer recoverCallback("accessibilityInsertionPointLineNumber")
	b, ref, n, s, ok := axTextOf(self)
	if !ok {
		return 0
	}
	m := b.hub.Tree(ref.Tree)
	if m == nil {
		return 0
	}
	start, _ := axSelection(&n, m.Doc())
	return int64(axLineOf(s, start))
}
