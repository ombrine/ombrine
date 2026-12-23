package atspi

import (
	"time"

	"browser/a11y"
	"browser/platform/internal/dbus"
)

// evActivated is a bridge-internal event: the hub became active.
const evActivated a11y.EventKind = 250

type evBatch struct {
	tree a11y.TreeID
	evs  []a11y.Event
}

// enqueue is the hub subscriber: it runs on the goroutine applying an
// update and must not block, so it copies the events into a bounded
// queue (dropping when the bus is slower than the page).
func (b *Bridge) enqueue(t a11y.TreeID, evs []a11y.Event) {
	if len(evs) == 0 {
		return
	}
	if t != 0 && !b.hub.Active() {
		return
	}
	if len(evs) > maxEventQueue {
		evs = evs[:maxEventQueue]
	}
	cp := make([]a11y.Event, len(evs))
	copy(cp, evs)
	select {
	case b.evq <- evBatch{t, cp}:
	default:
	}
}

// signal is one D-Bus signal to emit.
type signal struct {
	path   dbus.ObjectPath
	iface  string
	member string
	detail string
	d1, d2 int32
	data   dbus.Variant
}

const (
	evObject   = "org.a11y.atspi.Event.Object"
	evWindow   = "org.a11y.atspi.Event.Window"
	evDocument = "org.a11y.atspi.Event.Document"
)

func (b *Bridge) emitLoop() {
	defer b.wg.Done()
	var lastFocus obj
	haveFocus := false
	for {
		select {
		case <-b.stop:
			return
		case bt := <-b.evq:
			var sigs []signal
			if bt.tree == 0 {
				sigs = b.activationSignals()
			} else {
				sigs = b.convert(bt, &lastFocus, &haveFocus)
			}
			for _, s := range sigs {
				select {
				case <-b.stop:
					return
				default:
				}
				props := map[string]dbus.Variant{}
				b.conn.Emit(s.path, s.iface, s.member, "siiva{sv}", s.detail, s.d1, s.d2, s.data, props)
			}
		}
	}
}

func strVar(s string) dbus.Variant { return dbus.Variant{Sig: "s", Value: s} }
func intVar(i int32) dbus.Variant  { return dbus.Variant{Sig: "i", Value: i} }

// activationSignals announce the window to a newly listening assistive
// technology (window:activate on the chrome's window if it is active).
func (b *Bridge) activationSignals() []signal {
	// the ui builds the chrome tree once the hub is active: wait for it
	// (bounded), then announce the window
	kids := b.rootChildren()
	for i := 0; len(kids) == 0 && i < 60; i++ {
		select {
		case <-b.stop:
			return nil
		case <-time.After(50 * time.Millisecond):
		}
		kids = b.rootChildren()
	}
	var out []signal
	for i, k := range kids {
		out = append(out, signal{path: rootPath, iface: evObject, member: "ChildrenChanged", detail: "add", d1: int32(i),
			data: dbus.Variant{Sig: "(so)", Value: b.ref(k)}})
	}
	for _, k := range kids {
		m := b.hub.Tree(k.tree)
		if m == nil {
			continue
		}
		n, ok := m.Node(k.node)
		if !ok {
			continue
		}
		if n.States.Has(a11y.StateActive) || n.States.Has(a11y.StateFocused) {
			out = append(out, signal{path: b.path(k), iface: evWindow, member: "Activate", detail: "", data: strVar(n.Name)})
		}
	}
	return out
}

