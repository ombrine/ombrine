package dom

import (
	"strings"
	"unicode/utf8"
)

// ---------------------------------------------------------------------------
// Name validation (DOM Standard "valid ... name" productions, 2025 relaxed rules)

// IsValidElementLocalName reports whether s is a valid element local name.
func IsValidElementLocalName(s string) bool {
	if s == "" {
		return false
	}
	c0 := s[0]
	if isASCIIAlpha(c0) {
		for i := 0; i < len(s); i++ {
			switch s[i] {
			case ' ', '\t', '\n', '\f', '\r', 0, '/', '>':
				return false
			}
		}
		return true
	}
	r0, sz := utf8.DecodeRuneInString(s)
	if !(r0 == ':' || r0 == '_' || r0 >= 0x80) {
		return false
	}
	for _, r := range s[sz:] {
		if !(isASCIIAlnumRune(r) || r == '-' || r == '.' || r == ':' || r == '_' || r >= 0x80) {
			return false
		}
	}
	return true
}

// IsValidAttributeLocalName reports whether s is a valid attribute local name.
func IsValidAttributeLocalName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\n', '\f', '\r', 0, '/', '=', '>':
			return false
		}
	}
	return true
}

// IsValidNamespacePrefix reports whether s is a valid namespace prefix.
func IsValidNamespacePrefix(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\n', '\f', '\r', 0, '/', '>':
			return false
		}
	}
	return true
}

// IsValidDoctypeName reports whether s is a valid doctype name.
func IsValidDoctypeName(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\n', '\f', '\r', 0, '>':
			return false
		}
	}
	return true
}

func isASCIIAlpha(c byte) bool { return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' }
func isASCIIAlnumRune(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9'
}

// isXMLName is a simplified XML Name check (used for PI targets).
func isXMLName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		start := r == ':' || r == '_' || isASCIIAlnumRune(r) && !('0' <= r && r <= '9') || r >= 0xC0 && r != 0xD7 && r != 0xF7
		if i == 0 {
			if !start {
				return false
			}
			continue
		}
		if !(start || r == '-' || r == '.' || '0' <= r && r <= '9' || r == 0xB7) {
			return false
		}
	}
	return true
}

// ValidateAndExtract implements "validate and extract" for createElementNS
// (element=true) and setAttributeNS / createAttributeNS (element=false).
func ValidateAndExtract(ns, qname string, element bool) (nsOut, prefix, local string, err error) {
	prefix, local = "", qname
	hasPrefix := false
	if i := strings.IndexByte(qname, ':'); i >= 0 {
		prefix, local = qname[:i], qname[i+1:]
		hasPrefix = true
		if !IsValidNamespacePrefix(prefix) {
			return "", "", "", newErr("InvalidCharacterError", "invalid namespace prefix")
		}
	}
	if element {
		if !IsValidElementLocalName(local) {
			return "", "", "", newErr("InvalidCharacterError", "invalid element name")
		}
	} else if !IsValidAttributeLocalName(local) {
		return "", "", "", newErr("InvalidCharacterError", "invalid attribute name")
	}
	if hasPrefix && ns == "" {
		return "", "", "", newErr("NamespaceError", "prefix without namespace")
	}
	if prefix == "xml" && ns != NamespaceXML {
		return "", "", "", newErr("NamespaceError", "xml prefix requires the XML namespace")
	}
	if (qname == "xmlns" || prefix == "xmlns") != (ns == NamespaceXMLNS) {
		return "", "", "", newErr("NamespaceError", "xmlns requires the XMLNS namespace")
	}
	return ns, prefix, local, nil
}

// ---------------------------------------------------------------------------
// Attribute access

// lowersAttrNames reports whether attribute-name lookups lowercase the name
// (HTML element in an HTML document).
func (n *Node) lowersAttrNames() bool {
	return n.Namespace == NamespaceHTML && n.OwnerDocument != nil && n.OwnerDocument.IsHTML
}

func (n *Node) attrIndexByQName(qname string) int {
	if n.lowersAttrNames() {
		qname = asciiLower(qname)
	}
	for i := range n.Attrs {
		a := &n.Attrs[i]
		if a.Prefix == "" {
			if a.Name == qname {
				return i
			}
		} else if len(qname) == len(a.Prefix)+1+len(a.Name) && a.QualifiedName() == qname {
			return i
		}
	}
	return -1
}

