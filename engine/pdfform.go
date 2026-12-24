package engine

import (
	"context"
	"fmt"
	"html"
	"math"
	"strconv"
	"strings"
	"sync"
	"time"

	"browser/dom"
	"browser/internal/geom"
	"browser/internal/i18n"
	"browser/pdfform"
	"browser/pdfread"
)

// PDF form filling in the built-in viewer (pdfview.go; fields and
// appearances: pdfform).
//
// Each page has a form layer above its text and link layers holding one
// HTML control per visible, editable widget (input, textarea, select,
// checkbox, radio, button), positioned over the widget at the current
// zoom. The controls give focus, Tab order (the page's /Tabs order),
// keyboard and IME input, the select popups and accessibility for free;
// they are transparent except while a text control has focus, so the
// page bitmap, which pdfrender draws with the appearance streams pdfform
// generates for the current values, shows the values exactly as they
// print and save.
//
//   - Values flow from the controls to the form on trusted input and
//     change events (engine Go listeners: the viewer document has no
//     script). A change bumps the generation of the pages showing the
//     field; their bitmaps re-render, and a text control keeps showing
//     its text (class pend) until a bitmap of that generation is in.
//   - Download, Ctrl+S and Save as write the filled PDF (an incremental
//     update: pdfform.Save); print renders the filled values.
//   - No PDF JavaScript: field actions, formatting, calculation and
//     validation scripts are ignored. Push buttons run reset-form,
//     http(s)/mailto URI and page/print named actions only.
//   - XFA forms that need XFA get a notice bar; hybrid forms are filled
//     through their AcroForm fields.

const (
	pdfMaxFormElems   = 10000 // controls in one viewer (other widgets are drawn only)
	pdfMaxFormOptions = 50000 // <option> elements in one viewer
)

const pdfFormCSS = `
.fl{position:absolute;left:0;top:0;width:100%;height:100%;pointer-events:none}
.fl>*{position:absolute;box-sizing:border-box;margin:0;border:0;border-radius:0;padding:0 2px;background:rgba(0,84,255,.13);
 color:transparent;caret-color:#000;font-family:Helvetica,Arial,sans-serif;line-height:normal;pointer-events:auto;outline:none;min-width:0;min-height:0}
.fl>textarea{resize:none;overflow:hidden;padding:1px 2px;white-space:pre-wrap}
.fl>input:focus,.fl>textarea:focus,.fl>select:focus,.fl>.pend{background:#fff;color:#000}
.fl>:focus{outline:2px solid #1a73e8;outline-offset:0}
.fl>input[type=checkbox],.fl>input[type=radio]{appearance:none;cursor:pointer;padding:0}
.fl>input[type=radio]{border-radius:50%}
.fl>input[type=checkbox]:focus,.fl>input[type=radio]:focus{background:rgba(0,84,255,.13)}
.fl>select{appearance:none;cursor:pointer}
.fl>select[size]{appearance:auto;background:#fff;color:#000;padding:0}
.fl option{color:#000;background:#fff}
.fl>button{background:transparent;cursor:pointer;padding:0}
.fl>button:hover{background:rgba(0,84,255,.13)}
.fl>.req{box-shadow:inset 0 0 0 1px rgba(220,0,0,.6)}
#xfa{position:fixed;top:48px;inset-inline-start:0;inset-inline-end:0;z-index:8;background:#fef7e0;color:#3c4043;font-size:13px;padding:8px 16px;box-shadow:0 1px 3px rgba(0,0,0,.4)}
body.side #xfa{inset-inline-start:var(--sbw, 260px)}
@media print{.fl,#xfa{display:none!important}}
`

// pdfForm is the viewer's form state (loop goroutine, except form and
// gen, which render workers read).
type pdfForm struct {
	v      *pdfViewer
	form   *pdfform.Form
	els    []*dom.Node // per widget index: its control (nil: none)
	byEl   map[*dom.Node]*pdfform.Widget
	layers []*dom.Node // per page: the form layer
	n      int         // controls written
	opts   int         // options written

	genMu   sync.Mutex
	pageGen map[int]uint64 // bumped when a field shown on the page changes
	pend    map[*dom.Node]pendMark
	listen  bool
}

type pendMark struct {
	page int
	gen  uint64
}

