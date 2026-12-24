// Package atspi exposes an a11y.Hub to assistive technologies on Linux
// (Orca) over AT-SPI2: the accessibility bus is found through org.a11y.Bus
// on the session bus, the application registers with the AT-SPI registry
// (Socket.Embed), and every node is served as an object implementing the
// AT-SPI interfaces (Accessible, Component, Action, Text, EditableText,
// Value, Selection, Hyperlink, Hypertext, Document, Application), with
// events emitted as signals.
//
// As in Chromium, text leaves (StaticText, LineBreak) are not objects:
// their text is folded into their parent's Text interface, with one
// U+FFFC per child object (hypertext).
//
// Everything arriving from the bus is untrusted: object paths, offsets
// and counts are validated and clamped, replies are bounded, and a
// handler never blocks on the page for long (text geometry queries are
// bounded by the TextQuerier).
package atspi

import (
	"context"
	"errors"
	"os"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"
	"time"

	"browser/a11y"
	"browser/internal/brand"
	"browser/platform/internal/dbus"
)

// Options configure the bridge.
type Options struct {
	AppName, Version string
	// ScreenPosition returns the window's client-area origin on screen
	// (device px); nil or !ok: window coordinates are used as screen
	// coordinates.
	ScreenPosition func() (x, y int, ok bool)
	// BusAddress overrides the accessibility bus address (tests).
	BusAddress string
}

const (
	pathPrefix   = "/org/a11y/atspi/accessible"
	rootPath     = dbus.ObjectPath(pathPrefix + "/root")
	nullPath     = dbus.ObjectPath("/org/a11y/atspi/null")
	registryName = "org.a11y.atspi.Registry"

	ifAccessible   = "org.a11y.atspi.Accessible"
	ifApplication  = "org.a11y.atspi.Application"
	ifComponent    = "org.a11y.atspi.Component"
	ifAction       = "org.a11y.atspi.Action"
	ifText         = "org.a11y.atspi.Text"
	ifEditableText = "org.a11y.atspi.EditableText"
	ifValue        = "org.a11y.atspi.Value"
	ifSelection    = "org.a11y.atspi.Selection"
	ifHyperlink    = "org.a11y.atspi.Hyperlink"
	ifHypertext    = "org.a11y.atspi.Hypertext"
	ifDocument     = "org.a11y.atspi.Document"
	ifTable        = "org.a11y.atspi.Table"
	ifProps        = "org.freedesktop.DBus.Properties"
	ifIntrospect   = "org.freedesktop.DBus.Introspectable"

	// bounds on what one reply carries
	maxChildrenReply = 65536
	maxTextReply     = 1 << 20
	maxRelTargets    = 256
	maxEventQueue    = 4096
)

// Bridge is a running AT-SPI2 connection.
type Bridge struct {
	hub  *a11y.Hub
	opts Options
	conn *dbus.Conn

	mu      sync.Mutex
	desktop dbus.Struct // (so) the registry's desktop, our root's parent
	appID   int32
	lines   map[lineKey]*lineInfo

	evq      chan evBatch
	unsub    func()
	unact    func()
	stop     chan struct{}
	stopOnce sync.Once
	wg       sync.WaitGroup
}

