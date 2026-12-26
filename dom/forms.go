package dom

import (
	"math"
	"strconv"
	"strings"
)

// formState holds the dynamic state of form controls (HTML "dirty value
// flag", checkedness, selectedness, ...).
type formState struct {
	value         string
	valueDirty    bool
	checked       bool
	checkedDirty  bool
	selected      bool
	selectedDirty bool
	indeterminate bool
	// needsSelectedness (select elements): the list of options changed or
	// the select was reset, so the selectedness setting algorithm must run
	// before selectedness is observed.
	needsSelectedness bool
}

func (n *Node) formData() *formState {
	r := n.rareData()
	if r.form == nil {
		r.form = &formState{
			checked:  n.LocalName == "input" && n.HasAttribute("checked"),
			selected: n.LocalName == "option" && n.HasAttribute("selected"),

			needsSelectedness: n.LocalName == "select",
		}
	}
	return r.form
}

var inputTypes = map[string]bool{
	"hidden": true, "text": true, "search": true, "tel": true, "url": true, "email": true,
	"password": true, "date": true, "month": true, "week": true, "time": true,
	"datetime-local": true, "number": true, "range": true, "color": true, "checkbox": true,
	"radio": true, "file": true, "submit": true, "image": true, "reset": true, "button": true,
}

// InputType returns the state of an <input>'s type attribute (lowercase,
// "text" for missing/invalid values).
func (n *Node) InputType() string {
	t := asciiLower(n.GetAttr("type"))
	if inputTypes[t] {
		return t
	}
	return "text"
}

// IsFormControl reports whether n is a button, input, select, textarea,
// fieldset, output, option or optgroup element.
func (n *Node) IsFormControl() bool {
	if !n.IsHTML() {
		return false
	}
	switch n.LocalName {
	case "button", "input", "select", "textarea", "fieldset", "output", "option", "optgroup":
		return true
	}
	return false
}

func inputValueMode(t string) string {
	switch t {
	case "hidden", "submit", "image", "reset", "button":
		return "default"
	case "checkbox", "radio":
		return "default/on"
	case "file":
		return "filename"
	}
	return "value"
}

func stripNewlines(s string) string {
	if !strings.ContainsAny(s, "\r\n") {
		return s
	}
	return strings.NewReplacer("\r", "", "\n", "").Replace(s)
}

// SanitizeValue applies the value sanitization algorithm of input type t
// to v (range inputs use n's min/max/step).
func (n *Node) SanitizeValue(t, v string) string { return n.sanitizeInputValue(t, v) }

// sanitizeInputValue implements the value sanitization algorithms (subset).
func (n *Node) sanitizeInputValue(t, v string) string {
	switch t {
	case "text", "search", "tel", "password":
		return stripNewlines(v)
	case "url", "email":
		return TrimASCIIWhitespace(stripNewlines(v))
	case "number":
		v = TrimASCIIWhitespace(v)
		if _, err := strconv.ParseFloat(v, 64); err != nil || v == "" ||
			strings.ContainsAny(v, "xXpP_") || strings.HasPrefix(v, "+") ||
			strings.EqualFold(v, "inf") || strings.EqualFold(v, "infinity") || strings.EqualFold(v, "nan") ||
			strings.EqualFold(v, "+inf") || strings.EqualFold(v, "-inf") {
			return ""
		}
		return v
	case "range":
		return n.sanitizeRange(v)
	case "color":
		if len(v) == 7 && v[0] == '#' {
			for i := 1; i < 7; i++ {
				c := v[i]
				if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
					return "#000000"
				}
			}
			return asciiLower(v)
		}
		return "#000000"
	}
	return v
}

// parseHTMLFloat implements the rules for parsing floating-point number
// values (leading whitespace skipped, trailing garbage ignored).
func parseHTMLFloat(s string) (float64, bool) {
	s = strings.TrimLeft(s, " \t\n\f\r")
	i := 0
	if i < len(s) && (s[i] == '-' || s[i] == '+') {
		i++
	}
	start := i
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	digits := i > start
	if i < len(s) && s[i] == '.' && i+1 < len(s) && s[i+1] >= '0' && s[i+1] <= '9' {
		i++
		for i < len(s) && s[i] >= '0' && s[i] <= '9' {
			i++
		}
		digits = true
	}
	if !digits {
		return 0, false
	}
	if i < len(s) && (s[i] == 'e' || s[i] == 'E') {
		j := i + 1
		if j < len(s) && (s[j] == '-' || s[j] == '+') {
			j++
		}
		k := j
		for k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
		}
		if k > j {
			i = k
		}
	}
	f, err := strconv.ParseFloat(s[:i], 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}

