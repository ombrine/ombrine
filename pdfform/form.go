// Package pdfform reads the interactive form (AcroForm, PDF 32000-1
// 12.7) of a document opened by browser/pdfread, keeps the values the
// user enters, generates field appearance streams for them (12.7.3.3,
// from the default appearance string /DA) and saves the filled document
// as an incremental update (pdfread.WriteUpdate), so that the original
// bytes and the signatures over them are untouched.
//
// Supported: text fields (single and multi-line, comb, maximum length,
// password), check boxes, radio button groups, combo and list boxes and
// push buttons (reset-form, URI and named actions only). Not supported:
// JavaScript (actions, formatting, calculation and validation scripts
// are ignored), XFA (Form.NeedsXFA reports forms that cannot be shown
// without it), rich text values, file selection and signing.
//
// Hostile input: the field tree walk is bounded in depth, nodes and
// widgets and is cycle-safe; values, options and generated appearances
// are bounded in size; every exported entry point recovers panics.
package pdfform

import (
	"fmt"
	"math"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"

	"browser/pdfread"
)

// Limits on what is read from a document.
const (
	MaxFields         = 20000
	MaxWidgets        = 50000
	maxTreeDepth      = 32
	maxTreeNodes      = 100000
	MaxOptions        = 5000
	maxTotalOptions   = 50000
	maxTotalFormBytes = 16 << 20
	maxAPCacheBytes   = 16 << 20
	MaxValueBytes     = 64 << 10 // a text value (bytes of UTF-8)
	maxOptionBytes    = 1 << 10
	maxDABytes        = 4096   // matches parseDA cap
	maxPageScan       = 200000 // annotation references scanned to map widgets to pages
)

// Kind is a field type.
type Kind uint8

const (
	Text Kind = iota
	Check
	Radio
	Push
	Combo
	List
	Signature
)

func (k Kind) String() string {
	switch k {
	case Text:
		return "text"
	case Check:
		return "checkbox"
	case Radio:
		return "radio"
	case Push:
		return "button"
	case Combo:
		return "combo"
	case List:
		return "list"
	case Signature:
		return "signature"
	}
	return "unknown"
}

// Field flags (/Ff, PDF 32000-1 tables 221, 226, 228, 230).
const (
	FlagReadOnly        = 1 << 0
	FlagRequired        = 1 << 1
	FlagNoExport        = 1 << 2
	FlagMultiline       = 1 << 12
	FlagPassword        = 1 << 13
	FlagNoToggleToOff   = 1 << 14
	FlagRadio           = 1 << 15
	FlagPushButton      = 1 << 16
	FlagCombo           = 1 << 17
	FlagEdit            = 1 << 18
	FlagSort            = 1 << 19
	FlagFileSelect      = 1 << 20
	FlagMultiSelect     = 1 << 21
	FlagDoNotSpellCheck = 1 << 22
	FlagDoNotScroll     = 1 << 23
	FlagComb            = 1 << 24
	FlagRichText        = 1 << 25
	FlagRadiosInUnison  = 1 << 25
)

// Option is an entry of a choice field.
type Option struct {
	Export string // the value stored in /V
	Label  string // the text shown
}

// Field is a terminal field.
type Field struct {
	Name    string // fully qualified name ("a.b.c")
	Label   string // /TU (user-facing description), else ""
	Kind    Kind
	Flags   int
	MaxLen  int // text fields: 0 = none
	Q       int // quadding: 0 left, 1 centre, 2 right
	DA      string
	Options []Option // choice fields
	TopIdx  int      // list boxes: first visible option
	Widgets []*Widget

	ref    pdfread.Ref // field dictionary (zero: direct object, not savable)
	dict   pdfread.Dict
	idx    int
	orig   []string // value as read
	value  []string // current value (text: one string; buttons: the state name; choices: exports)
	def    []string // /DV
	states []string // check boxes and radios: the widgets' on-state names (distinct)
}

