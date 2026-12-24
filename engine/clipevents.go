package engine

import (
	"strings"
	"sync"

	"browser/dom"
	"browser/html"
	"browser/webapi"
)

// User clipboard commands (Ctrl/⌘+C/X/V, the context menu's Cut/Copy/
// Paste) as the Clipboard Events spec and Chromium run them:
//
//   - copy/cut: a ClipboardEvent ("copy"/"cut": bubbles, cancelable,
//     composed) at the focused text control or the element holding the
//     start of the selection, whose clipboardData (a read/write
//     DataTransfer) the page may fill. Canceled: what the page put in
//     clipboardData is written (nothing if it set nothing) and a cut
//     deletes nothing. Not canceled: the selection is written (text/plain,
//     and text/html for document selections) and a cut deletes it
//     (deleteByCut).
//   - paste: a "paste" ClipboardEvent whose clipboardData is read-only and
//     holds the clipboard's text/plain (and text/html and the page formats
//     of a copy made in this browser). Canceled: nothing else happens.
//     Otherwise the default insertion follows: beforeinput insertFromPaste
//     (a text control's has the text as data; an editing host's has data
//     null and the content in dataTransfer), the insertion (text into
//     controls; sanitized HTML, or text, into contenteditable), then input.
//
// The platform clipboard holds plain text only. The formats of the last
// copy made in this process (text/html, application/x-lexical-editor ...)
// are kept beside it (richClip) and offered on paste while the system
// clipboard still holds that copy's text, as Chromium's web custom
// formats are: editors that copy their own format paste it back.

// richClip is the full data of the last copy made in this process.
var richClip struct {
	sync.Mutex
	plain string            // the text/plain written to the system clipboard
	types []string          // formats in order (nil: none recorded)
	data  map[string]string // format -> data
}

// richClipLimit bounds the bytes richClip keeps (all formats).
const richClipLimit = 16 << 20

// ClipboardDetail is the Detail of copy/cut/paste events (ClipboardEvent):
// Data is the event's clipboardData store.
type ClipboardDetail struct{ Data *webapi.DragData }

// sysClipWrite writes text to the platform clipboard (or the in-process
// clipboard of pages without one).
func (ds *docState) sysClipWrite(text string) error {
	if cb := ds.p.cfg.Clipboard; cb != nil {
		return cb.WriteClipboard(text)
	}
	pageClipboard.Lock()
	pageClipboard.text = text
	pageClipboard.Unlock()
	return nil
}

// sysClipRead reads the platform clipboard's text.
func (ds *docState) sysClipRead() (string, error) {
	if cb := ds.p.cfg.Clipboard; cb != nil {
		return cb.ReadClipboard()
	}
	pageClipboard.Lock()
	defer pageClipboard.Unlock()
	return pageClipboard.text, nil
}

// clipWriteData writes a copy's data: text/plain to the system clipboard,
// every format to richClip.
func (ds *docState) clipWriteData(d *webapi.DragData) {
	text := d.Data("text/plain")
	if ds.sysClipWrite(text) != nil {
		return
	}
	types := d.Types()
	data := make(map[string]string, len(types))
	var kept []string
	total := 0
	for _, t := range types {
		v := d.Data(t)
		if total+len(v) > richClipLimit {
			continue
		}
		total += len(v)
		kept = append(kept, t)
		data[t] = v
	}
	richClip.Lock()
	richClip.plain, richClip.types, richClip.data = text, kept, data
	richClip.Unlock()
}

// clipWriteText writes plain text (and an optional HTML rendering of it).
func (ds *docState) clipWriteText(text, markup string) {
	d := webapi.NewDragData()
	d.SetData("text/plain", text)
	if markup != "" {
		d.SetData("text/html", markup)
	}
	ds.clipWriteData(d)
}

// clipReadData returns the clipboard's data for a paste: the system text,
// plus richClip's formats while the system clipboard holds their text.
func (ds *docState) clipReadData() *webapi.DragData {
	d := webapi.NewDragData()
	text, err := ds.sysClipRead()
	if err != nil {
		text = ""
	}
	if len(text) > cePasteLimit*8 {
		text = text[:cePasteLimit*8]
	}
	text = strings.ToValidUTF8(text, "\uFFFD")
	richClip.Lock()
	if richClip.types != nil && richClip.plain == text {
		for _, t := range richClip.types {
			d.SetData(t, richClip.data[t])
		}
	}
	richClip.Unlock()
	if text != "" && d.Data("text/plain") == "" {
		d.SetData("text/plain", text)
	}
	return d
}

