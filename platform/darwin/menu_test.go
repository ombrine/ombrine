package darwin

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"browser/internal/product"
	"browser/platform/internal/ptypes"
)

func findItem(t *testing.T, menus []menuDef, title string) menuItem {
	t.Helper()
	for _, m := range menus {
		for _, it := range m.Items {
			if it.Title == title {
				return it
			}
		}
	}
	t.Fatalf("no menu item %q", title)
	return menuItem{}
}

func TestAppMenus(t *testing.T) {
	menus := appMenus(product.Name)
	var titles []string
	for _, m := range menus {
		titles = append(titles, m.Title)
	}
	if got := strings.Join(titles, "|"); got != product.Name+"|File|Edit|View|History|Bookmarks|Window|Help" {
		t.Fatalf("menus %s", got)
	}
	for _, title := range []string{"About " + product.Name, "Hide " + product.Name, "Quit " + product.Name} {
		findItem(t, menus, title)
	}
	if it := findItem(t, menus, "Settings…"); it.Key != "," || !it.shortcutItem() {
		t.Fatalf("Settings %+v", it)
	}
	if it := findItem(t, menus, "Quit "+product.Name); it.Action != "terminate:" || it.Key != "q" {
		t.Fatalf("Quit %+v", it)
	}
	if it := findItem(t, menus, "About "+product.Name); it.Command != ptypes.CommandAbout {
		t.Fatalf("About %+v", it)
	}
	// every key equivalent is unique (per modifier set)
	seen := map[string]string{}
	for _, m := range menus {
		for _, it := range m.Items {
			if it.Key == "" {
				continue
			}
			k := fmt.Sprintf("%q/%x", it.Key, it.modifierMask())
			if prev, dup := seen[k]; dup {
				t.Errorf("%q and %q share a key equivalent", prev, it.Title)
			}
			seen[k] = it.Title
			if it.shortcutItem() {
				if _, _, ok := menuShortcutEvents(it); !ok {
					t.Errorf("%q: no key event for %q", it.Title, it.Key)
				}
			}
		}
	}
}

func TestMenuShortcutEvents(t *testing.T) {
	menus := appMenus("x")
	down, up, ok := menuShortcutEvents(findItem(t, menus, "New Tab"))
	if !ok || down.Key != "t" || down.Code != "KeyT" || down.Mods != ptypes.ModMeta || !down.Down || up.Down {
		t.Fatalf("New Tab: %+v %+v", down, up)
	}
	down, _, _ = menuShortcutEvents(findItem(t, menus, "Reopen Closed Tab"))
	if down.Key != "T" || down.Mods != ptypes.ModMeta|ptypes.ModShift {
		t.Fatalf("Reopen: %+v", down)
	}
	down, _, _ = menuShortcutEvents(findItem(t, menus, "Settings…"))
	if down.Key != "," || down.Code != "Comma" {
		t.Fatalf("Settings: %+v", down)
	}
	down, _, _ = menuShortcutEvents(findItem(t, menus, "Back"))
	if down.Key != "[" || down.Code != "BracketLeft" {
		t.Fatalf("Back: %+v", down)
	}
	down, _, _ = menuShortcutEvents(findItem(t, menus, "Select Next Tab"))
	if down.Key != "Tab" || down.Mods != ptypes.ModCtrl {
		t.Fatalf("Next tab: %+v", down)
	}
	if _, _, ok := menuShortcutEvents(findItem(t, menus, "Copy")); ok {
		t.Fatal("Copy is an AppKit action, not a synthesized shortcut")
	}
}

func TestDragEventFrom(t *testing.T) {
	urls := []dropURL{
		{File: true, Path: "/Users/a/notes.txt"},
		{File: true, Path: "relative/x"},      // not absolute: dropped
		{File: true, Path: "/Users/a/../b/c"}, // cleaned
		{File: true, Path: "/bad\x00path"},    // NUL: dropped
		{URL: "https://example.com/\x01x"},    // control chars filtered
		{URL: strings.Repeat("u", 9000)},      // too long
	}
	e := dragEventFrom(ptypes.DragDrop, 3, 4, ptypes.ModAlt, false, urls, strings.Repeat("é", maxDropTextBytes))
	if !e.HasFiles || len(e.Files) != 2 || e.Files[0] != "/Users/a/notes.txt" || e.Files[1] != "/Users/b/c" {
		t.Fatalf("files %q", e.Files)
	}
	if len(e.URIs) != 1 || e.URIs[0] != "https://example.com/x" {
		t.Fatalf("uris %q", e.URIs)
	}
	if len(e.Text) > maxDropTextBytes || e.X != 3 || e.Y != 4 || e.Mods != ptypes.ModAlt {
		t.Fatalf("event %d %d %d %v", len(e.Text), e.X, e.Y, e.Mods)
	}
	many := make([]dropURL, ptypes.MaxDragFiles+10)
	for i := range many {
		many[i] = dropURL{File: true, Path: "/f"}
	}
	if e := dragEventFrom(ptypes.DragDrop, 0, 0, 0, true, many, ""); len(e.Files) != ptypes.MaxDragFiles {
		t.Fatalf("files not bounded: %d", len(e.Files))
	}
}

