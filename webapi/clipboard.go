package webapi

// Clipboard access: navigator.clipboard (Async Clipboard API: writeText,
// readText, write, read, ClipboardItem), document.execCommand('copy' /
// 'cut') with copy/cut ClipboardEvents carrying a DataTransfer, plus the
// Permissions API (navigator.permissions.query) that copy widgets use to
// probe clipboard-write, and navigator.connection (NetworkInformation).
//
// Security model (as Chromium for writes, stricter for reads):
//   - navigator.clipboard exists only in secure contexts.
//   - Writes (writeText, write, execCommand copy/cut) need transient user
//     activation (UserActivationHost); without it they fail with
//     NotAllowedError / return false, so a page cannot overwrite the
//     clipboard behind the user's back.
//   - Reads need the clipboard-read permission (ClipboardReadPermitter);
//     in state "prompt" the host asks the user (ClipboardReadRequester)
//     and the read waits for the answer.
//     execCommand('paste') is never enabled for pages.
//   - Text is capped at maxClipboardText.
//   - Every system clipboard access happens while the document is fully
//     active (clipboardWrite/clipboardRead), and one write() call writes
//     at most once: ClipboardItem values are resolved through a promise of
//     this realm with one-shot resolving functions (clipboardValueText),
//     never by handing page code a callback that performs the write.

import (
	"strings"
	"unicode/utf16"

	"browser/dom"
	"browser/js"
	"browser/netload"
)

// ClipboardHost is an optional Host extension giving access to the system
// clipboard (plain text).
type ClipboardHost interface {
	WriteClipboard(text string) error
	ReadClipboard() (string, error)
}

// ClipboardDataHost is an optional Host extension writing every format
// of a copy (text/plain to the system clipboard, the others kept for
// pastes in this browser, as Chromium's web custom formats).
type ClipboardDataHost interface {
	WriteClipboardData(types []string, data map[string]string) error
}

// UserActivationHost is an optional Host extension reporting whether the
// document has transient user activation (HTML "Tracking user
// activation"). Without it, activation-gated APIs behave as if there was
// none.
type UserActivationHost interface {
	HasTransientActivation() bool
}

// ClipboardReadPermitter is an optional Host extension answering the
// clipboard-read permission state ("granted", "denied" or "prompt"; only
// "granted" allows reads). Hosts without it deny reads.
type ClipboardReadPermitter interface {
	ClipboardReadPermission() string
}

// ClipboardReadRequester is an optional Host extension asking the user
// for the clipboard-read permission when its state is "prompt"
// (readText/read). done runs on the event loop, once, with the answer.
type ClipboardReadRequester interface {
	RequestClipboardRead(done func(granted bool))
}

const maxClipboardText = 8 << 20

// lastSelectedKey is the document user-data key of the text control whose
// selection script set last (noteScriptSelection).
const lastSelectedKey = "webapi.lastSelectedControl"

// noteScriptSelection records n as the text control script selected last
// (select(), setSelectionRange()).
func (w *Window) noteScriptSelection(n *dom.Node) {
	if w.doc != nil {
		w.doc.SetUserData(lastSelectedKey, n)
	}
}

func (w *Window) hasTransientActivation() bool {
	if h, ok := w.host.(UserActivationHost); ok {
		return h.HasTransientActivation()
	}
	return false
}

func (w *Window) clipboardReadState() string {
	if _, ok := w.host.(ClipboardHost); !ok {
		return "denied"
	}
	if p, ok := w.host.(ClipboardReadPermitter); ok {
		switch s := p.ClipboardReadPermission(); s {
		case "granted", "prompt":
			return s
		}
	}
	return "denied"
}

// clipboardWrite writes text (activation already checked). A window
// whose document is no longer fully active (closed, navigated away, or in
// a removed frame) never writes, even from a completion that was
// authorized before.
func (w *Window) clipboardWrite(text string) error {
	ch, ok := w.host.(ClipboardHost)
	if !ok || !w.fullyActive() {
		return DOMErr("NotAllowedError", "Write permission denied.")
	}
	if len(text) > maxClipboardText {
		return DOMErr("DataError", "The data is too large for the clipboard.")
	}
	if err := ch.WriteClipboard(text); err != nil {
		return DOMErr("NotAllowedError", "Failed to write to the clipboard.")
	}
	return nil
}