// fireClipboardEvent dispatches a trusted copy/cut/paste ClipboardEvent at
// target with data as its clipboardData (read/write for copy and cut,
// read-only for paste); false if it was canceled. The DataTransfer is
// protected afterwards (a kept reference reads nothing, as in Chromium).
func (ds *docState) fireClipboardEvent(typ string, target *dom.Node, data *webapi.DragData) bool {
	if typ == "paste" {
		data.SetMode(webapi.DragReadOnly)
	} else {
		data.SetMode(webapi.DragReadWrite)
	}
	if target == nil || !target.IsConnected() || target.OwnerDocument != ds.doc {
		target = ds.clipTarget()
	}
	ev := dom.NewEvent(typ, true, true)
	ev.Interface = "ClipboardEvent"
	ev.Composed = true
	ev.Detail = &ClipboardDetail{Data: data}
	ok := ds.dispatch(target, ev)
	data.SetMode(webapi.DragProtected)
	return ok
}

// clipTarget is the target of a clipboard event (Clipboard Events "fire a
// clipboard event"): the focused text control, else the element holding
// the start of the selection, else the focused element or the body.
func (ds *docState) clipTarget() *dom.Node {
	f := ds.doc.Focused()
	if f != nil && isTextControl(f) {
		return f
	}
	if r := ds.doc.Selection().Range(); r != nil {
		n := r.StartContainer()
		if n != nil && n.Type != dom.ElementNode {
			n = n.Parent
		}
		if n != nil && n.Type == dom.ElementNode && n.IsConnected() && n.OwnerDocument == ds.doc {
			return n
		}
	}
	if f != nil {
		return f
	}
	if b := ds.doc.Body(); b != nil {
		return b
	}
	return &ds.doc.Node
}

// tcClipCopy runs copy (or cut) in the focused text control n.
func (ds *docState) tcClipCopy(n *dom.Node, cut bool) {
	if n.IsHTMLElement("input") && n.InputType() == "password" {
		return // the command is disabled: no event (Chromium)
	}
	typ := "copy"
	if cut {
		typ = "cut"
	}
	d := webapi.NewDragData()
	if !ds.fireClipboardEvent(typ, n, d) {
		if ds.current() && len(d.Types()) > 0 {
			ds.clipWriteData(d)
		}
		return
	}
	if !ds.current() || ds.doc.Focused() != n || ds.in.editNode != n {
		return
	}
	r := ds.syncEdit(n)
	s0, s1 := ds.in.selection()
	if s0 == s1 {
		return // nothing selected: nothing to write
	}
	ds.clipWriteText(string(r[s0:s1]), "")
	if cut {
		ds.edit(n, r, "", "deleteByCut", s0, s1)
	}
}

// tcPaste runs paste in the focused text control n.
func (ds *docState) tcPaste(n *dom.Node) {
	if n.IsReadOnly() || n.IsDisabled() {
		return // not editable: the command is disabled
	}
	d := ds.clipReadData()
	if !ds.fireClipboardEvent("paste", n, d) {
		return
	}
	if !ds.current() || ds.doc.Focused() != n || ds.in.editNode != n {
		return
	}
	t := d.Data("text/plain")
	if t == "" {
		return
	}
	if len(t) > cePasteLimit {
		t = t[:cePasteLimit]
	}
	t = strings.ToValidUTF8(t, "\uFFFD")
	r := ds.syncEdit(n)
	s0, s1 := ds.in.selection()
	ds.edit(n, r, t, "insertFromPaste", s0, s1)
}

// clipCopySelection runs copy (or cut) on the document selection (page
// text or an editing host); it reports whether the default action wrote
// a selection (a cut then deletes it). The event fires without a
// selection too (canvas apps copy their own objects in it); the default
// action then writes nothing.
func (ds *docState) clipCopySelection(cut bool) bool {
	typ := "copy"
	if cut {
		typ = "cut"
	}
	d := webapi.NewDragData()
	if !ds.fireClipboardEvent(typ, ds.clipTarget(), d) {
		if ds.current() && len(d.Types()) > 0 {
			ds.clipWriteData(d)
		}
		return false
	}
	if !ds.current() {
		return false
	}
	if r := ds.doc.Selection().Range(); r == nil || r.Collapsed() {
		return false
	}
	s := ds.selectedText()
	if s == "" {
		return false
	}
	ds.clipWriteText(s, ds.selectionHTML())
	return true
}

