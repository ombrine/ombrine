// The chrome is drawn by the browser itself (no toolkit): the tab strip or
// vertical tabs (vtabs.go), the toolbar (toolbar_layout.go is the only
// place that positions it) with the omnibox, JavaScript button and pin,
// content blocker shield and site information, menus and popups, the find
// bar, dialogs (authentication, permissions, passkeys, passwords, print
// preview), the downloads panel, the assistant side panel and the
// about:inspect tooling.
//
// Entry point: Run(Config) opens the first window and runs the browser
// until it is closed; cmd/browser calls it inside platform.RunMain. Each
// window is a Browser with its own UI goroutine (the windows of a run
// share the profile, loader and fonts, windows.go); each tab owns an
// engine.Page whose
// frames arrive through engine.Config.OnFrame and are composited with the
// chrome before the platform window presents them. Private windows,
// containers, session restore and the first-run page are wired here; the
// cross-package contracts are in ARCHITECTURE.md (Toolbar layout, Private
// windows, Vertical tabs).
package ui