// clipboardReadAsk reads the clipboard for readText/read: at once with
// the permission, after the user's answer while it is "prompt"; result
// turns the text into the promise's value.
func (w *Window) clipboardReadAsk(result func(string) js.Value) js.Value {
	rq, ok := w.host.(ClipboardReadRequester)
	if !ok || w.clipboardReadState() != "prompt" || !w.fullyActive() {
		s, err := w.clipboardRead()
		if err != nil {
			return w.RejectedPromise(err)
		}
		return w.ResolvedPromise(result(s))
	}
	p, resolve, reject := w.NewPromise()
	rq.RequestClipboardRead(func(granted bool) {
		if !granted {
			reject(w.ErrorValue(DOMErr("NotAllowedError", "Read permission denied.")))
			return
		}
		s, err := w.clipboardRead()
		if err != nil {
			reject(w.ErrorValue(err))
			return
		}
		resolve(result(s))
	})
	return p.Value()
}

func (w *Window) clipboardRead() (string, error) {
	ch, ok := w.host.(ClipboardHost)
	if !ok || !w.fullyActive() || w.clipboardReadState() != "granted" {
		return "", DOMErr("NotAllowedError", "Read permission denied.")
	}
	s, err := ch.ReadClipboard()
	if err != nil {
		return "", DOMErr("NotAllowedError", "Failed to read the clipboard.")
	}
	if len(s) > maxClipboardText {
		s = s[:maxClipboardText]
	}
	return strings.ToValidUTF8(s, "\uFFFD"), nil
}

// ---------------------------------------------------------------------------
// DataTransfer (clipboardData of copy/cut/paste events; drag data store)

type dataTransfer struct {
	formats []string
	data    map[string]string
	drop    string
	allowed string
	mode    DragMode // drag data store mode (read/write outside drags)
	items   js.Value // DataTransferItemList object (of itemsW)
	itemsW  *Window
	// files are the store's file items (a drop from another application,
	// items.add(file)); hasFiles says that files are offered when their
	// list is not known yet (an external drag before the drop). filesV
	// is the FileList of filesW for the current files.
	files    []*blobData
	hasFiles bool
	filesV   js.Value
	filesW   *Window
}

// maxDTFiles bounds the file items of a DataTransfer.
const maxDTFiles = MaxInputFiles

// typesList is the types attribute: the formats, then "Files" when the
// store has (or offers) files.
func (d *dataTransfer) typesList() []string {
	if !d.hasFiles && len(d.files) == 0 {
		return d.formats
	}
	return append(append(make([]string, 0, len(d.formats)+1), d.formats...), "Files")
}

// numItems is the length of the item list: string items, then files.
func (d *dataTransfer) numItems() int { return len(d.formats) + len(d.files) }

// setFiles replaces the file items.
func (d *dataTransfer) setFiles(files []*blobData) {
	if len(files) > maxDTFiles {
		files = files[:maxDTFiles]
	}
	d.files = files
	d.filesV, d.filesW = js.Value{}, nil
}

// fileList returns the files attribute's FileList in w: empty in
// protected mode (dragenter, dragover), else one File per file item
// (the same objects until the items change).
func (w *Window) dtFileList(d *dataTransfer) js.Value {
	if d.mode == DragProtected || len(d.files) == 0 {
		return w.formsNewFileList(nil)
	}
	if d.filesW == w && d.filesV.Object() != nil {
		return d.filesV
	}
	vals := make([]js.Value, len(d.files))
	for i, b := range d.files {
		vals[i] = w.newBlob(b)
	}
	d.filesV, d.filesW = w.formsNewFileList(vals), w
	return d.filesV
}

// dtFile returns the File of file item i in w (null in protected mode).
func (w *Window) dtFile(d *dataTransfer, i int) js.Value {
	if d.mode == DragProtected || i < 0 || i >= len(d.files) {
		return js.Null
	}
	fl := w.dtFileList(d)
	if o := fl.Object(); o != nil {
		if f, ok := o.Host().(*formsFileList); ok && i < len(f.files) {
			return f.files[i]
		}
	}
	return js.Null
}

func normalizeDTFormat(f string) string {
	f = strings.ToLower(strings.TrimSpace(f))
	switch f {
	case "text":
		return "text/plain"
	case "url":
		return "text/uri-list"
	}
	return f
}