// ReadOnly reports whether the user may not change the field.
func (f *Field) ReadOnly() bool {
	return f.Flags&FlagReadOnly != 0 || f.Kind == Signature || f.Kind == Text && f.Flags&FlagFileSelect != 0
}

// Index is the field's position in Form.Fields.
func (f *Field) Index() int { return f.idx }

// Widget is a widget annotation of a field: one place where it is shown.
type Widget struct {
	Field   *Field
	Ref     pdfread.Ref // zero: direct object
	Page    int         // 0-based; -1 when the widget is on no page
	Rect    pdfread.Rect
	Flags   int    // annotation flags (/F)
	OnState string // check boxes and radios: the name of the "on" appearance
	DA      string // the widget's own /DA, else the field's
	Q       int
	Rotate  int       // /MK /R (0, 90, 180, 270)
	BG, BC  []float64 // /MK background and border colours (nil: none)
	Caption string    // /MK /CA (push buttons; check style character)
	Border  float64   // border width (/BS /W, /Border)
	Style   byte      // border style: 'S', 'D', 'B', 'I', 'U'
	Action  Action    // push buttons
	idx     int       // position in Form.widgets
	dict    pdfread.Dict
	hasAP   bool // has a normal appearance (stream, or a state dict)
}

// Hidden reports whether the widget is not shown on screen.
func (w *Widget) Hidden() bool {
	return w.Flags&(pdfread.AnnotHidden|pdfread.AnnotNoView|pdfread.AnnotInvisible) != 0
}

// Index is the widget's position in the form's widget list.
func (w *Widget) Index() int { return w.idx }

// Action is the supported subset of a push button's /A action.
type Action struct {
	Kind  string // "ResetForm", "URI", "Named" or ""
	URI   string
	Named string // NextPage, PrevPage, FirstPage, LastPage, Print
}

// Form is a document's interactive form with the user's values. Its
// methods are safe for concurrent use (renders on other goroutines
// read appearances while the user edits).
type Form struct {
	doc    *pdfread.Document
	fonts  Fonts
	Fields []*Field

	// XFA: the form has an XFA description. NeedsXFA: it cannot be
	// shown without one (dynamic XFA, NeedsRendering, or no AcroForm
	// field).
	XFA, NeedsXFA bool
	// NeedAppearances: the document asks viewers to regenerate field
	// appearances.
	NeedAppearances bool
	// Signed: the document has a signed signature field (changes are
	// saved as an incremental update, which keeps it verifiable).
	Signed bool

	widgets []*Widget
	byRef   map[pdfread.Ref]*Widget
	byPage  map[int][]*Widget
	acro    pdfread.Dict
	acroRef pdfread.Ref
	da      string
	q       int
	dr      pdfread.Dict

	mu       sync.Mutex
	aps      map[*Widget]*pdfread.Stream // generated appearances (nil entry: none)
	apsBytes int64
	gen      uint64 // bumped by every value change
}

