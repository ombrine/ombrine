package engine

import (
	"math"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"

	"browser/css"
	"browser/dom"
	"browser/gfx"
	"browser/platform"
	"browser/webapi"
)

// Contenteditable editing.
//
// The caret and selection of an editing host are the document's
// dom.Selection, so window.getSelection() sees them and layout paints the
// selection. While an editing host is focused, keys edit its DOM:
//
//   - insertText (typed characters, IME-less commits), insertFromPaste
//     (sanitized HTML, or plain text whose line breaks become <br>; after
//     the paste ClipboardEvent, clipevents.go), with the space handling of
//     browsers (a space that would collapse is a no-break space until a
//     character follows it);
//   - insertParagraph (Enter): splits the block around the caret; inline
//     content directly in the host gets a new <div> for the line after the
//     caret (Chromium's default paragraph separator); an empty block gets a
//     placeholder <br>, which typing replaces;
//   - insertLineBreak (Shift+Enter): a <br> (two at the end of a block, so
//     the new line shows);
//   - deleteContentBackward/Forward, deleteWordBackward/Forward,
//     deleteByCut: characters (code points; forward delete takes combining
//     marks along), <br>s and atomic inline content (images, form
//     controls, contenteditable=false islands) one at a time, merging
//     blocks at block boundaries; a selection is deleted as a whole and the
//     blocks at its ends are merged;
//   - caret movement: characters, words, lines (Up/Down through layout),
//     line edges (through layout), block and host edges, Shift extending
//     the selection; select all selects the host. The keys are
//     editCommand's (editkeys.go: Ctrl or the macOS ⌘/⌥/Emacs bindings);
//   - undo/redo of these edits (editundo.go).
//
// Each edit fires a cancelable beforeinput at the host (InputEvent with
// inputType and data), then changes the DOM, then fires input.
//
// Hostile pages: every walk visits at most ceWalkLimit nodes and every
// climb at most ceDepthLimit levels; script that runs during an edit
// (beforeinput listeners, custom element reactions on moved nodes) may
// change anything, so the host, the caret and the selection are
// re-validated after each dispatch, every DOM call's error ends the edit,
// and the DOM work runs under Page.safely. Nodes outside the host, in
// nested non-editable islands (contenteditable=false) or in detached
// trees are never edited.

const (
	ceWalkLimit  = 10000
	ceDepthLimit = 256
	cePasteLimit = 1 << 20
)

type cePos struct {
	n *dom.Node
	o int
}

// editingHost returns the editing host of n: the outermost element of
// the contiguous run of editable inclusive ancestors (contenteditable ""
// /true/plaintext-only, inherited), nil if n is not editable.
func editingHost(n *dom.Node) *dom.Node {
	var host *dom.Node
	for i := 0; n != nil && i < ceDepthLimit*16; i, n = i+1, n.Parent {
		switch n.Type {
		case dom.ElementNode:
		case dom.TextNode, dom.CommentNode, dom.CDATASectionNode, dom.ProcessingInstructionNode:
			continue
		default:
			return host
		}
		v, ok := n.GetAttribute("contenteditable")
		if !ok {
			continue
		}
		switch strings.ToLower(v) {
		case "", "true", "plaintext-only":
			host = n
		case "false":
			return host
		}
	}
	return host
}

// ceOwns reports whether caret movement in host may reach n: n's editing
// host is host, or host is the non-editable root of caret browsing
// (caretbrowse.go) and n is non-editable content inside it.
func ceOwns(host, n *dom.Node) bool {
	if h := editingHost(n); h != nil || isEditingHost(host) {
		return h == host
	}
	return host.IsInclusiveAncestorOf(n)
}

// isEditingHost reports whether n is itself an editing host.
func isEditingHost(n *dom.Node) bool {
	return n != nil && n.Type == dom.ElementNode && !isTextControl(n) && editingHost(n) == n
}

// ceAtomic reports whether element n is edited as one unit (never
// entered by caret movement or deletion).
func ceAtomic(n *dom.Node) bool {
	if n.Type != dom.ElementNode {
		return false
	}
	if v, ok := n.GetAttribute("contenteditable"); ok && strings.EqualFold(v, "false") {
		return true
	}
	if !n.IsHTML() {
		return n.LocalName == "svg" || n.LocalName == "math"
	}
	switch n.LocalName {
	case "img", "br", "hr", "input", "button", "select", "textarea", "video", "audio", "canvas",
		"iframe", "embed", "object", "meter", "progress", "picture", "wbr":
		return true
	case "script", "style", "template", "head", "title":
		return true
	case "noscript":
		return !noscriptShown(n) // selection.go
	}
	return false
}

// ceInvisibleElement reports whether atomic element n renders nothing
// (never a deletion or caret-movement unit).
func ceInvisibleElement(n *dom.Node) bool {
	switch n.LocalName {
	case "script", "style", "template", "head", "title", "wbr":
		return n.IsHTML()
	case "noscript":
		return n.IsHTML() && !noscriptShown(n) // selection.go
	}
	return false
}

var ceBlockTags = map[string]bool{
	"address": true, "article": true, "aside": true, "blockquote": true, "dd": true, "details": true,
	"dialog": true, "div": true, "dl": true, "dt": true, "fieldset": true, "figcaption": true,
	"figure": true, "footer": true, "form": true, "h1": true, "h2": true, "h3": true, "h4": true,
	"h5": true, "h6": true, "header": true, "hgroup": true, "li": true, "main": true, "nav": true,
	"ol": true, "p": true, "pre": true, "section": true, "summary": true, "table": true, "tbody": true,
	"td": true, "tfoot": true, "th": true, "thead": true, "tr": true, "ul": true, "caption": true,
	"center": true, "listing": true, "menu": true,
}

// ceIsBlock reports whether n is a block for editing purposes (its own
// paragraph): a block-level HTML element by tag or by computed display.
func (ds *docState) ceIsBlock(n *dom.Node) bool {
	if n == nil || n.Type != dom.ElementNode || ceAtomic(n) {
		return false
	}
	if cs := ds.res.Style(n); cs != nil {
		switch cs.Display.Outer {
		case css.DisplayOuterBlock:
			return true
		case css.DisplayOuterInline:
			return false
		}
	}
	return n.IsHTML() && ceBlockTags[n.LocalName]
}

// ceBlockOf returns the nearest block inclusive ancestor of n inside host
// (host itself if none).
func (ds *docState) ceBlockOf(host, n *dom.Node) *dom.Node {
	for i := 0; n != nil && n != host && i < ceDepthLimit*16; i, n = i+1, n.Parent {
		if ds.ceIsBlock(n) {
			return n
		}
	}
	return host
}