func (d *dataTransfer) set(format, v string) {
	format = normalizeDTFormat(format)
	if format == "" {
		return
	}
	if d.data == nil {
		d.data = map[string]string{}
	}
	// setting a format again moves it to the end (the old item is
	// removed and a new one appended)
	d.remove(format)
	if len(d.formats) >= 64 {
		return
	}
	d.formats = append(d.formats, format)
	if len(v) > maxClipboardText {
		v = v[:maxClipboardText]
	}
	d.data[format] = v
}

func (d *dataTransfer) remove(format string) {
	delete(d.data, format)
	for i, x := range d.formats {
		if x == format {
			d.formats = append(d.formats[:i:i], d.formats[i+1:]...)
			return
		}
	}
}

// get implements getData: "url" is the first absolute URL of the
// text/uri-list data.
func (d *dataTransfer) get(format string) string {
	url := strings.ToLower(strings.TrimSpace(format)) == "url"
	v := d.data[normalizeDTFormat(format)]
	if !url {
		return v
	}
	for _, ln := range strings.Split(v, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || ln[0] == '#' {
			continue
		}
		if u, err := netload.Resolve(nil, ln); err == nil && u.IsAbs() {
			return ln
		}
		return ""
	}
	return ""
}

func (w *Window) installDataTransfer() {
	dt := w.DefineClass("DataTransfer", "", func(c *Call) js.Value {
		c.This.Object().SetHost(&dataTransfer{drop: "none", allowed: "none"})
		return js.Undefined
	}, 0)
	dh := func(c *Call) *dataTransfer { return HostAs[*dataTransfer](c) }
	dt.Prop("dropEffect", func(c *Call) js.Value { return Str(dh(c).drop) }, func(c *Call, v js.Value) {
		switch s := w.toStr(v); s {
		case "none", "copy", "link", "move":
			dh(c).drop = s
		}
	})
	dt.Prop("effectAllowed", func(c *Call) js.Value { return Str(dh(c).allowed) }, func(c *Call, v js.Value) {
		if dh(c).mode != DragReadWrite {
			return // only settable in dragstart
		}
		switch s := w.toStr(v); s {
		case "none", "copy", "copyLink", "copyMove", "link", "linkMove", "move", "all", "uninitialized":
			dh(c).allowed = s
		}
	})
	dt.Getter("types", func(c *Call) js.Value {
		arr := w.StrArray(dh(c).typesList())
		w.callHelper("freeze", arr)
		return arr
	})
	dt.Getter("files", func(c *Call) js.Value { return w.dtFileList(dh(c)) })
	dt.Getter("items", func(c *Call) js.Value { return w.dtItemList(dh(c)) })
	dt.Method("getData", 1, func(c *Call) js.Value {
		c.Need(1)
		if dh(c).mode == DragProtected {
			return Str("")
		}
		return Str(dh(c).get(c.Str(0)))
	})
	dt.Method("setData", 2, func(c *Call) js.Value {
		c.Need(2)
		if dh(c).mode != DragReadWrite {
			return js.Undefined
		}
		dh(c).set(c.Str(0), c.Str(1))
		return js.Undefined
	})
	dt.Method("clearData", 0, func(c *Call) js.Value {
		d := dh(c)
		if d.mode != DragReadWrite {
			return js.Undefined
		}
		if !c.Has(0) {
			d.formats, d.data = nil, nil
			return js.Undefined
		}
		d.remove(normalizeDTFormat(c.Str(0)))
		return js.Undefined
	})
	dt.Method("setDragImage", 3, func(c *Call) js.Value { c.Need(3); dh(c); return js.Undefined })
	w.installDataTransferItems()
}

// dtItem is the host of a DataTransferItem: a string item of a data
// store (format) or its file item number file (format "").
type dtItem struct {
	dt     *dataTransfer
	format string
	file   int
	fileB  *blobData // the file item's data (it stays valid if items change)
}

// dtItemList returns the DataTransferItemList of d (one object per store
// and window).
func (w *Window) dtItemList(d *dataTransfer) js.Value {
	if d.itemsW == w && d.items.Object() != nil {
		return d.items
	}
	cl := w.classes["DataTransferItemList"]
	item := func(i int) js.Value {
		if i < 0 || i >= d.numItems() {
			return js.Undefined
		}
		it := &dtItem{dt: d}
		if i < len(d.formats) {
			it.format = d.formats[i]
		} else {
			it.file = i - len(d.formats)
			it.fileB = d.files[it.file]
		}
		return w.rt.NewHostObject(w.classes["DataTransferItem"].JS, it).Value()
	}
	v := w.NewList(cl, d, &ListHooks{Length: d.numItems, Item: item}).Value()
	d.items, d.itemsW = v, w
	return v
}