// clipInlineTags are the formatting elements a copied selection inside
// them keeps as wrappers in its text/html.
var clipInlineTags = map[string]bool{
	"a": true, "b": true, "strong": true, "i": true, "em": true, "u": true, "s": true, "strike": true,
	"del": true, "ins": true, "code": true, "sub": true, "sup": true, "mark": true, "small": true,
	"span": true, "font": true, "kbd": true, "samp": true, "var": true, "q": true, "cite": true, "abbr": true,
}

// selectionHTML serializes the document selection for text/html: the
// selected content, wrapped in the formatting elements around it.
func (ds *docState) selectionHTML() string {
	r := ds.doc.Selection().Range()
	if r == nil || r.Collapsed() {
		return ""
	}
	frag, err := r.CloneContents()
	if err != nil || frag == nil {
		return ""
	}
	out := html.SerializeChildren(frag)
	a := r.CommonAncestorContainer()
	if a != nil && a.Type != dom.ElementNode {
		a = a.Parent
	}
	for i := 0; a != nil && a.Type == dom.ElementNode && i < 32; i, a = i+1, a.Parent {
		if !a.IsHTML() || !clipInlineTags[a.LocalName] || isEditingHost(a) {
			break
		}
		c, err := a.CloneNode(false)
		if err != nil || c == nil {
			break
		}
		c.RemoveAttribute("id")
		o := html.Serialize(c)
		end := "</" + a.LocalName + ">"
		if !strings.HasSuffix(o, end) {
			break
		}
		out = o[:len(o)-len(end)] + out + end
	}
	if len(out) > cePasteLimit*8 {
		return ""
	}
	return out
}

// clipPasteDocument runs paste outside editable content: the paste event
// only (pages that take pasted images or objects anywhere handle it).
func (ds *docState) clipPasteDocument() {
	ds.fireClipboardEvent("paste", ds.clipTarget(), ds.clipReadData())
}

// cePaste runs paste in editing host host.
func (ds *docState) cePaste(host *dom.Node) {
	d := ds.clipReadData()
	if !ds.fireClipboardEvent("paste", ds.clipTarget(), d) {
		return
	}
	if !ds.ceValid(host) {
		return
	}
	d.SetMode(webapi.DragReadOnly) // beforeinput's dataTransfer
	plain := strings.EqualFold(host.GetAttr("contenteditable"), "plaintext-only")
	if m := d.Data("text/html"); m != "" && !plain {
		if nodes := ds.pasteFragment(host, m); len(nodes) > 0 {
			ds.ceEditT(host, "insertFromPaste", "", false, d, func() bool {
				return ds.ceInsertNodes(host, nodes)
			})
			d.SetMode(webapi.DragProtected)
			return
		}
	}
	if t := d.Data("text/plain"); t != "" {
		ds.ceInsertTextT(host, t, "insertFromPaste", d)
	}
	d.SetMode(webapi.DragProtected)
}

// Pasted HTML is sanitized with allow lists: kept elements keep only
// presentational attributes (and safe link and image URLs), dropped
// elements go with their content, every other element is replaced by its
// children. Script, styles sheets, frames, plugins, forms controls,
// foreign content (SVG, MathML), comments and event handler attributes
// never reach the document.
var (
	pasteKeepTags = map[string]bool{
		"a": true, "abbr": true, "address": true, "article": true, "aside": true, "b": true, "bdi": true,
		"bdo": true, "big": true, "blockquote": true, "br": true, "caption": true, "center": true,
		"cite": true, "code": true, "col": true, "colgroup": true, "dd": true, "del": true, "dfn": true,
		"div": true, "dl": true, "dt": true, "em": true, "figcaption": true, "figure": true, "font": true,
		"footer": true, "h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
		"header": true, "hr": true, "i": true, "img": true, "ins": true, "kbd": true, "li": true,
		"main": true, "mark": true, "nav": true, "ol": true, "p": true, "pre": true, "q": true, "rp": true,
		"rt": true, "ruby": true, "s": true, "samp": true, "section": true, "small": true, "span": true,
		"strike": true, "strong": true, "sub": true, "sup": true, "table": true, "tbody": true, "td": true,
		"tfoot": true, "th": true, "thead": true, "time": true, "tr": true, "tt": true, "u": true,
		"ul": true, "var": true, "wbr": true,
	}
	pasteDropTags = map[string]bool{
		"script": true, "style": true, "template": true, "noscript": true, "iframe": true, "frame": true,
		"frameset": true, "object": true, "embed": true, "applet": true, "link": true, "meta": true,
		"base": true, "title": true, "head": true, "audio": true, "video": true, "source": true,
		"track": true, "canvas": true, "input": true, "button": true, "select": true, "textarea": true,
		"option": true, "optgroup": true, "datalist": true, "output": true, "progress": true,
		"meter": true, "dialog": true, "slot": true, "noembed": true, "noframes": true, "xmp": true,
		"plaintext": true, "param": true, "map": true, "area": true, "portal": true, "fencedframe": true,
		"selectedcontent": true,
	}
	pasteAttrs = map[string]bool{
		"style": true, "title": true, "dir": true, "lang": true, "colspan": true, "rowspan": true,
		"start": true, "reversed": true, "value": true, "alt": true, "width": true, "height": true,
		"align": true, "valign": true, "color": true, "face": true, "size": true, "datetime": true,
		"span": true, "type": true,
	}
)

