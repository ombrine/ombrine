package darwin

// Pure-Go model of the NSTextInputClient marked-text protocol (no build
// tag), translating AppKit's callbacks into platform events following
// the protocol documented in ptypes/ime.go:
//
//   - a key that the input system turns into plain text yields one
//     KeyEvent whose Text is that text;
//   - while composing, the key's KeyEvent has Key "Process" (or "Dead"
//     for a dead key) and empty Text, followed by CompositionStart /
//     CompositionUpdate (whole preedit, Cursor in UTF-8 bytes) /
//     CompositionEnd (empty Text);
//   - committed text is delivered after CompositionEnd as a KeyEvent
//     Down/Up pair with Key == Text == the committed string.
//
// NSRange values are in UTF-16 code units; the model keeps the marked
// text as UTF-8 and converts.

import (
	"unicode/utf16"
	"unicode/utf8"

	"browser/platform/internal/ptypes"
)

// maxMarkedText bounds the preedit string accepted from an input method.
const maxMarkedText = 4096

// maxInsertText bounds text accepted in one insertText: call (dictation
// or the character viewer can insert long strings).
const maxInsertText = 1 << 20

// nsNotFound is NSNotFound (NSIntegerMax).
const nsNotFound = uint64(1<<63 - 1)

// textState is the per-view marked-text state. It is used only on the
// main thread.
type textState struct {
	marked    string // current preedit (UTF-8), "" when not composing
	selLoc    int    // selection within marked, UTF-16 units
	selLen    int
	inKey     bool   // inside keyDown: → interpretKeyEvents:
	composing bool   // this key touched the composition
	keyText   []byte // plain text inserted by this key
	pending   []ptypes.Event
}