func (w *Window) installDataTransferItems() {
	il := w.DefineClass("DataTransferItemList", "", nil, 0)
	lh := func(c *Call) *dataTransfer { return HostAs[*dataTransfer](c) }
	il.Getter("length", func(c *Call) js.Value { return Int(lh(c).numItems()) })
	w.copyArrayMethods(il)
	il.Method("add", 1, func(c *Call) js.Value {
		c.Need(1)
		d := lh(c)
		if d.mode != DragReadWrite {
			return js.Null
		}
		if c.Arg(0).IsObject() {
			// add(file)
			b, ok := blobOf(c.Arg(0))
			if !ok || !b.isFile || len(d.files) >= maxDTFiles {
				return js.Null
			}
			d.setFiles(append(d.files[:len(d.files):len(d.files)], b))
			return w.rt.NewHostObject(w.classes["DataTransferItem"].JS, &dtItem{dt: d, file: len(d.files) - 1, fileB: b}).Value()
		}
		if !c.Has(1) {
			return js.Null
		}
		f := normalizeDTFormat(c.Str(1))
		if _, dup := d.data[f]; dup {
			c.DOMError("NotSupportedError", "Failed to execute 'add' on 'DataTransferItemList': An item already exists for type '"+f+"'.")
		}
		d.set(f, c.Str(0))
		if _, ok := d.data[f]; !ok {
			return js.Null
		}
		return w.rt.NewHostObject(w.classes["DataTransferItem"].JS, &dtItem{dt: d, format: f}).Value()
	})
	il.Method("remove", 1, func(c *Call) js.Value {
		c.Need(1)
		d := lh(c)
		if d.mode != DragReadWrite {
			c.DOMError("InvalidStateError", "Failed to execute 'remove' on 'DataTransferItemList': The list is not in read/write mode.")
		}
		if i := int(c.ULong(0)); i < len(d.formats) {
			d.remove(d.formats[i])
		} else if i -= len(d.formats); i < len(d.files) {
			d.setFiles(append(d.files[:i:i], d.files[i+1:]...))
		}
		return js.Undefined
	})
	il.Method("clear", 0, func(c *Call) js.Value {
		if d := lh(c); d.mode == DragReadWrite {
			d.formats, d.data = nil, nil
			d.setFiles(nil)
		}
		return js.Undefined
	})

	it := w.DefineClass("DataTransferItem", "", nil, 0)
	ih := func(c *Call) *dtItem { return HostAs[*dtItem](c) }
	it.Getter("kind", func(c *Call) js.Value {
		if ih(c).fileB != nil {
			return Str("file")
		}
		return Str("string")
	})
	it.Getter("type", func(c *Call) js.Value {
		if i := ih(c); i.fileB != nil {
			return Str(i.fileB.typ)
		}
		return Str(ih(c).format)
	})
	it.Method("getAsString", 1, func(c *Call) js.Value {
		i := ih(c)
		cb := c.Arg(0)
		if !cb.IsCallable() || i.dt.mode == DragProtected || i.fileB != nil {
			return js.Undefined
		}
		v, ok := i.dt.data[i.format]
		if !ok {
			return js.Undefined
		}
		w.Post("getAsString", func() { _, _ = w.rt.Call(cb, js.Undefined, Str(v)) })
		return js.Undefined
	})
	it.Method("getAsFile", 0, func(c *Call) js.Value {
		i := ih(c)
		if i.fileB == nil || i.dt.mode == DragProtected {
			return js.Null
		}
		if i.file < len(i.dt.files) && i.dt.files[i.file] == i.fileB {
			return w.dtFile(i.dt, i.file) // the File of the files list
		}
		return w.newBlob(i.fileB)
	})
	it.Method("webkitGetAsEntry", 0, func(c *Call) js.Value { ih(c); return js.Null })
}

// ---------------------------------------------------------------------------
// execCommand('copy' / 'cut')

