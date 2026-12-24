package webapi

import "strings"

// EditCommandHost is an optional Host extension running the editing
// commands of document.execCommand at the selection of the focused text
// control or editing host (the engine owns editing): insertText,
// insertHTML, delete, forwardDelete, and undo/redo of the user's edit
// history. supported reports whether cmd (lower case) is one of them; ok
// is execCommand's result (false when nothing is editable there, or
// nothing to undo).
type EditCommandHost interface {
	ExecEditCommand(cmd, value string) (ok, supported bool)
}

// EditCommandQuerier is an optional EditCommandHost extension answering
// queryCommandEnabled for undo and redo (whether the edit history has a
// step to undo or redo for the focused control or editing host).
type EditCommandQuerier interface {
	EditCommandEnabled(cmd string) bool
}

// editCommands are the commands EditCommandHost runs.
var editCommands = map[string]bool{"inserttext": true, "inserthtml": true, "delete": true, "forwarddelete": true,
	"undo": true, "redo": true}

// execEditCommand runs an editing command through the host; handled is
// false for commands it does not implement.
func (w *Window) execEditCommand(cmd, value string) (ok, handled bool) {
	cmd = strings.ToLower(cmd)
	h, has := w.host.(EditCommandHost)
	if !has || !editCommands[cmd] {
		return false, false
	}
	if len(value) > maxClipboardText {
		value = value[:maxClipboardText]
	}
	return h.ExecEditCommand(cmd, value)
}

// editCommandEnabled answers queryCommandEnabled for a supported editing
// command: undo and redo ask the host, the others are always enabled.
func (w *Window) editCommandEnabled(cmd string) bool {
	switch strings.ToLower(cmd) {
	case "undo", "redo":
		if q, ok := w.host.(EditCommandQuerier); ok {
			return q.EditCommandEnabled(strings.ToLower(cmd))
		}
		return false
	}
	return true
}

// editCommandSupported answers queryCommandSupported for the editing
// commands.
func (w *Window) editCommandSupported(cmd string) bool {
	_, has := w.host.(EditCommandHost)
	return has && editCommands[strings.ToLower(cmd)]
}