// Load reads the document's interactive form. It returns nil when the
// document has none (no /AcroForm, or no field and no XFA).
func Load(doc *pdfread.Document, fonts Fonts) (f *Form) {
	defer func() {
		if r := recover(); r != nil {
			f = nil
		}
	}()
	if doc == nil {
		return nil
	}
	cat := doc.Catalog()
	acro := doc.Dict(cat["AcroForm"])
	if acro == nil {
		return nil
	}
	if fonts == nil {
		fonts = BasicFonts{}
	}
	f = &Form{doc: doc, fonts: fonts, acro: acro, byRef: map[pdfread.Ref]*Widget{}, byPage: map[int][]*Widget{},
		aps: map[*Widget]*pdfread.Stream{}}
	f.acroRef, _ = cat["AcroForm"].(pdfread.Ref)
	f.da = clip(textOf(doc, acro["DA"]), maxDABytes)
	f.q, _ = doc.Int(acro["Q"])
	f.dr = doc.Dict(acro["DR"])
	if b, ok := doc.Resolve(acro["NeedAppearances"]).(bool); ok {
		f.NeedAppearances = b
	}
	if x := doc.Resolve(acro["XFA"]); x != nil {
		f.XFA = true
	}
	pages := f.annotPages()
	w := &walker{f: f, seen: map[pdfread.Ref]bool{}, pages: pages, strCache: map[strKey]string{}, totalBytes: int64(len(f.da))}
	for _, o := range doc.Array(acro["Fields"]) {
		if len(f.Fields) >= MaxFields || w.nodes >= maxTreeNodes || w.totalBytes >= maxTotalFormBytes {
			break
		}
		w.walk(o, inherited{q: f.q, da: f.da}, "", 0)
	}
	if f.XFA {
		nr, _ := doc.Resolve(cat["NeedsRendering"]).(bool)
		if nr || len(f.widgets) == 0 {
			f.NeedsXFA = true
		}
	}
	if len(f.Fields) == 0 && !f.XFA {
		return nil
	}
	for _, wd := range f.widgets {
		if wd.Page >= 0 {
			f.byPage[wd.Page] = append(f.byPage[wd.Page], wd)
		}
	}
	for p, ws := range f.byPage {
		f.byPage[p] = f.tabOrder(p, ws)
	}
	return f
}

// annotPages maps annotation references to page indices.
func (f *Form) annotPages() map[pdfread.Ref]int {
	d := f.doc
	m := map[pdfread.Ref]int{}
	n := 0
	for i := 0; i < d.NumPages() && n < maxPageScan; i++ {
		p, err := d.Page(i)
		if err != nil {
			continue
		}
		for _, o := range d.Array(p.Dict["Annots"]) {
			if n++; n > maxPageScan {
				break
			}
			if r, ok := o.(pdfread.Ref); ok {
				if _, dup := m[r]; !dup {
					m[r] = i
				}
			}
		}
	}
	return m
}

// tabOrder sorts a page's widgets for keyboard navigation: the page's
// /Tabs order (R: rows, C: columns), else the /Annots order.
func (f *Form) tabOrder(page int, ws []*Widget) []*Widget {
	d := f.doc
	p, err := d.Page(page)
	if err != nil {
		return ws
	}
	pos := map[pdfread.Ref]int{}
	for i, o := range d.Array(p.Dict["Annots"]) {
		if i >= maxPageScan {
			break
		}
		if r, ok := o.(pdfread.Ref); ok {
			if _, dup := pos[r]; !dup {
				pos[r] = i
			}
		}
	}
	out := append([]*Widget(nil), ws...)
	at := func(w *Widget) int {
		if i, ok := pos[w.Ref]; ok && w.Ref.Num != 0 {
			return i
		}
		return math.MaxInt32
	}
	switch d.Name(p.Dict["Tabs"]) {
	case "R":
		sort.SliceStable(out, func(i, j int) bool {
			a, b := out[i].Rect, out[j].Rect
			if math.Abs(a.Y1-b.Y1) > 2 {
				return a.Y1 > b.Y1
			}
			return a.X0 < b.X0
		})
	case "C":
		sort.SliceStable(out, func(i, j int) bool {
			a, b := out[i].Rect, out[j].Rect
			if math.Abs(a.X0-b.X0) > 2 {
				return a.X0 < b.X0
			}
			return a.Y1 > b.Y1
		})
	default:
		sort.SliceStable(out, func(i, j int) bool { return at(out[i]) < at(out[j]) })
	}
	return out
}

// Widgets returns the widgets on page i in tab order.
func (f *Form) Widgets(page int) []*Widget {
	if f == nil {
		return nil
	}
	return f.byPage[page]
}

// WidgetByRef returns the widget annotation r, or nil.
func (f *Form) WidgetByRef(r pdfread.Ref) *Widget {
	if f == nil || r.Num == 0 {
		return nil
	}
	return f.byRef[r]
}

// inherited holds the inheritable field attributes (12.7.3.1).
type inherited struct {
	ft     pdfread.Name
	ff     int
	v, dv  pdfread.Object
	da     string
	q      int
	maxLen int
	opt    pdfread.Array
	ti     int
}