// newPDFForm loads the document's form (nil without one).
func newPDFForm(v *pdfViewer) *pdfForm {
	f := pdfform.Load(v.doc, v.r.FormFonts())
	if f == nil {
		return nil
	}
	return &pdfForm{v: v, form: f, byEl: map[*dom.Node]*pdfform.Widget{}, pageGen: map[int]uint64{}, pend: map[*dom.Node]pendMark{}}
}

// gen returns page i's form generation (any goroutine).
func (pf *pdfForm) gen(i int) uint64 {
	if pf == nil {
		return 0
	}
	pf.genMu.Lock()
	defer pf.genMu.Unlock()
	return pf.pageGen[i]
}

// appearance is the renderer hook (render workers).
func (pf *pdfForm) appearance() func(pdfread.Ref) *pdfread.Stream {
	if pf == nil {
		return nil
	}
	return pf.form.Appearance
}

// noticeHTML is the XFA notice bar.
func (pf *pdfForm) noticeHTML() string {
	if pf == nil || !pf.form.NeedsXFA {
		return ""
	}
	msg := i18n.T("pdfform.xfa_notice", "This form needs XFA, which is not supported. Some fields or pages may be missing or not fillable.")
	return `<div id="xfa" role="status">` + html.EscapeString(msg) + `</div>`
}

// layerHTML writes page i's form layer with its controls.
func (pf *pdfForm) layerHTML(b *strings.Builder, i int) {
	b.WriteString(`<div class="fl">`)
	if pf != nil {
		for _, w := range pf.form.Widgets(i) {
			pf.controlHTML(b, w)
		}
	}
	b.WriteString(`</div>`)
}

func (pf *pdfForm) controlHTML(b *strings.Builder, w *pdfform.Widget) {
	fd := w.Field
	if w.Hidden() || pf.n >= pdfMaxFormElems || (fd.ReadOnly() && fd.Kind != pdfform.Push) {
		return
	}
	if fd.Kind == pdfform.Push && w.Action.Kind == "" {
		return
	}
	f := pf.form
	pf.n++
	label := fd.Label
	if label == "" {
		label = fd.Name
		if k := strings.LastIndexByte(label, '.'); k >= 0 {
			label = label[k+1:]
		}
	}
	attrs := ` data-w="` + strconv.Itoa(w.Index()) + `" style="` + pf.style(w) + `" aria-label="` + html.EscapeString(label) + `"`
	if fd.Flags&pdfform.FlagRequired != 0 {
		attrs += ` aria-required="true"`
	}
	switch fd.Kind {
	case pdfform.Text:
		val := html.EscapeString(f.Text(fd))
		spell := ""
		if fd.Flags&pdfform.FlagDoNotSpellCheck != 0 {
			spell = ` spellcheck="false"`
		}
		ml := ""
		if fd.MaxLen > 0 {
			ml = ` maxlength="` + strconv.Itoa(fd.MaxLen) + `"`
		}
		if fd.Flags&pdfform.FlagMultiline != 0 {
			b.WriteString(`<textarea` + attrs + ml + spell + `>` + val + `</textarea>`)
			return
		}
		typ := "text"
		if fd.Flags&pdfform.FlagPassword != 0 {
			typ = "password"
		}
		b.WriteString(`<input type="` + typ + `" autocomplete="off"` + attrs + ml + spell + ` value="` + val + `">`)
	case pdfform.Check, pdfform.Radio:
		typ := "checkbox"
		name := ""
		if fd.Kind == pdfform.Radio {
			typ = "radio"
			name = ` name="pdff` + strconv.Itoa(fd.Index()) + `"`
		}
		chk := ""
		if f.Checked(w) {
			chk = " checked"
		}
		b.WriteString(`<input type="` + typ + `"` + name + attrs + chk + `>`)
	case pdfform.Combo, pdfform.List:
		extra := ""
		if fd.Kind == pdfform.List {
			rows := max(2, int(w.Rect.H()/14))
			extra = ` size="` + strconv.Itoa(rows) + `"`
			if fd.Flags&pdfform.FlagMultiSelect != 0 {
				extra += " multiple"
			}
		}
		b.WriteString(`<select` + attrs + extra + `>`)
		cur := f.Value(fd)
		found := false
		if fd.Kind == pdfform.Combo {
			// a combo box shows its value; an empty first entry lets the
			// user clear it
			b.WriteString(`<option value="-1"></option>`)
		}
		for k, o := range fd.Options {
			if pf.opts >= pdfMaxFormOptions {
				break
			}
			pf.opts++
			sel := ""
			if f.Selected(fd, k) {
				sel = " selected"
				found = true
			}
			lab := o.Label
			if strings.TrimSpace(lab) == "" {
				lab = o.Export
			}
			b.WriteString(`<option value="` + strconv.Itoa(k) + `"` + sel + `>` + html.EscapeString(lab) + `</option>`)
		}
		if fd.Kind == pdfform.Combo && !found && len(cur) > 0 && cur[0] != "" {
			// a typed value of an editable combo box
			b.WriteString(`<option value="v" selected>` + html.EscapeString(cur[0]) + `</option>`)
		}
		b.WriteString(`</select>`)
	case pdfform.Push:
		b.WriteString(`<button type="button" data-pdfv="field"` + attrs + `></button>`)
	}
}