// selectionTextFor returns the text execCommand('copy') copies and the
// text control it comes from (nil for the document selection): the
// focused text control's selection, else the document selection, else the
// selection of the text control most recently selected by script
// (textarea.select() without focus(), the classic copy-button fallback).
func (w *Window) selectionTextFor() (string, *dom.Node) {
	ctl := func(n *dom.Node) (string, bool) {
		if n == nil || !formsSelectionApplies(n) || n.InputType() == "password" {
			return "", false
		}
		s := w.formsSelOf(n)
		if s.start >= s.end {
			return "", false
		}
		u := utf16.Encode([]rune(w.formsControlValue(n)))
		if s.end > len(u) {
			return "", false
		}
		return string(utf16.Decode(u[s.start:s.end])), true
	}
	if w.doc == nil {
		return "", nil
	}
	if f := w.doc.Focused(); f != nil {
		if t, ok := ctl(f); ok {
			return t, f
		}
	}
	if sel := w.doc.Selection(); sel != nil {
		if r := sel.Range(); r != nil && !r.Collapsed() {
			return sel.String(), nil
		}
	}
	if n, _ := w.doc.UserData(lastSelectedKey).(*dom.Node); n != nil && n.Root() == &w.doc.Node {
		if t, ok := ctl(n); ok {
			return t, n
		}
	}
	return "", nil
}

// execClipboardCommand implements execCommand('copy'|'cut').
func (w *Window) execClipboardCommand(cmd string) bool {
	if !w.hasTransientActivation() {
		return false
	}
	text, ctl := w.selectionTextFor()
	target := &w.doc.Node
	switch {
	case ctl != nil:
		target = ctl
	case w.doc.Focused() != nil:
		target = w.doc.Focused()
	default:
		if r := w.doc.Selection().Range(); r != nil {
			if n := r.StartContainer(); n != nil {
				if n.Type != dom.ElementNode && n.Parent != nil {
					n = n.Parent
				}
				if n.Type == dom.ElementNode {
					target = n
				}
			}
		} else if b := w.doc.Body(); b != nil {
			target = b
		}
	}
	dtd := &dataTransfer{drop: "none", allowed: "uninitialized"}
	dtObj := w.rt.NewHostObject(w.classes["DataTransfer"].JS, dtd)
	ev := dom.NewEvent(cmd, true, true)
	ev.Interface = "ClipboardEvent"
	ev.Composed = true
	d := &EventData{}
	d.setValue("clipboardData", dtObj.Value())
	ev.Detail = d
	notCanceled := w.DispatchEvent(target, ev)
	if !notCanceled {
		// the page supplied the data (or chose to copy nothing)
		if len(dtd.formats) > 0 {
			if ch, ok := w.host.(ClipboardDataHost); ok && w.fullyActive() {
				_ = ch.WriteClipboardData(dtd.formats, dtd.data)
			} else {
				_ = w.clipboardWrite(dtd.data["text/plain"])
			}
		}
		return true
	}
	if text == "" {
		return true
	}
	if w.clipboardWrite(text) != nil {
		return true
	}
	if cmd == "cut" && ctl != nil && !ctl.HasAttribute("readonly") && !ctl.HasAttribute("disabled") {
		w.cutFromControl(ctl)
	}
	return true
}

// cutFromControl deletes the selection of a text control (execCommand
// 'cut'), firing input like user editing does.
func (w *Window) cutFromControl(n *dom.Node) {
	s := w.formsSelOf(n)
	u := utf16.Encode([]rune(w.formsControlValue(n)))
	if s.start >= s.end || s.end > len(u) {
		return
	}
	nv := string(utf16.Decode(u[:s.start])) + string(utf16.Decode(u[s.end:]))
	if n.SetValue(nv) != nil {
		return
	}
	n.SetUserData(fkRaw, &formsRaw{raw: nv, dom: n.Value()})
	at := s.start
	n.SetUserData(fkSel, &formsSel{dir: "none"})
	w.formsSetSelection(n, at, at, "none")
	d := &EventData{InputType: "deleteByCut"}
	w.FireEventData(n, "input", "InputEvent", true, false, d)
}

// queryClipboardCommand answers queryCommandSupported/Enabled for the
// clipboard commands (ok=false for other commands).
func (w *Window) queryClipboardCommand(cmd string, enabled bool) (bool, bool) {
	switch strings.ToLower(cmd) {
	case "copy", "cut":
		if !enabled {
			return true, true
		}
		if !w.hasTransientActivation() {
			return false, true
		}
		t, _ := w.selectionTextFor()
		return t != "", true
	case "paste":
		return false, true
	}
	return false, false
}

// ---------------------------------------------------------------------------
// navigator.clipboard, ClipboardItem