// validFloat reports whether s is a valid floating-point number (HTML).
func validFloat(s string) (float64, bool) {
	if s == "" || s[0] == '+' || strings.ContainsAny(s, " \t\n\f\rxXpP_") || strings.HasSuffix(s, ".") ||
		strings.HasPrefix(s, ".") || strings.HasPrefix(s, "-.") {
		return 0, false
	}
	for _, c := range s {
		if !(c >= '0' && c <= '9' || c == '-' || c == '.' || c == 'e' || c == 'E' || c == '+') {
			return 0, false
		}
	}
	f, err := strconv.ParseFloat(s, 64)
	if err != nil || math.IsInf(f, 0) || math.IsNaN(f) {
		return 0, false
	}
	return f, true
}

// sanitizeRange implements the range state's value sanitization: the
// value is a valid floating-point number (default: the midpoint), clamped
// to [min, max] (max < min → min) and rounded to the nearest allowed step
// (ties toward +infinity).
func (n *Node) sanitizeRange(v string) string {
	lo, hi := 0.0, 100.0
	if f, ok := parseHTMLFloat(n.GetAttr("min")); ok && n.HasAttribute("min") {
		lo = f
	}
	if f, ok := parseHTMLFloat(n.GetAttr("max")); ok && n.HasAttribute("max") {
		hi = f
	}
	if hi < lo {
		hi = lo
	}
	f, ok := validFloat(v)
	if !ok {
		f = lo + (hi-lo)/2
	}
	step, hasStep := 1.0, true
	if sv, ok := n.GetAttribute("step"); ok {
		if strings.EqualFold(TrimASCIIWhitespace(sv), "any") {
			hasStep = false
		} else if x, ok := parseHTMLFloat(sv); ok && x > 0 {
			step = x
		}
	}
	base := 0.0
	if b, ok := parseHTMLFloat(n.GetAttr("min")); ok && n.HasAttribute("min") {
		base = b
	} else if b, ok := parseHTMLFloat(n.GetAttr("value")); ok && n.HasAttribute("value") {
		base = b
	}
	if hasStep {
		// the maximum is the largest step-aligned value <= max
		if k := math.Floor((hi-base)/step + 1e-9); base+k*step >= lo-1e-9 {
			hi = base + k*step
		}
	}
	if f < lo {
		f = lo
	}
	if f > hi {
		f = hi
	}
	if hasStep {
		k := math.Floor((f-base)/step + 0.5)
		c := base + k*step
		if c > hi+1e-9 {
			c -= step
		}
		if c < lo-1e-9 {
			c += step
		}
		if c >= lo-1e-9 && c <= hi+1e-9 {
			f = c
		}
	}
	return formatFloat(f)
}

// formatFloat formats f like Number.prototype.toString for the common
// range (rounding away binary noise such as 0.30000000000000004).
func formatFloat(f float64) string {
	if f == 0 {
		return "0"
	}
	s := strconv.FormatFloat(f, 'g', 15, 64)
	r, err := strconv.ParseFloat(s, 64)
	if err == nil {
		f = r
	}
	a := math.Abs(f)
	if a >= 1e-6 && a < 1e21 {
		return strconv.FormatFloat(f, 'f', -1, 64)
	}
	return strconv.FormatFloat(f, 'g', -1, 64)
}

// Value implements the value IDL attribute of input, textarea, select,
// option, button (and the value content attribute of other elements).
func (n *Node) Value() string {
	if !n.IsHTML() {
		return n.GetAttr("value")
	}
	switch n.LocalName {
	case "input":
		t := n.InputType()
		switch inputValueMode(t) {
		case "default":
			return n.GetAttr("value")
		case "default/on":
			if v, ok := n.getAttrNoNS("value"); ok {
				return v
			}
			return "on"
		case "filename":
			if n.rare != nil && n.rare.form != nil {
				return n.rare.form.value
			}
			return ""
		}
		if n.rare != nil && n.rare.form != nil && n.rare.form.valueDirty {
			if t == "range" {
				// underflow/overflow/step mismatch are corrected
				// continuously (min/max/step may change after the set)
				return n.sanitizeRange(n.rare.form.value)
			}
			return n.rare.form.value
		}
		return n.sanitizeInputValue(t, n.GetAttr("value"))
	case "textarea":
		if n.rare != nil && n.rare.form != nil && n.rare.form.valueDirty {
			return n.rare.form.value
		}
		return normalizeNewlines(n.ChildTextContent())
	case "select":
		if o := n.SelectedOption(); o != nil {
			return o.Value()
		}
		return ""
	case "option":
		if v, ok := n.getAttrNoNS("value"); ok {
			return v
		}
		return n.OptionText()
	}
	return n.GetAttr("value")
}

