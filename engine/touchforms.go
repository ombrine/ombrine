package engine

import (
	"strings"

	"browser/dom"
)

// Form control pickers drawn by the ui (touch screens).
//
// On a phone the engine's own <select> dropdown (select.go) is too small
// to hit and cannot be scrolled with a finger, and the date and time
// inputs have no picker at all. When the ui sets Config.OnSelectSheet,
// opening a <select> (a tap, or Space on a focused one) and tapping a
// list box asks the ui for a list sheet instead (SelectSheet), and the
// ui answers with Page.SelectSheetDone. When it sets
// Config.OnPickerSheet, a click on a date, time, datetime-local, month,
// week or color input asks for a picker (PickerSheet), answered with
// Page.PickerSheetDone. Answers for a sheet that is no longer the
// current one (another sheet opened, the element went away or changed)
// are ignored. Desktop windows set neither: nothing changes there.

// SelectSheet describes a <select>'s options for the ui's list sheet.
type SelectSheet struct {
	ID       uint64
	Multiple bool // several options may be picked (a Done button)
	Rows     []SelectSheetRow
}

// SelectSheetRow is one row of a SelectSheet: an option, or the heading
// of an <optgroup> (Option -1).
type SelectSheetRow struct {
	Label    string
	Option   int // index in the select's options; -1: a group heading
	Indent   bool
	Disabled bool
	Selected bool
}

// PickerSheet asks the ui for a date, time or color picker.
type PickerSheet struct {
	ID uint64
	// Kind is the input's type: date, time, datetime-local, month, week
	// or color.
	Kind     string
	Value    string // the current value ("" if none)
	Min, Max string // the min and max attributes ("" if none)
	Step     string
}

// Bounds of what a sheet carries.
const (
	maxSheetRows     = 5000
	maxSheetLabel    = 200
	maxPickerAttrLen = 64
)

// formSheetState is Page.tch.forms (loop goroutine).
type formSheetState struct {
	id   uint64
	ds   *docState
	el   *dom.Node   // the select or input
	opts []*dom.Node // the select's options when the sheet opened
}

var formSheetSeq uint64

// touchSelectSheet opens the ui's list sheet for sel if the ui has one;
// false means the engine shows its own popup or list box.
func (ds *docState) touchSelectSheet(sel *dom.Node) bool {
	p := ds.p
	cb := p.cfg.OnSelectSheet
	if cb == nil || sel == nil || sel.IsDisabled() {
		return false
	}
	opts := sel.Options()
	if len(opts) == 0 {
		return true // nothing to pick: no sheet, no popup
	}
	if len(opts) > maxSheetRows {
		opts = opts[:maxSheetRows]
	}
	ds.in.popup = nil
	formSheetSeq++
	sh := SelectSheet{ID: formSheetSeq, Multiple: sel.IsMultipleSelect()}
	var group *dom.Node
	for i, o := range opts {
		g := o.Parent
		if g == nil || !g.IsHTMLElement("optgroup") {
			g = nil
		}
		if g != nil && g != group {
			sh.Rows = append(sh.Rows, SelectSheetRow{Label: sheetLabel(g.GetAttr("label")), Option: -1, Disabled: true})
		}
		group = g
		sh.Rows = append(sh.Rows, SelectSheetRow{Label: sheetLabel(o.OptionText()), Option: i, Indent: g != nil,
			Disabled: o.IsDisabled(), Selected: o.Selected()})
	}
	p.tch.forms = formSheetState{id: sh.ID, ds: ds, el: sel, opts: opts}
	cb(sh)
	return true
}

func sheetLabel(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > maxSheetLabel {
		s = clipText(s, maxSheetLabel) + "…"
	}
	return s
}