type clipboardItem struct {
	types []string
	vals  map[string]js.Value // string, Blob or promise
}

func (w *Window) installClipboard() {
	nav := w.classes["Navigator"]
	if nav == nil {
		return
	}
	w.installDataTransfer()
	if !w.secureContext() {
		return // [SecureContext]
	}
	// %Promise% and %Promise.prototype.then%, read before page script
	// runs (clipboardValueText)
	var promiseThen clipboardPromise
	if pv, _ := w.global.Get(w.rt, "Promise"); pv.IsObject() {
		promiseThen.ctor = pv.Object()
		if proto, _ := pv.Object().Get(w.rt, "prototype"); proto.IsObject() {
			promiseThen.then, _ = proto.Object().Get(w.rt, "then")
		}
	}
	ci := w.DefineClass("ClipboardItem", "", func(c *Call) js.Value {
		c.Need(1)
		o := c.Obj(0)
		if o == nil {
			c.TypeError("Failed to construct 'ClipboardItem': The provided value is not of type '(record<DOMString, (Blob or DOMString or Promise<(Blob or DOMString)>)>)'.")
		}
		keys, err := o.Keys(c.RT)
		c.Check(err)
		if len(keys) == 0 {
			c.TypeError("Failed to construct 'ClipboardItem': Empty dictionary argument")
		}
		it := &clipboardItem{vals: map[string]js.Value{}}
		for i, k := range keys {
			if i >= 64 {
				break
			}
			t := k
			if _, dup := it.vals[t]; !dup {
				it.types = append(it.types, t)
			}
			it.vals[t] = c.Get(o, k)
		}
		c.This.Object().SetHost(it)
		return js.Undefined
	}, 1)
	ih := func(c *Call) *clipboardItem { return HostAs[*clipboardItem](c) }
	ci.Getter("types", func(c *Call) js.Value {
		arr := w.StrArray(ih(c).types)
		w.callHelper("freeze", arr)
		return arr
	})
	ci.Method("getType", 1, func(c *Call) js.Value {
		c.Need(1)
		it := ih(c)
		t := c.Str(0)
		v, ok := it.vals[t]
		if !ok {
			return w.RejectedPromise(DOMErr("NotFoundError", "The type was not found"))
		}
		p, resolve, reject := w.NewPromise()
		w.clipboardValueText(promiseThen, v, func(s string, err error) {
			if err != nil {
				reject(w.ErrorValue(err))
				return
			}
			resolve(w.newBlob(&blobData{data: []byte(s), typ: t}))
		})
		return p.Value()
	})
	ci.Static("supports", 1, func(c *Call) js.Value {
		c.Need(1)
		switch strings.ToLower(c.Str(0)) {
		case "text/plain":
			return Bool(true)
		}
		return Bool(false)
	})

	cb := w.DefineClass("Clipboard", "EventTarget", nil, 0)
	cb.Handlers("clipboardchange")
	cb.PromiseMethod("writeText", 1, func(c *Call) js.Value {
		c.Need(1)
		s := c.Str(0)
		if !w.hasTransientActivation() {
			return w.RejectedPromise(DOMErr("NotAllowedError", "Failed to execute 'writeText' on 'Clipboard': Write permission denied."))
		}
		if err := w.clipboardWrite(s); err != nil {
			return w.RejectedPromise(err)
		}
		return w.ResolvedPromise(js.Undefined)
	})
	cb.PromiseMethod("readText", 0, func(c *Call) js.Value {
		return w.clipboardReadAsk(func(s string) js.Value { return Str(s) })
	})
	cb.PromiseMethod("write", 1, func(c *Call) js.Value {
		c.Need(1)
		items := c.Sequence(c.Arg(0))
		if !w.hasTransientActivation() {
			return w.RejectedPromise(DOMErr("NotAllowedError", "Failed to execute 'write' on 'Clipboard': Write permission denied."))
		}
		if len(items) > 1 {
			return w.RejectedPromise(DOMErr("NotAllowedError", "Support for multiple ClipboardItems is not implemented."))
		}
		var text js.Value
		found := false
		for _, v := range items {
			o := v.Object()
			it, ok := o.Host().(*clipboardItem)
			if o == nil || !ok {
				c.TypeError("Failed to execute 'write' on 'Clipboard': Failed to convert value to 'ClipboardItem'.")
			}
			if tv, ok := it.vals["text/plain"]; ok {
				text, found = tv, true
			} else if len(it.types) > 0 {
				return w.RejectedPromise(DOMErr("NotAllowedError", "Type "+it.types[0]+" not supported on write."))
			}
		}
		p, resolve, reject := w.NewPromise()
		if !found {
			resolve(js.Undefined)
			return p.Value()
		}
		w.clipboardValueText(promiseThen, text, func(s string, err error) {
			if err == nil {
				err = w.clipboardWrite(s)
			}
			if err != nil {
				reject(w.ErrorValue(err))
				return
			}
			resolve(js.Undefined)
		})
		return p.Value()
	})
	cb.PromiseMethod("read", 0, func(c *Call) js.Value {
		return w.clipboardReadAsk(func(s string) js.Value {
			it := &clipboardItem{types: []string{"text/plain"}, vals: map[string]js.Value{"text/plain": Str(s)}}
			obj := w.rt.NewHostObject(ci.JS, it)
			return w.NewArray(obj.Value())
		})
	})
	t := &Target{}
	obj := w.rt.NewHostObject(cb.JS, t)
	t.SetJSObject(obj)
	nav.Getter("clipboard", func(c *Call) js.Value { return obj.Value() })
}