// pasteNodeLimit bounds the nodes a paste inserts.
const pasteNodeLimit = 20000

// pasteFragment parses and sanitizes pasted markup for host; the nodes
// are detached and owned by host's document.
func (ds *docState) pasteFragment(host *dom.Node, markup string) []*dom.Node {
	if len(markup) > cePasteLimit*4 {
		return nil
	}
	markup = strings.ToValidUTF8(markup, "\uFFFD")
	// a fragment of a whole clipboard document: its body's content
	if i := strings.Index(strings.ToLower(markup), "<!--startfragment-->"); i >= 0 {
		markup = markup[i+len("<!--startfragment-->"):]
		if j := strings.Index(strings.ToLower(markup), "<!--endfragment-->"); j >= 0 {
			markup = markup[:j]
		}
	}
	ctx := ds.doc.CreateElement("div")
	nodes := html.ParseFragmentString(markup, ctx, html.ParseOptions{})
	frag := ds.doc.CreateDocumentFragment()
	for _, n := range nodes {
		if frag.AppendChild(n) != nil {
			return nil
		}
	}
	budget := pasteNodeLimit
	pasteClean(frag, 0, &budget)
	var out []*dom.Node
	for c := frag.FirstChild; c != nil; c = frag.FirstChild {
		c.Remove()
		out = append(out, c)
	}
	// nothing but white space: no HTML insertion (the text is used)
	for _, n := range out {
		if n.Type != dom.TextNode || strings.TrimSpace(n.Data) != "" {
			return out
		}
	}
	return nil
}

// pasteClean sanitizes the children of n in place.
func pasteClean(n *dom.Node, depth int, budget *int) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		*budget--
		switch {
		case *budget < 0 || depth > ceDepthLimit:
			c.Remove()
		case c.Type == dom.TextNode:
		case c.Type != dom.ElementNode || c.Namespace != dom.NamespaceHTML || pasteDropTags[c.LocalName]:
			c.Remove()
		case pasteKeepTags[c.LocalName]:
			if !pasteCleanAttrs(c) {
				c.Remove()
				break
			}
			pasteClean(c, depth+1, budget)
		default:
			// unknown or structural (html, body, form, custom elements):
			// its children take its place
			pasteClean(c, depth+1, budget)
			for x := c.FirstChild; x != nil; x = c.FirstChild {
				if n.InsertBefore(x, c) != nil {
					x.Remove()
				}
			}
			c.Remove()
		}
		c = next
	}
}

// pasteCleanAttrs strips el's attributes to the allowed ones; false if el
// must go (an image without a safe source).
func pasteCleanAttrs(el *dom.Node) bool {
	var drop []string
	src, href := "", ""
	for _, a := range el.Attrs {
		switch {
		case a.Namespace != "":
			drop = append(drop, a.Name)
		case a.Name == "src" && el.LocalName == "img":
			src = a.Value
		case a.Name == "href" && el.LocalName == "a":
			href = a.Value
		case !pasteAttrs[a.Name]:
			drop = append(drop, a.Name)
		}
	}
	for _, name := range drop {
		el.RemoveAttribute(name)
	}
	if el.LocalName == "a" && href != "" && !pasteSafeURL(href, false) {
		el.RemoveAttribute("href")
	}
	if el.LocalName == "img" {
		return src != "" && pasteSafeURL(src, true)
	}
	return true
}