// Start connects to the accessibility bus and registers the application.
func Start(hub *a11y.Hub, opts Options) (*Bridge, error) {
	if hub == nil {
		return nil, errors.New("atspi: nil hub")
	}
	if v := strings.TrimSpace(os.Getenv("NO_AT_BRIDGE")); v == "1" {
		return nil, errors.New("atspi: disabled by NO_AT_BRIDGE")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	addr := opts.BusAddress
	if addr == "" {
		addr = os.Getenv("AT_SPI_BUS_ADDRESS")
	}
	if addr == "" {
		var err error
		addr, err = a11yBusAddress(ctx)
		if err != nil {
			return nil, err
		}
	}
	conn, err := dbus.Dial(ctx, addr, nil)
	if err != nil {
		return nil, err
	}
	b := newBridge(hub, opts, conn)
	if err := conn.ExportSubtree(pathPrefix, b.serve); err != nil {
		conn.Close()
		return nil, err
	}
	if err := conn.Export("/org/a11y/atspi/cache", "", b.serveCache); err != nil {
		conn.Close()
		return nil, err
	}
	r, err := conn.Call(ctx, registryName, rootPath, "org.a11y.atspi.Socket", "Embed", "(so)",
		dbus.Struct{conn.UniqueName(), rootPath})
	if err != nil {
		conn.Close()
		return nil, err
	}
	if len(r.Body) == 1 {
		if s, ok := r.Body[0].(dbus.Struct); ok && len(s) == 2 {
			name, ok1 := s[0].(string)
			p, ok2 := s[1].(dbus.ObjectPath)
			if ok1 && ok2 && len(name) < 256 && len(p) < 1024 {
				b.mu.Lock() // (D-Bus calls are already being served: rootProp)
				b.desktop = dbus.Struct{name, p}
				b.mu.Unlock()
			}
		}
	}
	b.run()
	return b, nil
}

// a11yBusAddress asks org.a11y.Bus on the session bus for the
// accessibility bus address.
func a11yBusAddress(ctx context.Context) (string, error) {
	sess, err := dbus.SessionBus(ctx, nil)
	if err != nil {
		return "", err
	}
	defer sess.Close()
	r, err := sess.Call(ctx, "org.a11y.Bus", "/org/a11y/bus", "org.a11y.Bus", "GetAddress", "")
	if err != nil {
		return "", err
	}
	if len(r.Body) != 1 {
		return "", errors.New("atspi: bad GetAddress reply")
	}
	s, ok := r.Body[0].(string)
	if !ok || s == "" || len(s) > 4096 {
		return "", errors.New("atspi: bad GetAddress reply")
	}
	return s, nil
}

func newBridge(hub *a11y.Hub, opts Options, conn *dbus.Conn) *Bridge {
	return &Bridge{hub: hub, opts: opts, conn: conn, desktop: dbus.Struct{registryName, rootPath},
		lines: map[lineKey]*lineInfo{}, evq: make(chan evBatch, 256), stop: make(chan struct{})}
}

func (b *Bridge) run() {
	b.unsub = b.hub.Subscribe(b.enqueue)
	b.unact = b.hub.OnActive(func(on bool) {
		if on {
			b.enqueue(0, []a11y.Event{{Kind: evActivated}})
		}
	})
	b.wg.Add(1)
	go b.emitLoop()
}

// Stop unregisters and closes the connection.
func (b *Bridge) Stop() {
	if b == nil {
		return
	}
	b.stopOnce.Do(func() {
		if b.unsub != nil {
			b.unsub()
		}
		if b.unact != nil {
			b.unact()
		}
		close(b.stop)
		b.wg.Wait()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		b.conn.Call(ctx, registryName, rootPath, "org.a11y.atspi.Socket", "Unembed", "(so)",
			dbus.Struct{b.conn.UniqueName(), rootPath})
		cancel()
		b.conn.Close()
	})
}

// obj names an exposed object: the application root (root) or a node.
type obj struct {
	root bool
	tree a11y.TreeID
	node a11y.NodeID
}

func (b *Bridge) path(o obj) dbus.ObjectPath {
	if o.root {
		return rootPath
	}
	return dbus.ObjectPath(pathPrefix + "/" + strconv.FormatUint(uint64(o.tree), 10) + "_" +
		strconv.FormatUint(uint64(o.node), 10))
}

// ref is an object reference "(so)".
func (b *Bridge) ref(o obj) dbus.Struct {
	return dbus.Struct{b.conn.UniqueName(), b.path(o)}
}

func (b *Bridge) nullRef() dbus.Struct {
	return dbus.Struct{b.conn.UniqueName(), nullPath}
}

// linkRef is the reference of an object's hyperlink: a path of its own,
// since libatspi caches proxies by path and a hyperlink proxy must not be
// the accessible's.
func (b *Bridge) linkRef(o obj) dbus.Struct {
	return dbus.Struct{b.conn.UniqueName(), b.path(o) + "_h"}
}

// parsePath maps an object path to an object; link reports a hyperlink
// path (linkRef).
func parsePath(p dbus.ObjectPath) (obj, bool) {
	o, link, ok := parseLinkPath(p)
	return o, ok && !link
}

func parseLinkPath(p dbus.ObjectPath) (obj, bool, bool) {
	if p == rootPath {
		return obj{root: true}, false, true
	}
	s, ok := strings.CutPrefix(string(p), pathPrefix+"/")
	if !ok || len(s) > 48 {
		return obj{}, false, false
	}
	link := false
	if t, ok := strings.CutSuffix(s, "_h"); ok {
		s, link = t, true
	}
	o, ok := parseIDs(s)
	return o, link, ok
}

func parseIDs(s string) (obj, bool) {
	ts, ns, ok := strings.Cut(s, "_")
	if !ok {
		return obj{}, false
	}
	t, err1 := strconv.ParseUint(ts, 10, 32)
	n, err2 := strconv.ParseUint(ns, 10, 64)
	if err1 != nil || err2 != nil || t == 0 || n == 0 {
		return obj{}, false
	}
	return obj{tree: a11y.TreeID(t), node: a11y.NodeID(n)}, true
}

func errUnknownObject() *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.UnknownObject", "no such accessible")
}