type strKey struct {
	ref       pdfread.Ref
	max       int
	allowName bool
}

type walker struct {
	f          *Form
	seen       map[pdfread.Ref]bool
	strCache   map[strKey]string
	nodes      int
	totalOpts  int
	totalBytes int64
	pages      map[pdfread.Ref]int
}

func (w *walker) textClip(o pdfread.Object, maxBytes int) string {
	if r, ok := o.(pdfread.Ref); ok {
		k := strKey{ref: r, max: maxBytes, allowName: true}
		if s, hit := w.strCache[k]; hit {
			return s
		}
		s := clip(textOf(w.f.doc, o), maxBytes)
		if len(w.strCache) < 4096 {
			w.strCache[k] = s
		}
		return s
	}
	return clip(textOf(w.f.doc, o), maxBytes)
}

func (w *walker) pdfTextClip(o pdfread.Object, maxBytes int) (string, bool) {
	if r, ok := o.(pdfread.Ref); ok {
		k := strKey{ref: r, max: maxBytes}
		if s, hit := w.strCache[k]; hit {
			return s, true
		}
		v, ok := w.f.doc.Resolve(o).(pdfread.String)
		if !ok {
			return "", false
		}
		s := clip(pdfread.TextString(v), maxBytes)
		if len(w.strCache) < 4096 {
			w.strCache[k] = s
		}
		return s, true
	}
	v, ok := w.f.doc.Resolve(o).(pdfread.String)
	if !ok {
		return "", false
	}
	return clip(pdfread.TextString(v), maxBytes), true
}

func (w *walker) walk(o pdfread.Object, inh inherited, prefix string, depth int) {
	f, d := w.f, w.f.doc
	if depth > maxTreeDepth || w.nodes >= maxTreeNodes || len(f.Fields) >= MaxFields || w.totalBytes >= maxTotalFormBytes {
		return
	}
	w.nodes++
	ref, isRef := o.(pdfread.Ref)
	if isRef {
		if w.seen[ref] {
			return
		}
		w.seen[ref] = true
	}
	node := d.Dict(o)
	if node == nil {
		return
	}
	name := prefix
	if part, ok := w.pdfTextClip(node["T"], 512); ok {
		if name != "" {
			name += "." + part
		} else {
			name = part
		}
	}
	if v, ok := node["FT"]; ok {
		inh.ft = d.Name(v)
	}
	if v, ok := d.Int(node["Ff"]); ok {
		inh.ff = v
	}
	if v, ok := node["V"]; ok {
		inh.v = v
	}
	if v, ok := node["DV"]; ok {
		inh.dv = v
	}
	if _, ok := node["DA"]; ok {
		inh.da = w.textClip(node["DA"], maxDABytes)
	}
	if v, ok := d.Int(node["Q"]); ok {
		inh.q = v
	}
	if v, ok := d.Int(node["MaxLen"]); ok {
		inh.maxLen = v
	}
	if v := d.Array(node["Opt"]); v != nil {
		inh.opt = v
	}
	if v, ok := d.Int(node["TI"]); ok {
		inh.ti = v
	}
	kids := d.Array(node["Kids"])
	var widgetKids []pdfread.Object
	for i, k := range kids {
		if i >= MaxWidgets || w.totalBytes >= maxTotalFormBytes {
			break
		}
		kd := d.Dict(k)
		if kd == nil {
			continue
		}
		_, hasT := kd["T"]
		_, hasKids := kd["Kids"]
		if hasT || hasKids {
			w.walk(k, inh, name, depth+1)
		} else {
			widgetKids = append(widgetKids, k)
		}
	}
	if len(kids) > 0 && len(widgetKids) == 0 {
		return // a non-terminal field
	}
	merged := false
	if len(kids) == 0 {
		if d.Name(node["Subtype"]) != "Widget" && node["Rect"] == nil {
			return // a terminal field without widget
		}
		widgetKids = []pdfread.Object{o}
		merged = true
	}
	w.terminal(ref, isRef, node, name, inh, widgetKids, merged)
}