// pasteSafeURL reports whether a pasted link (or image) URL may be kept:
// http(s), mailto/tel links, data: images, or relative references.
func pasteSafeURL(u string, img bool) bool {
	u = strings.TrimSpace(u)
	i := strings.IndexAny(u, ":/?#")
	if i < 0 || u[i] != ':' {
		return true // relative
	}
	switch scheme := strings.ToLower(u[:i]); scheme {
	case "http", "https":
		return true
	case "mailto", "tel":
		return !img
	case "data":
		return img && strings.HasPrefix(strings.ToLower(u[i+1:]), "image/")
	}
	return false
}

// pasteHasBlock reports whether pasted node n is or contains a block.
func pasteHasBlock(n *dom.Node) bool {
	found := false
	k := 0
	n.Walk(func(x *dom.Node) bool {
		k++
		if found || k > pasteNodeLimit {
			return false
		}
		if x.Type == dom.ElementNode && x.IsHTML() && (ceBlockTags[x.LocalName] || x.LocalName == "hr") {
			found = true
			return false
		}
		return true
	})
	return found
}

// ceBlank reports whether block b shows nothing but line breaks.
func ceBlank(b *dom.Node) bool {
	blank := true
	k := 0
	b.Walk(func(x *dom.Node) bool {
		k++
		if !blank || k > ceWalkLimit {
			blank = false
			return false
		}
		switch x.Type {
		case dom.TextNode:
			if strings.Trim(x.Data, " \t\n\r\f") != "" {
				blank = false
			}
		case dom.ElementNode:
			if x != b && ceAtomic(x) && !x.IsHTMLElement("br") {
				blank = false
			}
		}
		return blank
	})
	return blank
}

// ceInsertNodes inserts sanitized pasted nodes at the caret of host
// (replacing the selection): inline content goes into the caret's line;
// blocks split the caret's block, the content before the first block
// joining the first half and the content after the last joining the
// second.
func (ds *docState) ceInsertNodes(host *dom.Node, nodes []*dom.Node) bool {
	changed, ok := ds.ceDeleteSelection(host)
	if !ok {
		return changed
	}
	p, ok := ds.caretPos()
	if !ok || editingHost(p.n) != host {
		return changed
	}
	blk := ds.ceBlockOf(host, p.n)
	// pasting into an empty line replaces its placeholder <br>
	if nx := ds.ceVisibleAfter(blk, p); nx != nil && nx.IsHTMLElement("br") && nx.Parent != nil &&
		ds.ceVisibleBefore(blk, p) == nil && ds.ceVisibleAfter(blk, cePos{nx.Parent, nx.Index() + 1}) == nil {
		if p.n == nx.Parent && p.o > nx.Index() {
			p.o--
		}
		nx.Remove()
		changed = true
	}
	// insertInline puts nodes at p in order; false on a DOM error
	var last *dom.Node
	insertInline := func(list []*dom.Node) bool {
		for _, n := range list {
			if !ceInsertNode(p, n) || n.Parent == nil {
				return false
			}
			last = n
			p = cePos{n.Parent, n.Index() + 1}
		}
		return true
	}
	i := 0
	for i < len(nodes) && !pasteHasBlock(nodes[i]) {
		i++
	}
	if !insertInline(nodes[:i]) {
		return true
	}
	if i == len(nodes) {
		if last != nil {
			ds.collapse(p)
		}
		return changed || last != nil
	}
	j := len(nodes)
	for j > i && !pasteHasBlock(nodes[j-1]) {
		j--
	}
	blocks, tail := nodes[i:j], nodes[j:]
	parent := host
	if blk != host {
		parent = blk.Parent
	}
	if parent == nil {
		return true
	}
	bi := -1
	if blk != host {
		bi = blk.Index()
	}
	at, clone, ok := ceSplit(p, parent)
	if !ok {
		return true
	}
	var first, second *dom.Node
	if blk != host {
		switch {
		case clone != nil:
			first, second = blk, clone
		case at <= bi:
			second = blk
		default:
			first = blk
		}
	}
	ref := parent.ChildAt(at)
	var lastBlock *dom.Node
	for _, b := range blocks {
		if parent.InsertBefore(b, ref) != nil {
			return true
		}
		lastBlock = b
	}
	caret := ceLastPos(lastBlock)
	if len(tail) > 0 {
		switch {
		case blk == host:
			p = cePos{parent, lastBlock.Index() + 1}
		case second != nil:
			p = ceFirstPos(second)
		default:
			second = ds.ceNewBlock(blk)
			if parent.InsertBefore(second, lastBlock.NextSibling) != nil {
				return true
			}
			p = cePos{second, 0}
		}
		if !insertInline(tail) {
			return true
		}
		caret = p
	}
	for _, h := range []*dom.Node{first, second} {
		if h != nil && h.Parent != nil && ceBlank(h) && !h.IsInclusiveAncestorOf(caret.n) {
			h.Remove()
		}
	}
	if caret.n != nil && caret.n.IsConnected() {
		ds.collapse(caret)
	}
	return true
}