func (n *Node) attrIndexNS(ns, local string) int {
	for i := range n.Attrs {
		if n.Attrs[i].Name == local && n.Attrs[i].Namespace == ns {
			return i
		}
	}
	return -1
}

// getAttrNoNS returns the value of the no-namespace attribute local (exact match).
func (n *Node) getAttrNoNS(local string) (string, bool) {
	for i := range n.Attrs {
		if n.Attrs[i].Name == local && n.Attrs[i].Namespace == "" {
			return n.Attrs[i].Value, true
		}
	}
	return "", false
}

// GetAttrNoNS returns the value of the no-namespace attribute local.
// Internal HTML/SVG platform checks use this instead of GetAttribute so
// namespaced attributes with an empty prefix cannot spoof them.
func (n *Node) GetAttrNoNS(local string) (string, bool) { return n.getAttrNoNS(local) }

// HasAttrNoNS reports whether n has an attribute with no namespace and
// local name local.
func (n *Node) HasAttrNoNS(local string) bool {
	_, ok := n.getAttrNoNS(local)
	return ok
}

// GetAttribute implements Element.getAttribute (ok=false means null).
func (n *Node) GetAttribute(name string) (string, bool) {
	if i := n.attrIndexByQName(name); i >= 0 {
		return n.Attrs[i].Value, true
	}
	return "", false
}

// GetAttr returns the attribute value or "" (convenience).
func (n *Node) GetAttr(name string) string {
	v, _ := n.GetAttribute(name)
	return v
}

// GetAttributeNS implements Element.getAttributeNS.
func (n *Node) GetAttributeNS(ns, local string) (string, bool) {
	if i := n.attrIndexNS(ns, local); i >= 0 {
		return n.Attrs[i].Value, true
	}
	return "", false
}

// HasAttribute implements Element.hasAttribute.
func (n *Node) HasAttribute(name string) bool { return n.attrIndexByQName(name) >= 0 }

// HasAttr is an alias of HasAttribute (boolean attributes).
func (n *Node) HasAttr(name string) bool { return n.attrIndexByQName(name) >= 0 }

// HasAttributeNS implements Element.hasAttributeNS.
func (n *Node) HasAttributeNS(ns, local string) bool { return n.attrIndexNS(ns, local) >= 0 }

// HasAttributes implements Element.hasAttributes.
func (n *Node) HasAttributes() bool { return len(n.Attrs) > 0 }

// GetAttributeNames implements Element.getAttributeNames.
func (n *Node) GetAttributeNames() []string {
	out := make([]string, len(n.Attrs))
	for i, a := range n.Attrs {
		out[i] = a.QualifiedName()
	}
	return out
}

// SetAttribute implements Element.setAttribute without name validation
// (see SetAttributeChecked).
func (n *Node) SetAttribute(name, value string) {
	if n.Type != ElementNode {
		return
	}
	if n.lowersAttrNames() {
		name = asciiLower(name)
	}
	if i := n.attrIndexByQName(name); i >= 0 {
		n.changeAttr(i, value)
		return
	}
	n.appendAttr(Attr{Name: name, Value: value})
}

// SetAttributeChecked implements Element.setAttribute with
// InvalidCharacterError checking.
func (n *Node) SetAttributeChecked(name, value string) error {
	if !IsValidAttributeLocalName(name) {
		return newErr("InvalidCharacterError", "invalid attribute name")
	}
	n.SetAttribute(name, value)
	return nil
}

// SetAttributeNS implements Element.setAttributeNS.
func (n *Node) SetAttributeNS(ns, qname, value string) error {
	ns, prefix, local, err := ValidateAndExtract(ns, qname, false)
	if err != nil {
		return err
	}
	n.SetAttributeNSUnchecked(ns, prefix, local, value)
	return nil
}

// SetAttributeNSUnchecked sets the attribute (ns, local) without validation.
func (n *Node) SetAttributeNSUnchecked(ns, prefix, local, value string) {
	if i := n.attrIndexNS(ns, local); i >= 0 {
		n.changeAttr(i, value)
		return
	}
	n.appendAttr(Attr{Namespace: ns, Prefix: prefix, Name: local, Value: value})
}

// RemoveAttribute implements Element.removeAttribute.
func (n *Node) RemoveAttribute(name string) {
	if i := n.attrIndexByQName(name); i >= 0 {
		n.removeAttrAt(i)
	}
}

// RemoveAttributeNS implements Element.removeAttributeNS.
func (n *Node) RemoveAttributeNS(ns, local string) {
	if i := n.attrIndexNS(ns, local); i >= 0 {
		n.removeAttrAt(i)
	}
}

