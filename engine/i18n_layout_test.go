package engine

import (
	"image/png"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode"

	"browser/dom"
	"browser/internal/i18n"
	"browser/profile"
)

// about:settings, a network error page and the other internal pages in
// every UI language and the pseudo-locale, at the default window width and at phone width: the page
// is in the language (lang attribute, translated text) and nothing makes
// it wider than the window (long French and Spanish labels wrap instead
// of overflowing). With I18N_SHOT_DIR set, full-page screenshots are
// written there (i18n-<page>-<lang>-<width>.png) for review; pixel goldens
// are not committed because the text depends on each host's fonts.
func TestI18nInternalPagesLayout(t *testing.T) {
	old := i18n.Current()
	t.Cleanup(func() { i18n.SetLanguage(old) })
	dead, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Skip(err)
	}
	deadURL := "http://" + dead.Addr().String() + "/"
	dead.Close()

	pages := []struct {
		name, url string
		want      map[i18n.Lang]string // a string the page must show
	}{
		{"settings", "about:settings", map[i18n.Lang]string{i18n.French: "Langue d’Ombrine", i18n.Spanish: "Idioma de Ombrine"}},
		{"neterror", deadURL, nil},
		{"history", "about:history", nil},
		{"bookmarks", "about:bookmarks", nil},
		{"downloads", "about:downloads", nil},
		{"newtab", "about:newtab", nil},
		{"welcome", "about:welcome", nil},
		{"version", "about:version", nil},
		{"help", "about:help", nil},
		{"ombrine", "about:ombrine", map[i18n.Lang]string{i18n.French: "Tambourine", i18n.Spanish: "Tamborilea"}},
		{"passwords", "about:passwords", nil},
	}
	english := map[string]string{}
	enW := map[string]float64{} // the English page widths: wider pages than these are the translation's doing
	for _, l := range append(append([]i18n.Lang(nil), i18n.Languages...), i18n.Pseudo) {
		i18n.SetLanguage(l)
		for _, w := range []int{1280, 400} {
			for _, pg := range pages {
				prof := profile.OpenInMemory()
				tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.Width, c.Height = w, 800 })
				tp.load(pg.url)
				var docW float64
				var lang, title, text string
				tp.do(func(d *Doc) {
					if lt := d.Layout(); lt != nil {
						docW, _ = lt.DocumentSize()
					}
					if root := d.Document().DocumentElement(); root != nil {
						lang, _ = root.GetAttribute("lang")
					}
					title = d.Document().Title()
					text = docText0(d)
				})
				where := pg.name + "/" + string(l) + "/" + itoa(w)
				if l == i18n.English && w == 1280 {
					english[pg.name] = title
				}
				key := pg.name + "/" + itoa(w)
				if l == i18n.English {
					enW[key] = docW
				}
				if docW > float64(w)+1 {
					if l == i18n.English || docW <= enW[key]+1 {
						t.Logf("%s: page is %.0f px wide in a %d px window, as in English", where, docW, w)
					} else if l == i18n.Pseudo {
						t.Logf("%s: page is %.0f px wide in a %d px window (pseudo-locale)", where, docW, w)
					} else {
						t.Errorf("%s: page is %.0f px wide in a %d px window: a long label does not wrap", where, docW, w)
					}
				}
				if lang != "" && lang != l.Tag() {
					t.Errorf("%s: <html lang=%q>, want %q", where, lang, l.Tag())
				}
				if s := pg.want[l]; s != "" && !strings.Contains(text, s) {
					t.Errorf("%s: page lacks %q", where, s)
				}
				if l != i18n.English && l != i18n.Pseudo {
					if title == "" || title == english[pg.name] && pg.name == "neterror" {
						t.Errorf("%s: title %q is not translated", where, title)
					}
				}
				if l == i18n.Pseudo && w == 1280 && testing.Verbose() {
					if left := plainEnglishRuns(tp); len(left) > 0 {
						t.Logf("%s: %d text runs without pseudo-locale accents (untranslated?): %q", where, len(left), left[:min(len(left), 12)])
					}
				}
				if dir := os.Getenv("I18N_SHOT_DIR"); dir != "" {
					if img, err := tp.Snapshot(true); err == nil {
						if f, err := os.Create(filepath.Join(dir, "i18n-"+pg.name+"-"+string(l)+"-"+itoa(w)+".png")); err == nil {
							png.Encode(f, img)
							f.Close()
						}
					}
				}
			}
		}
	}
}

// plainEnglishRuns returns visible text nodes of tp's page with two or
// more Latin letters and none of the pseudo-locale's accented ones: text
// that does not come from a message (sample values, site names and URLs
// included).
func plainEnglishRuns(tp *testPage) []string {
	var out []string
	tp.do(func(d *Doc) {
		d.Document().Walk(func(n *dom.Node) bool {
			if n.IsHTMLElement("script") || n.IsHTMLElement("style") || n.IsHTMLElement("option") {
				return false
			}
			if n.Type != dom.TextNode {
				return true
			}
			s := strings.TrimSpace(n.Data)
			letters, accented := 0, false
			for _, r := range s {
				if r < 128 && unicode.IsLetter(r) {
					letters++
				} else if r > 127 && unicode.IsLetter(r) {
					accented = true
				}
			}
			if letters >= 2 && !accented && !strings.Contains(s, "://") && !strings.Contains(s, ".") {
				out = append(out, s)
			}
			return true
		})
	})
	return out
}

// Every settings section has a translatable title (TitleMsg), so the
// sidebar, headings and search are in the UI language: a section
// registered without one would show its English Title everywhere.
func TestI18nSettingsSectionTitles(t *testing.T) {
	registerDownloadSettings.Do(func() { RegisterSettingsSection(downloadSettingsSection()) })
	for _, s := range settingsSections() {
		if strings.HasPrefix(s.ID, "zz-") { // test sections
			continue
		}
		if s.TitleMsg.ID == "" {
			t.Errorf("settings section %q (%q) has no TitleMsg", s.ID, s.Title)
		}
	}
}
