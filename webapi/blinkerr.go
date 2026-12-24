package webapi

// Blink's wording for the DOMExceptions of the dom and style packages.
//
// Those packages report errors in their own short words ("offset out of
// range"); scripts see Blink's ("There is no child at offset 5."), with
// the arguments of the failing call spelled out. blinkDOMMessage rewords
// an exception when a binding call throws it (Call.inContext), taking the
// details from the call's receiver and arguments. Texts are Chromium
// 156's; testdata/blinkerrors has the probe they were measured with.

import (
	"strconv"
	"strings"
	"unicode/utf8"

	"browser/dom"
)

// blinkNodeName is the node name Blink prints in messages (nodeName).
func blinkNodeName(n *dom.Node) string {
	if n == nil {
		return "null"
	}
	return n.NodeName()
}

// firstNodeArg returns the first argument that is a node (nil if none).
func (c *Call) firstNodeArg() *dom.Node {
	for _, a := range c.Args {
		if n := c.W.nodeOf(a); n != nil {
			return n
		}
	}
	return nil
}

// argText returns argument i as the string a message quotes: strings as
// they are, other primitives as String() would print them, "" for
// objects and missing arguments (no script runs here).
func (c *Call) argText(i int) string {
	if i >= len(c.Args) {
		return ""
	}
	v := c.Args[i]
	switch {
	case v.IsString():
		return v.StringValue()
	case v.IsNull():
		return "null"
	case v.IsUndefined():
		return "undefined"
	case v.IsNumber(), v.IsBool():
		if s, err := c.RT.ToString(v); err == nil {
			return s
		}
	}
	return ""
}

// nullableArgText is argText for a DOMString? argument (null and
// undefined are the empty string).
func (c *Call) nullableArgText(i int) string {
	if i >= len(c.Args) || c.Args[i].IsNullish() {
		return ""
	}
	return c.argText(i)
}

// hierarchyParent returns the node the call inserts into, for messages:
// the receiver, or its parent for the ChildNode operations.
func (c *Call) hierarchyParent() *dom.Node {
	n := c.W.nodeOf(c.This)
	if n == nil {
		return nil
	}
	_, op, _ := strings.Cut(c.Name, ".")
	switch op {
	case "before", "after", "replaceWith", "outerHTML":
		return n.Parent
	}
	return n
}

// offsetArgs finds the (node, offset) argument pair of the call whose
// offset is past the node's length.
func (c *Call) offsetArgs() (n *dom.Node, off float64, ok bool) {
	for i := 0; i+1 < len(c.Args); i++ {
		n := c.W.nodeOf(c.Args[i])
		if n == nil || !c.Args[i+1].IsNumber() {
			continue
		}
		off := float64(toUint32(c.Args[i+1].Float()))
		if off > float64(n.Length()) {
			return n, off, true
		}
	}
	return nil, 0, false
}

func fmtNum(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

// invalidNameChar returns the first character that makes s an invalid
// element local name or prefix part (DOM "valid element local name"), as
// Blink reports it.
func invalidNameChar(s string) (rune, bool) {
	first := true
	alpha := false
	for _, r := range s {
		if first {
			first = false
			alpha = r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
			if !alpha && r != ':' && r != '_' && r < 0x80 {
				return r, true
			}
			continue
		}
		switch r {
		case '\t', '\n', '\f', '\r', ' ', 0, '/', '>':
			return r, true
		}
		if !alpha && !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '.' || r == ':' || r == '_' || r >= 0x80) {
			return r, true
		}
	}
	return utf8.RuneError, false
}

// qualifiedNameMessage is Blink's InvalidCharacterError text for a bad
// qualified name.
func qualifiedNameMessage(qn string) string {
	if qn == "" {
		return "The qualified name provided is empty."
	}
	prefix, local, has := strings.Cut(qn, ":")
	if !has {
		local = qn
		prefix = ""
	}
	for _, part := range []string{local, prefix} {
		if r, bad := invalidNameChar(part); bad {
			return "The qualified name provided ('" + qn + "') contains the invalid character '" + string(r) + "'."
		}
	}
	return "The qualified name provided ('" + qn + "') contains an invalid character."
}

