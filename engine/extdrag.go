package engine

import (
	"strings"

	"browser/dom"
	"browser/internal/geom"
	"browser/platform"
	"browser/webapi"
)

// Drags from other applications (a file manager, a text editor) over the
// page: the embedder forwards the window system's platform.DragEvent
// with Page.ExternalDrag.
//
// The drag runs like a drag within the page without a source (no
// dragstart, drag or dragend): dragenter/dragleave follow the element
// under the pointer, in the frame under it, and dragover decides the
// operation. The DataTransfer is in protected mode until the drop: its
// types include "Files" and its items list the files' types, but files
// and getAsFile() are empty. The files are read (LoadChosenFiles bounds)
// only when they are dropped on a target that accepts the drop, and are
// then readable in the drop event. A drop the page does not cancel sets
// the files of an <input type=file> under the pointer (as browsers do)
// or inserts dropped text into an editable target; anywhere else it does
// nothing (browsers would navigate to the file; we never do).

type extDrag struct {
	doc       *docState // document under the pointer
	data      *webapi.DragData
	immediate *dom.Node
	current   *dom.Node
	op        string
	files     []string // dropped file paths (known at enter on some systems)
	hasFiles  bool
}

// maxDragText bounds dropped text.
const maxDragText = 1 << 20

// ExternalDrag delivers a drag from another application over the page.
// e.X and e.Y are device pixels relative to the page viewport, as for
// SendInput. Moves are coalesced like pointer moves. On a drop the target
// accepts, the files are read off the page goroutine before the drop
// event fires.
func (p *Page) ExternalDrag(e platform.DragEvent) {
	if len(e.Files) > platform.MaxDragFiles {
		e.Files = e.Files[:platform.MaxDragFiles]
	}
	if len(e.Text) > maxDragText {
		e.Text = e.Text[:maxDragText]
	}
	if len(e.URIs) > platform.MaxDragFiles {
		e.URIs = e.URIs[:platform.MaxDragFiles]
	}
	p.inputMu.Lock()
	if e.Kind == platform.DragOver {
		if p.pendingDrag != nil {
			*p.pendingDrag = e
			p.inputMu.Unlock()
			return
		}
		slot := &e
		p.pendingDrag = slot
		if !p.post("user-interaction", func() {
			p.inputMu.Lock()
			ev := *slot
			if p.pendingDrag == slot {
				p.pendingDrag = nil
			}
			p.inputMu.Unlock()
			p.handleExtDrag(ev)
		}) {
			p.pendingDrag = nil
		}
		p.inputMu.Unlock()
		return
	}
	p.pendingDrag = nil
	p.inputMu.Unlock()
	p.post("user-interaction", func() { p.handleExtDrag(e) })
}

// extDragDoc returns the document at viewport point (x, y) of the top
// document (descending into frames) and the point in its viewport.
func (p *Page) extDragDoc(x, y float64) (*docState, float64, float64) {
	ds := p.cur
	for i := 0; ds != nil && i < 16; i++ {
		child, r := ds.frameAt(x, y)
		if child == nil || child.unloaded {
			break
		}
		ds, x, y = child, x-r.Min.X, y-r.Min.Y
	}
	return ds, x, y
}

