package webapi

import "strings"

// EditCommandHost is an optional Host extension running the editing
// commands of document.execCommand at the selection of the focused text
// control or editing host (the engine owns editing): insertText,
// insertHTML, delete and forwardDelete. supported reports whether cmd
// (lower case) is one of them; ok is execCommand's result (false when
// nothing is editable there).
type EditCommandHost interface {
	ExecEditCommand(cmd, value string) (ok, supported bool)
}

// editCommands are the commands EditCommandHost runs.
var editCommands = map[string]bool{"inserttext": true, "inserthtml": true, "delete": true, "forwarddelete": true}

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

// editCommandSupported answers queryCommandSupported for the editing
// commands.
func (w *Window) editCommandSupported(cmd string) bool {
	_, has := w.host.(EditCommandHost)
	return has && editCommands[strings.ToLower(cmd)]
}
