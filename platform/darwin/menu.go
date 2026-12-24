package darwin

// The menu bar's contents (no build tag: unit-tested on every OS).
// app_darwin.go builds the NSMenus from this table.
//
// Items that stand for a browser keyboard shortcut deliver that
// shortcut's KeyEvent (the original key press when chosen with the key
// equivalent, a synthesized ⌘-key pair when picked with the mouse), so
// the application handles menu and keyboard the same way and needs no
// menu-specific code. Items without a shortcut send a CommandEvent;
// standard AppKit items (Hide, Quit, Minimize...) use AppKit's own
// actions.

import (
	"strings"
	"sync"

	"browser/internal/i18n"
	"browser/platform/internal/ptypes"
)

// menuItem is one item of a menu (a separator when Title is "").
type menuItem struct {
	Title string
	// Key is the key equivalent: a lowercase character ("t", ",", "["),
	// "\t" for Tab. Command is implied unless NoCmd.
	Key   string
	Shift bool
	Alt   bool
	Ctrl  bool
	NoCmd bool
	// Action is an AppKit selector sent to the first responder
	// ("terminate:", "performMiniaturize:"). Empty: the item delivers its
	// shortcut (Key...) as a KeyEvent, or Command.
	Action  string
	Command string // CommandEvent name (Action and Key empty)
	// Optional items (Command only) start hidden; the UI shows them with
	// Window.ShowMenuCommand.
	Optional bool
}

// menuDef is one menu of the menu bar.
type menuDef struct {
	Title string
	Role  string // "app", "window" (setWindowsMenu:), "help" (setHelpMenu:) or ""
	Items []menuItem
}

var menuSep = menuItem{}

