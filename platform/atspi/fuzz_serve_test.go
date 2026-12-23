package atspi

import (
	"context"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"browser/a11y"
	"browser/internal/fuzzcheck"
	"browser/internal/geom"
	"browser/platform/internal/dbus"
	"browser/platform/internal/dbus/dbustest"
)

// Structure-aware fuzzing of the AT-SPI method dispatcher (b.serve):
// every interface with out-of-range offsets, huge ranges, Collection rules
// and multi-byte UTF-8 page text near the clip limits. Replies must be
// valid UTF-8, encodable, fast and small.

// buildFuzzBridge returns a Bridge on a fake bus, with a chrome tree
// hosting a page tree (long UTF-8 strings straddling the clip limits when
// utf8Long).
func buildFuzzBridge(t testing.TB, utf8Long bool) (*Bridge, *a11y.Hub, *a11y.Mirror, *a11y.Mirror) {
	t.Helper()
	bus := dbustest.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dbus.Dial(ctx, bus.Addr, nil)
	if err != nil {
		t.Fatalf("dial: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	hub := a11y.NewHub()
	hub.SetActive(true)
	chrome := hub.NewTree()
	hub.SetRoot(chrome)
	page := hub.NewTree()
	h := &recHandler{}
	chrome.SetHandler(h, nil)
	page.SetHandler(h, fakeQuerier{})

	name20 := "Hello "
	url22 := "http://t.test/w"
	ak22 := "k"
	if utf8Long {
		// Multi-byte UTF-8 strings straddling clip() boundaries (16, 64, 4096, 8192).
		name20 = strings.Repeat("é", 40)
		url22 = "http://t.test/" + strings.Repeat("é", 4100)
		ak22 = strings.Repeat("é", 12)
	}
	chrome.Apply(&a11y.Update{Root: 1, Focus: 3, Nodes: []a11y.Node{
		{ID: 1, Role: a11y.RoleWindow, Name: "Browser", Children: []a11y.NodeID{2, 3}, States: a11y.StateActive,
			Bounds: geom.RectXYWH(0, 0, 800, 600)},
		{ID: 2, Parent: 1, Role: a11y.RoleButton, Name: "Back", Actions: a11y.ActDefault | a11y.ActFocus,
			States: a11y.StateFocusable, Bounds: geom.RectXYWH(0, 0, 30, 30)},
		{ID: 3, Parent: 1, Role: a11y.RoleWebView, ChildTree: page.ID(), Bounds: geom.RectXYWH(0, 40, 800, 560)},
	}})
	page.SetOrigin(0, 40, geom.RectXYWH(0, 40, 800, 560))
	page.Apply(&a11y.Update{
		Root: 1, Focus: 22, Title: "Test " + strings.Repeat("é", 2050), URL: url22,
		Caret: a11y.Position{Node: 31, Offset: 2},
		SelAnchor: a11y.Position{Node: 21, Offset: 1}, SelFocus: a11y.Position{Node: 24, Offset: 3},
		Nodes: []a11y.Node{
			{ID: 1, Role: a11y.RoleRootWebArea, Name: "Test", Children: []a11y.NodeID{10, 20, 30, 40, 50, 60},
				Bounds: geom.RectXYWH(0, 0, 800, 560)},
			{ID: 10, Parent: 1, Role: a11y.RoleHeading, Level: 1, Name: "Title", Children: []a11y.NodeID{11}, Tag: "h1",
				Bounds: geom.RectXYWH(0, 0, 200, 30)},
			{ID: 11, Parent: 10, Role: a11y.RoleStaticText, Name: "Title", Bounds: geom.RectXYWH(0, 0, 50, 30)},
			{ID: 20, Parent: 1, Role: a11y.RoleParagraph, Children: []a11y.NodeID{21, 22, 24}, Tag: "p",
				Bounds: geom.RectXYWH(0, 40, 400, 20)},
			{ID: 21, Parent: 20, Role: a11y.RoleStaticText, Name: name20},
			{ID: 22, Parent: 20, Role: a11y.RoleLink, Name: "world", URL: url22, AccessKey: ak22,
				Children: []a11y.NodeID{23}, Actions: a11y.ActDefault | a11y.ActFocus | a11y.ActShowMenu,
				States: a11y.StateFocusable | a11y.StateLinked, Bounds: geom.RectXYWH(60, 40, 50, 20)},
			{ID: 23, Parent: 22, Role: a11y.RoleStaticText, Name: "world"},
			{ID: 24, Parent: 20, Role: a11y.RoleStaticText, Name: ". End.\nLine 2."},
			{ID: 30, Parent: 1, Role: a11y.RoleTextField, Name: "Name", Value: "abcdef\ngh", Children: []a11y.NodeID{31},
				SelStart: 1, SelEnd: 4,
				States: a11y.StateFocusable | a11y.StateEditable, Actions: a11y.ActDefault | a11y.ActSetValue,
				Bounds: geom.RectXYWH(0, 80, 200, 20)},
			{ID: 31, Parent: 30, Role: a11y.RoleStaticText, Name: "abcdef\ngh"},
			{ID: 40, Parent: 1, Role: a11y.RoleCheckBox, Name: "Agree", LabelledBy: []a11y.NodeID{11},
				States: a11y.StateCheckable | a11y.StateChecked | a11y.StateFocusable,
				Actions: a11y.ActDefault, Bounds: geom.RectXYWH(0, 110, 20, 20)},
			{ID: 50, Parent: 1, Role: a11y.RoleSlider, Name: "Vol", HasRange: true, ValueMin: 0, ValueMax: 10,
				ValueNow: 3, ValueStep: 1, Value: "30%", Actions: a11y.ActIncrement,
				Bounds: geom.RectXYWH(0, 140, 100, 20)},
			{ID: 60, Parent: 1, Role: a11y.RoleListBox, Children: []a11y.NodeID{61, 62},
				Bounds: geom.RectXYWH(0, 170, 100, 40)},
			{ID: 61, Parent: 60, Role: a11y.RoleOption, Name: "A", States: a11y.StateSelectable | a11y.StateSelected},
			{ID: 62, Parent: 60, Role: a11y.RoleOption, Name: "B", States: a11y.StateSelectable},
		},
	})
	b := newBridge(hub, Options{AppName: "fuzz-browser", Version: "1.0"}, conn)
	return b, hub, chrome, page
}

func checkValidReply(t testing.TB, sig dbus.Signature, body []any) {
	t.Helper()
	var walkVal func(v any)
	walkVal = func(v any) {
		switch x := v.(type) {
		case string:
			if !utf8.ValidString(x) {
				t.Fatalf("reply contains invalid UTF-8 string (len=%d): %x", len(x), x[max(0, len(x)-8):])
			}
		case dbus.Variant:
			walkVal(x.Value)
		case dbus.Struct:
			for _, e := range x {
				walkVal(e)
			}
		case []any:
			for _, e := range x {
				walkVal(e)
			}
		case []string:
			for _, e := range x {
				walkVal(e)
			}
		case map[string]string:
			for k, val := range x {
				walkVal(k)
				walkVal(val)
			}
		case map[string]dbus.Variant:
			for k, val := range x {
				walkVal(k)
				walkVal(val)
			}
		}
	}
	walkVal(body)
	if _, err := dbus.Marshal(sig, body...); err != nil {
		t.Fatalf("reply cannot be marshaled (sig=%q): %v", sig, err)
	}
}

func fuzzInt32(b []byte, idx int) int32 {
	if idx >= len(b) {
		return 0
	}
	switch b[idx] % 10 {
	case 0:
		return 0
	case 1:
		return -1
	case 2:
		return 1
	case 3:
		return math.MinInt32
	case 4:
		return math.MaxInt32
	case 5:
		return -100000
	case 6:
		return 100000
	default:
		return int32(int8(b[idx]))
	}
}

// buildFuzzRequest constructs a structure-aware AT-SPI D-Bus method call
// covering all interfaces, out-of-range offsets, huge ranges, and Collection queries.
func buildFuzzRequest(pid, cid a11y.TreeID, data []byte) *dbus.Message {
	if len(data) < 3 {
		return &dbus.Message{Type: dbus.TypeMethodCall, Path: rootPath, Interface: ifAccessible, Member: "GetChildren"}
	}
	paths := []dbus.ObjectPath{
		rootPath,
		dbus.ObjectPath(fmt.Sprintf("%s/%d_1", pathPrefix, cid)),
		dbus.ObjectPath(fmt.Sprintf("%s/%d_3", pathPrefix, cid)),
		dbus.ObjectPath(fmt.Sprintf("%s/%d_1", pathPrefix, pid)),
		dbus.ObjectPath(fmt.Sprintf("%s/%d_10", pathPrefix, pid)),
		dbus.ObjectPath(fmt.Sprintf("%s/%d_20", pathPrefix, pid)),
		dbus.ObjectPath(fmt.Sprintf("%s/%d_22", pathPrefix, pid)),
		dbus.ObjectPath(fmt.Sprintf("%s/%d_22_h", pathPrefix, pid)),
		dbus.ObjectPath(fmt.Sprintf("%s/%d_30", pathPrefix, pid)),
		dbus.ObjectPath(fmt.Sprintf("%s/%d_40", pathPrefix, pid)),
		dbus.ObjectPath(fmt.Sprintf("%s/%d_50", pathPrefix, pid)),
		dbus.ObjectPath(fmt.Sprintf("%s/%d_60", pathPrefix, pid)),
		dbus.ObjectPath(pathPrefix + "/999_999"),
		dbus.ObjectPath(pathPrefix + "/bad_path"),
	}
	p := paths[int(data[0])%len(paths)]
	ifaceSel := data[1] % 13
	memSel := data[2]
	args := data[3:]
	i0, i1, i2 := fuzzInt32(args, 0), fuzzInt32(args, 1), fuzzInt32(args, 2)

	m := &dbus.Message{Type: dbus.TypeMethodCall, Path: p, Serial: 1}
	switch ifaceSel {
	case 0:
		m.Interface = ifAccessible
		mems := []string{"GetChildAtIndex", "GetChildren", "GetIndexInParent", "GetRelationSet",
			"GetRole", "GetRoleName", "GetLocalizedRoleName", "GetState", "GetAttributes", "GetApplication", "GetInterfaces"}
		m.Member = mems[int(memSel)%len(mems)]
		if m.Member == "GetChildAtIndex" {
			m.Body = []any{i0}
		}
	case 1:
		m.Interface = ifText
		mems := []string{"GetText", "GetCharacterAtOffset", "GetTextAtOffset", "GetTextBeforeOffset",
			"GetTextAfterOffset", "GetStringAtOffset", "SetCaretOffset", "GetNSelections", "GetSelection",
			"AddSelection", "SetSelection", "RemoveSelection", "GetAttributes", "GetAttributeRun",
			"GetAttributeValue", "GetDefaultAttributes", "GetCharacterExtents", "GetRangeExtents",
			"GetOffsetAtPoint", "GetBoundedRanges", "ScrollSubstringTo", "ScrollSubstringToPoint"}
		m.Member = mems[int(memSel)%len(mems)]
		m.Body = []any{i0, i1, i2}
	case 2:
		m.Interface = ifEditableText
		mems := []string{"SetTextContents", "InsertText", "DeleteText", "CutText", "CopyText", "PasteText"}
		m.Member = mems[int(memSel)%len(mems)]
		switch m.Member {
		case "SetTextContents":
			m.Body = []any{string(args)}
		case "InsertText":
			m.Body = []any{i0, string(args), i1}
		default:
			m.Body = []any{i0, i1}
		}
	case 3:
		m.Interface = ifCollection
		mems := []string{"GetMatches", "GetMatchesFrom", "GetMatchesTo", "GetActiveDescendant"}
		m.Member = mems[int(memSel)%len(mems)]
		roles := []any{int32(i0), int32(i1), int32(i2), int32(0)}
		states := []any{int32(i0), int32(i1)}
		var dict []dbus.DictEntry
		if len(args) > 4 {
			k := []string{"tag", "xml-roles", "toolkit", "level", "display"}[int(args[4])%5]
			val := string(args[4:])
			if len(val) > 1024 {
				val = val[:1024]
			}
			dict = append(dict, dbus.DictEntry{Key: k, Value: val})
		}
		rule := dbus.Struct{
			states, int32(i0 % 5), dict, int32(i1 % 5), roles, int32(i2 % 5),
			[]any{"Accessible", "Text", "Hypertext"}, int32((i0 + i1) % 5), (memSel & 1) != 0,
		}
		cur := paths[int(i0&0x7fffffff)%len(paths)]
		switch m.Member {
		case "GetMatches":
			m.Body = []any{rule, uint32(i0 & 7), i1, true}
		case "GetMatchesFrom":
			m.Body = []any{cur, rule, uint32(i0 & 7), uint32(i1 & 3), i2, true}
		case "GetMatchesTo":
			m.Body = []any{cur, rule, uint32(i0 & 7), uint32(i1 & 3), (memSel & 2) != 0, i2, true}
		}
	case 4:
		m.Interface = ifComponent
		mems := []string{"GetExtents", "GetPosition", "GetSize", "Contains", "GetLayer",
			"GetMDIZOrder", "GetAlpha", "GrabFocus", "ScrollTo", "ScrollToPoint", "GetAccessibleAtPoint"}
		m.Member = mems[int(memSel)%len(mems)]
		m.Body = []any{i0, i1, i2}
	case 5:
		m.Interface = ifHypertext
		mems := []string{"GetNLinks", "GetLink", "GetLinkIndex"}
		m.Member = mems[int(memSel)%len(mems)]
		m.Body = []any{i0}
	case 6:
		m.Interface = ifHyperlink
		mems := []string{"GetObject", "GetURI", "IsValid"}
		m.Member = mems[int(memSel)%len(mems)]
		m.Body = []any{i0}
	case 7:
		m.Interface = ifAction
		mems := []string{"GetName", "GetLocalizedName", "GetDescription", "GetKeyBinding", "GetActions", "DoAction"}
		m.Member = mems[int(memSel)%len(mems)]
		m.Body = []any{i0}
	case 8:
		m.Interface = ifSelection
		mems := []string{"GetSelectedChild", "IsChildSelected", "SelectChild", "SelectAll", "ClearSelection"}
		m.Member = mems[int(memSel)%len(mems)]
		m.Body = []any{i0}
	case 9:
		m.Interface = ifDocument
		mems := []string{"GetLocale", "GetAttributeValue", "GetAttributes"}
		m.Member = mems[int(memSel)%len(mems)]
		m.Body = []any{[]string{"DocURL", "Title", "MimeType", "DocType", "Unknown"}[int(i0&0x7fffffff)%5]}
	case 10:
		m.Interface = ifProps
		mems := []string{"Get", "GetAll", "Set"}
		m.Member = mems[int(memSel)%len(mems)]
		ifaces := []string{ifAccessible, ifApplication, ifAction, ifText, ifValue, ifSelection, ifHyperlink, ifDocument}
		ifn := ifaces[int(i0&0x7fffffff)%len(ifaces)]
		props := []string{"Name", "Description", "Parent", "ChildCount", "Locale", "AccessibleId",
			"CharacterCount", "CaretOffset", "CurrentValue", "StartIndex", "EndIndex", "Id", "NActions", "NSelectedChildren"}
		pn := props[int(i1&0x7fffffff)%len(props)]
		if m.Member == "Set" {
			val := any(float64(i2))
			if memSel&1 != 0 {
				val = math.NaN()
			} else if memSel&2 != 0 {
				val = int32(i2)
			}
			m.Body = []any{ifn, pn, dbus.Variant{Sig: "d", Value: val}}
		} else {
			m.Body = []any{ifn, pn}
		}
	case 11:
		m.Interface = ifApplication
		mems := []string{"GetLocale", "RegisterEventListener", "DeregisterEventListener", "GetApplicationBusAddress"}
		m.Member = mems[int(memSel)%len(mems)]
	default:
		m.Interface = ifIntrospect
		m.Member = "Introspect"
	}
	return m
}

// FuzzServe drives the dispatcher with up to 8 generated calls per input.
func FuzzServe(f *testing.F) {
	f.Add(false, []byte{5, 1, 0, 3, 4})               // Text.GetText(MinInt32, MaxInt32)
	f.Add(false, []byte{5, 1, 2, 1, 5})               // Text.GetTextAtOffset
	f.Add(false, []byte{3, 3, 0, 0, 1, 2, 3, 0, ':'}) // Collection.GetMatches
	f.Add(false, []byte{3, 3, 1, 0, 1, 2, 3, 0, 'p'}) // Collection.GetMatchesFrom
	f.Add(false, []byte{3, 3, 2, 4, 2, 0, 1, 1, 'a'}) // Collection.GetMatchesTo
	f.Add(false, []byte{8, 2, 1, 3, 4, 0, 'x', 'y'})  // EditableText.InsertText
	f.Add(false, []byte{3, 0, 2, 0, 4, 2, 0, 0})      // page root GetIndexInParent, GetExtents
	f.Add(true, []byte{6, 6, 1, 0})                   // Hyperlink.GetURI with long UTF-8 URL
	f.Add(true, []byte{6, 7, 3, 0})                   // Action.GetKeyBinding with long UTF-8 AccessKey
	f.Add(true, []byte{3, 9, 2, 0})                   // Document.GetAttributes with long UTF-8 Title/URL
	f.Add(true, []byte{3, 10, 0, 0, 0})               // Properties.Get Name on the page root

	bNormal, _, chromeN, pageN := buildFuzzBridge(f, false)
	bUTF8, _, chromeU, pageU := buildFuzzBridge(f, true)

	f.Fuzz(func(t *testing.T, utf8Long bool, data []byte) {
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Slow: 500 * time.Millisecond, Alloc: 32 << 20}, func() {
			b, cid, pid := bNormal, chromeN.ID(), pageN.ID()
			if utf8Long {
				b, cid, pid = bUTF8, chromeU.ID(), pageU.ID()
			}
			rem := data
			for i := 0; i < 8 && len(rem) >= 3; i++ {
				n := min(len(rem), 16)
				m := buildFuzzRequest(pid, cid, rem[:n])
				rem = rem[n:]
				sig, body, err := b.serve(m)
				if err == nil {
					checkValidReply(t, sig, body)
				}
			}
		}, utf8Long, data)
	})
}
