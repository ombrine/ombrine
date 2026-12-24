package android

import (
	"browser/platform/internal/ptypes"
)

// Soft keyboard input (InputConnection in the shell) mapped onto the
// ptypes IME protocol: setComposingText → CompositionStart/Update,
// commitText → CompositionEnd (when composing) plus a KeyEvent pair
// carrying the text, finishComposingText → the preedit is committed,
// deleteSurroundingText, setSelection and setComposingRegion →
// TextEditEvent, editor actions → Enter (Next/Previous → TextEditFocus*).
//
// imeState is used from the connection goroutine only.
type imeState struct {
	composing bool
	preedit   string
}

// maxDeleteKeys bounds the keys one deleteSurroundingText produces.
const maxDeleteKeys = 256

func keyPair(k, code, text string) []ptypes.Event {
	return []ptypes.Event{
		ptypes.KeyEvent{Key: k, Code: code, Text: text, Down: true},
		ptypes.KeyEvent{Key: k, Code: code},
	}
}

// commit handles commitText.
func (s *imeState) commit(t imeText) []ptypes.Event {
	var out []ptypes.Event
	if s.composing {
		out = append(out, ptypes.CompositionEvent{Kind: ptypes.CompositionEnd})
		s.composing, s.preedit = false, ""
	}
	return append(out, textEvents(t.text)...)
}

// textEvents types text: a KeyEvent pair carrying it, with newlines
// turned into Enter presses.
func textEvents(text string) []ptypes.Event {
	var out []ptypes.Event
	start := 0
	for i := 0; i <= len(text); i++ {
		if i < len(text) && text[i] != '\n' {
			continue
		}
		if seg := text[start:i]; seg != "" {
			out = append(out, keyPair(seg, "", seg)...)
		}
		if i < len(text) {
			out = append(out, keyPair("Enter", "Enter", "")...)
		}
		start = i + 1
	}
	return out
}

// compose handles setComposingText.
func (s *imeState) compose(t imeText) []ptypes.Event {
	var out []ptypes.Event
	if !s.composing {
		if t.text == "" {
			return nil
		}
		s.composing = true
		out = append(out, ptypes.CompositionEvent{Kind: ptypes.CompositionStart})
	}
	s.preedit = t.text
	return append(out, ptypes.CompositionEvent{Kind: ptypes.CompositionUpdate, Text: t.text, Cursor: len(t.text)})
}

// finish handles finishComposingText: the preedit becomes text.
func (s *imeState) finish() []ptypes.Event {
	if !s.composing {
		return nil
	}
	text := s.preedit
	s.composing, s.preedit = false, ""
	out := []ptypes.Event{ptypes.CompositionEvent{Kind: ptypes.CompositionEnd}}
	return append(out, textEvents(text)...)
}

// del handles deleteSurroundingText (UTF-16 units around the
// selection): the ui and engine delete by offset (TextEditDelete), or
// press Backspace/Delete where the editable has no offsets.
func (s *imeState) del(before, after int) []ptypes.Event {
	out := s.finish()
	before = clampInt(before, 0, maxDeleteUnits)
	after = clampInt(after, 0, maxDeleteUnits)
	if before == 0 && after == 0 {
		return out
	}
	return append(out, ptypes.TextEditEvent{Kind: ptypes.TextEditDelete, Before: before, After: after})
}

// maxDeleteUnits bounds one deleteSurroundingText (the ui and engine
// clamp to the value; key presses stop at maxDeleteKeys).
const maxDeleteUnits = 1 << 20

// sel handles setSelection: any composition is committed first.
func (s *imeState) sel(start, end int) []ptypes.Event {
	out := s.finish()
	return append(out, ptypes.TextEditEvent{Kind: ptypes.TextEditSelect, Start: max(start, 0), End: max(end, 0)})
}

// region handles setComposingRegion: the existing text start..end (text,
// read from the last description sent) becomes the composition, which
// the next setComposingText replaces and finishComposingText keeps.
// Without the text (an editable described without it), or for an empty
// region, the composition is only finished.
func (s *imeState) region(start, end int, text string, ok bool) []ptypes.Event {
	out := s.finish()
	if start > end {
		start, end = end, start
	}
	if !ok || start < 0 || start == end || text == "" {
		return out
	}
	s.composing, s.preedit = true, text
	return append(out, ptypes.TextEditEvent{Kind: ptypes.TextEditComposeRegion, Start: start, End: end})
}

// action handles performEditorAction: Enter (the page's form handles
// Go/Search/Send through the submit it triggers).
// action handles performEditorAction: Next and Previous move the focus
// (Tab, Shift+Tab, as in Chrome); Go, Search, Send, Done and the rest
// submit (Enter).
func (s *imeState) action(a uint32) []ptypes.Event {
	out := s.finish()
	switch a {
	case 5: // IME_ACTION_NEXT: the next text field (else Tab)
		return append(out, ptypes.TextEditEvent{Kind: ptypes.TextEditFocusNext})
	case 7: // IME_ACTION_PREVIOUS
		return append(out, ptypes.TextEditEvent{Kind: ptypes.TextEditFocusPrevious})
	}
	return append(out, keyPair("Enter", "Enter", "")...)
}

// reset forgets the composition (focus moved, keyboard hidden).
func (s *imeState) reset() []ptypes.Event {
	if !s.composing {
		return nil
	}
	s.composing, s.preedit = false, ""
	return []ptypes.Event{ptypes.CompositionEvent{Kind: ptypes.CompositionEnd}}
}