func TestEventQueueCoalescesDragOver(t *testing.T) {
	q := newIdleQueue(16)
	q.push(ptypes.DragEvent{Kind: ptypes.DragEnter})
	q.push(ptypes.DragEvent{Kind: ptypes.DragOver, X: 1})
	q.push(ptypes.DragEvent{Kind: ptypes.DragOver, X: 2})
	q.push(ptypes.DragEvent{Kind: ptypes.DragDrop, X: 3})
	q.mu.Lock()
	n := len(q.items)
	last := q.items[1].(ptypes.DragEvent)
	q.mu.Unlock()
	if n != 3 || last.X != 2 {
		t.Fatalf("queue %d items, over at %d", n, last.X)
	}
}

func TestPanelExtensions(t *testing.T) {
	got := panelExtensions([]ptypes.FileFilter{{Patterns: []string{"*.PDF", "*.tar.gz"}}, {Patterns: []string{"*.pdf"}}})
	if strings.Join(got, ",") != "pdf,tar.gz" {
		t.Fatalf("extensions %q", got)
	}
	for _, fs := range [][]ptypes.FileFilter{nil, {{Patterns: []string{"*.png", "*"}}}, {{Patterns: []string{"a*b"}}}, {{Patterns: []string{"*./x"}}}} {
		if got := panelExtensions(fs); got != nil {
			t.Errorf("%+v: %q, want any file", fs, got)
		}
	}
}

func TestCleanDialogPaths(t *testing.T) {
	got := cleanDialogPaths([]string{"/a/b/../c", "rel", "", "/x\x00y", "/ok"})
	if strings.Join(got, ",") != "/a/c,/ok" {
		t.Fatalf("paths %q", got)
	}
}

func TestDialogSet(t *testing.T) {
	var s dialogSet
	cancelled := 0
	done, ok := s.add(func() { cancelled++ })
	if !ok {
		t.Fatal("add refused")
	}
	_, _ = s.add(func() { cancelled++ })
	done() // the first dialog ended normally
	s.closeAll()
	if cancelled != 1 {
		t.Fatalf("cancelled %d, want 1", cancelled)
	}
	if _, ok := s.add(func() {}); ok {
		t.Fatal("add after close must fail")
	}
}

func TestOnceReply(t *testing.T) {
	ch := make(chan int, 4)
	r := onceReply(func(v int, err error) { ch <- v })
	r(1, nil)
	r(2, nil)
	if v := <-ch; v != 1 {
		t.Fatalf("got %d", v)
	}
	select {
	case v := <-ch:
		t.Fatalf("second reply ran: %d", v)
	default:
	}
}

func TestQuarantineURLs(t *testing.T) {
	for in, want := range map[string]string{
		"https://user:pw@example.com/a.zip?x=1": "https://example.com/a.zip?x=1",
		"http://example.com/":                   "http://example.com/",
		"data:text/plain,hi":                    "",
		"blob:https://example.com/uuid":         "",
		"javascript:alert(1)":                   "",
		"":                                      "",
	} {
		if got := quarantineURL(in); got != want {
			t.Errorf("quarantineURL(%q) = %q, want %q", in, got, want)
		}
	}
	if got := whereFroms("https://a.example/f.dmg", "https://a.example/page"); len(got) != 2 || got[1] != "https://a.example/page" {
		t.Fatalf("whereFroms %q", got)
	}
	if got := whereFroms("blob:x", ""); got != nil {
		t.Fatalf("whereFroms of a blob %q", got)
	}
	v := quarantineValue("browser;go\n", time.Unix(0x6b2c3191, 0))
	if v != "0081;6b2c3191;browsergo;" {
		t.Fatalf("value %q", v)
	}
}

// TestOptionalMenuItem: File › New Regular Window is an optional command
// item, hidden until the UI shows it; unknown names are ignored.
func TestOptionalMenuItem(t *testing.T) {
	menus := appMenus(product.Name)
	it := findItem(t, menus, "New Regular Window")
	if it.Command != ptypes.CommandNewRegularWindow || !it.Optional || it.Key != "" {
		t.Fatalf("New Regular Window %+v", it)
	}
	if menuItemShown(it) {
		t.Fatal("optional item shown before the UI asked")
	}
	if !menuItemShown(findItem(t, menus, "New Window")) {
		t.Fatal("a plain item is hidden")
	}
	if !setMenuShown(ptypes.CommandNewRegularWindow, true) || !menuItemShown(it) {
		t.Fatal("ShowMenuCommand(true) did not show the item")
	}
	if setMenuShown(ptypes.CommandNewRegularWindow, true) {
		t.Error("showing it again reported a change")
	}
	if !setMenuShown(ptypes.CommandNewRegularWindow, false) || menuItemShown(it) {
		t.Fatal("ShowMenuCommand(false) did not hide the item")
	}
	if setMenuShown("no-such-command", true) || setMenuShown(ptypes.CommandAbout, false) {
		t.Error("an unknown or non-optional command was accepted")
	}
}