func errUnknownMethod(iface, member string) *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.UnknownMethod", "unknown method "+clip(iface, 80)+"."+clip(member, 80))
}

func errInvalidArgs() *dbus.Error {
	return dbus.NewError("org.freedesktop.DBus.Error.InvalidArgs", "invalid arguments")
}

// clip bounds a string sent over D-Bus to n bytes, cut at a rune
// boundary, and makes it encodable (D-Bus strings are valid UTF-8 without
// NUL; page text may hold either).
func clip(s string, n int) string {
	if len(s) > n {
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n]
	}
	if strings.IndexByte(s, 0) >= 0 {
		s = strings.ReplaceAll(s, "\x00", "")
	}
	if !utf8.ValidString(s) {
		s = strings.ToValidUTF8(s, "\uFFFD")
	}
	return s
}

// activate turns the hub on at the first request from an assistive
// technology (tree building is off while nobody listens).
func (b *Bridge) activate() {
	if !b.hub.Active() {
		go b.hub.SetActive(true)
	}
}

// rootActivates reports whether a call on the application root comes
// from a client exploring the application (not the registry's own
// bookkeeping): asking for its children.
func rootActivates(m *dbus.Message) bool {
	switch m.Interface {
	case ifAccessible:
		return m.Member == "GetChildren" || m.Member == "GetChildAtIndex"
	case ifProps:
		iface, prop, ok := propArgs(m)
		return ok && iface == ifAccessible && (prop == "ChildCount" || m.Member == "GetAll")
	}
	return false
}

// serve handles a method call on an accessible object.
func (b *Bridge) serve(m *dbus.Message) (dbus.Signature, []any, error) {
	o, link, ok := parseLinkPath(m.Path)
	if !ok || link && o.root {
		return "", nil, errUnknownObject()
	}
	if link && m.Interface != ifHyperlink && !(m.Interface == ifProps && len(m.Body) > 0 && m.Body[0] == ifHyperlink) &&
		m.Interface != ifIntrospect {
		return "", nil, errUnknownMethod(m.Interface, m.Member)
	}
	if !o.root || rootActivates(m) {
		b.activate()
	}
	if m.Interface == ifIntrospect && m.Member == "Introspect" {
		return "s", []any{introspectXML(o.root)}, nil
	}
	if o.root {
		return b.serveRoot(m)
	}
	mr := b.hub.Tree(o.tree)
	if mr == nil {
		return "", nil, errUnknownObject()
	}
	var (
		sig  dbus.Signature
		body []any
		err  error
		seen bool
	)
	if m.Interface == ifProps && m.Member == "Set" {
		if iface, prop, ok := propArgs(m); ok && iface == ifValue && prop == "CurrentValue" && len(m.Body) == 3 {
			if f, ok := argFloat(m, 2); ok && f == f {
				return "", nil, b.setValue(mr, o, f)
			}
			return "", nil, errInvalidArgs()
		}
	}
	// geometry-dependent text calls query the page outside the read lock
	if m.Interface == ifText || m.Interface == ifComponent || m.Interface == ifEditableText || m.Interface == ifAction ||
		m.Interface == ifValue || m.Interface == ifSelection {
		if s, bd, e, handled := b.serveOutside(mr, o, m); handled {
			return s, bd, e
		}
	}
	// A grafted tree's root needs its host's data: read it before taking
	// this mirror's lock (lock order: host tree, then grafted tree).
	var host *hostInfo
	if h := b.hub.Host(o.tree); h.Tree != 0 && h.Tree != o.tree {
		if n, ok := mr.Node(o.node); ok && n.Parent == 0 {
			host = b.hostInfoOf(o, h)
		}
	}
	mr.Read(func(v a11y.View) {
		n := v.Node(o.node)
		if n == nil {
			return
		}
		seen = true
		x := &ctxObj{b: b, m: mr, v: v, o: o, n: n, host: host}
		sig, body, err = x.call(m)
	})
	if !seen {
		return "", nil, errUnknownObject()
	}
	return sig, body, err
}