// convert maps model events to AT-SPI signals, reading the tree once.
func (b *Bridge) convert(bt evBatch, lastFocus *obj, haveFocus *bool) []signal {
	mr := b.hub.Tree(bt.tree)
	if mr == nil {
		return nil
	}
	var out []signal
	// Whether the focus is in this tree reads the hosts' mirrors: do it
	// before locking mr (lock order: host tree, then grafted tree).
	inFocus := true
	for _, e := range bt.evs {
		if e.Kind == a11y.EventFocus {
			inFocus = b.treeFocused(bt.tree)
			break
		}
	}
	mr.Read(func(v a11y.View) {
		for _, e := range bt.evs {
			n := v.Node(e.Node)
			if n == nil {
				continue
			}
			o := obj{tree: bt.tree, node: e.Node}
			if isLeafText(n) && n.Parent != 0 {
				o.node = n.Parent
			}
			p := b.path(o)
			switch e.Kind {
			case a11y.EventFocus:
				if n.ChildTree != 0 {
					// focus on a web view: the page's focused node
					if ct := b.hub.Tree(n.ChildTree); ct != nil && n.ChildTree != bt.tree {
						d := ct.Doc()
						f := d.Focus
						if f == 0 {
							f = d.Root
						}
						if f != 0 {
							o = obj{tree: n.ChildTree, node: f}
							p = b.path(o)
						}
					}
				} else if !inFocus {
					continue // a background page moved its focus
				}
				if *haveFocus && *lastFocus != o {
					out = append(out, signal{path: b.path(*lastFocus), iface: evObject, member: "StateChanged",
						detail: "focused", d1: 0, data: intVar(0)})
				}
				*lastFocus, *haveFocus = o, true
				out = append(out, signal{path: p, iface: evObject, member: "StateChanged", detail: "focused", d1: 1,
					data: intVar(0)})
			case a11y.EventStateChanged:
				st := stateOf(e.State)
				if st < 0 {
					continue
				}
				on := e.On
				if e.State == a11y.StateDisabled || e.State == a11y.StateOffscreen {
					on = !on
				}
				d1 := int32(0)
				if on {
					d1 = 1
				}
				out = append(out, signal{path: p, iface: evObject, member: "StateChanged", detail: stateNames[st], d1: d1,
					data: intVar(0)})
				if e.State == a11y.StateDisabled {
					out = append(out, signal{path: p, iface: evObject, member: "StateChanged", detail: "sensitive", d1: d1,
						data: intVar(0)})
				}
				if e.State == a11y.StateActive && n.Role == a11y.RoleWindow {
					mem := "Deactivate"
					if e.On {
						mem = "Activate"
					}
					out = append(out, signal{path: p, iface: evWindow, member: mem, data: strVar(n.Name)})
				}
			case a11y.EventChildrenChanged:
				c := v.Node(e.Child)
				if e.On && (c == nil || isLeafText(c)) {
					continue
				}
				if !e.On && c != nil && isLeafText(c) {
					continue
				}
				det := "remove"
				if e.On {
					det = "add"
				}
				out = append(out, signal{path: p, iface: evObject, member: "ChildrenChanged", detail: det,
					d1: int32(clampInt(e.Index, 0, 1<<30)), data: dbus.Variant{Sig: "(so)", Value: b.ref(obj{tree: bt.tree, node: e.Child})}})
			case a11y.EventTextInserted, a11y.EventTextRemoved:
				id, off := v.ExposedObject(a11y.Position{Node: e.Node, Offset: e.Offset})
				det := "insert"
				if e.Kind == a11y.EventTextRemoved {
					det = "delete"
				}
				t := clip(e.Text, 1<<16)
				out = append(out, signal{path: b.path(obj{tree: bt.tree, node: id}), iface: evObject, member: "TextChanged",
					detail: det, d1: int32(off), d2: int32(len([]rune(t))), data: strVar(t)})
			case a11y.EventCaretMoved:
				id, off := v.ExposedObject(a11y.Position{Node: e.Node, Offset: e.Offset})
				out = append(out, signal{path: b.path(obj{tree: bt.tree, node: id}), iface: evObject, member: "TextCaretMoved",
					d1: int32(off), data: intVar(0)})
			case a11y.EventTextSelectionChanged:
				out = append(out, signal{path: p, iface: evObject, member: "TextSelectionChanged", data: intVar(0)})
			case a11y.EventNameChanged:
				out = append(out, signal{path: p, iface: evObject, member: "PropertyChange", detail: "accessible-name",
					data: strVar(clip(n.Name, 1<<16))})
			case a11y.EventDescriptionChanged:
				out = append(out, signal{path: p, iface: evObject, member: "PropertyChange", detail: "accessible-description",
					data: strVar(clip(n.Description, 1<<16))})
			case a11y.EventValueChanged:
				if n.HasRange {
					out = append(out, signal{path: p, iface: evObject, member: "PropertyChange", detail: "accessible-value",
						data: dbus.Variant{Sig: "d", Value: n.ValueNow}})
				}
			case a11y.EventRoleChanged:
				out = append(out, signal{path: p, iface: evObject, member: "PropertyChange", detail: "accessible-role",
					data: dbus.Variant{Sig: "u", Value: atspiRole(n)}})
			case a11y.EventSelectedChildrenChanged:
				out = append(out, signal{path: p, iface: evObject, member: "SelectionChanged", data: intVar(0)})
			case a11y.EventLiveRegionChanged:
				pol := int32(1)
				if e.Str == "assertive" {
					pol = 2
				}
				if e.Text != "" {
					out = append(out, signal{path: p, iface: evObject, member: "Announcement", d1: pol,
						data: strVar(clip(e.Text, 1<<16))})
				}
			case a11y.EventAlert:
				out = append(out, signal{path: p, iface: evObject, member: "StateChanged", detail: "showing", d1: 1,
					data: intVar(0)})
			case a11y.EventLoadStart:
				out = append(out, signal{path: p, iface: evObject, member: "StateChanged", detail: "busy", d1: 1, data: intVar(0)})
			case a11y.EventLoadComplete:
				out = append(out, signal{path: p, iface: evObject, member: "StateChanged", detail: "busy", d1: 0, data: intVar(0)},
					signal{path: p, iface: evDocument, member: "LoadComplete", data: strVar("")})
			case a11y.EventDocumentChanged:
				if h := b.hub.Host(bt.tree); h.Tree != 0 {
					out = append(out, signal{path: b.path(obj{tree: h.Tree, node: h.Node}), iface: evObject,
						member: "ChildrenChanged", detail: "add", data: dbus.Variant{Sig: "(so)", Value: b.ref(o)}})
				}
			case a11y.EventActiveDescendantChanged:
				if e.Child != 0 {
					out = append(out, signal{path: p, iface: evObject, member: "ActiveDescendantChanged",
						data: dbus.Variant{Sig: "(so)", Value: b.ref(obj{tree: bt.tree, node: e.Child})}})
				}
			case a11y.EventMenuPopupStart, a11y.EventMenuPopupEnd:
				d1 := int32(0)
				if e.Kind == a11y.EventMenuPopupStart {
					d1 = 1
				}
				out = append(out, signal{path: p, iface: evObject, member: "StateChanged", detail: "showing", d1: d1,
					data: intVar(0)})
			case a11y.EventBoundsChanged:
				if n.Role == a11y.RoleWindow {
					out = append(out, signal{path: p, iface: evObject, member: "BoundsChanged", data: intVar(0)})
				}
			}
			if len(out) > maxEventQueue {
				return
			}
		}
	})
	return out
}

