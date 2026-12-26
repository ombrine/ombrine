package ui

import (
	"browser/internal/i18n"
	"browser/platform"
)

// Copilot key support (Shift+Super+F23 on Linux, Shift+Win+F23 on Windows).
//
// Many laptops map a dedicated Copilot key to KEY_LEFTMETA +
// KEY_LEFTSHIFT + KEY_F23. When an Ombrine window has focus, the key runs
// the browser command chosen in about:settings (default: toggle the AI
// assistant side panel, opening its setup state if no model provider is
// configured). New customizable commands can be added in one place in
// copilotCommands below.

const (
	copilotActionAssistant     = "assistant"
	copilotActionAddress       = "address"
	copilotActionNewTab        = "new-tab"
	copilotActionPrivateWindow = "private-window"
	copilotActionFind          = "find"
	copilotActionTabSearch     = "tab-search"
	copilotActionNone          = "none"
)

// browserCommand is an existing browser action that can be bound to a
// customizable key (currently the Copilot key).
type browserCommand struct {
	id    string
	label i18n.Msg
	run   func(b *Browser) // nil for "Do nothing"
}

// copilotCommands is populated in init so its command callbacks do not
// form a package-variable initialization cycle with Browser.handleKey.
var copilotCommands []browserCommand

func init() {
	copilotCommands = []browserCommand{
		{
			id:    copilotActionAssistant,
			label: i18n.M("copilot.action_assistant", "Open the AI assistant"),
			run:   func(b *Browser) { b.toggleAssistant() },
		},
		{
			id:    copilotActionAddress,
			label: i18n.M("copilot.action_address", "Focus the address bar"),
			run:   func(b *Browser) { b.focusAddress() },
		},
		{
			id:    copilotActionNewTab,
			label: i18n.M("copilot.action_new_tab", "New tab"),
			run:   func(b *Browser) { b.openNewTab() },
		},
		{
			id:    copilotActionPrivateWindow,
			label: i18n.M("copilot.action_private_window", "New private window"),
			run: func(b *Browser) {
				if b.canOpenPrivateTabs() {
					b.openNewPrivateTab()
				} else {
					_, _ = b.openPrivateWindow()
				}
			},
		},
		{
			id:    copilotActionFind,
			label: i18n.M("copilot.action_find", "Find in page"),
			run:   func(b *Browser) { b.openFindBar() },
		},
		{
			id:    copilotActionTabSearch,
			label: i18n.M("copilot.action_tab_search", "Search open tabs"),
			run: func(b *Browser) {
				if b.tx.search != nil {
					b.closeTabOverlays()
				} else {
					b.openTabSearch()
				}
			},
		},
		{
			id:    copilotActionNone,
			label: i18n.M("copilot.action_none", "Do nothing"),
		},
	}
}

// copilotCommandByID resolves a stored command ID ("" and unknown values
// fall back to the default, Open the AI assistant).
func copilotCommandByID(id string) browserCommand {
	if id == "" {
		return copilotCommands[0]
	}
	for _, c := range copilotCommands {
		if c.id == id {
			return c
		}
	}
	return copilotCommands[0]
}

// copilotValidID reports whether id names a known Copilot key command.
func copilotValidID(id string) bool {
	for _, c := range copilotCommands {
		if c.id == id {
			return true
		}
	}
	return false
}

// copilotActionOptions builds the <select> options for about:settings.
func copilotActionOptions(cur string) []assistOption {
	active := copilotCommandByID(cur).id
	opts := make([]assistOption, 0, len(copilotCommands))
	for _, c := range copilotCommands {
		opts = append(opts, assistOption{V: c.id, L: c.label.String(), Sel: c.id == active})
	}
	return opts
}

// isCopilotKey reports whether e is the Copilot key chord
// (Shift+Meta+F23). On Linux, standard xkeyboard-config inet maps <FK23>
// (evdev 193) to XF86TouchpadOff (Key=="Unidentified", Code=="F23"), so
// match either Key=="F23" or Code=="F23". Lock modifiers (CapsLock,
// NumLock) are ignored.
func isCopilotKey(e platform.KeyEvent) bool {
	if e.Key != "F23" && e.Code != "F23" {
		return false
	}
	m := e.Mods
	return m.Shift() && m.Meta() && !m.Ctrl() && !m.Alt() && m&platform.ModAltGraph == 0
}

// copilotCommand returns the command configured for the Copilot key.
func (b *Browser) copilotCommand() browserCommand {
	ps := b.mainPrefs()
	if ps == nil {
		return copilotCommands[0]
	}
	return copilotCommandByID(ps.Get().CopilotKey)
}

// copilotBound reports whether e is the Copilot key and has an active
// action configured (i.e. not set to "Do nothing").
func (b *Browser) copilotBound(e platform.KeyEvent) bool {
	return isCopilotKey(e) && b.copilotCommand().run != nil
}

// copilotShortcut handles the Copilot key chord; true if consumed.
// Like other browser-reserved shortcuts, a bound Copilot key never
// reaches web pages and cannot be prevented by page scripts.
func (b *Browser) copilotShortcut(e platform.KeyEvent) bool {
	if !isCopilotKey(e) {
		return false
	}
	cmd := b.copilotCommand()
	if cmd.run == nil {
		return false
	}
	if !e.Repeat {
		// Move keyboard focus out of the assistant panel when running a
		// non-assistant command from inside it.
		if cmd.id != copilotActionAssistant && b.as != nil && b.as.focus {
			b.as.focus = false
			b.as.dirty = true
		}
		cmd.run(b)
	}
	return true
}