// rect returns a widget's box in CSS px at the current zoom and
// rotation.
func (pf *pdfForm) rect(w *pdfform.Widget) (x, y, wd, ht float64) {
	v := pf.v
	if w.Page < 0 || w.Page >= len(v.geom) {
		return 0, 0, 0, 0
	}
	g := v.geom[w.Page]
	r := w.Rect
	p0 := g.Matrix.Apply(geom.Pt(r.X0, r.Y0))
	p1 := g.Matrix.Apply(geom.Pt(r.X1, r.Y1))
	s := pdfPt * v.zoom
	x0, x1 := math.Min(p0.X, p1.X)*s, math.Max(p0.X, p1.X)*s
	y0, y1 := math.Min(p0.Y, p1.Y)*s, math.Max(p0.Y, p1.Y)*s
	return x0, y0, x1 - x0, y1 - y0
}

// style is a control's style attribute: position, size and font size.
func (pf *pdfForm) style(w *pdfform.Widget) string {
	x, y, wd, ht := pf.rect(w)
	fd := w.Field
	size := daSize(w.DA)
	s := pdfPt * pf.v.zoom
	multi := fd.Kind == pdfform.Text && fd.Flags&pdfform.FlagMultiline != 0 || fd.Kind == pdfform.List
	h := w.Rect.H()
	if w.Rotate == 90 || w.Rotate == 270 {
		h = w.Rect.W()
	}
	if size <= 0 {
		if multi {
			size = 12
		} else {
			size = math.Max(4, (h-2)/1.15)
		}
	}
	fs := math.Max(1, math.Min(size*s, 500))
	st := fmt.Sprintf("left:%.2fpx;top:%.2fpx;width:%.2fpx;height:%.2fpx;font-size:%.2fpx", x, y, wd, ht, fs)
	if fd.Kind == pdfform.Text && fd.Flags&pdfform.FlagComb != 0 && fd.MaxLen > 0 && fd.MaxLen <= 1000 && !multi {
		cell := wd / float64(fd.MaxLen)
		gap := math.Max(0, cell-0.6*fs)
		st += fmt.Sprintf(";font-family:monospace;letter-spacing:%.2fpx;padding:0 0 0 %.2fpx", gap, gap/2)
	}
	switch w.Q {
	case 1:
		st += ";text-align:center"
	case 2:
		st += ";text-align:right"
	}
	return st
}

// daSize returns the font size of a default appearance string (0: auto).
func daSize(da string) float64 {
	f := strings.Fields(da)
	for i := 2; i < len(f) && i < 64; i++ {
		if f[i] == "Tf" {
			if v, err := strconv.ParseFloat(f[i-1], 64); err == nil && v >= 0 && v < 1000 {
				return v
			}
		}
	}
	return 0
}

// bind locates the form layers and controls once the viewer document is
// parsed, and installs the input listeners (once).
func (pf *pdfForm) bind(pageDivs []*dom.Node) {
	if pf == nil {
		return
	}
	pf.layers = make([]*dom.Node, len(pageDivs))
	pf.els = make([]*dom.Node, pf.widgetCount())
	pf.byEl = map[*dom.Node]*pdfform.Widget{}
	for i, div := range pageDivs {
		for k := div.FirstChild; k != nil; k = k.NextSibling {
			if k.Type == dom.ElementNode && k.HasClass("fl") {
				pf.layers[i] = k
			}
		}
		ws := pf.form.Widgets(i)
		if pf.layers[i] == nil {
			continue
		}
		for c := pf.layers[i].FirstChild; c != nil; c = c.NextSibling {
			if c.Type != dom.ElementNode {
				continue
			}
			idx, err := strconv.Atoi(c.GetAttr("data-w"))
			if err != nil || idx < 0 || idx >= len(pf.els) {
				continue
			}
			for _, w := range ws {
				if w.Index() == idx {
					pf.els[idx] = c
					pf.byEl[c] = w
					break
				}
			}
		}
	}
	if pf.listen {
		return
	}
	pf.listen = true
	d := pf.v.ds.doc
	d.Node.AddEventListener("input", &dom.Listener{Type: "input", Capture: true, Callback: func(ev *dom.Event) {
		if ev.IsTrusted {
			pf.onInput(ev, false)
		}
	}})
	d.Node.AddEventListener("change", &dom.Listener{Type: "change", Capture: true, Callback: func(ev *dom.Event) {
		if ev.IsTrusted {
			pf.onInput(ev, true)
		}
	}})
	d.Node.AddEventListener("focusout", &dom.Listener{Type: "focusout", Capture: true, Callback: func(ev *dom.Event) {
		if ev.IsTrusted {
			pf.onBlur(ev)
		}
	}})
}