// appMenus returns the menu bar for the product name. The shortcuts are
// the browser's (ui/browser.go shortcut, accelerator ⌘ on macOS).
func appMenus(name string) []menuDef {
	return []menuDef{
		{Title: name, Role: "app", Items: []menuItem{
			{Title: i18n.T("darwin_menu.about", "About {name}", "name", name), Command: ptypes.CommandAbout},
			menuSep,
			{Title: i18n.T("darwin_menu.settings", "Settings…"), Key: ","},
			menuSep,
			{Title: i18n.T("darwin_menu.hide", "Hide {name}", "name", name), Key: "h", Action: "hide:"},
			{Title: i18n.T("darwin_menu.hide_others", "Hide Others"), Key: "h", Alt: true, Action: "hideOtherApplications:"},
			{Title: i18n.T("darwin_menu.show_all", "Show All"), Action: "unhideAllApplications:"},
			menuSep,
			{Title: i18n.T("darwin_menu.quit", "Quit {name}", "name", name), Key: "q", Action: "terminate:"},
		}},
		{Title: i18n.T("darwin_menu.menu_file", "File"), Items: []menuItem{
			{Title: i18n.T("darwin_menu.new_tab", "New Tab"), Key: "t"},
			{Title: i18n.T("darwin_menu.new_window", "New Window"), Key: "n"},
			{Title: i18n.T("darwin_menu.new_private_window", "New Private Window"), Key: "n", Shift: true},
			{Title: i18n.T("darwin_menu.new_regular_window", "New Regular Window"), Command: ptypes.CommandNewRegularWindow, Optional: true},
			{Title: i18n.T("darwin_menu.reopen_closed_tab", "Reopen Closed Tab"), Key: "t", Shift: true},
			{Title: i18n.T("darwin_menu.open_location", "Open Location…"), Key: "l"},
			menuSep,
			{Title: i18n.T("darwin_menu.close_tab", "Close Tab"), Key: "w"},
			{Title: i18n.T("darwin_menu.close_window", "Close Window"), Key: "w", Shift: true, Action: "performClose:"},
			menuSep,
			{Title: i18n.T("darwin_menu.save_page_as", "Save Page As…"), Key: "s"},
			menuSep,
			{Title: i18n.T("darwin_menu.print", "Print…"), Key: "p"},
		}},
		{Title: i18n.T("darwin_menu.menu_edit", "Edit"), Items: []menuItem{
			// the edit actions of editActions (keymap.go), handled by the view
			{Title: i18n.T("darwin_menu.undo", "Undo"), Key: "z", Action: "undo:"},
			{Title: i18n.T("darwin_menu.redo", "Redo"), Key: "z", Shift: true, Action: "redo:"},
			menuSep,
			{Title: i18n.T("darwin_menu.cut", "Cut"), Key: "x", Action: "cut:"},
			{Title: i18n.T("darwin_menu.copy", "Copy"), Key: "c", Action: "copy:"},
			{Title: i18n.T("darwin_menu.paste", "Paste"), Key: "v", Action: "paste:"},
			{Title: i18n.T("darwin_menu.select_all", "Select All"), Key: "a", Action: "selectAll:"},
			menuSep,
			{Title: i18n.T("darwin_menu.find", "Find…"), Key: "f"},
			{Title: i18n.T("darwin_menu.find_next", "Find Next"), Key: "g"},
		}},
		{Title: i18n.T("darwin_menu.menu_view", "View"), Items: []menuItem{
			{Title: i18n.T("darwin_menu.always_show_bookmarks_bar", "Always Show Bookmarks Bar"), Key: "b", Shift: true},
			menuSep,
			{Title: i18n.T("darwin_menu.reload_page", "Reload Page"), Key: "r"},
			menuSep,
			{Title: i18n.T("darwin_menu.actual_size", "Actual Size"), Key: "0"},
			{Title: i18n.T("darwin_menu.zoom_in", "Zoom In"), Key: "="},
			{Title: i18n.T("darwin_menu.zoom_out", "Zoom Out"), Key: "-"},
			menuSep,
			{Title: i18n.T("darwin_menu.dark_mode_for_pages", "Dark Mode for Pages"), Key: "d", Shift: true},
			{Title: i18n.T("darwin_menu.enter_full_screen", "Enter Full Screen"), Key: "f", Ctrl: true, Action: "toggleFullScreen:"},
			menuSep,
			{Title: i18n.T("darwin_menu.view_source", "View Source"), Key: "u"},
			{Title: i18n.T("darwin_menu.developer_tools", "Developer Tools"), Key: "i", Alt: true},
			{Title: i18n.T("darwin_menu.ai_assistant", "AI Assistant"), Key: "y", Shift: true},
		}},
		{Title: i18n.T("darwin_menu.menu_history", "History"), Items: []menuItem{
			{Title: i18n.T("darwin_menu.back", "Back"), Key: "["},
			{Title: i18n.T("darwin_menu.forward", "Forward"), Key: "]"},
			menuSep,
			{Title: i18n.T("darwin_menu.show_all_history", "Show All History"), Key: "y"},
		}},
		{Title: i18n.T("darwin_menu.menu_bookmarks", "Bookmarks"), Items: []menuItem{
			{Title: i18n.T("darwin_menu.bookmark_this_page", "Bookmark This Page…"), Key: "d"},
			{Title: i18n.T("darwin_menu.bookmark_manager", "Bookmark Manager"), Key: "o", Shift: true},
		}},
		{Title: i18n.T("darwin_menu.menu_window", "Window"), Role: "window", Items: []menuItem{
			{Title: i18n.T("darwin_menu.minimize", "Minimize"), Key: "m", Action: "performMiniaturize:"},
			{Title: i18n.T("darwin_menu.zoom_window", "Zoom"), Action: "performZoom:"},
			menuSep,
			{Title: i18n.T("darwin_menu.select_next_tab", "Select Next Tab"), Key: "\t", Ctrl: true, NoCmd: true},
			{Title: i18n.T("darwin_menu.select_previous_tab", "Select Previous Tab"), Key: "\t", Ctrl: true, Shift: true, NoCmd: true},
			menuSep,
			{Title: i18n.T("darwin_menu.downloads", "Downloads"), Key: "j"},
			menuSep,
			{Title: i18n.T("darwin_menu.bring_all_to_front", "Bring All to Front"), Action: "arrangeInFront:"},
		}},
		{Title: i18n.T("darwin_menu.menu_help", "Help"), Role: "help", Items: []menuItem{
			{Title: i18n.T("darwin_menu.help_item", "{name} Help", "name", name), Command: ptypes.CommandHelp},
		}},
	}
}

