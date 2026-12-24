package ui

import (
	"strings"

	"browser/engine"
	"browser/internal/i18n"
)

// mediaMenuEntries adds the items of a right click on a video or audio
// element (engine.ContextMenu.Media), as Chromium: Loop and Show
// controls (checked when on), then Open in new tab, Save as and Copy
// address of the media. There is no picture-in-picture yet.
func (b *Browser) mediaMenuEntries(t *tab, m engine.ContextMenu, es []menuEntry) []menuEntry {
	md := m.Media
	if md == nil {
		return es
	}
	open, save, copyAddr := i18n.T("mediamenu.open_video", "Open video in new tab"), i18n.T("mediamenu.save_video", "Save video as…"), i18n.T("mediamenu.copy_video", "Copy video address")
	if !md.Video {
		open, save, copyAddr = i18n.T("mediamenu.open_audio", "Open audio in new tab"), i18n.T("mediamenu.save_audio", "Save audio as…"), i18n.T("mediamenu.copy_audio", "Copy audio address")
	}
	check := func(on bool, s string) string {
		if on {
			return "✓  " + s
		}
		return s
	}
	id, page := m.ID, t.page
	cmd := func(c string) func() { return func() { page.ContextCommand(id, c, "") } }
	if len(es) > 0 && !es[len(es)-1].sep {
		es = append(es, menuEntry{sep: true})
	}
	es = append(es,
		menuEntry{label: check(md.Loop, i18n.T("mediamenu.loop", "Loop")), act: cmd(engine.CmdMediaLoop)},
		menuEntry{label: check(md.Controls, i18n.T("mediamenu.show_controls", "Show controls")), act: cmd(engine.CmdMediaControls)},
	)
	if u := md.URL; u != "" {
		web := downloadableURL(u) && !strings.HasPrefix(u, "data:")
		es = append(es, menuEntry{sep: true},
			menuEntry{label: open, disabled: len(b.tabs) >= maxTabs || !web, act: func() {
				cur := b.active
				b.openTabFromTab(t, engine.NewTabRequest{URL: u, Initiator: m.FrameURL}) // jstier.go, containers.go
				if cur >= 0 && cur < len(b.tabs) {
					b.switchTab(cur) // background tab, as for images
				}
			}},
			menuEntry{label: save, disabled: b.dl.m == nil || !downloadableURL(u), act: func() { b.saveURL(u, m) }},
			menuEntry{label: copyAddr, disabled: b.clip == nil, act: func() { _ = b.clip.WriteClipboard(u) }},
		)
	}
	return append(es, menuEntry{sep: true})
}