func (pf *pdfForm) widgetCount() int {
	n := 0
	for _, fd := range pf.form.Fields {
		for _, w := range fd.Widgets {
			n = max(n, w.Index()+1)
		}
	}
	return n
}

// onInput applies a trusted input or change event of a control.
func (pf *pdfForm) onInput(ev *dom.Event, commit bool) {
	t, ok := ev.Target.(*dom.Node)
	if !ok || t == nil || pf.v.closed.Load() {
		return
	}
	w := pf.byEl[t]
	if w == nil {
		return
	}
	f := pf.form
	fd := w.Field
	changed := false
	switch fd.Kind {
	case pdfform.Text:
		changed = f.SetText(fd, t.Value())
		if commit || changed {
			pf.markPending(t, w)
		}
	case pdfform.Check, pdfform.Radio:
		changed = f.SetChecked(w, t.Checked())
	case pdfform.Combo, pdfform.List:
		var sel []int
		keep := false
		for _, o := range t.SelectedOptions() {
			v := o.GetAttr("value")
			if v == "v" {
				keep = true // the editable combo's own value: unchanged
				continue
			}
			if k, err := strconv.Atoi(v); err == nil && k >= 0 {
				sel = append(sel, k)
			}
		}
		if !keep {
			changed = f.SetChoice(fd, sel)
		}
	}
	if !changed && !commit {
		return
	}
	pf.syncField(fd, t)
	if fd.Kind == pdfform.Text && !commit {
		return // typing: the control shows the text; pages re-render on change or blur
	}
	pf.bump(fd)
}

// onBlur re-renders the pages of a text field left with a pending value
// (typed and put back, so no change event).
func (pf *pdfForm) onBlur(ev *dom.Event) {
	t, ok := ev.Target.(*dom.Node)
	if !ok || t == nil || pf.v.closed.Load() {
		return
	}
	if w := pf.byEl[t]; w != nil {
		if m, pending := pf.pend[t]; pending && pf.gen(m.page) < m.gen {
			pf.bump(w.Field)
		}
	}
}

// markPending keeps a text control showing its text until the page
// bitmap shows the value.
func (pf *pdfForm) markPending(el *dom.Node, w *pdfform.Widget) {
	if !el.HasClass("pend") {
		el.SetAttribute("class", strings.TrimSpace(el.GetAttr("class")+" pend"))
	}
	pf.pend[el] = pendMark{page: w.Page, gen: pf.gen(w.Page) + 1}
}

// syncField updates the other controls of a field (widgets on several
// pages, radio-like check boxes) from the form's value.
func (pf *pdfForm) syncField(fd *pdfform.Field, from *dom.Node) {
	f := pf.form
	for _, w := range fd.Widgets {
		if w.Index() >= len(pf.els) {
			continue
		}
		el := pf.els[w.Index()]
		if el == nil {
			continue
		}
		switch fd.Kind {
		case pdfform.Text:
			if el != from {
				if s := f.Text(fd); el.Value() != s {
					el.SetValue(s)
				}
				pf.markPending(el, w)
			}
		case pdfform.Check, pdfform.Radio:
			if on := f.Checked(w); el.Checked() != on {
				el.SetChecked(on)
			}
		case pdfform.Combo, pdfform.List:
			if el == from {
				continue
			}
			for _, o := range el.Options() {
				k, err := strconv.Atoi(o.GetAttr("value"))
				on := err == nil && f.Selected(fd, k)
				if o.Selected() != on {
					o.SetSelected(on)
				}
			}
		}
	}
}