// ToggleAttribute implements Element.toggleAttribute (force may be nil).
func (n *Node) ToggleAttribute(name string, force *bool) (bool, error) {
	if !IsValidAttributeLocalName(name) {
		return false, newErr("InvalidCharacterError", "invalid attribute name")
	}
	if n.lowersAttrNames() {
		name = asciiLower(name)
	}
	i := n.attrIndexByQName(name)
	if i < 0 {
		if force == nil || *force {
			n.appendAttr(Attr{Name: name})
			return true, nil
		}
		return false, nil
	}
	if force == nil || !*force {
		n.removeAttrAt(i)
		return false, nil
	}
	return true, nil
}

// SetBoolAttr adds (value "") or removes a boolean attribute.
func (n *Node) SetBoolAttr(name string, on bool) {
	if on {
		if !n.HasAttribute(name) {
			n.SetAttribute(name, "")
		}
	} else {
		n.RemoveAttribute(name)
	}
}

// InitAttrs sets the attribute list of a freshly created element (no
// mutation records) and runs the element's reset algorithm. Used by the
// HTML parser ("create an element for a token").
func (n *Node) InitAttrs(attrs []Attr) {
	n.Attrs = attrs
	n.OwnerDocument.charge(0, attrsWeight(attrs)) // budget.go
	for _, a := range attrs {
		if a.Namespace == "" {
			n.attributeChanged(a.Name, "", a.Value, false)
			if a.Name == "is" && n.Namespace == NamespaceHTML && n.CEState() == CEUncustomized {
				n.SetIsValue(a.Value)
			}
		}
	}
}

// AppendAttrUnchecked appends an attribute without checking for duplicates
// (used by the parser when merging attributes onto <html>/<body>).
func (n *Node) AppendAttrUnchecked(a Attr) { n.appendAttr(a) }

// changeAttr, appendAttr and removeAttrAt follow the DOM "change",
// "append" and "remove an attribute" algorithms: the attribute list is
// updated first, then the attribute change steps run and the mutation
// record (carrying the old value) is delivered, so synchronous observers
// see the new value.
func (n *Node) changeAttr(i int, value string) {
	a := &n.Attrs[i]
	old := a.Value
	name, ns := a.Name, a.Namespace
	a.Value = value
	if len(value) > len(old) {
		n.OwnerDocument.charge(0, int64(len(value)-len(old))) // budget.go
	}
	n.OwnerDocument.bump()
	n.attributeChanged(name, ns, value, false)
	n.ceAttributeChanged(name, ns, old, true, value, true)
	n.OwnerDocument.queueAttr(n, name, ns, old, true)
}

func (n *Node) appendAttr(a Attr) {
	n.Attrs = append(n.Attrs, a)
	n.OwnerDocument.charge(0, BudgetAttrCost+int64(len(a.Name)+len(a.Value))) // budget.go
	n.OwnerDocument.bump()
	n.attributeChanged(a.Name, a.Namespace, a.Value, false)
	n.ceAttributeChanged(a.Name, a.Namespace, "", false, a.Value, true)
	n.OwnerDocument.queueAttr(n, a.Name, a.Namespace, "", false)
}

func (n *Node) removeAttrAt(i int) {
	a := n.Attrs[i]
	n.Attrs = append(n.Attrs[:i:i], n.Attrs[i+1:]...)
	n.OwnerDocument.bump()
	n.attributeChanged(a.Name, a.Namespace, "", true)
	n.ceAttributeChanged(a.Name, a.Namespace, a.Value, true, "", false)
	n.OwnerDocument.queueAttr(n, a.Name, a.Namespace, a.Value, true)
}

// ceAttributeChanged tells the custom element hooks about an attribute
// change of a custom element.
func (n *Node) ceAttributeChanged(local, ns, old string, hadOld bool, value string, hasNew bool) {
	if n.rare == nil || n.rare.ce == nil || n.rare.ce.state != CECustom {
		return
	}
	if h := ceHooks(n, n.OwnerDocument); h != nil {
		h.AttributeChanged(n, local, ns, old, hadOld, value, hasNew)
	}
}

