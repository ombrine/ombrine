package ui

import (
	"fmt"
	"testing"

	"browser/internal/i18n"
)

// The chrome's fixed-width popups (the main menu, site information,
// shield, theme, toolbar and JavaScript menus) at the default window size
// and at phone width: every label fits its row in every language (French
// and Spanish run 20-30% longer than English, German more). The
// pseudo-locale (about 40% longer) is reported, not enforced. With
// UI_SHOT_DIR set, the open main menu is saved per language
// (i18n-menu-<lang>-<layout>.png).
func TestI18nPopupsFit(t *testing.T) {
	old := i18n.Current()
	t.Cleanup(func() { i18n.SetLanguage(old) })
	kinds := []struct {
		name string
		k    popupKind
	}{{"menu", popupMenu}, {"siteinfo", popupSiteInfo}, {"shield", popupShield}, {"theme", popupTheme}, {"toolbar", popupToolbar}, {"js", popupJS}}
	layouts := []struct {
		name         string
		w, h         int
		scale        float64
		touch, phone bool
	}{
		{"desktop", 1280, 870, 1, false, false}, // the default 1280x800 viewport plus the chrome
		{"phone", 800, 1600, 2, true, true},     // 400x800 dp at scale 2
	}
	for _, lay := range layouts {
		h := startTouch(t, lay.w, lay.h, lay.scale, lay.touch, Config{})
		for _, l := range append(append([]i18n.Lang(nil), i18n.Languages...), i18n.Pseudo) {
			i18n.SetLanguage(l)
			for _, k := range kinds {
				var over []string
				h.call(func() {
					if lay.phone != h.b.phoneLayout() {
						t.Fatalf("%s: phone layout %v", lay.name, h.b.phoneLayout())
					}
					h.b.openPopup(k.k, false)
					if h.b.popupOpen() {
						over = popupOverflow(h.b)
					}
				})
				if k.k == popupMenu {
					h.browseShot(fmt.Sprintf("i18n-menu-%s-%s.png", l, lay.name))
				}
				h.call(func() { h.b.closePopup() })
				for _, o := range over {
					if l == i18n.Pseudo {
						t.Logf("%s %s %s: %s", lay.name, l, k.name, o)
					} else {
						t.Errorf("%s %s %s: label clipped: %s", lay.name, l, k.name, o)
					}
				}
			}
		}
		i18n.SetLanguage(i18n.English) // the harness quits at cleanup
	}
}

// TestI18nSiteInfoPopupFitsOnHTTPS checks the site information popup
// while on an https:// page (which includes the Autoplay and Browser
// identity rows) in every language so labels are not truncated.
func TestI18nSiteInfoPopupFitsOnHTTPS(t *testing.T) {
	old := i18n.Current()
	t.Cleanup(func() { i18n.SetLanguage(old) })
	h := startTouch(t, 1280, 870, 1, false, Config{})
	for _, l := range i18n.Languages {
		i18n.SetLanguage(l)
		var over []string
		h.call(func() {
			t0 := h.b.cur()
			t0.url = "https://example.com/"
			h.b.openPopup(popupSiteInfo, false)
			if h.b.popupOpen() {
				over = popupOverflow(h.b)
			}
			h.b.closePopup()
		})
		for _, o := range over {
			t.Errorf("%s siteinfo(https): label clipped: %s", l, o)
		}
	}
	i18n.SetLanguage(i18n.English)
}

// popupOverflow returns the rows of the open popup whose label is wider
// than the space paintPopItem gives it (it would be elided).
func popupOverflow(b *Browser) []string {
	items := b.popupItems()
	_, rows := b.popupRect(items)
	p := b.painter(nil)
	var out []string
	for i, it := range items {
		if i >= len(rows) || it.label == "" {
			continue
		}
		row := rows[i]
		var avail float64
		switch it.kind {
		case itemAction, itemLink, itemRadio:
			hw := 0.0
			if it.sub {
				hw = 14
			}
			if it.hint != "" {
				hw += p.measure(it.hint)
			}
			avail = row.W() - 48 - hw
		case itemHeader:
			if it.id == "host" {
				continue // elided on purpose, keeping the domain
			}
			avail = row.W() - 32
		case itemSecurity:
			avail = row.W() - 58
		case itemZoom:
			avail = zoomParts(row)[0].Min.X - (row.Min.X + 16) - 4
		default:
			continue
		}
		if w := p.measure(it.label); w > avail+0.5 {
			out = append(out, fmt.Sprintf("%q is %.0f px, %.0f px available", it.label, w, avail))
		}
	}
	return out
}