func (w *walker) terminal(ref pdfread.Ref, isRef bool, node pdfread.Dict, name string, inh inherited, kids []pdfread.Object, merged bool) {
	f, d := w.f, w.f.doc
	if w.totalBytes >= maxTotalFormBytes {
		return
	}
	fd := &Field{Name: name, Flags: inh.ff, MaxLen: max(0, min(inh.maxLen, MaxValueBytes)), Q: inh.q, DA: inh.da, dict: node, idx: len(f.Fields)}
	if isRef {
		fd.ref = ref
	}
	if label, ok := w.pdfTextClip(node["TU"], 1024); ok {
		fd.Label = label
	}
	if fd.Q < 0 || fd.Q > 2 {
		fd.Q = 0
	}
	switch inh.ft {
	case "Tx":
		fd.Kind = Text
	case "Btn":
		switch {
		case fd.Flags&FlagPushButton != 0:
			fd.Kind = Push
		case fd.Flags&FlagRadio != 0:
			fd.Kind = Radio
		default:
			fd.Kind = Check
		}
	case "Ch":
		fd.Kind = List
		if fd.Flags&FlagCombo != 0 {
			fd.Kind = Combo
		}
	case "Sig":
		fd.Kind = Signature
		if d.Resolve(inh.v) != nil {
			f.Signed = true
		}
	default:
		return
	}
	fieldCost := int64(256) + int64(len(fd.Name)) + int64(len(fd.Label)) + int64(len(fd.DA))
	if w.totalBytes+fieldCost > maxTotalFormBytes {
		w.totalBytes = maxTotalFormBytes
		return
	}
	w.totalBytes += fieldCost
	if fd.Kind == Combo || fd.Kind == List {
		for i, o := range inh.opt {
			if i >= MaxOptions || w.totalOpts >= maxTotalOptions || w.totalBytes >= maxTotalFormBytes {
				break
			}
			var op Option
			switch v := d.Resolve(o).(type) {
			case pdfread.String:
				op.Export, _ = w.pdfTextClip(o, maxOptionBytes)
				op.Label = op.Export
			case pdfread.Array:
				if len(v) >= 2 {
					op.Export = w.textClip(v[0], maxOptionBytes)
					op.Label = w.textClip(v[1], maxOptionBytes)
				} else if len(v) == 1 {
					op.Export = w.textClip(v[0], maxOptionBytes)
					op.Label = op.Export
				}
			default:
				continue
			}
			optCost := int64(len(op.Export)+len(op.Label)) + 32
			if w.totalBytes+optCost > maxTotalFormBytes {
				w.totalBytes = maxTotalFormBytes
				break
			}
			w.totalOpts++
			w.totalBytes += optCost
			fd.Options = append(fd.Options, op)
		}
		fd.TopIdx = max(0, min(inh.ti, len(fd.Options)-1))
	}
	if rem := maxTotalFormBytes - w.totalBytes; rem > 32 {
		fd.orig = valueOf(d, fd.Kind, inh.v, rem)
		for _, s := range fd.orig {
			w.totalBytes += int64(len(s)) + 32
		}
	}
	if rem := maxTotalFormBytes - w.totalBytes; rem > 16 {
		fd.def = valueOf(d, fd.Kind, inh.dv, rem)
		for _, s := range fd.def {
			w.totalBytes += int64(len(s)) + 16
		}
	}
	for _, k := range kids {
		if len(f.widgets) >= MaxWidgets || w.totalBytes >= maxTotalFormBytes {
			break
		}
		wr, wIsRef := k.(pdfread.Ref)
		if wIsRef && wr != ref && w.seen[wr] {
			continue
		}
		if wIsRef {
			w.seen[wr] = true
		}
		wd := d.Dict(k)
		r, ok := d.Rect(wd["Rect"])
		if !ok {
			continue
		}
		wg := &Widget{Field: fd, Rect: r, Page: -1, DA: fd.DA, Q: fd.Q, dict: wd, Border: 1, Style: 'S', idx: len(f.widgets)}
		if wIsRef {
			wg.Ref = wr
			if p, ok := w.pages[wr]; ok {
				wg.Page = p
			}
		}
		if wg.Page < 0 {
			if pr, ok := wd["P"].(pdfread.Ref); ok {
				if i := d.PageIndex(pr); i >= 0 {
					wg.Page = i
				}
			}
		}
		wg.Flags, _ = d.Int(wd["F"])
		sameDict := merged || (wIsRef && isRef && wr == ref)
		var ownDACost int64
		if !sameDict {
			if _, ok := wd["DA"]; ok {
				wg.DA = w.textClip(wd["DA"], maxDABytes)
				ownDACost = int64(len(wg.DA))
			}
		}
		if q, ok := d.Int(wd["Q"]); ok && q >= 0 && q <= 2 {
			wg.Q = q
		}
		w.readMK(wg)
		ap := d.Dict(wd["AP"])
		if ap != nil {
			switch n := d.Resolve(ap["N"]).(type) {
			case *pdfread.Stream:
				wg.hasAP = true
			case pdfread.Dict:
				wg.hasAP = len(n) > 0
				if fd.Kind == Check || fd.Kind == Radio {
					keys := make([]string, 0, len(n))
					for k := range n {
						if k != "Off" {
							keys = append(keys, string(k))
						}
					}
					sort.Strings(keys)
					if len(keys) > 0 {
						wg.OnState = keys[0]
					}
				}
			}
		}
		if (fd.Kind == Check || fd.Kind == Radio) && wg.OnState == "" {
			// no appearance: the export value of /Opt (by widget
			// position), else "Yes" (check boxes) or a per-widget name
			wg.OnState = "Yes"
			if fd.Kind == Radio {
				wg.OnState = fmt.Sprintf("%d", len(fd.Widgets))
			}
			if oa := inh.opt; len(fd.Widgets) < len(oa) {
				if s := w.textClip(oa[len(fd.Widgets)], 127); s != "" {
					wg.OnState = s
				}
			}
		}
		if fd.Kind == Push {
			wg.Action = readAction(d, wd["A"])
		}
		wCost := int64(256) + ownDACost + int64(len(wg.Caption)) + int64(len(wg.OnState)) + int64(len(wg.Action.URI))
		if w.totalBytes+wCost > maxTotalFormBytes {
			w.totalBytes = maxTotalFormBytes
			break
		}
		w.totalBytes += wCost
		if wg.Ref.Num != 0 {
			f.byRef[wg.Ref] = wg
		}
		fd.Widgets = append(fd.Widgets, wg)
		f.widgets = append(f.widgets, wg)
	}
	if len(fd.Widgets) == 0 {
		return
	}
	if fd.Kind == Check || fd.Kind == Radio {
		seen := map[string]bool{}
		for _, wg := range fd.Widgets {
			if !seen[wg.OnState] {
				seen[wg.OnState] = true
				fd.states = append(fd.states, wg.OnState)
			}
		}
		if len(fd.orig) == 0 {
			// no /V: the state shown by the widgets (/AS)
			for _, wg := range fd.Widgets {
				if as := string(d.Name(wg.dict["AS"])); as != "" && as != "Off" {
					fd.orig = []string{as}
					w.totalBytes += int64(len(as)) + 32
					break
				}
			}
		}
	}
	fd.value = append([]string(nil), fd.orig...)
	f.Fields = append(f.Fields, fd)
}