// attributeChanged runs the "attribute change steps".
func (n *Node) attributeChanged(local, ns, value string, removed bool) {
	if ns != "" {
		return
	}
	switch local {
	case "class":
		if n.rare != nil {
			n.rare.classValid = false
		}
	case "slot":
		n.slotAttributeChanged(local)
	case "name":
		if n.LocalName == "slot" && n.Namespace == NamespaceHTML {
			n.slotAttributeChanged(local)
		}
	}
	if n.Namespace != NamespaceHTML {
		return
	}
	switch {
	case local == "checked" && n.LocalName == "input":
		f := n.formData()
		if !f.checkedDirty {
			f.checked = !removed
		}
	case local == "selected" && n.LocalName == "option":
		f := n.formData()
		if !f.selectedDirty {
			f.selected = !removed
			if sel := n.OwnerSelect(); sel != nil {
				if !removed && !sel.IsMultipleSelect() {
					for _, o := range sel.Options() {
						if o != n {
							o.formData().selected = false
						}
					}
				}
				sel.formData().needsSelectedness = true
			}
		}
	case (local == "multiple" || local == "size") && n.LocalName == "select":
		n.formData().needsSelectedness = true
	case local == "href" && n.LocalName == "base":
		if d := n.OwnerDocument; d != nil {
			d.baseGen++
		}
	case local == "inert":
		if d := n.OwnerDocument; d != nil && !removed {
			d.inertAttr = true // (toplayer.go)
		}
	case local == "open" && removed && n.LocalName == "dialog":
		n.SetModal(false) // no longer open: not modal (toplayer.go)
	}
}

// ---------------------------------------------------------------------------
// id / class / style helpers

// ID returns the id attribute.
func (n *Node) ID() string {
	if n.rare != nil {
		v, _ := n.attrNoNSAt("id", &n.rare.idAt)
		return v
	}
	v, _ := n.getAttrNoNS("id")
	return v
}

// attrNoNSAt is getAttrNoNS with a remembered position (*at: index+1, 0
// unknown): selector matching reads the class and id attributes of an
// element again and again, and a position check is cheaper than a scan of
// a long attribute list. (Attributes are unique by namespace and local
// name, so the attribute found at the position is the one a scan finds.)
func (n *Node) attrNoNSAt(local string, at *int32) (string, bool) {
	if i := int(*at) - 1; i >= 0 && i < len(n.Attrs) && n.Attrs[i].Name == local && n.Attrs[i].Namespace == "" {
		return n.Attrs[i].Value, true
	}
	for i := range n.Attrs {
		if n.Attrs[i].Name == local && n.Attrs[i].Namespace == "" {
			if i < 1<<30 {
				*at = int32(i + 1)
			}
			return n.Attrs[i].Value, true
		}
	}
	return "", false
}

// SetID sets the id attribute.
func (n *Node) SetID(id string) { n.SetAttribute("id", id) }

// ClassName returns the class attribute.
func (n *Node) ClassName() string {
	if n.rare != nil {
		v, _ := n.attrNoNSAt("class", &n.rare.classAt)
		return v
	}
	v, _ := n.getAttrNoNS("class")
	return v
}

// SetClassName sets the class attribute.
func (n *Node) SetClassName(s string) { n.SetAttribute("class", s) }

// ClassList returns the element's classes (cached; do not modify the slice).
func (n *Node) ClassList() []string {
	if n.Type != ElementNode {
		return nil
	}
	r := n.rare
	if r == nil {
		if _, ok := n.getAttrNoNS("class"); !ok {
			return nil
		}
		r = n.rareData()
	}
	src, ok := n.attrNoNSAt("class", &r.classAt)
	if !ok {
		return nil
	}
	if !r.classValid || r.classSrc != src {
		r.setClasses(src)
	}
	return r.classList
}

// classSetMin is the class count from which HasClass uses a map.
const classSetMin = 9

func (r *rareData) setClasses(src string) { r.setClassList(src, orderedSetParse(src)) }

// setClassList caches list, the ordered set of src (not retained by the
// caller), as the class list.
func (r *rareData) setClassList(src string, list []string) {
	r.classSrc = src
	r.classList = list
	r.classValid = true
	r.classBloom = 0
	for _, c := range r.classList {
		r.classBloom |= classBit(c)
	}
	r.classSet = nil
	if len(r.classList) >= classSetMin {
		r.classSet = make(map[string]struct{}, len(r.classList))
		for _, c := range r.classList {
			r.classSet[c] = struct{}{}
		}
	}
}

// classBit hashes a class name to one of 64 bits in O(1) (length, first
// and last byte: atomic-CSS class names that share a length rarely share
// both ends).
func classBit(s string) uint64 {
	if s == "" {
		return 1
	}
	h := uint(len(s))*31 + uint(s[0])*7 + uint(s[len(s)-1])
	return 1 << (h & 63)
}