// clipboardPromise holds the realm's original %Promise% and
// %Promise.prototype.then%.
type clipboardPromise struct {
	ctor *js.Object
	then js.Value
}

// clipboardValueText resolves a ClipboardItem value (string, Blob or a
// promise of either) to text and calls done at most once.
//
// An object value is converted like a WebIDL Promise<T>, with
// PromiseResolve(%Promise%, v): a native promise of this realm is used as
// is, anything else resolves a fresh promise whose resolving functions
// are one-shot, so a thenable cannot settle it twice and a throw after
// settling is ignored. The result is observed with the original
// Promise.prototype.then (a page replacement is never used). Page code
// therefore never gets a callback that reaches done, and done (which may
// write the system clipboard) is also guarded by a settled flag that is
// set before it runs.
func (w *Window) clipboardValueText(intr clipboardPromise, v js.Value, done func(string, error)) {
	settled := false
	finish := func(s string, err error) {
		if settled {
			return
		}
		settled = true
		done(s, err)
	}
	conv := func(v js.Value) {
		if b, _, ok := w.blobBytesOf(v); ok {
			if len(b) > maxClipboardText {
				finish("", DOMErr("DataError", "The data is too large for the clipboard."))
				return
			}
			finish(strings.ToValidUTF8(string(b), "\uFFFD"), nil)
			return
		}
		if v.IsObject() && !v.IsString() {
			finish("", DOMErr("DataError", "Failed to read or decode ClipboardItemData for type text/plain."))
			return
		}
		finish(w.toStr(v), nil)
	}
	o := v.Object()
	if o == nil {
		conv(v)
		return
	}
	if !intr.then.IsCallable() {
		finish("", DOMErr("NotAllowedError", "The ClipboardItem promise was rejected."))
		return
	}
	p, err := w.clipboardPromiseResolve(intr, o)
	if err != nil {
		finish("", err)
		return
	}
	onOK := w.Func("", 1, func(c *Call) js.Value { conv(c.Arg(0)); return js.Undefined })
	onErr := w.Func("", 1, func(c *Call) js.Value {
		finish("", DOMErr("NotAllowedError", "The ClipboardItem promise was rejected."))
		return js.Undefined
	})
	if _, err := w.rt.Call(intr.then, p.Value(), onOK.Value(), onErr.Value()); err != nil {
		finish("", err)
	}
}

// clipboardPromiseResolve is PromiseResolve(%Promise%, o).
func (w *Window) clipboardPromiseResolve(intr clipboardPromise, o *js.Object) (*js.Object, error) {
	if s, _ := w.rt.PromiseState(o); s != "" {
		c, err := o.Get(w.rt, "constructor")
		if err != nil {
			return nil, err
		}
		if intr.ctor != nil && c.Object() == intr.ctor {
			return o, nil
		}
	}
	p, resolve, _ := w.rt.NewPromise()
	resolve(o.Value()) // a thenable's then runs in a job, with one-shot resolving functions
	return p, nil
}

// ---------------------------------------------------------------------------
// Permissions API

type permStatus struct {
	Target
	name, state string
}