// Utf16Len returns the length of s in UTF-16 code units.
func Utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 && r <= utf8.MaxRune {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// Utf16ToUTF8Offset converts a UTF-16 offset in s to a UTF-8 byte offset
// (clamped to [0, len(s)]; an offset inside a surrogate pair rounds up
// to the end of that character).
func Utf16ToUTF8Offset(s string, off int) int {
	if off <= 0 {
		return 0
	}
	u := 0
	for i, r := range s {
		if u >= off {
			return i
		}
		u += len(utf16.Encode([]rune{r}))
	}
	return len(s)
}

// truncateUTF8 cuts s to at most n bytes at a character boundary.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// HasMarked reports whether a composition is in progress.
func (t *textState) HasMarked() bool { return t.marked != "" }

// MarkedRange returns the NSRange (location, length) of the marked text.
// The model's "document" is the marked text itself, so the range starts
// at 0; {NSNotFound, 0} when nothing is marked.
func (t *textState) MarkedRange() (uint64, uint64) {
	if t.marked == "" {
		return nsNotFound, 0
	}
	return 0, uint64(Utf16Len(t.marked))
}

// SelectedRange returns the NSRange of the selection (the caret inside
// the marked text while composing, otherwise an empty range at 0).
func (t *textState) SelectedRange() (uint64, uint64) {
	if t.marked == "" {
		return 0, 0
	}
	return uint64(t.selLoc), uint64(t.selLen)
}

// Substring returns the part of the marked text in the UTF-16 range
// (loc, n), clamped, with the clamped range; ok is false when nothing is
// marked or the range does not intersect the marked text.
func (t *textState) Substring(loc, n uint64) (s string, aloc, an uint64, ok bool) {
	if t.marked == "" {
		return "", 0, 0, false
	}
	u := utf16.Encode([]rune(t.marked))
	total := uint64(len(u))
	if loc >= total {
		return "", 0, 0, false
	}
	if n > total-loc {
		n = total - loc
	}
	return string(utf16.Decode(u[loc : loc+n])), loc, n, true
}

// BeginKey is called before interpretKeyEvents: for a keyDown:.
func (t *textState) BeginKey() {
	t.inKey = true
	t.composing = t.marked != ""
	t.keyText = t.keyText[:0]
}

// EndKey is called after interpretKeyEvents: returns; k is the key's
// KeyEvent (without Text). It returns the events to deliver, in order.
func (t *textState) EndKey(k ptypes.KeyEvent) []ptypes.Event {
	t.inKey = false
	if t.composing || t.marked != "" {
		if k.Key != "Dead" {
			k.Key = "Process"
		}
		k.Text = ""
	} else if k.Mods&(ptypes.ModCtrl|ptypes.ModMeta) == 0 {
		k.Text = FilterText(string(t.keyText))
		if k.Text != "" && k.Mods&ptypes.ModAlt != 0 {
			// Option typed a character (å, €, @ on many layouts): report
			// it like X11's AltGr, so consumers that ignore Text while
			// Alt is held (shortcuts) still insert it.
			k.Mods = k.Mods&^ptypes.ModAlt | ptypes.ModAltGraph
		}
	} else {
		k.Text = ""
	}
	out := make([]ptypes.Event, 0, 1+len(t.pending))
	out = append(out, k)
	out = append(out, t.pending...)
	t.pending = t.pending[:0]
	t.keyText = t.keyText[:0]
	t.composing = false
	return out
}

// Take returns (and clears) events produced outside a key press, e.g.
// by dictation, the character viewer or a click in the candidate window.
func (t *textState) Take() []ptypes.Event {
	if t.inKey || len(t.pending) == 0 {
		return nil
	}
	out := append([]ptypes.Event(nil), t.pending...)
	t.pending = t.pending[:0]
	return out
}

func (t *textState) emit(e ptypes.Event) {
	if len(t.pending) < 1024 {
		t.pending = append(t.pending, e)
	}
}

func (t *textState) commit(text string) {
	text = FilterText(text)
	if text == "" {
		return
	}
	t.emit(ptypes.KeyEvent{Key: text, Text: text, Down: true})
	t.emit(ptypes.KeyEvent{Key: text, Down: false})
}

// SetMarked handles setMarkedText:selectedRange:replacementRange:.
// selLoc/selLen are the selection within text in UTF-16 units.
func (t *textState) SetMarked(text string, selLoc, selLen uint64) {
	text = FilterText(text)
	text = truncateUTF8(text, maxMarkedText)
	if t.inKey {
		t.composing = true
	}
	if text == "" {
		if t.marked != "" {
			t.marked = ""
			t.selLoc, t.selLen = 0, 0
			t.emit(ptypes.CompositionEvent{Kind: ptypes.CompositionUpdate})
			t.emit(ptypes.CompositionEvent{Kind: ptypes.CompositionEnd})
		}
		return
	}
	n := uint64(Utf16Len(text))
	if selLoc > n {
		selLoc = n
	}
	if selLen > n-selLoc {
		selLen = n - selLoc
	}
	if t.marked == "" {
		t.emit(ptypes.CompositionEvent{Kind: ptypes.CompositionStart})
	}
	t.marked = text
	t.selLoc, t.selLen = int(selLoc), int(selLen)
	t.emit(ptypes.CompositionEvent{Kind: ptypes.CompositionUpdate, Text: text,
		Cursor: Utf16ToUTF8Offset(text, int(selLoc))})
}

// Insert handles insertText:replacementRange:.
func (t *textState) Insert(text string) {
	text = truncateUTF8(text, maxInsertText)
	if t.marked != "" {
		t.marked = ""
		t.selLoc, t.selLen = 0, 0
		t.emit(ptypes.CompositionEvent{Kind: ptypes.CompositionEnd})
		t.commit(text)
		if t.inKey {
			t.composing = true
		}
		return
	}
	if t.inKey && !t.composing {
		if len(t.keyText)+len(text) <= maxInsertText {
			t.keyText = append(t.keyText, text...)
		}
		return
	}
	t.commit(text)
}

// Unmark handles unmarkText: the input method accepts the marked text
// as it is.
func (t *textState) Unmark() {
	if t.marked == "" {
		return
	}
	text := t.marked
	t.marked = ""
	t.selLoc, t.selLen = 0, 0
	t.emit(ptypes.CompositionEvent{Kind: ptypes.CompositionEnd})
	t.commit(text)
	if t.inKey {
		t.composing = true
	}
}

// Cancel abandons any composition without committing (e.g. on focus
// loss after the input context was told to discard it).
func (t *textState) Cancel() {
	if t.marked == "" {
		return
	}
	t.marked = ""
	t.selLoc, t.selLen = 0, 0
	t.emit(ptypes.CompositionEvent{Kind: ptypes.CompositionUpdate})
	t.emit(ptypes.CompositionEvent{Kind: ptypes.CompositionEnd})
}