// ceVisible reports whether leaf n is a unit of content: text that renders
// something, a <br>, or a visible atomic element.
func (ds *docState) ceVisible(n *dom.Node) bool {
	if ds.in.cbStrict && !ds.cbRendered(n) {
		return false // caret browsing: hidden content is skipped
	}
	switch n.Type {
	case dom.TextNode:
		if n.Data == "" {
			return false
		}
		if strings.Trim(n.Data, " \t\n\r\f") != "" {
			return true
		}
		// whitespace only: visible if preserved or layout renders it
		if p := n.Parent; p != nil {
			if cs := ds.res.Style(p); cs != nil && cs.WhiteSpaceCollapse != css.WhiteSpaceCollapseCollapse {
				return true
			}
		}
		if t := ds.layoutTree(); t != nil {
			for _, r := range t.ClientRects(n) {
				if r.W() > 0.5 {
					return true
				}
			}
		}
		return false
	case dom.ElementNode:
		return ceAtomic(n) && !ceInvisibleElement(n)
	}
	return false
}

func ceLastDeep(n *dom.Node) *dom.Node {
	for i := 0; i < ceDepthLimit && n.Type == dom.ElementNode && !ceAtomic(n) && n.LastChild != nil; i++ {
		n = n.LastChild
	}
	return n
}

func ceFirstDeep(n *dom.Node) *dom.Node {
	for i := 0; i < ceDepthLimit && n.Type == dom.ElementNode && !ceAtomic(n) && n.FirstChild != nil; i++ {
		n = n.FirstChild
	}
	return n
}

// cePrevLeaf returns the leaf preceding n in document order inside host.
func cePrevLeaf(host, n *dom.Node) *dom.Node {
	for i := 0; n != nil && n != host && i < ceDepthLimit*16; i, n = i+1, n.Parent {
		if n.PrevSibling != nil {
			return ceLastDeep(n.PrevSibling)
		}
	}
	return nil
}

// ceNextLeaf returns the leaf following n in document order inside host.
func ceNextLeaf(host, n *dom.Node) *dom.Node {
	for i := 0; n != nil && n != host && i < ceDepthLimit*16; i, n = i+1, n.Parent {
		if n.NextSibling != nil {
			return ceFirstDeep(n.NextSibling)
		}
	}
	return nil
}

// ceLeafBefore returns the leaf just before boundary point p.
func ceLeafBefore(host *dom.Node, p cePos) *dom.Node {
	if p.n.Type == dom.ElementNode && p.o > 0 && !ceAtomic(p.n) {
		if c := p.n.ChildAt(p.o - 1); c != nil {
			return ceLastDeep(c)
		}
	}
	if p.n == host {
		return nil
	}
	return cePrevLeaf(host, p.n)
}

// ceLeafAfter returns the leaf just after boundary point p.
func ceLeafAfter(host *dom.Node, p cePos) *dom.Node {
	if p.n.Type == dom.ElementNode && !ceAtomic(p.n) {
		if c := p.n.ChildAt(p.o); c != nil {
			return ceFirstDeep(c)
		}
	}
	if p.n == host {
		return nil
	}
	return ceNextLeaf(host, p.n)
}

// ceVisibleBefore returns the nearest visible leaf before p inside host.
func (ds *docState) ceVisibleBefore(host *dom.Node, p cePos) *dom.Node {
	l := ceLeafBefore(host, p)
	for i := 0; l != nil && i < ceWalkLimit; i++ {
		if ds.ceVisible(l) {
			return l
		}
		l = cePrevLeaf(host, l)
	}
	return nil
}

// ceVisibleAfter returns the nearest visible leaf after p inside host.
func (ds *docState) ceVisibleAfter(host *dom.Node, p cePos) *dom.Node {
	l := ceLeafAfter(host, p)
	for i := 0; l != nil && i < ceWalkLimit; i++ {
		if ds.ceVisible(l) {
			return l
		}
		l = ceNextLeaf(host, l)
	}
	return nil
}

// ceHasVisible reports whether n contains a visible leaf.
func (ds *docState) ceHasVisible(n *dom.Node) bool {
	if n.Type != dom.ElementNode || ceAtomic(n) {
		return ds.ceVisible(n)
	}
	return ds.ceVisibleAfter(n, cePos{n, 0}) != nil
}

// ceFirstPos returns the first caret position inside n.
func ceFirstPos(n *dom.Node) cePos {
	l := ceFirstDeep(n)
	if l == n {
		return cePos{n, 0}
	}
	if l.Type == dom.TextNode {
		return cePos{l, 0}
	}
	if l.Parent != nil {
		return cePos{l.Parent, l.Index()}
	}
	return cePos{n, 0}
}

// ceLastPos returns the last caret position inside n (before a trailing
// placeholder <br>).
func ceLastPos(n *dom.Node) cePos {
	l := ceLastDeep(n)
	if l == n {
		return cePos{n, n.ChildCount()}
	}
	if l.Type == dom.TextNode {
		return cePos{l, l.Length()}
	}
	if l.Parent != nil {
		if l.IsHTMLElement("br") {
			return cePos{l.Parent, l.Index()}
		}
		return cePos{l.Parent, l.Index() + 1}
	}
	return cePos{n, n.ChildCount()}
}

// ceSelectionIn reports whether the selection exists and both its ends
// are editable content of host.
func (ds *docState) ceSelectionIn(host *dom.Node) bool {
	r := ds.doc.Selection().Range()
	if r == nil {
		return false
	}
	return editingHost(r.StartContainer()) == host && editingHost(r.EndContainer()) == host
}

// ceEnsureCaret puts the caret at the start of host unless the selection
// is already inside it (focus moving to an editing host).
func (ds *docState) ceEnsureCaret(host *dom.Node) {
	if host == nil || !host.IsConnected() || ds.ceSelectionIn(host) {
		return
	}
	p := ceFirstPos(host)
	_ = ds.doc.Selection().Collapse(p.n, p.o)
	ds.in.blinkStart = time.Now()
	ds.p.dirty = true
}

// ceFocused updates the editing state after focus moved to n.
func (ds *docState) ceFocused(n *dom.Node, placeCaret bool) {
	ds.in.ceHost = nil
	if n == nil || !isEditingHost(n) {
		return
	}
	ds.in.ceHost = n
	ds.in.blinkStart = time.Now()
	ds.in.winFocused = true
	if placeCaret {
		ds.ceEnsureCaret(n)
	}
}