func (w *walker) readMK(wg *Widget) {
	d := w.f.doc
	wd := wg.dict
	mk := d.Dict(wd["MK"])
	if mk != nil {
		wg.BG = colorOf(d, mk["BG"])
		wg.BC = colorOf(d, mk["BC"])
		if caption, ok := w.pdfTextClip(mk["CA"], 1024); ok {
			wg.Caption = caption
		}
		if r, ok := d.Int(mk["R"]); ok {
			wg.Rotate = ((r%360 + 360) % 360) / 90 * 90
		}
	}
	if bs := d.Dict(wd["BS"]); bs != nil {
		if v, ok := d.Num(bs["W"]); ok && v >= 0 && v < 100 {
			wg.Border = v
		}
		if s := d.Name(bs["S"]); len(s) > 0 {
			wg.Style = s[0]
		}
	} else if b := d.Array(wd["Border"]); len(b) >= 3 {
		if v, ok := d.Num(b[2]); ok && v >= 0 && v < 100 {
			wg.Border = v
		}
	}
	if wg.BC == nil {
		wg.Border = 0
	}
}

func readAction(d *pdfread.Document, o pdfread.Object) Action {
	a := d.Dict(o)
	if a == nil {
		return Action{}
	}
	switch s := d.Name(a["S"]); s {
	case "ResetForm":
		return Action{Kind: "ResetForm"}
	case "URI":
		if u, ok := d.Resolve(a["URI"]).(pdfread.String); ok && len(u) <= 4096 {
			return Action{Kind: "URI", URI: string(u)}
		}
	case "Named":
		switch n := string(d.Name(a["N"])); n {
		case "NextPage", "PrevPage", "FirstPage", "LastPage", "Print":
			return Action{Kind: "Named", Named: n}
		}
	}
	return Action{}
}