const blinkPositions = "is not one of 'beforeBegin', 'afterBegin', 'beforeEnd', or 'afterEnd'."

// blinkDOMMessage returns Blink's message for a DOMException thrown by
// the call ("" keeps the message).
func (c *Call) blinkDOMMessage(e *dom.DOMException) string {
	iface, op, _ := strings.Cut(c.Name, ".")
	msg := e.Message
	switch msg {
	// ---- tree mutation (dom/mutate.go) ----
	case "the new child is an ancestor of the parent":
		return "The new child element contains the parent."
	case "parent cannot have children":
		return "This node type does not support this method."
	case "node cannot be a child of this parent", "node cannot be inserted", "document cannot have text children", "cannot insert here":
		child, parent := c.firstNodeArg(), c.hierarchyParent()
		childName := "#text" // a string argument becomes a Text node
		if child != nil {
			childName = blinkNodeName(child)
		}
		if iface == "Range" {
			if h, ok := c.Host().(*dom.Range); ok && h != nil {
				parent = h.StartContainer()
			}
		}
		if parent == nil {
			return "The operation would yield an incorrect node tree."
		}
		return "Nodes of type '" + childName + "' may not be inserted inside nodes of type '" + blinkNodeName(parent) + "'."
	case "document can have only one element child":
		return "Only one element on document allowed."
	case "document can have only one doctype":
		return "Only one doctype on document allowed."
	case "misplaced doctype":
		if n := c.firstNodeArg(); n != nil && n.Type != dom.DocumentTypeNode {
			return "Can't insert an element before the doctype."
		}
		return "Can't insert a doctype after the root element."
	case "the reference child is not a child of this node", "the reference child is no longer a child of this node":
		return "The node before which the new node is to be inserted is not a child of this node."
	case "the node to be removed is not a child of this node":
		return "The node to be removed is not a child of this node."
	case "the node to be replaced is not a child of this node":
		return "The node to be replaced is not a child of this node."
	case "shadow roots cannot be cloned":
		return "ShadowRoot nodes are not clonable."
	case "invalid position":
		return "The value provided ('" + c.argText(0) + "') " + blinkPositions
	case "no parent element":
		return "The element has no parent."
	case "cannot replace the document element":
		return "This element's parent is a Document, which may not be modified."

	// ---- names (dom/attr.go, dom/document.go) ----
	case "invalid element name":
		switch op {
		case "createElement":
			return "The tag name provided ('" + c.argText(0) + "') is not a valid name."
		case "createElementNS", "createDocument", "createAttributeNS", "setAttributeNS":
			return qualifiedNameMessage(c.nullableArgText(1))
		}
	case "invalid namespace prefix":
		return qualifiedNameMessage(c.nullableArgText(1))
	case "invalid attribute name":
		switch op {
		case "setAttribute", "toggleAttribute":
			return "'" + c.argText(0) + "' is not a valid attribute name."
		case "createAttribute":
			return "The localName provided ('" + c.argText(0) + "') contains an invalid character."
		case "setAttributeNS", "createAttributeNS":
			return qualifiedNameMessage(c.nullableArgText(1))
		}
	case "prefix without namespace", "xml prefix requires the XML namespace", "xmlns requires the XMLNS namespace":
		if op == "setAttributeNS" || op == "createAttributeNS" {
			return "'" + c.nullableArgText(0) + "' is an invalid namespace for attributes."
		}
		return "The namespace URI provided ('" + c.nullableArgText(0) + "') is not valid for the qualified name provided ('" + c.nullableArgText(1) + "')."
	case "invalid processing instruction target":
		return "The target provided ('" + c.argText(0) + "') is not a valid name."
	case "data contains ?>":
		return "The data provided ('" + c.argText(1) + "') contains '?>'."
	case "CDATA sections are not supported in HTML documents":
		return "This operation is not supported for HTML documents."
	case "data contains ]]>":
		return "String cannot contain ']]>' since that is the end delimiter of a CData section."
	case "invalid doctype name":
		return "The provided doctype name ('" + c.argText(0) + "') contains an invalid character."
	case "invalid dataset name":
		return "'" + c.argText(0) + "' is not a valid property name."

	// ---- adoption, body, shadow trees (dom/document.go, dom/shadow.go) ----
	case "cannot adopt a document":
		return "The node provided is of type '#document', which may not be adopted."
	case "cannot adopt a shadow root":
		return "The node provided is a shadow root, which may not be adopted."
	case "cannot import a document or shadow root":
		if n := c.firstNodeArg(); n != nil && n.Type == dom.DocumentNode {
			return "The node provided is a document, which may not be imported."
		}
		return "The node provided is a shadow root, which may not be imported."
	case "body must be a body or frameset element":
		return "The new body element is of type '" + blinkNodeName(c.firstNodeArg()) + "'. It must be either a 'BODY' or 'FRAMESET' element."
	case "this element does not support attachShadow":
		return "This element does not support attachShadow"
	case "cannot set the value of a file input":
		return "This input element accepts a filename, which may only be programmatically set to the empty string."
	case "filter is already running":
		return "Filter function can't be recursive"

	// ---- character data, ranges, selection ----
	case "offset out of range":
		switch iface {
		case "CharacterData", "Text", "Comment", "CDATASection", "ProcessingInstruction":
			n := c.W.nodeOf(c.This)
			if n == nil || len(c.Args) == 0 || !c.Args[0].IsNumber() {
				break
			}
			off := fmtNum(float64(toUint32(c.Args[0].Float())))
			if op == "splitText" {
				return "The offset " + off + " is larger than the Text node's length."
			}
			return "The offset " + off + " is greater than the node's length (" + strconv.Itoa(n.Length()) + ")."
		default:
			if n, off, ok := c.offsetArgs(); ok {
				if n.IsCharacterData() {
					return "The offset " + fmtNum(off) + " is larger than the node's length (" + strconv.Itoa(n.Length()) + ")."
				}
				return "There is no child at offset " + fmtNum(off) + "."
			}
		}
	case "boundary point cannot be a doctype", "cannot select a doctype", "invalid node", "invalid new parent":
		if n := c.firstNodeArg(); n != nil {
			return "The node provided is of type '" + blinkNodeName(n) + "'."
		}
	case "node has no parent":
		return "the given Node has no parent."
	case "ranges are in different trees":
		return "The source range is in a different document than this range."
	case "node is in a different tree":
		return "The node provided and the Range are not in the same tree."
	case "range partially contains a non-Text node":
		return "The Range has partially selected a non-Text node."
	case "range contains a doctype":
		return "The Range contains a doctype node."
	case "there is no selection to extend":
		return "This Selection object doesn't have any Ranges."
	case "the range is not in the selection":
		return "Range not found."

	// ---- tokens (dom/attr.go) ----
	case "empty token":
		return "The token provided must not be empty."
	case "token contains whitespace":
		for i := range c.Args {
			if t := c.argText(i); strings.ContainsAny(t, " \t\n\f\r") {
				return "The token provided ('" + t + "') contains HTML space characters, which are not valid in tokens."
			}
		}
	}
	switch {
	case strings.HasPrefix(msg, "invalid position "):
		return "The value provided ('" + strings.TrimPrefix(msg, "invalid position ") + "') " + blinkPositions
	case e.Name == "SyntaxError" && strings.HasSuffix(msg, "' is not a valid selector"):
		// style/query.go
		if msg == "'' is not a valid selector" {
			return "The provided selector is empty."
		}
		return msg + "."
	}
	return ""
}