// bump marks the pages showing fd for re-rendering.
func (pf *pdfForm) bump(fd *pdfform.Field) {
	pf.genMu.Lock()
	seen := map[int]bool{}
	for _, w := range fd.Widgets {
		if w.Page >= 0 && !seen[w.Page] {
			seen[w.Page] = true
			pf.pageGen[w.Page]++
		}
	}
	pf.genMu.Unlock()
	ds := pf.v.ds
	ds.loadGen++ // canvases are not damage-tracked: repaint the frame
	ds.p.dirty = true
}

// installed is called when a page bitmap of form generation gen is in:
// text controls waiting for it stop showing their text.
func (pf *pdfForm) installed(page int, gen uint64) {
	if pf == nil || len(pf.pend) == 0 {
		return
	}
	for el, m := range pf.pend {
		if m.page == page && gen >= m.gen {
			delete(pf.pend, el)
			cls := strings.TrimSpace(strings.ReplaceAll(" "+el.GetAttr("class")+" ", " pend ", " "))
			if cls == "" {
				el.RemoveAttribute("class")
			} else {
				el.SetAttribute("class", cls)
			}
		}
	}
}

// relayout repositions the controls (zoom or rotation change).
func (pf *pdfForm) relayout() {
	if pf == nil {
		return
	}
	for idx, el := range pf.els {
		if el == nil {
			continue
		}
		if w := pf.byEl[el]; w != nil && w.Index() == idx {
			el.SetAttribute("style", pf.style(w))
		}
	}
}

// push runs a push button's action (trusted click).
func (pf *pdfForm) push(el *dom.Node) {
	if pf == nil {
		return
	}
	w := pf.byEl[el]
	if w == nil || w.Field.Kind != pdfform.Push {
		return
	}
	v := pf.v
	switch w.Action.Kind {
	case "ResetForm":
		pf.form.Reset()
		for _, fd := range pf.form.Fields {
			pf.syncField(fd, nil)
			pf.bump(fd)
		}
	case "URI":
		if href := safeLinkURI(w.Action.URI); href != "" {
			v.ds.navigateNamed("", navRequest{url: href}) // as the link layer's links
		}
	case "Named":
		cur := v.currentPage()
		switch w.Action.Named {
		case "NextPage":
			v.goToPage(min(cur+1, len(v.geom)-1), math.NaN(), math.NaN())
		case "PrevPage":
			v.goToPage(max(cur-1, 0), math.NaN(), math.NaN())
		case "FirstPage":
			v.goToPage(0, math.NaN(), math.NaN())
		case "LastPage":
			v.goToPage(len(v.geom)-1, math.NaN(), math.NaN())
		case "Print":
			if v.ds.p.cfg.OnPrint != nil {
				v.ds.p.cfg.OnPrint()
			}
		}
	}
}

// saveBytes returns the bytes to save: the filled document when a value
// changed, else the original.
func (pf *pdfForm) saveBytes() []byte {
	v := pf.v
	if !pf.form.Modified() {
		return v.data
	}
	out, err := pf.form.Save()
	if err != nil {
		v.ds.p.console("warning", "PDF form: "+err.Error()) // i18n:ignore (developer-facing)
	}
	if len(out) == 0 {
		return v.data
	}
	return out
}

// pdfTopViewers maps a page to the viewer of its top-level document
// while it shows one (Ctrl+S and Save as save the PDF, not the viewer).
var pdfTopViewers sync.Map // *Page -> *pdfViewer

// ShowsPDFViewer reports whether the page's top-level document is the
// built-in PDF viewer (which never runs page scripts: the UI hides its
// JavaScript hints there). Goroutine-safe; no wait for the page loop.
func (p *Page) ShowsPDFViewer() bool {
	_, ok := pdfTopViewers.Load(p)
	return ok
}

// SavePDFViewer saves the PDF shown by the page's built-in viewer, with
// the values filled into its form, through the download manager (as the
// viewer's download button). It returns false, and does nothing, when
// the page does not show the viewer.
func (p *Page) SavePDFViewer() bool {
	if _, ok := pdfTopViewers.Load(p); !ok {
		return false // the usual case: no viewer, no wait for the loop
	}
	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	saved := false
	p.do(ctx, "user-interaction", func(d *Doc) {
		if ds := d.ds; ds != nil && ds.pdf != nil && !ds.pdf.closed.Load() && !ds.unloaded {
			ds.pdf.download()
			saved = true
		}
	})
	return saved
}
