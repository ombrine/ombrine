package engine

import (
	"runtime"
	"strings"

	"browser/platform"
)

// Key bindings of text editing, shared by text controls (edit.go) and
// contenteditable (editable.go). editCommand turns a key press into an
// editing command for the platform's conventions:
//
//   - Windows/Linux (Chrome's): Ctrl is the accelerator (Ctrl+A/C/X/V,
//     Ctrl+Insert copy, Shift+Insert paste, Ctrl+Z undo, Ctrl+Y and
//     Ctrl+Shift+Z redo), Ctrl+arrows move by word, Ctrl+Home/End to the
//     text edges, Ctrl+Backspace/Delete delete a word; Alt+arrows are the
//     browser's (history).
//   - macOS (Chrome's, i.e. the Cocoa text system's): ⌘ is the accelerator
//     (⌘A/C/X/V, ⌘Z undo, ⇧⌘Z redo); ⌥←/→ move by word, ⌘←/→ to the line
//     edges, ⌘↑/↓ to the text edges, ⌥↑/↓ to the paragraph edges, ⌥⌫/⌥⌦
//     delete a word, ⌘⌫/⌘⌦ delete to the line edge; ↑/↓ in a single-line
//     field go to its start/end; and the Emacs bindings of Cocoa:
//     Ctrl+A/E paragraph start/end, Ctrl+F/B character forward/back,
//     Ctrl+N/P line down/up, Ctrl+D/H delete forward/backward, Ctrl+K
//     delete to the paragraph end. Plain Ctrl+C etc. do nothing there.
//
// Shift extends the selection for every movement. Keys with other
// modifier combinations are not editing commands (they reach the page's
// default actions, and the browser's shortcuts never get here).

// editOp is an editing command.
type editOp uint8

const (
	opNone editOp = iota
	opSelectAll
	opCopy
	opCut
	opPaste
	opUndo
	opRedo

	// caret movement (extend: Shift)
	opCharLeft
	opCharRight
	opWordLeft
	opWordRight
	opLineStart // visual line (Home/End, ⌘←/→)
	opLineEnd
	opParaStart // paragraph (⌥↑/↓, Ctrl+A/E on macOS)
	opParaEnd
	opDocStart // whole field / editing host
	opDocEnd
	opLineUp
	opLineDown

	// deletion (a selection is deleted as a whole)
	opDelBack
	opDelFwd
	opDelWordBack
	opDelWordFwd
	opDelLineStart
	opDelLineEnd
	opDelParaEnd // Ctrl+K on macOS
)

type editCmd struct {
	op     editOp
	extend bool // movement extends the selection
}

// isMove reports whether op moves the caret.
func (op editOp) isMove() bool { return op >= opCharLeft && op <= opLineDown }

// keymapMacDefault selects the macOS bindings (a variable for tests).
var keymapMacDefault = runtime.GOOS == "darwin"

// macKeys reports whether this page uses the macOS editing bindings
// (Page.plat.keymap overrides the build's OS: tests inject either).
func (p *Page) macKeys() bool {
	switch p.plat.keymap {
	case keymapMac:
		return true
	case keymapPC:
		return false
	}
	return keymapMacDefault
}

const (
	keymapOS  = iota // runtime.GOOS
	keymapMac        // macOS bindings
	keymapPC         // Windows/Linux bindings
)

// accel reports whether m is exactly the platform's accelerator for a
// shortcut key (⌘ on macOS, Ctrl elsewhere; Shift is the caller's).
func (p *Page) accel(m platform.Mods) bool {
	if p.macKeys() {
		return m.Meta() && !m.Ctrl() && !m.Alt()
	}
	return m.Ctrl() && !m.Alt()
}

// editCommand maps key press k to an editing command (opNone: not an
// editing key; typing, Enter and Tab are the caller's).
func editCommand(k platform.KeyEvent, mac bool) editCmd {
	shift := k.Mods.Shift()
	ctrl, alt, meta := k.Mods.Ctrl(), k.Mods.Alt(), k.Mods.Meta()
	key := k.Key
	if len(key) == 1 {
		key = strings.ToLower(key)
	}
	mv := func(op editOp) editCmd { return editCmd{op: op, extend: shift} }
	cmd := func(op editOp) editCmd { return editCmd{op: op} }
	switch {
	case !ctrl && !alt && !meta:
		switch key {
		case "ArrowLeft":
			return mv(opCharLeft)
		case "ArrowRight":
			return mv(opCharRight)
		case "ArrowUp":
			return mv(opLineUp)
		case "ArrowDown":
			return mv(opLineDown)
		case "Home":
			return mv(opLineStart)
		case "End":
			return mv(opLineEnd)
		case "Backspace":
			return cmd(opDelBack)
		case "Delete":
			return cmd(opDelFwd)
		case "Insert":
			if shift && !mac {
				return cmd(opPaste)
			}
		}
	case mac && meta && !ctrl && !alt:
		switch key {
		case "a":
			if !shift {
				return cmd(opSelectAll)
			}
		case "c":
			if !shift {
				return cmd(opCopy)
			}
		case "x":
			if !shift {
				return cmd(opCut)
			}
		case "v":
			return cmd(opPaste) // ⇧⌘V / ⌥⇧⌘V: paste and match style
		case "z":
			if shift {
				return cmd(opRedo)
			}
			return cmd(opUndo)
		case "ArrowLeft":
			return mv(opLineStart)
		case "ArrowRight":
			return mv(opLineEnd)
		case "ArrowUp":
			return mv(opDocStart)
		case "ArrowDown":
			return mv(opDocEnd)
		case "Backspace":
			return cmd(opDelLineStart)
		case "Delete":
			return cmd(opDelLineEnd)
		}
	case mac && alt && !ctrl && !meta:
		switch key {
		case "ArrowLeft":
			return mv(opWordLeft)
		case "ArrowRight":
			return mv(opWordRight)
		case "ArrowUp":
			return mv(opParaStart)
		case "ArrowDown":
			return mv(opParaEnd)
		case "Backspace":
			return cmd(opDelWordBack)
		case "Delete":
			return cmd(opDelWordFwd)
		}
	case mac && ctrl && !alt && !meta:
		// Cocoa's Emacs bindings
		switch key {
		case "a":
			return mv(opParaStart)
		case "e":
			return mv(opParaEnd)
		case "f":
			return mv(opCharRight)
		case "b":
			return mv(opCharLeft)
		case "n":
			return mv(opLineDown)
		case "p":
			return mv(opLineUp)
		case "d":
			if !shift {
				return cmd(opDelFwd)
			}
		case "h":
			if !shift {
				return cmd(opDelBack)
			}
		case "k":
			if !shift {
				return cmd(opDelParaEnd)
			}
		}
	case !mac && ctrl && !alt && !meta:
		switch key {
		case "a":
			if !shift {
				return cmd(opSelectAll)
			}
		case "c", "Insert":
			if !shift {
				return cmd(opCopy)
			}
		case "x":
			if !shift {
				return cmd(opCut)
			}
		case "v":
			return cmd(opPaste) // Ctrl+Shift+V: paste as plain text
		case "z":
			if shift {
				return cmd(opRedo)
			}
			return cmd(opUndo)
		case "y":
			if !shift {
				return cmd(opRedo)
			}
		case "ArrowLeft":
			return mv(opWordLeft)
		case "ArrowRight":
			return mv(opWordRight)
		case "Home":
			return mv(opDocStart)
		case "End":
			return mv(opDocEnd)
		case "Backspace":
			return cmd(opDelWordBack)
		case "Delete":
			return cmd(opDelWordFwd)
		}
	}
	return editCmd{}
}
