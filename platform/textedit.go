package platform

import "browser/platform/internal/ptypes"

// Direct edits from a soft keyboard (see ptypes.TextEditEvent).
// Emitted by platform/android.
type (
	TextEditEvent     = ptypes.TextEditEvent
	TextEditKind      = ptypes.TextEditKind
	TextInputGesturer = ptypes.TextInputGesturer
	PageTextInput     = ptypes.PageTextInput
)

const (
	TextEditSelect        = ptypes.TextEditSelect
	TextEditComposeRegion = ptypes.TextEditComposeRegion
	TextEditDelete        = ptypes.TextEditDelete
	TextEditFocusNext     = ptypes.TextEditFocusNext
	TextEditFocusPrevious = ptypes.TextEditFocusPrevious
)