// HasClass reports whether the element has class name (ASCII
// case-insensitively in quirks mode documents). The parsed class list is
// cached per element with a 64-bit filter and, for long lists, a set:
// selector matching calls this for every class selector it tests.
func (n *Node) HasClass(name string) bool {
	if n.Type != ElementNode {
		return false
	}
	r := n.rare
	if r == nil {
		if _, ok := n.getAttrNoNS("class"); !ok {
			return false
		}
		r = n.rareData()
	}
	src, ok := n.attrNoNSAt("class", &r.classAt)
	if !ok {
		return false
	}
	if !r.classValid || r.classSrc != src {
		r.setClasses(src)
	}
	if n.OwnerDocument != nil && n.OwnerDocument.Mode == Quirks {
		for _, c := range r.classList {
			if c == name || asciiLower(c) == asciiLower(name) {
				return true
			}
		}
		return false
	}
	if r.classBloom&classBit(name) == 0 {
		return false
	}
	if r.classSet != nil {
		_, ok := r.classSet[name]
		return ok
	}
	for _, c := range r.classList {
		if c == name {
			return true
		}
	}
	return false
}

// StyleAttr returns the style attribute string.
func (n *Node) StyleAttr() string {
	v, _ := n.getAttrNoNS("style")
	return v
}

// SetStyleAttr sets the style attribute string.
func (n *Node) SetStyleAttr(s string) { n.SetAttribute("style", s) }

func orderedSetParse(s string) []string {
	toks := SplitASCIIWhitespace(s)
	if len(toks) < 2 {
		return toks
	}
	out := toks[:0:0]
	if len(toks) > 16 {
		seen := make(map[string]struct{}, len(toks))
		for _, t := range toks {
			if _, ok := seen[t]; !ok {
				seen[t] = struct{}{}
				out = append(out, t)
			}
		}
		return out
	}
	for _, t := range toks {
		dup := false
		for _, o := range out {
			if o == t {
				dup = true
				break
			}
		}
		if !dup {
			out = append(out, t)
		}
	}
	return out
}

// ---------------------------------------------------------------------------
// DOMTokenList

// TokenList is a DOMTokenList view of a space-separated attribute
// (classList, relList, sandbox, ...).
type TokenList struct {
	El   *Node
	Attr string
}

// TokenList returns a DOMTokenList for attribute attr of the element.
func (n *Node) TokenList(attr string) TokenList { return TokenList{n, attr} }

// Items returns the ordered set of tokens.
func (t TokenList) Items() []string {
	if t.Attr == "class" {
		return t.El.ClassList()
	}
	v, _ := t.El.getAttrNoNS(t.Attr)
	return orderedSetParse(v)
}

// Len returns the number of tokens.
func (t TokenList) Len() int { return len(t.Items()) }

// Item returns the i-th token.
func (t TokenList) Item(i int) (string, bool) {
	it := t.Items()
	if i < 0 || i >= len(it) {
		return "", false
	}
	return it[i], true
}

// Contains reports whether token is present.
func (t TokenList) Contains(token string) bool {
	for _, x := range t.Items() {
		if x == token {
			return true
		}
	}
	return false
}

// Value returns the attribute value.
func (t TokenList) Value() string {
	v, _ := t.El.getAttrNoNS(t.Attr)
	return v
}

// SetValue sets the attribute value.
func (t TokenList) SetValue(v string) { t.El.SetAttribute(t.Attr, v) }

func validateToken(tok string) error {
	if tok == "" {
		return newErr("SyntaxError", "empty token")
	}
	for i := 0; i < len(tok); i++ {
		if isASCIIWhitespace(tok[i]) {
			return newErr("InvalidCharacterError", "token contains whitespace")
		}
	}
	return nil
}

func (t TokenList) update(set []string) {
	_, has := t.El.getAttrNoNS(t.Attr)
	if !has && len(set) == 0 {
		return
	}
	v := strings.Join(set, " ")
	t.El.SetAttribute(t.Attr, v)
	if t.Attr == "class" && t.El.Type == ElementNode {
		// set is already the ordered set of v: prime the class cache
		// instead of re-parsing v at the next lookup
		if cur, ok := t.El.getAttrNoNS("class"); ok && cur == v {
			r := t.El.rareData()
			if !r.classValid || r.classSrc != cur {
				r.setClassList(cur, set)
			}
		}
	}
}