func (b *Bridge) setValue(mr *a11y.Mirror, o obj, f float64) error {
	if !mr.Do(a11y.Action{Kind: a11y.DoSetValue, Node: o.node, Number: f}) {
		return dbus.NewError("org.a11y.atspi.Error.Failed", "cannot set value")
	}
	return nil
}

// serveCache answers the (unused by us) cache interface with an empty
// cache so that clients fall back to querying objects.
func (b *Bridge) serveCache(m *dbus.Message) (dbus.Signature, []any, error) {
	if m.Member == "GetItems" {
		return "a((so)(so)(so)iiassusau)", []any{[]any{}}, nil
	}
	if m.Interface == ifIntrospect {
		return "s", []any{`<node/>`}, nil
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}

// rootChildren returns the objects under the application root: the
// root tree's root node.
func (b *Bridge) rootChildren() []obj {
	rt := b.hub.Root()
	if rt == nil {
		return nil
	}
	r := rt.Doc().Root
	if r == 0 || !rt.Has(r) {
		return nil
	}
	return []obj{{tree: rt.ID(), node: r}}
}

func (b *Bridge) serveRoot(m *dbus.Message) (dbus.Signature, []any, error) {
	name := b.opts.AppName
	if name == "" {
		name = "browser"
	}
	kids := b.rootChildren()
	switch m.Interface {
	case ifProps:
		iface, prop, ok := propArgs(m)
		if !ok {
			return "", nil, errInvalidArgs()
		}
		switch m.Member {
		case "Get":
			v, ok := b.rootProp(iface, prop, name, len(kids))
			if !ok {
				return "", nil, dbus.NewError("org.freedesktop.DBus.Error.UnknownProperty", "unknown property")
			}
			return "v", []any{v}, nil
		case "GetAll":
			out := map[string]dbus.Variant{}
			for _, p := range rootProps[iface] {
				if v, ok := b.rootProp(iface, p, name, len(kids)); ok {
					out[p] = v
				}
			}
			return "a{sv}", []any{out}, nil
		case "Set":
			if iface == ifApplication && prop == "Id" && len(m.Body) == 3 {
				if v, ok := m.Body[2].(dbus.Variant); ok {
					if id, ok := v.Value.(int32); ok {
						b.mu.Lock()
						b.appID = id
						b.mu.Unlock()
						return "", nil, nil
					}
				}
			}
			return "", nil, errInvalidArgs()
		}
	case ifAccessible:
		switch m.Member {
		case "GetChildAtIndex":
			i, ok := argInt(m, 0)
			if !ok || i < 0 || i >= len(kids) {
				return "(so)", []any{b.nullRef()}, nil
			}
			return "(so)", []any{b.ref(kids[i])}, nil
		case "GetChildren":
			out := make([]any, 0, len(kids))
			for _, k := range kids {
				out = append(out, b.ref(k))
			}
			return "a(so)", []any{out}, nil
		case "GetIndexInParent":
			return "i", []any{int32(-1)}, nil
		case "GetRelationSet":
			return "a(ua(so))", []any{[]any{}}, nil
		case "GetRole":
			return "u", []any{uint32(roleApplication)}, nil
		case "GetRoleName", "GetLocalizedRoleName":
			return "s", []any{"application"}, nil
		case "GetState":
			return "au", []any{[]uint32{0, 0}}, nil
		case "GetAttributes":
			return "a{ss}", []any{map[string]string{"toolkit": brand.Name}}, nil
		case "GetApplication":
			return "(so)", []any{b.ref(obj{root: true})}, nil
		case "GetInterfaces":
			return "as", []any{[]string{ifAccessible, ifApplication}}, nil
		}
	case ifApplication:
		switch m.Member {
		case "GetLocale":
			return "s", []any{locale()}, nil
		case "RegisterEventListener", "DeregisterEventListener":
			return "", nil, nil
		case "GetApplicationBusAddress":
			return "s", []any{""}, nil
		}
	case "org.freedesktop.DBus.Peer":
		return "", nil, nil
	}
	return "", nil, errUnknownMethod(m.Interface, m.Member)
}

var rootProps = map[string][]string{
	ifAccessible:  {"Name", "Description", "Parent", "ChildCount", "Locale", "AccessibleId", "HelpText"},
	ifApplication: {"ToolkitName", "Version", "AtspiVersion", "Id"},
}

func (b *Bridge) rootProp(iface, prop, name string, nkids int) (dbus.Variant, bool) {
	switch iface {
	case ifAccessible:
		switch prop {
		case "Name":
			return dbus.MakeVariant(name), true
		case "Description", "AccessibleId", "HelpText":
			return dbus.MakeVariant(""), true
		case "Parent":
			b.mu.Lock()
			d := b.desktop
			b.mu.Unlock()
			return dbus.Variant{Sig: "(so)", Value: d}, true
		case "ChildCount":
			return dbus.MakeVariant(int32(nkids)), true
		case "Locale":
			return dbus.MakeVariant(locale()), true
		}
	case ifApplication:
		switch prop {
		case "ToolkitName":
			return dbus.MakeVariant(brand.Name), true
		case "Version":
			v := b.opts.Version
			if v == "" {
				v = "0"
			}
			return dbus.MakeVariant(v), true
		case "AtspiVersion":
			return dbus.MakeVariant("2.1"), true
		case "Id":
			b.mu.Lock()
			id := b.appID
			b.mu.Unlock()
			return dbus.MakeVariant(id), true
		}
	}
	return dbus.Variant{}, false
}

func locale() string {
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := os.Getenv(k); v != "" {
			if i := strings.IndexAny(v, ".@"); i >= 0 {
				v = v[:i]
			}
			return clip(v, 32)
		}
	}
	return "C"
}