// valueOf converts a /V or /DV value within maxBytes.
func valueOf(d *pdfread.Document, k Kind, o pdfread.Object, maxBytes int64) []string {
	if maxBytes <= 0 {
		return nil
	}
	switch v := d.Resolve(o).(type) {
	case pdfread.String:
		return []string{clip(pdfread.TextString(v), min(MaxValueBytes, int(maxBytes)))}
	case pdfread.Name:
		if k == Check || k == Radio {
			if v == "Off" || v == "" {
				return nil
			}
			return []string{clip(string(v), min(127, int(maxBytes)))}
		}
		return []string{clip(string(v), min(MaxValueBytes, int(maxBytes)))}
	case pdfread.Array:
		if k != List && k != Combo {
			return nil
		}
		var out []string
		var used int64
		for i, e := range v {
			if i >= MaxOptions || used >= maxBytes {
				break
			}
			if s := textOf(d, e); s != "" {
				s = clip(s, maxOptionBytes)
				if used+int64(len(s))+16 > maxBytes {
					break
				}
				used += int64(len(s)) + 16
				out = append(out, s)
			}
		}
		return out
	case *pdfread.Stream:
		// rich text or long values as a stream: not supported
	}
	return nil
}

func textOf(d *pdfread.Document, o pdfread.Object) string {
	switch v := d.Resolve(o).(type) {
	case pdfread.String:
		return pdfread.TextString(v)
	case pdfread.Name:
		return string(v)
	}
	return ""
}

func colorOf(d *pdfread.Document, o pdfread.Object) []float64 {
	a := d.Array(o)
	if len(a) != 1 && len(a) != 3 && len(a) != 4 {
		return nil
	}
	out := make([]float64, len(a))
	for i, e := range a {
		v, ok := d.Num(e)
		if !ok || v != v {
			return nil
		}
		out[i] = math.Max(0, math.Min(1, v))
	}
	return out
}

// clip cuts s to at most n bytes without splitting a UTF-8 sequence at
// the end (invalid bytes elsewhere are left as they are, as in a short s).
// When truncated it clones the prefix so callers do not pin a huge backing buffer.
func clip(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	s = s[:n]
	// the last rune start within the final UTFMax bytes
	j := len(s) - 1
	for j > 0 && j > len(s)-utf8.UTFMax && !utf8.RuneStart(s[j]) {
		j--
	}
	if j >= 0 && utf8.RuneStart(s[j]) && !utf8.FullRuneInString(s[j:]) {
		s = s[:j]
	}
	return strings.Clone(s)
}

// ---- values ----