// treeFocused reports whether the keyboard focus is in tree t: every
// host up the graft chain has its tree's focus on the hosting node.
func (b *Bridge) treeFocused(t a11y.TreeID) bool {
	for i := 0; i < 8; i++ {
		h := b.hub.Host(t)
		if h.Tree == 0 || h.Tree == t {
			return true
		}
		hm := b.hub.Tree(h.Tree)
		if hm == nil {
			return true
		}
		if hm.Doc().Focus != h.Node {
			return false
		}
		t = h.Tree
	}
	return true
}

// introspectXML describes the objects (enough for generic D-Bus tools;
// AT-SPI clients do not introspect).
func introspectXML(root bool) string {
	ifs := []string{ifAccessible, ifComponent, ifAction, ifText, ifEditableText, ifValue, ifSelection, ifHyperlink,
		ifHypertext, ifDocument}
	if root {
		ifs = []string{ifAccessible, ifApplication}
	}
	s := `<!DOCTYPE node PUBLIC "-//freedesktop//DTD D-BUS Object Introspection 1.0//EN" "http://www.freedesktop.org/standards/dbus/1.0/introspect.dtd"><node>`
	s += `<interface name="org.freedesktop.DBus.Introspectable"><method name="Introspect"><arg type="s" direction="out"/></method></interface>`
	s += `<interface name="org.freedesktop.DBus.Properties"/>`
	for _, i := range ifs {
		s += `<interface name="` + i + `"/>`
	}
	return s + `</node>`
}