// NSEventModifierFlags of an item's key equivalent.
func (it menuItem) modifierMask() uint64 {
	var m uint64
	if !it.NoCmd {
		m |= flagCommand
	}
	if it.Shift {
		m |= flagShift
	}
	if it.Alt {
		m |= flagOption
	}
	if it.Ctrl {
		m |= flagControl
	}
	return m
}

// shortcutItem reports whether the item delivers its shortcut as a
// KeyEvent (no AppKit action, no command).
func (it menuItem) shortcutItem() bool {
	return it.Title != "" && it.Action == "" && it.Command == "" && it.Key != ""
}

// keyCodeFor returns the kVK_* code of a key-equivalent character on the
// ANSI layout.
func keyCodeFor(key string) (uint16, bool) {
	if key == "\t" {
		return kvkTab, true
	}
	code := ""
	switch {
	case len(key) == 1 && key[0] >= 'a' && key[0] <= 'z':
		code = "Key" + strings.ToUpper(key)
	case len(key) == 1 && key[0] >= '0' && key[0] <= '9':
		code = "Digit" + key
	default:
		code = map[string]string{",": "Comma", ".": "Period", "=": "Equal", "-": "Minus",
			"[": "BracketLeft", "]": "BracketRight", ";": "Semicolon", "/": "Slash"}[key]
	}
	if code == "" {
		return 0, false
	}
	for kc, c := range domCodes {
		if c == code {
			return kc, true
		}
	}
	return 0, false
}

// menuShortcutEvents returns the KeyEvent pair a shortcut item delivers
// when picked with the mouse.
func menuShortcutEvents(it menuItem) (down, up ptypes.KeyEvent, ok bool) {
	if !it.shortcutItem() {
		return down, up, false
	}
	kc, ok := keyCodeFor(it.Key)
	if !ok {
		return down, up, false
	}
	down = ptypes.KeyEvent{Key: it.Key, Code: domCodes[kc], Mods: ModsFromFlags(it.modifierMask()), Down: true, Keycode: uint32(kc)}
	if it.Key == "\t" {
		down.Key = "Tab"
	}
	if it.Shift && len(it.Key) == 1 && it.Key[0] >= 'a' && it.Key[0] <= 'z' {
		down.Key = strings.ToUpper(it.Key) // as a real ⇧⌘ press reports it
	}
	up = down
	up.Down = false
	return down, up, true
}

// menuShown records which optional command items the UI has shown
// (ShowMenuCommand); buildMenu and the main-thread update read it.
var menuShown = struct {
	sync.Mutex
	m map[string]bool
}{m: map[string]bool{}}

// optionalCommand reports whether name is an optional item of the menu
// bar.
func optionalCommand(name string) bool {
	for _, d := range appMenus("") {
		for _, it := range d.Items {
			if it.Optional && it.Command == name {
				return true
			}
		}
	}
	return false
}

// setMenuShown records whether optional item name is shown; it reports
// whether that changed (false for unknown names).
func setMenuShown(name string, show bool) bool {
	if !optionalCommand(name) {
		return false
	}
	menuShown.Lock()
	defer menuShown.Unlock()
	if menuShown.m[name] == show {
		return false
	}
	menuShown.m[name] = show
	return true
}

// menuItemShown reports whether item it is visible.
func menuItemShown(it menuItem) bool {
	if !it.Optional {
		return true
	}
	menuShown.Lock()
	defer menuShown.Unlock()
	return menuShown.m[it.Command]
}