func normalizeNewlines(s string) string {
	if !strings.Contains(s, "\r") {
		return s
	}
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\r", "\n")
}

// SetValue implements the value IDL attribute setter.
func (n *Node) SetValue(v string) error {
	if !n.IsHTML() {
		n.SetAttribute("value", v)
		return nil
	}
	switch n.LocalName {
	case "input":
		t := n.InputType()
		switch inputValueMode(t) {
		case "default", "default/on":
			n.SetAttribute("value", v)
		case "filename":
			if v != "" {
				return newErr("InvalidStateError", "cannot set the value of a file input")
			}
			n.formData().value = ""
		default:
			f := n.formData()
			f.value = n.sanitizeInputValue(t, v)
			f.valueDirty = true
			if n.State&StateAutofill != 0 {
				n.SetState(StateAutofill, false)
			}
			n.OwnerDocument.formStateChanged(n, formValueStates)
		}
	case "textarea":
		f := n.formData()
		f.value = normalizeNewlines(v)
		f.valueDirty = true
		if n.State&StateAutofill != 0 {
			n.SetState(StateAutofill, false)
		}
		n.OwnerDocument.formStateChanged(n, formValueStates)
	case "select":
		found := false
		for _, o := range n.Options() {
			f := o.formData()
			f.selectedDirty = true
			if !found && o.Value() == v {
				f.selected = true
				found = true
			} else {
				f.selected = false
			}
		}
		if n.State&StateAutofill != 0 {
			n.SetState(StateAutofill, false)
		}
		n.OwnerDocument.formStateChanged(n, StateChecked|StateValid|StateInvalid)
	default:
		n.SetAttribute("value", v)
	}
	return nil
}

// DefaultValue implements defaultValue (input: value attribute; textarea:
// child text content).
func (n *Node) DefaultValue() string {
	if n.IsHTMLElement("textarea") {
		return n.ChildTextContent()
	}
	return n.GetAttr("value")
}

// SetDefaultValue implements the defaultValue setter.
func (n *Node) SetDefaultValue(v string) {
	if n.IsHTMLElement("textarea") {
		n.SetTextContent(v)
		return
	}
	n.SetAttribute("value", v)
}

// ValueDirty reports the dirty value flag.
func (n *Node) ValueDirty() bool {
	return n.rare != nil && n.rare.form != nil && n.rare.form.valueDirty
}

// ResetFormControl implements the reset algorithm for input/textarea/select.
func (n *Node) ResetFormControl() {
	if !n.IsHTML() {
		return
	}
	switch n.LocalName {
	case "input", "textarea":
		f := n.formData()
		f.valueDirty = false
		f.checkedDirty = false
		f.value = ""
		f.checked = n.HasAttribute("checked")
	case "select":
		for _, o := range n.Options() {
			f := o.formData()
			f.selected = o.HasAttribute("selected")
			f.selectedDirty = false
		}
		n.formData().needsSelectedness = true
	}
	if n.State&StateAutofill != 0 {
		n.SetState(StateAutofill, false)
	}
	n.OwnerDocument.formStateChanged(n, StateChecked|StateIndeterminate|formValueStates)
}

// Checked returns the checkedness of an input element.
func (n *Node) Checked() bool {
	if !n.IsHTMLElement("input") {
		return false
	}
	return n.formData().checked
}

// SetChecked implements the checked IDL setter (sets the dirty checkedness
// flag and unchecks other radio buttons in the group).
func (n *Node) SetChecked(v bool) {
	if !n.IsHTMLElement("input") {
		return
	}
	f := n.formData()
	changed := f.checked != v
	f.checked = v
	f.checkedDirty = true // not rendered: no version bump of its own
	if v && n.InputType() == "radio" {
		n.uncheckRadioGroup() // bumps for each button it unchecks
	}
	if changed {
		// frameworks re-assign the same checkedness on every render: only
		// real changes bump
		n.OwnerDocument.formStateChanged(n, StateChecked|StateIndeterminate|StateValid|StateInvalid)
	}
}