// ceKeyHost returns the editing host that receives keys typed while f is
// focused (nil if none).
func (ds *docState) ceKeyHost(f *dom.Node) *dom.Node {
	if f == nil || isTextControl(f) || !f.IsConnected() {
		return nil
	}
	sel := ds.doc.Selection()
	if sel.Range() != nil {
		fn, _ := sel.Focus()
		if h := editingHost(fn); h != nil && (h == f || h.IsInclusiveAncestorOf(f)) && ds.ceSelectionIn(h) {
			return h
		}
	}
	if isEditingHost(f) {
		ds.ceEnsureCaret(f)
		if ds.ceSelectionIn(f) {
			return f
		}
	}
	return nil
}

// ceValid reports whether host can still be edited at the selection
// (after script ran).
func (ds *docState) ceValid(host *dom.Node) bool {
	return ds.current() && host.IsConnected() && host.OwnerDocument == ds.doc &&
		editingHost(host) == host && ds.ceSelectionIn(host)
}

// ceKey handles a key typed into editing host host; true if consumed. The
// bindings are editCommand's (editkeys.go).
func (ds *docState) ceKey(host *dom.Node, k platform.KeyEvent, isChar bool) bool {
	cmd := editCommand(k, ds.p.macKeys())
	sel := ds.doc.Selection()
	switch op := cmd.op; {
	case op == opNone:
	case op == opSelectAll:
		_ = sel.SelectAllChildren(host)
		ds.p.dirty = true
		return true
	case op == opCopy:
		ds.clipCopySelection(false) // clipevents.go
		return true
	case op == opCut:
		if ds.clipCopySelection(true) && ds.ceValid(host) {
			ds.ceDelete(host, false, false, "deleteByCut")
		}
		return true
	case op == opPaste:
		ds.cePaste(host) // clipevents.go
		return true
	case op == opUndo, op == opRedo:
		ds.ceHistory(host, op == opRedo) // editundo.go
		return true
	case op == opDelBack:
		ds.ceDelete(host, false, false, "deleteContentBackward")
		return true
	case op == opDelFwd:
		ds.ceDelete(host, true, false, "deleteContentForward")
		return true
	case op == opDelWordBack:
		ds.ceDelete(host, false, true, "deleteWordBackward")
		return true
	case op == opDelWordFwd:
		ds.ceDelete(host, true, true, "deleteWordForward")
		return true
	case op == opDelLineStart:
		ds.ceDeleteTo(host, false, false, "deleteSoftLineBackward")
		return true
	case op == opDelLineEnd:
		ds.ceDeleteTo(host, true, false, "deleteSoftLineForward")
		return true
	case op == opDelParaEnd:
		ds.ceDeleteTo(host, true, true, "deleteHardLineForward")
		return true
	case op.isMove():
		ds.ceMove(host, op, cmd.extend)
		return true
	}
	if k.Mods.Ctrl() || k.Mods.Alt() || k.Mods.Meta() {
		return false
	}
	switch k.Key {
	case "Enter":
		if k.Mods.Shift() || strings.EqualFold(host.GetAttr("contenteditable"), "plaintext-only") {
			ds.ceInsertLineBreak(host)
		} else {
			ds.ceInsertParagraph(host)
		}
		return true
	case "Tab", "Escape", "PageUp", "PageDown":
		return false
	}
	if isChar {
		ds.ceInsertText(host, k.Text, "insertText")
		return true
	}
	return false
}

// ceEdit runs one editing command at host: a cancelable beforeinput, the
// DOM change (op reports whether it changed anything), then input.
func (ds *docState) ceEdit(host *dom.Node, inputType, data string, hasData bool, op func() bool) {
	ds.ceEditT(host, inputType, data, hasData, nil, op)
}

// ceEditT is ceEdit with the events' dataTransfer (insertFromPaste).
func (ds *docState) ceEditT(host *dom.Node, inputType, data string, hasData bool, dt *webapi.DragData, op func() bool) {
	detail := func() *InputDetail {
		return &InputDetail{InputType: inputType, Data: data, HasData: hasData, IsComposing: ds.composing(), Transfer: dt}
	}
	bi := dom.NewEvent("beforeinput", true, true)
	bi.Interface = "InputEvent"
	bi.Composed = true
	bi.Detail = detail()
	// execCommand edits fire no beforeinput (Input Events)
	if ds.in.execCmd == 0 && !ds.dispatch(host, bi) || !ds.ceValid(host) {
		return
	}
	hist := inputType == "historyUndo" || inputType == "historyRedo"
	var snap *ceSnap
	if !hist {
		snap = ds.ceUndoBegin(host, inputType) // editundo.go
	}
	changed := false
	ds.in.undo.applying = true
	ds.p.safely("contenteditable "+inputType, func() { changed = op() })
	ds.in.undo.applying = false
	if changed && !hist {
		ds.ceUndoEnd(host, snap, inputType)
	}
	if !changed || !ds.current() {
		return
	}
	ds.in.blinkStart = time.Now()
	ds.p.dirty = true
	ds.scrollCaretIntoView(host)
	ie := dom.NewEvent("input", true, false)
	ie.Interface = "InputEvent"
	ie.Composed = true
	ie.Detail = detail()
	if host.IsConnected() {
		ds.dispatch(host, ie)
	}
}

// scrollCaretIntoView scrolls the caret of host into view after an edit.
func (ds *docState) scrollCaretIntoView(host *dom.Node) {
	fn, _ := ds.doc.Selection().Focus()
	if fn == nil || !fn.IsConnected() {
		return
	}
	el := fn
	if el.Type != dom.ElementNode {
		el = el.Parent
	}
	if el != nil && el.Type == dom.ElementNode {
		ds.scrollIntoViewIfNeeded(el)
	}
}

func (ds *docState) collapse(p cePos) {
	if p.n != nil {
		_ = ds.doc.Selection().Collapse(p.n, p.o)
	}
}

func (ds *docState) caretPos() (cePos, bool) {
	sel := ds.doc.Selection()
	if sel.Range() == nil {
		return cePos{}, false
	}
	fn, fo := sel.Focus()
	if fn == nil {
		return cePos{}, false
	}
	return cePos{fn, fo}, true
}