func (p *Page) handleExtDrag(e platform.DragEvent) {
	xd := p.xd
	if e.Kind == platform.DragEnter || xd == nil {
		if xd != nil {
			p.extDragLeave(xd, e)
		}
		if e.Kind == platform.DragLeave {
			p.xd = nil
			return
		}
		xd = &extDrag{data: webapi.NewDragData(), op: "none"}
		xd.data.SetEffectAllowed("all")
		p.xd = xd
	}
	if len(e.Files) > 0 {
		xd.files = e.Files
	}
	xd.hasFiles = xd.hasFiles || e.HasFiles || len(e.Files) > 0
	data := xd.data
	data.SetHasFiles(xd.hasFiles)
	if len(xd.files) > 0 && len(data.Files()) == 0 {
		// names and types only until the drop (protected mode hides them
		// from script, items show the types)
		ph := make([]webapi.FormFile, len(xd.files))
		for i, f := range xd.files {
			name := f[strings.LastIndexAny(f, `/\`)+1:]
			ph[i] = webapi.FormFile{Name: name, Type: guessFileType(name)}
		}
		data.SetFiles(ph)
	}
	switch e.Kind {
	case platform.DragLeave:
		p.extDragLeave(xd, e)
		p.xd = nil
	case platform.DragEnter, platform.DragOver:
		p.extDragMove(xd, e)
	case platform.DragDrop:
		p.extDragMove(xd, e)
		if p.xd != xd {
			return
		}
		p.xd = nil
		if xd.op == "none" || len(xd.files) == 0 {
			p.extDragDrop(xd, e, nil)
			return
		}
		// read the files only now that the target accepts them
		paths := xd.files
		go func() {
			files, err := LoadChosenFiles(paths, false)
			if err != nil {
				files = nil
			}
			p.post("user-interaction", func() { p.extDragDrop(xd, e, files) })
		}()
	}
}

// extDragDetail is the MouseDetail of a drag event at (x, y) of ds.
func extDragDetail(ds *docState, e platform.DragEvent, x, y float64) *MouseDetail {
	ds.in.mx, ds.in.my = x, y
	d := ds.mouseDetail(0, geom.Point{})
	d.Buttons = 1
	d.Ctrl, d.Shift, d.Alt, d.Meta = modsDetail(e.Mods)
	return d
}

func (p *Page) extDragLeave(xd *extDrag, e platform.DragEvent) {
	if xd.current != nil && xd.doc != nil && xd.doc.current() {
		xd.data.SetMode(webapi.DragProtected)
		xd.doc.fireDrag(xd.current, "dragleave", false, extDragDetail(xd.doc, e, xd.doc.in.mx, xd.doc.in.my), xd.data, nil)
	}
	xd.current, xd.immediate, xd.doc, xd.op = nil, nil, nil, "none"
}

// extDragMove updates the target under the pointer and fires dragover.
func (p *Page) extDragMove(xd *extDrag, e platform.DragEvent) {
	if p.cur == nil || p.cur.unloaded {
		return
	}
	dpr := p.dpr
	ds, x, y := p.extDragDoc(float64(e.X)/dpr, float64(e.Y)/dpr)
	if ds == nil {
		return
	}
	data := xd.data
	data.SetMode(webapi.DragProtected)
	if ds != xd.doc {
		p.extDragLeave(xd, e)
		xd.doc = ds
	}
	d := extDragDetail(ds, e, x, y)
	target, _ := ds.hit(x, y)
	if target != xd.immediate {
		xd.immediate = target
		prev := xd.current
		ds.fireDrag(target, "dragenter", true, d, data, prev)
		if !ds.current() || p.xd != xd {
			return
		}
		xd.current = target
		if prev != nil && prev != target {
			ds.fireDrag(prev, "dragleave", false, d, data, target)
			if !ds.current() || p.xd != xd {
				return
			}
		}
	}
	cur := xd.current
	if cur == nil || !cur.IsConnected() {
		xd.current, xd.op = nil, "none"
		return
	}
	data.SetDropEffect("copy")
	ok := ds.fireDrag(cur, "dragover", true, d, data, nil)
	if !ds.current() || p.xd != xd {
		return
	}
	switch {
	case !ok:
		xd.op = data.DropEffect()
		if !dndAllowed(xd.op, data.EffectAllowed()) {
			xd.op = "none"
		}
	case xd.hasFiles && fileInputMutable(fileInputAt(cur)):
		xd.op = "copy"
	case !xd.hasFiles && dndEditable(cur):
		xd.op = "copy" // text (known only at the drop)
	default:
		xd.op = "none"
	}
	data.SetDropEffect(xd.op)
	p.dirty = true
}

// fileInputAt returns n if it is a file input, else nil.
func fileInputAt(n *dom.Node) *dom.Node {
	if n != nil && n.IsHTMLElement("input") && n.InputType() == "file" {
		return n
	}
	return nil
}

// extDragDrop fires drop (or dragleave when the operation is none) and
// runs the default action.
func (p *Page) extDragDrop(xd *extDrag, e platform.DragEvent, files []ChosenFile) {
	ds, cur := xd.doc, xd.current
	if ds == nil || !ds.current() || cur == nil || !cur.IsConnected() {
		return
	}
	data := xd.data
	d := extDragDetail(ds, e, ds.in.mx, ds.in.my)
	if xd.op == "none" {
		data.SetMode(webapi.DragProtected)
		ds.fireDrag(cur, "dragleave", false, d, data, nil)
		return
	}
	ff := formFiles(files)
	data.SetFiles(ff)
	data.SetHasFiles(len(ff) > 0)
	if e.Text != "" {
		data.SetData("text/plain", e.Text)
	}
	if len(e.URIs) > 0 {
		data.SetData("text/uri-list", strings.Join(e.URIs, "\r\n"))
	}
	data.SetMode(webapi.DragReadOnly)
	data.SetDropEffect(xd.op)
	ok := ds.fireDrag(cur, "drop", true, d, data, nil)
	data.SetMode(webapi.DragProtected)
	if !ok || !ds.current() {
		return
	}
	if in := fileInputAt(cur); in != nil && fileInputMutable(in) && len(ff) > 0 {
		if len(ff) > 1 && !in.HasAttribute("multiple") {
			ff = ff[:1]
		}
		_ = ds.setFiles(in, ff)
		return
	}
	if len(ff) == 0 && dndEditable(cur) {
		text := e.Text
		if text == "" && len(e.URIs) > 0 {
			text = e.URIs[0]
		}
		ds.dndInsert(cur, text)
	}
}