// setCheckedness changes checkedness without touching the dirty flag
// (radio group side-effects).
func (n *Node) setCheckedness(v bool) {
	n.formData().checked = v
	n.OwnerDocument.formStateChanged(n, StateChecked|StateIndeterminate|StateValid|StateInvalid)
}

// DefaultChecked reflects the checked content attribute.
func (n *Node) DefaultChecked() bool { return n.HasAttribute("checked") }

// Indeterminate returns the indeterminate IDL attribute.
func (n *Node) Indeterminate() bool {
	return n.rare != nil && n.rare.form != nil && n.rare.form.indeterminate
}

// SetIndeterminate sets the indeterminate IDL attribute.
func (n *Node) SetIndeterminate(v bool) {
	if f := n.formData(); f.indeterminate != v {
		f.indeterminate = v
		n.OwnerDocument.formStateChanged(n, StateIndeterminate)
	}
}

// RadioGroup returns the radio buttons in n's radio button group (including n).
func (n *Node) RadioGroup() []*Node {
	name := n.GetAttr("name")
	if name == "" || !n.IsHTMLElement("input") {
		return []*Node{n}
	}
	owner := n.FormOwner()
	var out []*Node
	n.Root().Walk(func(x *Node) bool {
		if x.IsHTMLElement("input") && x.InputType() == "radio" && x.GetAttr("name") == name &&
			x.FormOwner() == owner {
			out = append(out, x)
		}
		return true
	})
	return out
}

func (n *Node) uncheckRadioGroup() {
	for _, x := range n.RadioGroup() {
		if x != n && x.Checked() {
			x.setCheckedness(false)
		}
	}
}

// FormOwner returns the form element the control is associated with: the
// element referenced by the form attribute, else the nearest ancestor form.
func (n *Node) FormOwner() *Node {
	if !n.IsHTML() {
		return nil
	}
	if f, ok := n.UserData("formOwner").(*Node); ok && f != nil && f.Root() == n.Root() {
		if _, has := n.getAttrNoNS("form"); !has {
			return f
		}
	}
	if id, ok := n.getAttrNoNS("form"); ok {
		if n.IsConnected() {
			f := n.OwnerDocument.GetElementByID(id)
			if f.IsHTMLElement("form") {
				return f
			}
		}
		return nil
	}
	for p := n.Parent; p != nil; p = p.Parent {
		if p.IsHTMLElement("form") {
			return p
		}
	}
	return nil
}

// FormElements returns the listed form-associated elements whose form owner is form.
func (n *Node) FormElements() []*Node {
	var out []*Node
	n.Root().Walk(func(x *Node) bool {
		if x.IsHTML() {
			switch x.LocalName {
			case "button", "fieldset", "input", "object", "output", "select", "textarea":
				if x.FormOwner() == n {
					out = append(out, x)
				}
			default:
				if x.IsFormAssociatedCustom() && x.FormOwner() == n {
					out = append(out, x)
				}
			}
		}
		return true
	})
	return out
}

// ---------------------------------------------------------------------------
// select / option

// Options returns the select's list of options (option descendants not
// inside a nested select or datalist).
func (n *Node) Options() []*Node {
	var out []*Node
	if n.IsHTMLElement("datalist") || n.IsHTMLElement("select") {
		n.Descendants2(func(x *Node) bool {
			if x.IsHTMLElement("option") {
				out = append(out, x)
				return true
			}
			if x.IsHTMLElement("select") || x.IsHTMLElement("datalist") {
				return false
			}
			return true
		})
	}
	return out
}

// Descendants2 is like Walk over descendants, skipping children when fn returns false.
func (n *Node) Descendants2(fn func(*Node) bool) {
	for x := n.FirstChild; x != nil; {
		if fn(x) && x.FirstChild != nil {
			x = x.FirstChild
			continue
		}
		x = x.NextSkippingChildren(n)
	}
}

// IsMultipleSelect reports whether a select has the multiple attribute.
func (n *Node) IsMultipleSelect() bool { return n.HasAttribute("multiple") }

// displaySize returns a select's display size (size attribute; default 4
// for multiple selects, else 1).
func (n *Node) displaySize() int {
	if s, err := strconv.Atoi(TrimASCIIWhitespace(n.GetAttr("size"))); err == nil && s > 0 {
		return s
	}
	if n.IsMultipleSelect() {
		return 4
	}
	return 1
}