// permissionNames is PermissionName as Chromium knows it.
var permissionNames = map[string]bool{
	"accelerometer": true, "ambient-light-sensor": true, "background-fetch": true, "background-sync": true,
	"camera": true, "captured-surface-control": true, "clipboard-read": true, "clipboard-write": true,
	"display-capture": true, "fullscreen": true, "geolocation": true, "gyroscope": true, "idle-detection": true,
	"keyboard-lock": true, "local-fonts": true, "magnetometer": true, "microphone": true, "midi": true,
	"notifications": true, "payment-handler": true, "periodic-background-sync": true, "persistent-storage": true,
	"pointer-lock": true, "push": true, "screen-wake-lock": true, "speaker-selection": true, "storage-access": true,
	"system-wake-lock": true, "top-level-storage-access": true, "web-app-installation": true, "window-management": true,
}

func (w *Window) permissionState(name string) string {
	switch name {
	case "clipboard-write":
		if _, ok := w.host.(ClipboardHost); ok {
			return "granted"
		}
	case "clipboard-read":
		return w.clipboardReadState()
	case "storage-access":
		return w.storageAccessPermission() // storageaccess.go
	case "notifications":
		return w.notificationQueryState() // notification.go
	case "camera", "microphone", "display-capture":
		// the engine's capture permission store: "prompt" until the user
		// decides, whether or not a device is present (Chromium)
		if h, ok := w.captureHost(); ok && w.secureContext() {
			if ca, ok := h.(CaptureAvailability); !ok || ca.CaptureAvailable() {
				return h.PermissionState(name)
			}
		}
	}
	// the other powerful features are not implemented: never granted
	return "denied"
}

func (w *Window) installPermissions(navClass *Class) {
	if navClass == nil {
		return
	}
	ps := w.DefineClass("PermissionStatus", "EventTarget", nil, 0)
	ph := func(c *Call) *permStatus { return HostAs[*permStatus](c) }
	ps.Getter("name", func(c *Call) js.Value { return Str(ph(c).name) })
	ps.Getter("state", func(c *Call) js.Value { return Str(ph(c).state) })
	ps.Handlers("change")
	pc := w.DefineClass("Permissions", "", nil, 0)
	pc.PromiseMethod("query", 1, func(c *Call) js.Value {
		c.Need(1)
		o := c.Obj(0)
		if o == nil {
			return w.RejectedPromise(TypeErr("%s", "Failed to execute 'query' on 'Permissions': parameter 1 is not of type 'object'."))
		}
		nv := c.Get(o, "name")
		if nv.IsUndefined() {
			return w.RejectedPromise(TypeErr("%s", "Failed to execute 'query' on 'Permissions': Failed to read the 'name' property from 'PermissionDescriptor': Required member is undefined."))
		}
		name := w.toStr(nv)
		if !permissionNames[name] {
			return w.RejectedPromise(TypeErr("%s", "Failed to execute 'query' on 'Permissions': Failed to read the 'name' property from 'PermissionDescriptor': The provided value '"+name+"' is not a valid enum value of type PermissionName."))
		}
		st := &permStatus{name: name, state: w.permissionState(name)}
		so := w.rt.NewHostObject(ps.JS, st)
		st.SetJSObject(so)
		w.watchPermStatus(st) // change events (permissions_watch.go)
		return w.ResolvedPromise(so.Value())
	})
	obj := w.rt.NewHostObject(pc.JS, &struct{ perms bool }{true})
	navClass.Getter("permissions", func(c *Call) js.Value { return obj.Value() })
}

// ---------------------------------------------------------------------------
// navigator.connection (Network Information API, as Chromium on desktop:
// no "type"; values are fixed so they cannot fingerprint the network)

func (w *Window) installNetworkInformation(navClass *Class) {
	if navClass == nil {
		return
	}
	ni := w.DefineClass("NetworkInformation", "EventTarget", nil, 0)
	ni.Getter("effectiveType", func(c *Call) js.Value { return Str("4g") })
	ni.Getter("rtt", func(c *Call) js.Value { return Int(50) })
	ni.Getter("downlink", func(c *Call) js.Value { return Num(10) })
	ni.Getter("saveData", func(c *Call) js.Value { return Bool(false) })
	ni.Handlers("change")
	t := &Target{}
	obj := w.rt.NewHostObject(ni.JS, t)
	t.SetJSObject(obj)
	navClass.Getter("connection", func(c *Call) js.Value { return obj.Value() })
}
