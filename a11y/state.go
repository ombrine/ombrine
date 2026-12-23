package a11y

import "strings"

// State is a set of boolean accessibility states.
type State uint64

// States. Tri-state ARIA values use two bits (Checked+Mixed,
// Pressed+Mixed); "not expandable" is neither Expanded nor Collapsed.
const (
	StateFocusable State = 1 << iota
	StateFocused
	StateCheckable // has a checked state (checkbox, radio, switch, menuitemcheckbox/radio, option with aria-checked)
	StateChecked
	StateMixed // aria-checked=mixed / aria-pressed=mixed / indeterminate checkbox
	StatePressable
	StatePressed
	StateExpanded
	StateCollapsed
	StateSelectable
	StateSelected
	StateDisabled
	StateReadOnly
	StateRequired
	StateInvalid
	StateEditable // text field, contenteditable
	StateRichEditable
	StateMultiline
	StateMultiselectable
	StateVisited
	StateLinked
	StateBusy
	StateModal
	StateHasPopup
	StateOffscreen // laid out but outside the viewport (or clipped)
	StateInvisible // not rendered (only in nodes kept for relations)
	StateHovered
	StateDefault
	StateHorizontal
	StateVertical
	StateProtected // password field
	StateAutocomplete
	StateIndeterminate // progress bar without a value
	StateActive        // the active tab / window
	StateSingleLine
	StateAtomic // aria-atomic on a live region
	StateFocusVisible
	StateSupportsAutocompletion
	StateHasDetails
	StateShowing // laid out, visible in principle (AT-SPI SHOWING)
)

var stateNames = []string{
	"focusable", "focused", "checkable", "checked", "mixed", "pressable", "pressed", "expanded", "collapsed",
	"selectable", "selected", "disabled", "readonly", "required", "invalid", "editable", "richlyEditable",
	"multiline", "multiselectable", "visited", "linked", "busy", "modal", "hasPopup", "offscreen", "invisible",
	"hovered", "default", "horizontal", "vertical", "protected", "autocomplete", "indeterminate", "active",
	"singleLine", "atomic", "focusVisible", "supportsAutocompletion", "hasDetails", "showing",
}

// Has reports whether every state in t is set.
func (s State) Has(t State) bool { return s&t == t }

// String lists the set states, space separated.
func (s State) String() string {
	var b strings.Builder
	for i, n := range stateNames {
		if s&(1<<uint(i)) != 0 {
			if b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteString(n)
		}
	}
	return b.String()
}
