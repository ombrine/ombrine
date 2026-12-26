package engine

import (
	"math"
	"strings"
	"time"
	"unicode"

	"browser/dom"
	"browser/internal/geom"
	"browser/platform"
)

// Keyboard and wheel navigation of <select> dropdowns, as in Chromium:
//
//   - In the open popup, Home/End highlight the first/last enabled
//     option, PageUp/PageDown move by a page of rows, and typing
//     highlights by prefix (type-ahead); Enter or Space picks.
//   - On a closed dropdown the same keys change the selection at once
//     (input and change fire), as the arrow keys do.
//   - The wheel over the open popup scrolls it; elsewhere it closes the
//     popup and scrolls the page.
//
// Type-ahead (Chromium's TypeAhead): characters typed within a second of
// each other build a prefix matched case-insensitively against the
// option labels (leading white space ignored) from the current option;
// repeating one character cycles through the options starting with it.

// typeaheadTimeout ends a type-ahead prefix.
const typeaheadTimeout = time.Second

// maxTypeahead bounds the prefix.
const maxTypeahead = 64

// selTypeahead is the type-ahead prefix of a document (inputState.ta).
type selTypeahead struct {
	sel *dom.Node
	buf []rune
	at  time.Time
}

// typeaheadRune returns the character k types for type-ahead (0: none).
func typeaheadRune(k platform.KeyEvent) rune {
	if k.Mods.Ctrl() || k.Mods.Alt() || k.Mods.Meta() {
		return 0
	}
	rs := []rune(k.Text)
	if len(rs) != 1 || !unicode.IsPrint(rs[0]) {
		return 0
	}
	return rs[0]
}

// typeahead extends the prefix of sel with r and returns the option to
// go to (-1: no match). cur is the current option.
func (ds *docState) typeahead(sel *dom.Node, opts []*dom.Node, cur int, r rune) int {
	ta := &ds.in.ta
	now := time.Now()
	if ta.sel != sel || now.Sub(ta.at) > typeaheadTimeout {
		ta.buf = ta.buf[:0]
	}
	ta.sel, ta.at = sel, now
	if len(ta.buf) < maxTypeahead {
		ta.buf = append(ta.buf, unicode.ToLower(r))
	}
	if len(opts) == 0 {
		return -1
	}
	prefix := string(ta.buf)
	start := max(cur, 0) // a longer prefix may still match the current option
	same := true
	for _, c := range ta.buf {
		same = same && c == ta.buf[0]
	}
	if same {
		prefix = string(ta.buf[:1])
		start = cur + 1 // cycle through the options with this initial
	}
	for step := 0; step < len(opts); step++ {
		i := (start + step) % len(opts)
		o := opts[i]
		if !o.IsHTMLElement("option") || o.IsDisabled() {
			continue // (list box items include optgroups)
		}
		label := strings.ToLower(strings.TrimLeftFunc(o.OptionText(), unicode.IsSpace))
		if strings.HasPrefix(label, prefix) {
			return i
		}
	}
	return -1
}

// enabledFrom returns the first enabled option at i or beyond in
// direction d (±1), -1 if none.
func enabledFrom(opts []*dom.Node, i, d int) int {
	for ; i >= 0 && i < len(opts); i += d {
		if !opts[i].IsDisabled() {
			return i
		}
	}
	return -1
}

// jumpIndex returns the option Home, End, PageUp or PageDown goes to
// from cur with page rows per page (-1: not such a key or nowhere).
func jumpIndex(opts []*dom.Node, cur, page int, key string) int {
	n := len(opts)
	page = max(page, 1)
	switch key {
	case "Home":
		return enabledFrom(opts, 0, 1)
	case "End":
		return enabledFrom(opts, n-1, -1)
	case "PageDown":
		t := min(cur+page, n-1)
		if i := enabledFrom(opts, t, -1); i > cur {
			return i
		}
		return enabledFrom(opts, t, 1)
	case "PageUp":
		t := max(cur-page, 0)
		if i := enabledFrom(opts, t, 1); i >= 0 && i < cur {
			return i
		}
		return enabledFrom(opts, t, -1)
	}
	return -1
}