// runSelectedness runs the HTML "selectedness setting algorithm" if the
// option list changed (or a reset happened) since it last ran: a
// single-select with display size 1 and no selected option selects its
// first non-disabled option; if several options are selected, all but
// the last are deselected.
func (n *Node) runSelectedness() {
	f := n.formData()
	if !f.needsSelectedness {
		return
	}
	f.needsSelectedness = false
	if n.IsMultipleSelect() {
		return
	}
	opts := n.Options()
	last := -1
	for i, o := range opts {
		if o.formData().selected {
			if last >= 0 {
				opts[last].formData().selected = false
			}
			last = i
		}
	}
	if last >= 0 || n.displaySize() != 1 {
		return
	}
	for _, o := range opts {
		if !o.IsDisabled() {
			o.formData().selected = true
			return
		}
	}
}

// optionListChanged is called when child is inserted into or removed from
// parent: if that may change the list of options of a select, the select
// re-runs the selectedness setting algorithm before its next use.
func optionListChanged(parent, child *Node) {
	if parent == nil || child == nil || child.Type != ElementNode {
		return
	}
	if !child.IsHTMLElement("option") && !child.IsHTMLElement("optgroup") && !parent.IsHTMLElement("select") {
		return
	}
	for p, i := parent, 0; p != nil && i < 64; p, i = p.Parent, i+1 {
		if p.IsHTMLElement("select") {
			p.formData().needsSelectedness = true
			return
		}
		if p.IsHTMLElement("datalist") || p.Type != ElementNode {
			return
		}
	}
}

// SelectedIndex implements select.selectedIndex.
func (n *Node) SelectedIndex() int {
	n.runSelectedness()
	opts := n.Options()
	if n.IsMultipleSelect() {
		for i, o := range opts {
			if o.formData().selected {
				return i
			}
		}
		return -1
	}
	last := -1
	for i, o := range opts {
		if o.formData().selected {
			last = i
		}
	}
	return last
}

// SetSelectedIndex implements the select.selectedIndex setter.
func (n *Node) SetSelectedIndex(idx int) {
	for i, o := range n.Options() {
		f := o.formData()
		f.selected = i == idx
		f.selectedDirty = true
	}
	n.OwnerDocument.formStateChanged(n, StateChecked|StateValid|StateInvalid)
}

// SelectedOption returns the option at SelectedIndex, or nil.
func (n *Node) SelectedOption() *Node {
	i := n.SelectedIndex()
	if i < 0 {
		return nil
	}
	return n.Options()[i]
}

// SelectedOptions returns all selected options.
func (n *Node) SelectedOptions() []*Node {
	if !n.IsMultipleSelect() {
		if o := n.SelectedOption(); o != nil {
			return []*Node{o}
		}
		return nil
	}
	n.runSelectedness()
	var out []*Node
	for _, o := range n.Options() {
		if o.formData().selected {
			out = append(out, o)
		}
	}
	return out
}

// OwnerSelect returns the select element an option belongs to.
func (n *Node) OwnerSelect() *Node {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.IsHTMLElement("select") {
			return p
		}
		if p.IsHTMLElement("datalist") {
			return nil
		}
	}
	return nil
}

// Selected implements option.selected.
func (n *Node) Selected() bool {
	if !n.IsHTMLElement("option") {
		return false
	}
	if sel := n.OwnerSelect(); sel != nil && !sel.IsMultipleSelect() {
		return sel.SelectedOption() == n
	}
	return n.formData().selected
}

// SetSelected implements the option.selected setter.
func (n *Node) SetSelected(v bool) {
	if !n.IsHTMLElement("option") {
		return
	}
	changed := n.Selected() != v // runs a pending selectedness algorithm
	f := n.formData()
	f.selected = v
	f.selectedDirty = true
	if sel := n.OwnerSelect(); v && sel != nil && !sel.IsMultipleSelect() {
		for _, o := range sel.Options() {
			if of := o.formData(); o != n && of.selected {
				of.selected = false
				changed = true
			}
		}
	}
	if changed { // as SetChecked: same-value assignments are not changes
		t := n
		if sel := n.OwnerSelect(); sel != nil {
			t = sel // other options may have been deselected
		}
		n.OwnerDocument.formStateChanged(t, StateChecked|StateValid|StateInvalid)
	}
}