// SelectSheetDone answers SelectSheet id with the picked option indexes
// (one for a single select; nil: cancelled). Goroutine-safe.
func (p *Page) SelectSheetDone(id uint64, picked []int) {
	if picked == nil {
		return
	}
	if len(picked) > maxSheetRows {
		picked = picked[:maxSheetRows]
	}
	picked = append([]int(nil), picked...)
	p.post("user-interaction", func() {
		st := p.tch.forms
		ds, sel := st.ds, st.el
		if st.id != id || id == 0 || ds == nil || !ds.current() || sel == nil || !sel.IsConnected() || sel.IsDisabled() {
			return
		}
		p.tch.forms = formSheetState{}
		opts := sel.Options()
		if len(opts) > maxSheetRows {
			opts = opts[:maxSheetRows]
		}
		if len(opts) != len(st.opts) {
			return // the options changed meanwhile
		}
		for i := range opts {
			if opts[i] != st.opts[i] {
				return
			}
		}
		p.safely("select sheet", func() {
			if !sel.IsMultipleSelect() {
				if len(picked) == 1 && picked[0] >= 0 && picked[0] < len(opts) && !opts[picked[0]].IsDisabled() {
					ds.setSelectIndex(sel, picked[0])
				}
				return
			}
			want := make([]bool, len(opts))
			for _, i := range picked {
				if i >= 0 && i < len(opts) {
					want[i] = true
				}
			}
			changed := false
			for i, o := range opts {
				if o.IsDisabled() || o.Selected() == want[i] {
					continue
				}
				o.SetSelected(want[i])
				changed = true
			}
			if !changed {
				return
			}
			p.dirty = true
			in := dom.NewEvent("input", true, false)
			in.Composed = true
			ds.dispatch(sel, in)
			if ds.current() {
				ds.dispatch(sel, dom.NewEvent("change", true, false))
			}
		})
	})
}

// pickerKind reports whether n is an input the picker sheet edits.
func pickerKind(n *dom.Node) (string, bool) {
	if n == nil || !n.IsHTMLElement("input") {
		return "", false
	}
	switch t := n.InputType(); t {
	case "date", "time", "datetime-local", "month", "week", "color":
		return t, true
	}
	return "", false
}

// touchPickerSheet opens the ui's picker for a click on target if it is
// a date, time or color input and the ui has a picker (click, input.go).
func (ds *docState) touchPickerSheet(target *dom.Node) bool {
	p := ds.p
	cb := p.cfg.OnPickerSheet
	if cb == nil {
		return false
	}
	el := target
	for i := 0; el != nil && i < 8 && !el.IsHTMLElement("input"); i++ {
		el = el.Parent // (a click on the input's shadow content)
	}
	kind, ok := pickerKind(el)
	if !ok || el.IsDisabled() || el.IsReadOnly() && kind != "color" {
		return false
	}
	attr := func(name string) string {
		v := strings.TrimSpace(el.GetAttr(name))
		if len(v) > maxPickerAttrLen {
			return ""
		}
		return v
	}
	v := el.Value()
	if len(v) > maxPickerAttrLen {
		v = ""
	}
	formSheetSeq++
	sh := PickerSheet{ID: formSheetSeq, Kind: kind, Value: v, Min: attr("min"), Max: attr("max"), Step: attr("step")}
	p.tch.forms = formSheetState{id: sh.ID, ds: ds, el: el}
	cb(sh)
	return true
}

// PickerSheetDone answers PickerSheet id with the new value ("" clears
// the input). Goroutine-safe.
func (p *Page) PickerSheetDone(id uint64, value string) {
	if len(value) > maxPickerAttrLen {
		return
	}
	p.post("user-interaction", func() {
		st := p.tch.forms
		ds, el := st.ds, st.el
		if st.id != id || id == 0 || ds == nil || !ds.current() || el == nil || !el.IsConnected() || el.IsDisabled() {
			return
		}
		p.tch.forms = formSheetState{}
		if _, ok := pickerKind(el); !ok {
			return // the type changed meanwhile
		}
		p.safely("picker sheet", func() {
			old := el.Value()
			_ = el.SetValue(value)
			if el.Value() == old {
				return
			}
			p.dirty = true
			in := dom.NewEvent("input", true, false)
			in.Composed = true
			ds.dispatch(el, in)
			if ds.current() {
				ds.dispatch(el, dom.NewEvent("change", true, false))
			}
		})
	})
}