// ceDeleteSelection deletes the selected content (if any) and merges the
// blocks at its ends; changed reports whether anything was deleted. The
// selection is collapsed afterwards.
func (ds *docState) ceDeleteSelection(host *dom.Node) (changed, ok bool) {
	r := ds.doc.Selection().Range()
	if r == nil {
		return false, false
	}
	if r.Collapsed() {
		return false, true
	}
	sb := ds.ceBlockOf(host, r.StartContainer())
	eb := ds.ceBlockOf(host, r.EndContainer())
	if err := r.DeleteContents(); err != nil {
		return false, false
	}
	r = ds.doc.Selection().Range()
	if r == nil {
		return true, false
	}
	p := cePos{r.StartContainer(), r.StartOffset()}
	ds.collapse(p)
	if sb != eb && sb.IsConnected() && eb.IsConnected() && host.IsInclusiveAncestorOf(sb) && host.IsInclusiveAncestorOf(eb) {
		if jp, ok := ds.ceMergeBlocks(host, sb, eb); ok {
			ds.collapse(jp)
		}
	}
	ds.ceFixEmpty(host)
	return true, true
}

// ceFixEmpty gives the caret's block a placeholder <br> when it has no
// visible content left (so the empty line keeps its height).
func (ds *docState) ceFixEmpty(host *dom.Node) {
	p, ok := ds.caretPos()
	if !ok {
		return
	}
	blk := ds.ceBlockOf(host, p.n)
	if blk == host || !blk.IsConnected() || ds.ceHasVisible(blk) {
		return
	}
	br := ds.doc.CreateElement("br")
	if blk.AppendChild(br) == nil {
		ds.collapse(cePos{blk, br.Index()})
	}
}

// ceRemoveTrailingBR removes a <br> that is the last visible content of
// block b (a placeholder or a line break that ends the block anyway).
func (ds *docState) ceRemoveTrailingBR(b *dom.Node) {
	l := ds.ceVisibleBefore(b, cePos{b, b.ChildCount()})
	if l != nil && l.IsHTMLElement("br") {
		l.Remove()
	}
}

// ceUnwrap replaces block b by its children; the result is the position
// where b was.
func (ds *docState) ceUnwrap(b *dom.Node) (cePos, bool) {
	parent := b.Parent
	if parent == nil {
		return cePos{}, false
	}
	ds.ceRemoveTrailingBR(b)
	idx := b.Index()
	for i := 0; b.FirstChild != nil && i < ceWalkLimit; i++ {
		if parent.InsertBefore(b.FirstChild, b) != nil {
			return cePos{}, false
		}
	}
	if b.FirstChild == nil {
		b.Remove()
	}
	return cePos{parent, idx}, true
}

// ceMergeBlocks joins block b into the block a that precedes it (either
// may be the host or contain the other) and returns the junction.
func (ds *docState) ceMergeBlocks(host, a, b *dom.Node) (cePos, bool) {
	if a == nil || b == nil || a == b {
		return cePos{}, false
	}
	switch {
	case a.IsInclusiveAncestorOf(b):
		// b is nested in a after the junction: unwrap it
		return ds.ceUnwrap(b)
	case b.IsInclusiveAncestorOf(a):
		// a is nested in b: pull the inline run following a into it
		top := a
		for i := 0; top.Parent != nil && top.Parent != b && i < ceDepthLimit; i++ {
			top = top.Parent
		}
		if top.Parent != b {
			return cePos{}, false
		}
		ds.ceRemoveTrailingBR(a)
		jp := cePos{a, a.ChildCount()}
		run, br := ds.ceInlineRun(top.NextSibling)
		for _, x := range run {
			if a.AppendChild(x) != nil {
				break
			}
		}
		if br != nil {
			br.Remove()
		}
		return jp, true
	default:
		ds.ceRemoveTrailingBR(a)
		jp := cePos{a, a.ChildCount()}
		if !ds.ceHasVisible(b) {
			b.Remove()
			return jp, true
		}
		ds.ceRemoveTrailingBR(b)
		for i := 0; b.FirstChild != nil && i < ceWalkLimit; i++ {
			if a.AppendChild(b.FirstChild) != nil {
				return jp, true
			}
		}
		parent := b.Parent
		if b.FirstChild == nil {
			b.Remove()
		}
		// drop ancestors the merge emptied
		for i := 0; parent != nil && parent != host && parent.FirstChild == nil && host.IsInclusiveAncestorOf(parent) && i < ceDepthLimit; i++ {
			next := parent.Parent
			parent.Remove()
			parent = next
		}
		return jp, true
	}
}

// ceInlineRun collects the inline siblings from x on, up to the next block
// or <br> (returned separately: it ends the line), before anything moves.
func (ds *docState) ceInlineRun(x *dom.Node) (run []*dom.Node, br *dom.Node) {
	for i := 0; x != nil && i < ceWalkLimit; i, x = i+1, x.NextSibling {
		if ds.ceIsBlock(x) {
			break
		}
		if x.IsHTMLElement("br") {
			return run, x
		}
		run = append(run, x)
	}
	return run, nil
}

// ceInsertNode inserts node at p, splitting a text node.
func ceInsertNode(p cePos, node *dom.Node) bool {
	parent, ref := p.n, (*dom.Node)(nil)
	if p.n.Type == dom.ElementNode {
		ref = p.n.ChildAt(p.o)
	} else {
		parent = p.n.Parent
		if parent == nil {
			return false
		}
		switch {
		case p.o <= 0:
			ref = p.n
		case p.o >= p.n.Length():
			ref = p.n.NextSibling
		default:
			nn, err := p.n.SplitText(p.o)
			if err != nil {
				return false
			}
			ref = nn
		}
	}
	return parent.InsertBefore(node, ref) == nil
}

// ceSplit splits the tree at p up to (excluding) top: afterwards the
// content after p starts at child index idx of top. clone is the new
// child of top holding that content when the split cut through a child
// of top (nil if p was at a child boundary).
func ceSplit(p cePos, top *dom.Node) (idx int, clone *dom.Node, ok bool) {
	n, o := p.n, p.o
	if n.Type != dom.ElementNode {
		parent := n.Parent
		if parent == nil {
			return 0, nil, false
		}
		i := n.Index()
		switch {
		case o <= 0:
			n, o = parent, i
		case o >= n.Length():
			n, o = parent, i+1
		default:
			if _, err := n.SplitText(o); err != nil {
				return 0, nil, false
			}
			n, o = parent, i+1
		}
	}
	for depth := 0; n != top; depth++ {
		if depth > ceDepthLimit || n == nil || n.Parent == nil || n.Type != dom.ElementNode {
			return 0, nil, false
		}
		parent := n.Parent
		i := n.Index()
		first := n.ChildAt(o)
		switch {
		case o <= 0:
			n, o, clone = parent, i, nil
		case first == nil:
			n, o, clone = parent, i+1, nil
		default:
			c, err := n.CloneNode(false)
			if err != nil || c == nil {
				return 0, nil, false
			}
			c.RemoveAttribute("id")
			if parent.InsertBefore(c, n.NextSibling) != nil {
				return 0, nil, false
			}
			for k, x := 0, first; x != nil && k < ceWalkLimit; k++ {
				next := x.NextSibling
				if c.AppendChild(x) != nil {
					return 0, nil, false
				}
				x = next
			}
			n, o, clone = parent, i+1, c
		}
	}
	return o, clone, true
}

