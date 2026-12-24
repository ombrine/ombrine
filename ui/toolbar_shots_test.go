package ui

import (
	"fmt"
	"image"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/contentblock"
	"browser/profile"
)

// TestToolbarScreenshots writes the toolbar at several window widths,
// display scales and themes to $TOOLBAR_SHOT_DIR (skipped without it):
// the visual check of the toolbar layout (toolbar_layout.go).
func TestToolbarScreenshots(t *testing.T) {
	dir := os.Getenv("TOOLBAR_SHOT_DIR")
	if dir == "" {
		t.Skip("TOOLBAR_SHOT_DIR not set")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(`<title>Example page</title><body style="margin:0;background:#f4f4f4"><img src="http://ads.test/a.png" width=1 height=1><script>1</script><p>content</p>`))
	}))
	defer srv.Close()
	type cfg struct {
		w       int
		scale   float64
		private bool
	}
	cases := []cfg{{700, 1, false}, {900, 1, false}, {1400, 1, false}, {900, 1.5, false}, {900, 2, false}, {520, 1, false}, {700, 1, true}}
	for _, c := range cases {
		prof := profile.OpenInMemory()
		prof.Prefs().SetJavaScriptDefault(false)
		pol := contentblock.PolicyFromPrefs(prof.Prefs())
		svc := contentblock.New(contentblock.Options{Rules: "||ads.test^\n", Policy: &pol})
		h := int(float64(130) * c.scale)
		win := newFancy(int(float64(c.w)*c.scale), h, c.scale)
		b, done := startMenuUI(t, Config{Window: win, Home: srv.URL + "/", Profile: prof, Scripting: true, Quiet: true, ContentBlock: svc, Private: c.private})
		waitUntil(t, "page", func() bool { return strings.HasPrefix(win.Title(), "Example") })
		time.Sleep(300 * time.Millisecond)
		for _, th := range []string{profile.ThemeLight, profile.ThemeDark} {
			onUI(t, b, func() {
				b.jsui.hintOff = true
				b.setThemePref(th)
				b.dirtyCh = true
				b.render()
			})
			time.Sleep(100 * time.Millisecond)
			onUI(t, b, func() { b.dirtyCh = true; b.render() })
			name := fmt.Sprintf("toolbar-%d-x%g-%s", c.w, c.scale, th)
			if c.private {
				name += "-private"
			}
			img := win.Image()
			r := img.Bounds()
			r.Max.Y = int(float64(chromeH+4) * c.scale)
			writeShotPNG(t, filepath.Join(dir, name+".png"), img.SubImage(r))
		}
		onUI(t, b, func() { b.setThemePref(profile.ThemeSystem) })
		quitUI(t, win, done)
	}
}

func writeShotPNG(t *testing.T, path string, img image.Image) {
	f, err := os.Create(path)
	if err != nil {
		t.Log(err)
		return
	}
	defer f.Close()
	if err := png.Encode(f, img); err != nil {
		t.Log(err)
	}
}