// closedPageStep is how far PageUp/PageDown move a closed dropdown's
// selection (Chromium's menu list: three options, then on to the next
// enabled one).
const closedPageStep = 3

// closedJumpIndex is jumpIndex for a closed dropdown.
func closedJumpIndex(opts []*dom.Node, cur int, key string) int {
	d := 1
	switch key {
	case "PageUp":
		d = -1
	case "PageDown":
	default:
		return jumpIndex(opts, cur, 1, key)
	}
	t := min(max(cur+d*closedPageStep, 0), len(opts)-1)
	if i := enabledFrom(opts, t, d); i >= 0 {
		return i
	}
	return enabledFrom(opts, t, -d)
}

// popupNavKey handles Home/End/PageUp/PageDown and type-ahead in the
// open select popup (not the autofill dropdown); false: not such a key.
func (ds *docState) popupNavKey(k platform.KeyEvent) bool {
	pp := ds.in.popup
	i := -1
	switch k.Key {
	case "Home", "End", "PageUp", "PageDown":
		i = jumpIndex(pp.opts, pp.hi, pp.rows-1, k.Key)
	default:
		r := typeaheadRune(k)
		if r == 0 {
			return false
		}
		i = ds.typeahead(pp.sel, pp.opts, pp.hi, r)
	}
	if i >= 0 && i != pp.hi {
		pp.hi = i
		pp.ensureVisible()
		ds.p.dirty = true
	}
	return true
}

// selectNavKey handles Home/End/PageUp/PageDown and type-ahead on a
// focused closed dropdown; false: not such a key.
func (ds *docState) selectNavKey(f *dom.Node, k platform.KeyEvent) bool {
	if f == nil || !f.IsHTMLElement("select") || isListBox(f) || f.IsDisabled() {
		return false
	}
	opts := f.Options()
	cur := f.SelectedIndex()
	i := -1
	switch k.Key {
	case "ArrowDown", "ArrowUp":
		if k.Mods.Alt() && !k.Mods.Ctrl() && !k.Mods.Meta() {
			ds.openSelectPopup(f)
			return true
		}
		return false
	case "F4":
		if !k.Mods.Ctrl() && !k.Mods.Alt() && !k.Mods.Meta() {
			ds.openSelectPopup(f)
			return true
		}
		return false
	case "Home", "End", "PageUp", "PageDown":
		if k.Mods.Ctrl() || k.Mods.Alt() || k.Mods.Meta() {
			return false
		}
		i = closedJumpIndex(opts, cur, k.Key)
	default:
		r := typeaheadRune(k)
		if r == 0 || r == ' ' && len(ds.in.ta.buf) == 0 {
			return false // Space opens the popup
		}
		i = ds.typeahead(f, opts, cur, r)
	}
	if i >= 0 {
		ds.setSelectIndex(f, i)
	}
	return true
}

// popupWheel scrolls the open select popup by a wheel event over it;
// false: not over the popup.
func (ds *docState) popupWheel(e platform.WheelEvent) bool {
	pp := ds.in.popup
	if pp == nil || pp.af != nil || !pp.rect.Contains(geom.Pt(ds.in.mx, ds.in.my)) {
		return false
	}
	rows := e.DY
	switch e.DeltaMode {
	case platform.DeltaPixel:
		rows = e.DY / pp.rowH
	case platform.DeltaPage:
		rows = e.DY * float64(pp.rows)
	}
	d := int(math.Round(rows))
	if d == 0 && rows != 0 {
		d = int(math.Copysign(1, rows))
	}
	first := min(max(pp.first+d, 0), max(pp.count()-pp.rows, 0))
	if first != pp.first {
		pp.first = first
		ds.p.dirty = true
	}
	return true
}