// Add implements DOMTokenList.add.
func (t TokenList) Add(tokens ...string) error {
	for _, tok := range tokens {
		if err := validateToken(tok); err != nil {
			return err
		}
	}
	set := append([]string(nil), t.Items()...)
	for _, tok := range tokens {
		found := false
		for _, x := range set {
			if x == tok {
				found = true
				break
			}
		}
		if !found {
			set = append(set, tok)
		}
	}
	t.update(set)
	return nil
}

// Remove implements DOMTokenList.remove.
func (t TokenList) Remove(tokens ...string) error {
	for _, tok := range tokens {
		if err := validateToken(tok); err != nil {
			return err
		}
	}
	var set []string
	for _, x := range t.Items() {
		keep := true
		for _, tok := range tokens {
			if x == tok {
				keep = false
				break
			}
		}
		if keep {
			set = append(set, x)
		}
	}
	t.update(set)
	return nil
}

// Toggle implements DOMTokenList.toggle (force may be nil).
func (t TokenList) Toggle(token string, force *bool) (bool, error) {
	if err := validateToken(token); err != nil {
		return false, err
	}
	if t.Contains(token) {
		if force == nil || !*force {
			return false, t.Remove(token)
		}
		return true, nil
	}
	if force == nil || *force {
		return true, t.Add(token)
	}
	return false, nil
}

// Replace implements DOMTokenList.replace.
func (t TokenList) Replace(token, newToken string) (bool, error) {
	if err := validateToken(token); err != nil {
		return false, err
	}
	if err := validateToken(newToken); err != nil {
		return false, err
	}
	items := t.Items()
	idx := -1
	for i, x := range items {
		if x == token {
			idx = i
			break
		}
	}
	if idx < 0 {
		return false, nil
	}
	var set []string
	placed := false
	for i, x := range items {
		switch {
		case i == idx:
			if !placed {
				set = append(set, newToken)
				placed = true
			}
		case x == newToken:
			if !placed && i < idx {
				set = append(set, newToken)
				placed = true
			}
		default:
			set = append(set, x)
		}
	}
	t.update(set)
	return true, nil
}

// ---------------------------------------------------------------------------
// dataset

// DatasetGet returns the value of data-* attribute for the camelCase name.
func (n *Node) DatasetGet(name string) (string, bool) {
	attr, ok := datasetAttrName(name)
	if !ok {
		return "", false
	}
	return n.getAttrNoNS(attr)
}

// DatasetSet implements the DOMStringMap setter.
func (n *Node) DatasetSet(name, value string) error {
	for i := 0; i+1 < len(name); i++ {
		if name[i] == '-' && 'a' <= name[i+1] && name[i+1] <= 'z' {
			return newErr("SyntaxError", "invalid dataset name")
		}
	}
	attr, _ := datasetAttrName(name)
	if !IsValidAttributeLocalName(attr) {
		return newErr("InvalidCharacterError", "invalid attribute name")
	}
	n.SetAttribute(attr, value)
	return nil
}

// DatasetDelete implements the DOMStringMap deleter.
func (n *Node) DatasetDelete(name string) {
	if attr, ok := datasetAttrName(name); ok {
		n.RemoveAttribute(attr)
	}
}

// DatasetNames returns the camelCase names of the element's data-* attributes.
func (n *Node) DatasetNames() []string {
	var out []string
	for _, a := range n.Attrs {
		if a.Namespace != "" || !strings.HasPrefix(a.Name, "data-") {
			continue
		}
		rest := a.Name[5:]
		upperOK := true
		for i := 0; i < len(rest); i++ {
			if 'A' <= rest[i] && rest[i] <= 'Z' {
				upperOK = false
			}
		}
		if !upperOK {
			continue
		}
		var sb strings.Builder
		for i := 0; i < len(rest); i++ {
			if rest[i] == '-' && i+1 < len(rest) && 'a' <= rest[i+1] && rest[i+1] <= 'z' {
				sb.WriteByte(rest[i+1] - 32)
				i++
				continue
			}
			sb.WriteByte(rest[i])
		}
		out = append(out, sb.String())
	}
	return out
}

func datasetAttrName(name string) (string, bool) {
	var sb strings.Builder
	sb.WriteString("data-")
	for i := 0; i < len(name); i++ {
		c := name[i]
		if 'A' <= c && c <= 'Z' {
			sb.WriteByte('-')
			sb.WriteByte(c + 32)
		} else {
			sb.WriteByte(c)
		}
	}
	return sb.String(), true
}
