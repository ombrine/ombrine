//go:build darwin && !ios

package darwin

import "browser/platform/internal/ptypes"

// Menu bar actions of the view (first responder): the items of
// menuActions (app_darwin.go buildMenu) by tag.

func menuViewMethods() []method {
	return []method{
		{"browserGoMenuShortcut:", viewMenuShortcut, "v@:@"},
		{"browserGoMenuCommand:", viewMenuCommand, "v@:@"},
	}
}

func menuActionFor(sender uintptr) (menuItem, bool) {
	if sender == 0 {
		return menuItem{}, false
	}
	tag := int64(msg(sender, "tag"))
	if tag < 0 || tag >= int64(len(menuActions)) {
		return menuItem{}, false
	}
	return menuActions[tag], true
}

// viewMenuShortcut delivers the item's shortcut: the key press itself
// when the key equivalent triggered the item, else a synthesized pair.
func viewMenuShortcut(self, cmd, sender uintptr) {
	defer recoverCallback("browserGoMenuShortcut:")
	w := windowFor(self)
	it, ok := menuActionFor(sender)
	if w == nil || !ok {
		return
	}
	if cur := msg(app.nsApp, "currentEvent"); cur != 0 && msg(cur, "type") == nsEventTypeKeyDown {
		w.keyDown(self, cur, true)
		return
	}
	if down, up, ok := menuShortcutEvents(it); ok {
		w.q.push(down)
		w.q.push(up)
	}
}

func viewMenuCommand(self, cmd, sender uintptr) {
	defer recoverCallback("browserGoMenuCommand:")
	w := windowFor(self)
	it, ok := menuActionFor(sender)
	if w == nil || !ok || it.Command == "" {
		return
	}
	w.q.push(ptypes.CommandEvent{Name: it.Command})
}

// ShowMenuCommand implements ptypes.MenuCommandShower: it shows or hides
// the optional menu bar item sending CommandEvent{name} (File › New
// Regular Window). The menu bar is the application's, so the call is not
// tied to w.
func (w *Window) ShowMenuCommand(name string, show bool) {
	if !setMenuShown(name, show) {
		return
	}
	mainAsync(func() {
		if item := menuOptional[name]; item != 0 {
			msg(item, "setHidden:", !show)
		}
	})
}

var _ ptypes.MenuCommandShower = (*Window)(nil)