// propArgs extracts the (interface, property) arguments of a Properties
// call.
func propArgs(m *dbus.Message) (string, string, bool) {
	if len(m.Body) == 0 {
		return "", "", false
	}
	iface, ok := m.Body[0].(string)
	if !ok {
		return "", "", false
	}
	if m.Member == "GetAll" {
		return iface, "", true
	}
	if len(m.Body) < 2 {
		return "", "", false
	}
	prop, ok := m.Body[1].(string)
	return iface, prop, ok
}

// argInt returns integer argument i of a call (any integer type).
func argInt(m *dbus.Message, i int) (int, bool) {
	if i >= len(m.Body) {
		return 0, false
	}
	switch v := m.Body[i].(type) {
	case int32:
		return int(v), true
	case uint32:
		if v > 1<<31 {
			return 0, false
		}
		return int(v), true
	case int16:
		return int(v), true
	case uint16:
		return int(v), true
	case byte:
		return int(v), true
	case int64:
		if v > 1<<31 || v < -(1<<31) {
			return 0, false
		}
		return int(v), true
	}
	return 0, false
}

func argString(m *dbus.Message, i int) (string, bool) {
	if i >= len(m.Body) {
		return "", false
	}
	s, ok := m.Body[i].(string)
	return s, ok
}

func argBool(m *dbus.Message, i int) bool {
	if i >= len(m.Body) {
		return false
	}
	v, _ := m.Body[i].(bool)
	return v
}

func argFloat(m *dbus.Message, i int) (float64, bool) {
	if i >= len(m.Body) {
		return 0, false
	}
	switch v := m.Body[i].(type) {
	case float64:
		return v, true
	case dbus.Variant:
		f, ok := v.Value.(float64)
		return f, ok
	}
	return 0, false
}