// ceNewBlock creates the block that follows b when Enter splits it.
func (ds *docState) ceNewBlock(b *dom.Node) *dom.Node {
	name := "div"
	if b.IsHTML() {
		switch b.LocalName {
		case "p", "li", "dt", "dd", "div":
			name = b.LocalName
		}
	}
	return ds.doc.CreateElement(name)
}

// ceEnsurePlaceholder gives an empty block a <br> placeholder.
func (ds *docState) ceEnsurePlaceholder(b *dom.Node) {
	if b != nil && !ds.ceHasVisible(b) {
		_ = b.AppendChild(ds.doc.CreateElement("br"))
	}
}

// ceSanitize drops control characters from inserted text (keeping line
// breaks when lines is set) and bounds its size.
func ceSanitize(s string, lines bool) string {
	if len(s) > cePasteLimit {
		s = s[:cePasteLimit]
	}
	s = strings.ToValidUTF8(s, "\uFFFD")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\r':
			if lines {
				return '\n'
			}
			return ' '
		case r == '\t':
			return r
		case r < 0x20 || r == 0x7f:
			return -1
		}
		return r
	}, s)
}

// ceInsertText inserts s at the caret (replacing the selection).
func (ds *docState) ceInsertText(host *dom.Node, s, inputType string) {
	ds.ceInsertTextT(host, s, inputType, nil)
}

// ceInsertTextT is ceInsertText with the events' dataTransfer.
func (ds *docState) ceInsertTextT(host *dom.Node, s, inputType string, dt *webapi.DragData) {
	paste := inputType == "insertFromPaste"
	s = ceSanitize(s, paste)
	if s == "" {
		return
	}
	data, hasData := s, true
	if paste {
		data, hasData = "", false // Chromium: data null, the text is in dataTransfer
	}
	ds.ceEditT(host, inputType, data, hasData, dt, func() bool {
		changed, ok := ds.ceDeleteSelection(host)
		if !ok {
			return changed
		}
		for i, line := range strings.Split(s, "\n") {
			if i > 0 {
				if !ds.ceBreak(host) {
					return true
				}
			}
			if line != "" && !ds.ceInsertString(host, line) {
				return changed || i > 0
			}
			changed = true
		}
		return changed
	})
}