// ExecEditCommand implements webapi.EditCommandHost: document.execCommand
// insertText, insertHTML, delete and forwardDelete at the focused text
// control's selection or the selection of an editing host, and undo/redo
// of the edit history (editundo.go). They edit like
// the user's commands (undo, input events) but fire no beforeinput.
// Nested calls (from input listeners) are bounded.
func (h webHost) ExecEditCommand(cmd, value string) (ok, supported bool) {
	ds := h.ds
	if !h.clipboardAllowed() || ds.in.execCmd > 4 {
		return false, true
	}
	ds.in.execCmd++
	defer func() { ds.in.execCmd-- }()
	if cmd == "undo" || cmd == "redo" {
		return ds.execHistory(cmd == "redo"), true // editundo.go
	}
	if f := ds.doc.Focused(); f != nil && isTextControl(f) {
		if f != ds.in.editNode || f.IsReadOnly() || f.IsDisabled() {
			return false, true
		}
		r := ds.syncEdit(f)
		s0, s1 := ds.in.selection()
		switch cmd {
		case "inserttext":
			if len(value) > cePasteLimit {
				value = value[:cePasteLimit]
			}
			ds.edit(f, r, strings.ToValidUTF8(value, "\uFFFD"), "insertText", s0, s1)
		case "delete":
			if s0 == s1 && s0 > 0 {
				s0--
			}
			if s0 != s1 {
				ds.edit(f, r, "", "deleteContentBackward", s0, s1)
			}
		case "forwarddelete":
			if s0 == s1 && s1 < len(r) {
				s1++
			}
			if s0 != s1 {
				ds.edit(f, r, "", "deleteContentForward", s0, s1)
			}
		default:
			return false, true // insertHTML: not in a text control
		}
		return true, true
	}
	sel := ds.doc.Selection()
	if sel.Range() == nil {
		return false, true
	}
	fn, _ := sel.Focus()
	host := editingHost(fn)
	if host == nil || !ds.ceValid(host) {
		return false, true
	}
	switch cmd {
	case "inserttext":
		if value == "" {
			ds.ceEdit(host, "insertText", "", true, func() bool { c, _ := ds.ceDeleteSelection(host); return c })
		} else {
			ds.ceInsertText(host, value, "insertText")
		}
	case "inserthtml":
		if len(value) > cePasteLimit*4 {
			return false, true
		}
		nodes := html.ParseFragmentString(strings.ToValidUTF8(value, "\uFFFD"), ds.doc.CreateElement("div"), html.ParseOptions{})
		if len(nodes) > 0 {
			ds.ceEdit(host, "", "", false, func() bool { return ds.ceInsertNodes(host, nodes) })
		}
	case "delete":
		ds.ceDelete(host, false, false, "deleteContentBackward")
	case "forwarddelete":
		ds.ceDelete(host, true, false, "deleteContentForward")
	}
	return true, true
}

// EditCommandEnabled implements webapi.EditCommandQuerier:
// queryCommandEnabled('undo'/'redo').
func (h webHost) EditCommandEnabled(cmd string) bool {
	if !h.clipboardAllowed() {
		return false
	}
	switch cmd {
	case "undo", "redo":
		return h.ds.historyTarget(cmd == "redo") != nil
	}
	return true
}

// WriteClipboardData implements webapi.ClipboardDataHost: a canceled
// copy/cut of execCommand writes every format the page set.
func (h webHost) WriteClipboardData(types []string, data map[string]string) error {
	if !h.clipboardAllowed() {
		return errClipboardInactive
	}
	d := webapi.NewDragData()
	for _, t := range types {
		d.SetData(t, data[t])
	}
	h.ds.clipWriteData(d)
	return nil
}
