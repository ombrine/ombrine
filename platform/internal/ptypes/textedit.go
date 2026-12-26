package ptypes

import "image"

// Direct edits from a soft keyboard (Android InputConnection), which
// works on the focused editable's text by offset rather than by key
// presses. Offsets count UTF-16 code units from the start of the
// editable's value, as in TextInputState.

// TextEditKind distinguishes text edit events.
type TextEditKind uint8

const (
	// TextEditSelect selects Start..End (setSelection; equal: a caret).
	TextEditSelect TextEditKind = iota
	// TextEditComposeRegion makes the existing text Start..End the
	// composition (setComposingRegion), so that the next
	// CompositionUpdate replaces it; the caret does not move. The
	// backend then treats the input method as composing, and commits
	// the region's text when it finishes. Start == End: no effect.
	TextEditComposeRegion
	// TextEditDelete deletes Before units before the selection and
	// After units after it (deleteSurroundingText); the selection stays.
	TextEditDelete
	// TextEditFocusNext and TextEditFocusPrevious move the focus to the
	// next or previous text field of the same form (the keyboard's Next
	// and Previous keys), skipping buttons and selects, as Chrome does.
	// Without one, they act as Tab and Shift+Tab.
	TextEditFocusNext
	TextEditFocusPrevious
)

// TextEditEvent asks the application to edit the focused editable
// directly. Start/End are used by Select and ComposeRegion, Before/After
// by Delete.
type TextEditEvent struct {
	Kind          TextEditKind
	Start, End    int
	Before, After int
}

func (TextEditEvent) isEvent() {}

// TextInputGesturer is optionally implemented by windows with a soft
// keyboard that opens only for focus following a user gesture (Android).
// TextInputGesture says that the focus change described next (by
// TextInputStater.SetTextInputState) comes from a user gesture the page
// handled, e.g. focus() called in a click handler, even if it came
// later than the backend's own tap window; the keyboard then opens, as
// in Chrome (transient user activation).
type TextInputGesturer interface {
	TextInputGesture()
}

// PageTextInput is optionally implemented by windows whose soft keyboard
// must know which page it types into. SetPageTextInputRect is
// TextInput.SetTextInputRect for an editable of a page that
// TextInputStater.SetTextInputState can't describe; doc is its
// TextInputState.Doc.
type PageTextInput interface {
	SetPageTextInputRect(r image.Rectangle, doc uint64)
}