func len16(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// ceInsertString inserts text (no line breaks) at the caret.
func (ds *docState) ceInsertString(host *dom.Node, s string) bool {
	p, ok := ds.caretPos()
	if !ok || editingHost(p.n) != host {
		return false
	}
	var tn *dom.Node
	off := 0
	if p.n.Type == dom.TextNode {
		tn, off = p.n, p.o
	} else if p.n.Type == dom.ElementNode && !ceAtomic(p.n) {
		before, after := p.n.ChildAt(p.o-1), p.n.ChildAt(p.o)
		switch {
		case before != nil && before.Type == dom.TextNode:
			tn, off = before, before.Length()
		case after != nil && after.Type == dom.TextNode:
			tn, off = after, 0
		default:
			tn = ds.doc.CreateTextNode("")
			if !ceInsertNode(p, tn) {
				return false
			}
		}
	} else {
		return false
	}
	// typing into an empty line replaces its placeholder <br>
	if tn.Length() == 0 {
		blk := ds.ceBlockOf(host, tn)
		if nx := ds.ceVisibleAfter(blk, cePos{tn, 0}); nx != nil && nx.IsHTMLElement("br") &&
			ds.ceVisibleBefore(blk, cePos{tn, 0}) == nil && ds.ceVisibleAfter(blk, cePos{nx.Parent, nx.Index() + 1}) == nil {
			nx.Remove()
		}
	}
	collapse := true
	if p := tn.Parent; p != nil {
		if cs := ds.res.Style(p); cs != nil {
			collapse = cs.WhiteSpaceCollapse == css.WhiteSpaceCollapseCollapse
		}
	}
	if collapse {
		s, off = ceSpaces(tn, off, s)
	}
	if err := tn.InsertData(off, s); err != nil {
		return false
	}
	ds.collapse(cePos{tn, off + len16(s)})
	return true
}

// ceSpaces applies the browsers' space handling for collapsible white
// space to text s inserted at offset off of text node tn: a space that
// would collapse (at the start, after another space, at the end) is
// inserted as a no-break space, and a no-break space before inserted
// non-space text turns back into a space. It may rewrite the character
// before off; the returned offset is where s goes.
func ceSpaces(tn *dom.Node, off int, s string) (string, int) {
	u := utf16.Encode([]rune(tn.Data))
	if off > len(u) {
		off = len(u)
	}
	prev := rune(0)
	if off > 0 {
		prev = rune(u[off-1])
	}
	atEnd := off >= len(u)
	rs := []rune(s)
	if prev == '\u00a0' && len(rs) > 0 && rs[0] != ' ' && off >= 2 && u[off-2] != ' ' && u[off-2] != 0xa0 {
		_ = tn.ReplaceData(off-1, 1, " ")
	}
	for i, r := range rs {
		if r != ' ' && r != '\t' {
			prev = r
			continue
		}
		last := i == len(rs)-1
		if prev == 0 || prev == ' ' || prev == '\u00a0' || (last && atEnd) {
			rs[i] = '\u00a0'
		} else {
			rs[i] = ' '
		}
		prev = rs[i]
	}
	return string(rs), off
}

// ceBreak inserts a line break at the caret: a "\n" text character in
// plaintext-only hosts whose white-space preserves newlines (matching
// Chromium and WPT editing/plaintext-only/insertLineBreak.html), or a
// <br> otherwise, plus a trailing <br> placeholder when nothing visible
// follows in the block so the new line shows.
func (ds *docState) ceBreak(host *dom.Node) bool {
	p, ok := ds.caretPos()
	if !ok || editingHost(p.n) != host {
		return false
	}
	if strings.EqualFold(host.GetAttr("contenteditable"), "plaintext-only") {
		el := p.n
		if el.Type != dom.ElementNode {
			el = el.Parent
		}
		preserveNL := false
		if el != nil {
			if cs := ds.res.Style(el); cs != nil {
				preserveNL = cs.WhiteSpaceCollapse == css.WhiteSpaceCollapsePreserve ||
					cs.WhiteSpaceCollapse == css.WhiteSpaceCollapsePreserveBreaks
			}
		}
		if preserveNL {
			if !ds.ceInsertString(host, "\n") {
				return false
			}
			cur, ok := ds.caretPos()
			if !ok {
				return true
			}
			blk := ds.ceBlockOf(host, cur.n)
			hasAfter := (cur.n.Type == dom.TextNode && cur.o < cur.n.Length()) || ds.ceVisibleAfter(blk, cur) != nil
			if !hasAfter {
				if ceInsertNode(cur, ds.doc.CreateElement("br")) {
					ds.collapse(cur)
				}
			}
			return true
		}
	}
	br := ds.doc.CreateElement("br")
	if !ceInsertNode(p, br) || br.Parent == nil {
		return false
	}
	after := cePos{br.Parent, br.Index() + 1}
	blk := ds.ceBlockOf(host, br.Parent)
	if nx := ds.ceVisibleAfter(blk, after); nx == nil {
		if !ceInsertNode(after, ds.doc.CreateElement("br")) {
			return false
		}
	}
	ds.collapse(after)
	return true
}

// ceInsertLineBreak handles Shift+Enter.
func (ds *docState) ceInsertLineBreak(host *dom.Node) {
	ds.ceEdit(host, "insertLineBreak", "", false, func() bool {
		changed, ok := ds.ceDeleteSelection(host)
		if !ok {
			return changed
		}
		return ds.ceBreak(host) || changed
	})
}

// ceInsertParagraph handles Enter: splits the caret's block.
func (ds *docState) ceInsertParagraph(host *dom.Node) {
	ds.ceEdit(host, "insertParagraph", "", false, func() bool {
		changed, ok := ds.ceDeleteSelection(host)
		if !ok {
			return changed
		}
		p, ok := ds.caretPos()
		if !ok {
			return changed
		}
		blk := ds.ceBlockOf(host, p.n)
		if blk == host {
			return ds.ceSplitHostLine(host, p) || changed
		}
		parent := blk.Parent
		if parent == nil {
			return changed
		}
		// Enter in an empty list item exits the list (splitting it if
		// more items follow), as in Chromium.
		if blk.IsHTMLElement("li") && ds.ceIsEmptyBlock(blk) &&
			(parent.IsHTMLElement("ul") || parent.IsHTMLElement("ol")) &&
			parent != host && host.IsInclusiveAncestorOf(parent) {
			return ds.ceExitListItem(blk, parent) || changed
		}
		bi := blk.Index()
		at, clone, ok := ceSplit(p, parent)
		if !ok {
			return true
		}
		var first, second *dom.Node
		switch {
		case clone != nil:
			first, second = blk, clone
		case at <= bi:
			// caret at the start of the block: a new empty block before it
			nb := ds.ceNewBlock(blk)
			if parent.InsertBefore(nb, blk) != nil {
				return true
			}
			first, second = nb, blk
		default:
			nb := ds.ceNewBlock(blk)
			if parent.InsertBefore(nb, blk.NextSibling) != nil {
				return true
			}
			first, second = blk, nb
		}
		ds.ceEnsurePlaceholder(first)
		ds.ceEnsurePlaceholder(second)
		ds.collapse(ceFirstPos(second))
		return true
	})
}

// ceIsEmptyBlock reports whether blk has no visible content other than
// an optional single placeholder <br>.
func (ds *docState) ceIsEmptyBlock(blk *dom.Node) bool {
	first := ds.ceVisibleAfter(blk, cePos{blk, 0})
	if first == nil {
		return true
	}
	return first.IsHTMLElement("br") && first.Parent != nil &&
		ds.ceVisibleAfter(blk, cePos{first.Parent, first.Index() + 1}) == nil
}

// ceExitListItem handles Enter in an empty <li>: removes the empty item,
// splits the enclosing list if items follow it, inserts a new empty block
// outside the list and places the caret in it.
func (ds *docState) ceExitListItem(li, list *dom.Node) bool {
	listParent := list.Parent
	if listParent == nil {
		return false
	}
	nb := ds.doc.CreateElement("div")
	_ = nb.AppendChild(ds.doc.CreateElement("br"))
	prev, next := li.PrevSibling, li.NextSibling
	switch {
	case prev == nil && next == nil:
		if listParent.InsertBefore(nb, list) != nil {
			return false
		}
		list.Remove()
	case prev == nil:
		li.Remove()
		if listParent.InsertBefore(nb, list) != nil {
			return false
		}
	case next == nil:
		li.Remove()
		if listParent.InsertBefore(nb, list.NextSibling) != nil {
			return false
		}
	default:
		list2, err := list.CloneNode(false)
		if err != nil || list2 == nil {
			return false
		}
		list2.RemoveAttribute("id")
		for k, x := 0, next; x != nil && k < ceWalkLimit; k++ {
			nx := x.NextSibling
			if list2.AppendChild(x) != nil {
				return false
			}
			x = nx
		}
		li.Remove()
		after := list.NextSibling
		if listParent.InsertBefore(nb, after) != nil {
			return false
		}
		if listParent.InsertBefore(list2, after) != nil {
			return false
		}
	}
	ds.collapse(ceFirstPos(nb))
	return true
}

// ceSplitHostLine handles Enter in inline content directly inside the
// host: the rest of the line after the caret moves into a new <div>.
func (ds *docState) ceSplitHostLine(host *dom.Node, p cePos) bool {
	at, _, ok := ceSplit(p, host)
	if !ok {
		return false
	}
	div := ds.doc.CreateElement("div")
	run, br := ds.ceInlineRun(host.ChildAt(at))
	var ref *dom.Node
	switch {
	case br != nil:
		ref = br.NextSibling
	case len(run) > 0:
		ref = run[len(run)-1].NextSibling
	default:
		ref = host.ChildAt(at)
	}
	for _, x := range run {
		if div.AppendChild(x) != nil {
			return false
		}
	}
	if br != nil {
		br.Remove()
	}
	if ref != nil && ref.Parent != host {
		ref = nil
	}
	if host.InsertBefore(div, ref) != nil {
		return false
	}
	// an empty line before the split becomes an empty paragraph
	if l := ds.ceVisibleBefore(host, cePos{host, div.Index()}); l == nil || ds.ceBlockOf(host, l) != host && !l.IsHTMLElement("br") {
		pre := ds.doc.CreateElement("div")
		_ = pre.AppendChild(ds.doc.CreateElement("br"))
		_ = host.InsertBefore(pre, div)
	}
	ds.ceEnsurePlaceholder(div)
	ds.collapse(ceFirstPos(div))
	return true
}

// prevRuneLen16 returns the UTF-16 length of the code point before off in
// text node data (1 for an unpaired surrogate).
func ceRuneBefore(tn *dom.Node, off int) int {
	u := utf16.Encode([]rune(tn.Data))
	if off > len(u) {
		off = len(u)
	}
	if off <= 0 {
		return 0
	}
	if off >= 2 && utf16.IsSurrogate(rune(u[off-1])) && utf16.IsSurrogate(rune(u[off-2])) {
		return 2
	}
	return 1
}

// ceRuneAfter returns the UTF-16 length of the grapheme-ish unit after
// off: a code point and the combining marks following it.
func ceRuneAfter(tn *dom.Node, off int, marks bool) int {
	u := utf16.Encode([]rune(tn.Data))
	if off >= len(u) {
		return 0
	}
	n := 1
	if off+1 < len(u) && utf16.IsSurrogate(rune(u[off])) && utf16.IsSurrogate(rune(u[off+1])) {
		n = 2
	}
	if marks {
		for k := 0; off+n < len(u) && k < 32; k++ {
			r := rune(u[off+n])
			if utf16.IsSurrogate(r) || !unicode.Is(unicode.Mn, r) {
				break
			}
			n++
		}
	}
	return n
}

// ceWordRange returns the range a word deletion from p removes inside
// p's text node (start == end when p is not inside text).
func ceWordRange(p cePos, forward bool) (int, int) {
	if p.n.Type != dom.TextNode {
		return p.o, p.o
	}
	r := []rune(p.n.Data)
	i := utf16ToRune(r, p.o)
	if forward {
		return p.o, runeToUTF16(r, wordRight(r, i))
	}
	return runeToUTF16(r, wordLeft(r, i)), p.o
}

// ceDelete handles Backspace/Delete (word: Ctrl) and cut.
func (ds *docState) ceDelete(host *dom.Node, forward, word bool, inputType string) {
	ds.ceEdit(host, inputType, "", false, func() bool {
		if r := ds.doc.Selection().Range(); r != nil && !r.Collapsed() {
			changed, _ := ds.ceDeleteSelection(host)
			return changed
		}
		if inputType == "deleteByCut" {
			return false
		}
		p, ok := ds.caretPos()
		if !ok {
			return false
		}
		if word {
			if a, b := ceWordRange(p, forward); a != b {
				if err := p.n.DeleteData(a, b-a); err != nil {
					return false
				}
				ds.collapse(cePos{p.n, a})
				ds.ceFixEmpty(host)
				return true
			}
		}
		blk := ds.ceBlockOf(host, p.n)
		if p.n.Type == dom.TextNode {
			if !forward && p.o > 0 {
				k := ceRuneBefore(p.n, p.o)
				if err := p.n.DeleteData(p.o-k, k); err != nil {
					return false
				}
				ds.collapse(cePos{p.n, p.o - k})
				ds.ceFixEmpty(host)
				return true
			}
			if forward && p.o < p.n.Length() {
				k := ceRuneAfter(p.n, p.o, true)
				if err := p.n.DeleteData(p.o, k); err != nil {
					return false
				}
				ds.collapse(p)
				ds.ceFixEmpty(host)
				return true
			}
		}
		var l *dom.Node
		if forward {
			l = ds.ceVisibleAfter(host, p)
		} else {
			l = ds.ceVisibleBefore(host, p)
		}
		if l == nil {
			return false
		}
		lb := ds.ceBlockOf(host, l)
		if lb != blk {
			var jp cePos
			if forward {
				jp, ok = ds.ceMergeBlocks(host, blk, lb)
			} else {
				jp, ok = ds.ceMergeBlocks(host, lb, blk)
			}
			if !ok {
				return false
			}
			ds.collapse(jp)
			ds.ceFixEmpty(host)
			return true
		}
		if l.Type == dom.TextNode {
			if forward {
				k := ceRuneAfter(l, 0, true)
				if err := l.DeleteData(0, k); err != nil {
					return false
				}
				ds.collapse(cePos{l, 0})
			} else {
				n := l.Length()
				k := ceRuneBefore(l, n)
				if err := l.DeleteData(n-k, k); err != nil {
					return false
				}
				ds.collapse(cePos{l, n - k})
			}
		} else {
			parent := l.Parent
			if parent == nil {
				return false
			}
			i := l.Index()
			l.Remove()
			ds.collapse(cePos{parent, i})
		}
		ds.ceFixEmpty(host)
		return true
	})
}

// ceDeleteTo deletes from the caret to the edge of its line (para: of
// its block), or the selection if there is one; at the edge, the line
// break before (after) it goes, as one character deletion would.
func (ds *docState) ceDeleteTo(host *dom.Node, forward, para bool, inputType string) {
	if r := ds.doc.Selection().Range(); r == nil || !r.Collapsed() {
		ds.ceDelete(host, forward, false, inputType)
		return
	}
	p, ok := ds.caretPos()
	if !ok {
		return
	}
	var np cePos
	switch {
	case para && forward:
		np = ceLastPos(ds.ceBlockOf(host, p.n))
	case para:
		np = ceFirstPos(ds.ceBlockOf(host, p.n))
	default:
		np = ds.ceLineEdge(host, p, forward)
	}
	if np.n == nil || np == p || !ceOwns(host, np.n) {
		ds.ceDelete(host, forward, false, inputType)
		return
	}
	ds.ceEdit(host, inputType, "", false, func() bool {
		// the beforeinput listeners ran: the caret must not have moved
		if q, ok := ds.caretPos(); !ok || q != p || !np.n.IsConnected() || !ceOwns(host, np.n) {
			return false
		}
		if err := ds.doc.Selection().SetBaseAndExtent(p.n, p.o, np.n, np.o); err != nil {
			return false
		}
		changed, _ := ds.ceDeleteSelection(host)
		return changed
	})
}

// ceMove carries out caret movement op (shift: extends the selection).
func (ds *docState) ceMove(host *dom.Node, op editOp, shift bool) {
	sel := ds.doc.Selection()
	p, ok := ds.caretPos()
	if !ok {
		return
	}
	an, ao := sel.Anchor()
	var np cePos
	switch op {
	case opCharLeft, opCharRight:
		fwd := op == opCharRight
		if r := sel.Range(); !shift && r != nil && !r.Collapsed() {
			if fwd {
				np = cePos{r.EndContainer(), r.EndOffset()}
			} else {
				np = cePos{r.StartContainer(), r.StartOffset()}
			}
		} else {
			np = ds.ceStep(host, p, fwd)
		}
	case opWordLeft, opWordRight:
		np = ds.ceWordStep(host, p, op == opWordRight)
	case opLineUp, opLineDown:
		np = ds.ceLineMove(host, p, op == opLineDown)
	case opLineStart, opLineEnd:
		np = ds.ceLineEdge(host, p, op == opLineEnd)
	case opParaStart:
		np = ceFirstPos(ds.ceBlockOf(host, p.n))
	case opParaEnd:
		np = ceLastPos(ds.ceBlockOf(host, p.n))
	case opDocStart:
		np = ceFirstPos(host)
	case opDocEnd:
		np = ceLastPos(host)
	default:
		return
	}
	if np.n == nil || !ceOwns(host, np.n) {
		return
	}
	if shift && an != nil {
		_ = sel.SetBaseAndExtent(an, ao, np.n, np.o)
	} else {
		ds.collapse(np)
	}
	ds.undoSeal()
	ds.in.blinkStart = time.Now()
	ds.p.dirty = true
	ds.scrollCaretIntoView(host)
}

// ceStep returns the caret position one character before or after p.
func (ds *docState) ceStep(host *dom.Node, p cePos, fwd bool) cePos {
	if p.n.Type == dom.TextNode {
		if !fwd && p.o > 0 {
			return cePos{p.n, p.o - ceRuneBefore(p.n, p.o)}
		}
		if fwd && p.o < p.n.Length() {
			return cePos{p.n, p.o + ceRuneAfter(p.n, p.o, true)}
		}
	}
	blk := ds.ceBlockOf(host, p.n)
	var l *dom.Node
	if fwd {
		l = ds.ceVisibleAfter(host, p)
	} else {
		l = ds.ceVisibleBefore(host, p)
	}
	if l == nil || l.Parent == nil {
		return p
	}
	same := ds.ceBlockOf(host, l) == blk
	switch {
	case l.Type == dom.TextNode && fwd && same:
		return cePos{l, ceRuneAfter(l, 0, true)}
	case l.Type == dom.TextNode && fwd:
		return cePos{l, 0}
	case l.Type == dom.TextNode && same:
		n := l.Length()
		return cePos{l, n - ceRuneBefore(l, n)}
	case l.Type == dom.TextNode:
		return cePos{l, l.Length()}
	case fwd && same:
		return cePos{l.Parent, l.Index() + 1}
	case fwd:
		return cePos{l.Parent, l.Index()}
	case same || l.IsHTMLElement("br"):
		return cePos{l.Parent, l.Index()}
	default:
		return cePos{l.Parent, l.Index() + 1}
	}
}

// ceWordStep moves by a word inside a text node, else by a character.
func (ds *docState) ceWordStep(host *dom.Node, p cePos, fwd bool) cePos {
	if a, b := ceWordRange(p, fwd); a != b {
		if fwd {
			return cePos{p.n, b}
		}
		return cePos{p.n, a}
	}
	return ds.ceStep(host, p, fwd)
}

// ceLineMove moves the caret to the line above or below through layout.
func (ds *docState) ceLineMove(host *dom.Node, p cePos, down bool) cePos {
	t := ds.layoutTree()
	if t == nil {
		return p
	}
	cr := t.CaretRect(p.n, p.o)
	if cr.Empty() && cr.H() <= 0 {
		return p
	}
	h := math.Max(cr.H(), 4)
	y := cr.Min.Y - h/2
	if down {
		y = cr.Max.Y + h/2
	}
	if tn, off, ok := t.TextPositionAt(cr.Min.X, y); ok && tn != nil && ceOwns(host, tn) {
		if np := (cePos{tn, off}); np != p {
			ncr := t.CaretRect(tn, off)
			if down && ncr.Min.Y > cr.Min.Y+0.5 || !down && ncr.Min.Y < cr.Min.Y-0.5 {
				return np
			}
		}
	}
	if down {
		return ceLastPos(host)
	}
	return ceFirstPos(host)
}

// ceLineEdge returns the start or end of the caret's line through layout
// (the block's edge when layout cannot tell).
func (ds *docState) ceLineEdge(host *dom.Node, p cePos, end bool) cePos {
	blk := ds.ceBlockOf(host, p.n)
	if t := ds.layoutTree(); t != nil {
		cr := t.CaretRect(p.n, p.o)
		if bb, ok := t.BorderBox(blk); ok && cr.H() > 0 {
			x := bb.Min.X + 0.5
			if end {
				x = bb.Max.X - 0.5
			}
			y := (cr.Min.Y + cr.Max.Y) / 2
			if tn, off, ok := t.TextPositionAt(x, y); ok && tn != nil && ceOwns(host, tn) && blk.IsInclusiveAncestorOf(tn) {
				return cePos{tn, off}
			}
		}
	}
	if end {
		return ceLastPos(blk)
	}
	return ceFirstPos(blk)
}

// ceMouseDownCaret places the caret for a press inside editing host h
// when no text position inside it was found under the pointer.
func (ds *docState) ceMouseDownCaret(h *dom.Node) {
	p := ceLastPos(h)
	if t := ds.layoutTree(); t != nil {
		if bb, ok := t.BorderBox(h); ok && ds.in.my+ds.scrollY < bb.Min.Y+bb.H()/2 && !ds.ceHasVisible(h) {
			p = ceFirstPos(h)
		}
	}
	ds.collapse(p)
	ds.in.blinkStart = time.Now()
	ds.p.dirty = true
}

// paintEditableCaret paints the caret of the focused editing host
// (collapsed selection inside it).
func (ds *docState) paintEditableCaret(c *gfx.Canvas) {
	in := &ds.in
	h := in.ceHost
	if h == nil || ds.doc.Focused() != h || !h.IsConnected() || !in.winFocused || in.blinkPhase() != 0 {
		return
	}
	sel := ds.doc.Selection()
	r := sel.Range()
	if r == nil || !r.Collapsed() || editingHost(r.StartContainer()) != h {
		return
	}
	t := ds.layoutTree()
	if t == nil {
		return
	}
	cr := t.CaretRect(r.StartContainer(), r.StartOffset())
	if cr.H() <= 0 {
		return
	}
	cr.Max.X = cr.Min.X + math.Max(1, 1/ds.p.dpr)
	el := r.StartContainer()
	if el.Type != dom.ElementNode {
		el = el.Parent
	}
	col := gfx.SolidRGBA(0, 0, 0, 255)
	if el != nil {
		if cs := ds.res.Style(el); cs != nil {
			cc := cs.Color
			if !cs.CaretColor.Auto {
				cc = cs.CaretColor.Color
			}
			col = gfx.SolidRGBA(cc.R, cc.G, cc.B, 255)
		}
	}
	c.FillRect(cr, col)
}
