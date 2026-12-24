package ui

import (
	"browser/gfx"
	"browser/internal/i18n"
)

// Tab groups: coloured, named, collapsible sets of contiguous tabs, as in
// Chromium. A group exists while it has tabs (tabExt.group points to it);
// its chip in the tab strip collapses it on click and opens the group
// editor (groupeditor.go) on right click. Groups are saved with the
// session (tabsession.go).

type tabGroup struct {
	title     string
	color     int // index into groupColors
	collapsed bool
}

// maxGroupTitle bounds a group name (runes).
const maxGroupTitle = 64

// groupColors are Chromium's tab group colour names; the colours are
// theme tokens (colGroups, theme.go: light and dark variants).
var groupColors = []struct {
	name string
}{
	{"grey"}, {"blue"}, {"red"}, {"yellow"}, {"green"}, {"pink"}, {"purple"}, {"cyan"}, {"orange"},
}

// groupColorLabel is the colour's name shown to the user.
func groupColorLabel(i int) string {
	switch i {
	case 1:
		return i18n.T("tabgroups.color_blue", "Blue")
	case 2:
		return i18n.T("tabgroups.color_red", "Red")
	case 3:
		return i18n.T("tabgroups.color_yellow", "Yellow")
	case 4:
		return i18n.T("tabgroups.color_green", "Green")
	case 5:
		return i18n.T("tabgroups.color_pink", "Pink")
	case 6:
		return i18n.T("tabgroups.color_purple", "Purple")
	case 7:
		return i18n.T("tabgroups.color_cyan", "Cyan")
	case 8:
		return i18n.T("tabgroups.color_orange", "Orange")
	}
	return i18n.T("tabgroups.color_grey", "Grey")
}

func groupColor(i int) gfx.Solid {
	if i < 0 || i >= len(groupColors) {
		i = 0
	}
	return colGroups[i]
}

func groupColorIndex(name string) int {
	for i, c := range groupColors {
		if c.name == name {
			return i
		}
	}
	return 0
}

// groups returns the window's groups in tab order.
func (b *Browser) groups() []*tabGroup {
	var out []*tabGroup
	seen := map[*tabGroup]bool{}
	for _, t := range b.tabs {
		if g := t.x.group; g != nil && !seen[g] {
			seen[g] = true
			out = append(out, g)
		}
	}
	return out
}

// groupTabs returns the tabs of g.
func (b *Browser) groupTabs(g *tabGroup) []*tab {
	var out []*tab
	for _, t := range b.tabs {
		if t.x.group == g {
			out = append(out, t)
		}
	}
	return out
}

// nextGroupColor picks the least used colour (Chromium cycles through
// unused colours).
func (b *Browser) nextGroupColor() int {
	used := make([]int, len(groupColors))
	for _, g := range b.groups() {
		if g.color >= 0 && g.color < len(used) {
			used[g.color]++
		}
	}
	best := 1 // blue first, like Chromium
	for i := 1; i < len(used); i++ {
		if used[i] < used[best] {
			best = i
		}
	}
	if used[0] < used[best] {
		best = 0
	}
	return best
}

// addToNewGroup puts t in a new group and opens the group editor.
func (b *Browser) addToNewGroup(t *tab) *tabGroup {
	if b.tabIndex(t) < 0 {
		return nil
	}
	if t.x.pinned {
		b.setPinned(t, false)
	}
	g := &tabGroup{color: b.nextGroupColor()}
	t.x.group = g
	b.fixTabOrder()
	return g
}

// addToGroup moves t into g (to the end of g's tabs).
func (b *Browser) addToGroup(t *tab, g *tabGroup) {
	if b.tabIndex(t) < 0 || g == nil || t.x.group == g {
		return
	}
	members := b.groupTabs(g)
	if len(members) == 0 {
		return
	}
	if t.x.pinned {
		b.setPinned(t, false)
	}
	last := members[len(members)-1]
	i := b.tabIndex(t)
	cur := b.cur()
	rest := append(append([]*tab{}, b.tabs[:i]...), b.tabs[i+1:]...)
	j := b.indexIn(rest, last) + 1
	b.tabs = append(append(append([]*tab{}, rest[:j]...), t), rest[j:]...)
	t.x.group = g
	if k := b.tabIndex(cur); k >= 0 {
		b.active = k
	}
	b.fixTabOrder()
}

// removeFromGroup takes t out of its group (it moves after the group).
func (b *Browser) removeFromGroup(t *tab) {
	g := t.x.group
	if g == nil || b.tabIndex(t) < 0 {
		return
	}
	members := b.groupTabs(g)
	t.x.group = nil
	if last := members[len(members)-1]; last != t {
		i, cur := b.tabIndex(t), b.cur()
		rest := append(append([]*tab{}, b.tabs[:i]...), b.tabs[i+1:]...)
		j := b.indexIn(rest, last) + 1
		b.tabs = append(append(append([]*tab{}, rest[:j]...), t), rest[j:]...)
		if k := b.tabIndex(cur); k >= 0 {
			b.active = k
		}
	}
	b.fixTabOrder()
}

// ungroup removes the group, keeping its tabs.
func (b *Browser) ungroup(g *tabGroup) {
	for _, t := range b.tabs {
		if t.x.group == g {
			t.x.group = nil
		}
	}
	b.fixTabOrder()
}

// closeGroup closes every tab of g.
func (b *Browser) closeGroup(g *tabGroup) {
	b.closeTabsWhere(func(t *tab) bool { return t.x.group == g })
}

// toggleGroupCollapsed collapses or expands g. Collapsing the group of
// the active tab activates the nearest tab outside it (none: nothing
// happens, as a window always shows a tab).
func (b *Browser) toggleGroupCollapsed(g *tabGroup) {
	if g.collapsed {
		g.collapsed = false
		b.fixTabOrder()
		return
	}
	if t := b.cur(); t != nil && t.x.group == g {
		next := -1
		for d := 1; d < len(b.tabs) && next < 0; d++ {
			for _, k := range []int{b.active + d, b.active - d} {
				if k >= 0 && k < len(b.tabs) && b.tabs[k].x.group != g && !(b.tabs[k].x.group != nil && b.tabs[k].x.group.collapsed) {
					next = k
					break
				}
			}
		}
		if next < 0 {
			return
		}
		g.collapsed = true
		b.switchTab(next)
	} else {
		g.collapsed = true
	}
	b.fixTabOrder()
}

// newTabInGroup opens a new tab at the end of g.
func (b *Browser) newTabInGroup(g *tabGroup) {
	members := b.groupTabs(g)
	t := b.newTab("")
	if t == nil || len(members) == 0 {
		return
	}
	b.insertTabAfter(t, members[len(members)-1])
	b.loadNewTabPage(t) // newtab.go
	b.focusAddress()
}

// closeTabsWhere closes the tabs matching f (UI goroutine).
func (b *Browser) closeTabsWhere(f func(*tab) bool) {
	var victims []*tab
	for _, t := range b.tabs {
		if f(t) {
			victims = append(victims, t)
		}
	}
	for _, t := range victims {
		if i := b.tabIndex(t); i >= 0 && !b.quit {
			b.closeTab(i)
		}
	}
}