// Value returns the field's current value: text fields and combo boxes
// one string (possibly empty), check boxes and radios the selected state
// name (empty: off), list boxes the selected export values.
func (f *Form) Value(fd *Field) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), fd.value...)
}

// Text returns a text or combo field's value.
func (f *Form) Text(fd *Field) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(fd.value) == 0 {
		return ""
	}
	return fd.value[0]
}

// Checked reports whether a check box or radio widget is on.
func (f *Form) Checked(w *Widget) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(w.Field.value) > 0 && w.Field.value[0] == w.OnState
}

// Selected reports whether option i of a choice field is selected.
func (f *Form) Selected(fd *Field, i int) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i < 0 || i >= len(fd.Options) {
		return false
	}
	for _, v := range fd.value {
		if v == fd.Options[i].Export {
			return true
		}
	}
	return false
}

// SetText sets a text field's (or an editable combo box's) value; it is
// cut at MaxLen characters. It reports whether the value changed.
func (f *Form) SetText(fd *Field, s string) bool {
	if fd == nil || fd.ReadOnly() || fd.Kind != Text && (fd.Kind != Combo || fd.Flags&FlagEdit == 0) {
		return false
	}
	s = clip(strings.ToValidUTF8(s, "\uFFFD"), MaxValueBytes)
	if fd.Kind == Combo || fd.Flags&FlagMultiline == 0 {
		s = strings.Map(func(r rune) rune {
			if r == '\n' || r == '\r' {
				return ' '
			}
			return r
		}, s)
	}
	if fd.MaxLen > 0 {
		if rs := []rune(s); len(rs) > fd.MaxLen {
			s = string(rs[:fd.MaxLen])
		}
	}
	return f.set(fd, []string{s})
}

// SetChecked turns a check box or radio widget on or off (radios: on
// selects this widget's state; off is refused with NoToggleToOff).
func (f *Form) SetChecked(w *Widget, on bool) bool {
	fd := w.Field
	if fd.ReadOnly() || fd.Kind != Check && fd.Kind != Radio {
		return false
	}
	if on {
		return f.set(fd, []string{w.OnState})
	}
	if fd.Kind == Radio && fd.Flags&FlagNoToggleToOff != 0 {
		return false
	}
	f.mu.Lock()
	cur := len(fd.value) > 0 && fd.value[0] == w.OnState
	f.mu.Unlock()
	if !cur {
		return false
	}
	return f.set(fd, nil)
}

// SetChoice selects the options at the given indices of a choice field
// (one at most unless the field is multi-select).
func (f *Form) SetChoice(fd *Field, sel []int) bool {
	if fd == nil || fd.ReadOnly() || fd.Kind != Combo && fd.Kind != List {
		return false
	}
	var v []string
	for _, i := range sel {
		if i >= 0 && i < len(fd.Options) {
			v = append(v, fd.Options[i].Export)
			if fd.Flags&FlagMultiSelect == 0 || fd.Kind == Combo {
				break
			}
		}
	}
	return f.set(fd, v)
}

// Reset puts every field back to its default value (/DV).
func (f *Form) Reset() {
	for _, fd := range f.Fields {
		if !fd.ReadOnly() && fd.Kind != Push {
			f.set(fd, fd.def)
		}
	}
}

func (f *Form) set(fd *Field, v []string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if equalStrings(fd.value, v) {
		return false
	}
	fd.value = append([]string(nil), v...)
	for _, w := range fd.Widgets {
		if old, ok := f.aps[w]; ok {
			if old != nil {
				f.apsBytes -= int64(len(old.Raw()))
			}
			delete(f.aps, w)
		}
	}
	f.gen++
	return true
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// Modified reports whether a value differs from the document's.
func (f *Form) Modified() bool {
	if f == nil {
		return false
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, fd := range f.Fields {
		if !equalStrings(fd.value, fd.orig) {
			return true
		}
	}
	return false
}

// Generation is bumped by every value change.
func (f *Form) Generation() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gen
}