// DefaultSelected reflects the selected content attribute.
func (n *Node) DefaultSelected() bool { return n.HasAttribute("selected") }

// OptionText implements option.text: descendant text excluding script
// elements, with whitespace stripped and collapsed.
func (n *Node) OptionText() string {
	var sb strings.Builder
	n.Descendants2(func(x *Node) bool {
		if x.IsHTMLElement("script") || x.Is(NamespaceSVG, "script") {
			return false
		}
		if x.IsText() {
			sb.WriteString(x.Data)
		}
		return true
	})
	return StripAndCollapseWhitespace(sb.String())
}

// ---------------------------------------------------------------------------
// disabled / readonly / required

// IsDisabled reports whether the element is "actually disabled" (matches :disabled).
func (n *Node) IsDisabled() bool {
	if !n.IsHTML() {
		return false
	}
	switch n.LocalName {
	case "button", "input", "select", "textarea", "fieldset", "output":
		if n.HasAttribute("disabled") {
			return n.LocalName != "output"
		}
		if n.LocalName == "output" {
			return false
		}
		return n.inDisabledFieldset()
	default:
		if n.IsFormAssociatedCustom() {
			return n.HasAttribute("disabled") || n.inDisabledFieldset()
		}
		return false
	case "optgroup":
		return n.HasAttribute("disabled")
	case "option":
		if n.HasAttribute("disabled") {
			return true
		}
		p := n.Parent
		return p.IsHTMLElement("optgroup") && p.HasAttribute("disabled")
	}
}

func (n *Node) inDisabledFieldset() bool {
	child := n
	for p := n.Parent; p != nil; child, p = p, p.Parent {
		if p.IsHTMLElement("fieldset") && p.HasAttribute("disabled") {
			// not disabled if inside the fieldset's first legend child
			var firstLegend *Node
			for c := p.FirstChild; c != nil; c = c.NextSibling {
				if c.IsHTMLElement("legend") {
					firstLegend = c
					break
				}
			}
			if firstLegend == nil || child != firstLegend {
				return true
			}
		}
	}
	return false
}

// CanBeDisabled reports whether :enabled/:disabled apply to the element.
func (n *Node) CanBeDisabled() bool {
	if !n.IsHTML() {
		return false
	}
	switch n.LocalName {
	case "button", "input", "select", "textarea", "fieldset", "optgroup", "option":
		return true
	}
	return false
}

// IsReadOnly reports whether :read-only matches (inverse of :read-write).
func (n *Node) IsReadOnly() bool {
	if n.IsHTMLElement("input") {
		switch n.InputType() {
		case "hidden", "range", "color", "checkbox", "radio", "file", "submit", "image", "reset", "button":
			return true
		}
		return n.HasAttribute("readonly") || n.IsDisabled()
	}
	if n.IsHTMLElement("textarea") {
		return n.HasAttribute("readonly") || n.IsDisabled()
	}
	return !n.IsContentEditable()
}

// IsContentEditable reports whether the element is editable via contenteditable.
func (n *Node) IsContentEditable() bool {
	for x := n; x != nil && x.Type == ElementNode; x = x.Parent {
		if v, ok := x.getAttrNoNS("contenteditable"); ok {
			switch asciiLower(v) {
			case "", "true", "plaintext-only":
				return true
			case "false":
				return false
			}
		}
	}
	return false
}

// SelectedContent returns the select's selectedcontent element (the first
// selectedcontent descendant not inside a nested select), or nil.
func (n *Node) SelectedContent() *Node {
	var found *Node
	n.Descendants2(func(x *Node) bool {
		if found != nil {
			return false
		}
		if x.IsHTMLElement("selectedcontent") {
			found = x
			return false
		}
		return !x.IsHTMLElement("select")
	})
	return found
}

// MaybeCloneIntoSelectedContent implements "maybe clone an option into
// selectedcontent": if the option is its select's selected option, its
// children are cloned into the select's selectedcontent element.
func (n *Node) MaybeCloneIntoSelectedContent() {
	if !n.IsHTMLElement("option") {
		return
	}
	sel := n.OwnerSelect()
	if sel == nil || sel.IsMultipleSelect() {
		return
	}
	sc := sel.SelectedContent()
	if sc == nil || sel.SelectedOption() != n {
		return
	}
	frag := n.OwnerDocument.CreateDocumentFragment()
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		frag.appendChildFast(c.Clone(true))
	}
	sc.replaceAll(frag)
}
