package engine

import (
	"image/color"
	"testing"

	"browser/profile"
)

// TestPrefersColorSchemeSwitch: prefers-color-scheme follows
// SetPrefersDark live, in style sheets and matchMedia (with change
// events), and forced dark mode also reports dark.
func TestPrefersColorSchemeSwitch(t *testing.T) {
	s := newServer(t, map[string]string{"/p": `<!doctype html><style>
body{margin:0;background:rgb(250,250,250)}
@media (prefers-color-scheme: dark){body{background:rgb(0,0,90)}}
</style><body><script>
window.L=[];
var mq=matchMedia('(prefers-color-scheme: dark)');
mq.addEventListener('change',function(e){L.push('change:'+e.matches+':'+e.media)});
mq.onchange=function(e){L.push('onchange:'+e.matches)};
matchMedia('(prefers-color-scheme: light)').addListener(function(e){L.push('light:'+e.matches)});
</script>`})
	tp := newWebPage(t)
	tp.load(s.URL + "/p")
	wantJS(t, tp, `[mq.matches, matchMedia('(prefers-color-scheme: light)').matches]`, `[false,true]`)
	if c := tp.pixel(400, 300); c != (color.RGBA{250, 250, 250, 255}) {
		t.Fatalf("light page pixel %v", c)
	}
	tp.SetPrefersDark(true)
	tp.idle()
	tp.waitPixel("dark style sheet", 400, 300, color.RGBA{0, 0, 90, 255})
	wantJS(t, tp, `mq.matches`, `true`)
	wantJS(t, tp, `L.join()`, `"change:true:(prefers-color-scheme: dark),onchange:true,light:false"`)
	tp.SetPrefersDark(false)
	tp.idle()
	tp.waitPixel("light again", 400, 300, color.RGBA{250, 250, 250, 255})
	wantJS(t, tp, `L.length+':'+mq.matches`, `"6:false"`)
	// forced dark reports dark too
	tp.SetForcedDark(true)
	tp.idle()
	wantJS(t, tp, `mq.matches`, `true`)
}

// TestPrefersDarkConfig: the initial preference comes from Config.
func TestPrefersDarkConfig(t *testing.T) {
	tp := newWebPage(t, func(c *Config) { c.PrefersDark = true })
	tp.load(`data:text/html,<script>document.title=matchMedia("(prefers-color-scheme: dark)").matches</script>`)
	wantJS(t, tp, `document.title`, `"true"`)
}

// TestColorSchemeDarkUADefaults: a page that opts into dark gets a dark
// canvas, light text, dark form controls; one that does not stays light
// whatever the preference.
func TestColorSchemeDarkUADefaults(t *testing.T) {
	const controls = `<body style="margin:0"><input type=checkbox id=c style="position:absolute;left:10px;top:10px;width:40px;height:40px;margin:0">
<input id=t style="position:absolute;left:100px;top:10px;width:150px;height:30px">`
	cases := []struct {
		name        string
		page        string
		prefersDark bool
		dark        bool
	}{
		{"meta dark", `<meta name=color-scheme content=dark>` + controls, false, true},
		{"css light dark, prefers dark", `<style>:root{color-scheme:light dark}</style>` + controls, true, true},
		{"css light dark, prefers light", `<style>:root{color-scheme:light dark}</style>` + controls, false, false},
		{"no opt-in, prefers dark", controls, true, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newServer(t, map[string]string{"/p": `<!doctype html>` + c.page})
			tp := newTestPage(t, false, func(cfg *Config) { cfg.PrefersDark = c.prefersDark })
			tp.load(s.URL + "/p")
			canvas := tp.pixel(400, 300)
			box := tp.pixel(30, 30)    // checkbox interior
			field := tp.pixel(200, 25) // text field background
			if c.dark {
				if canvas != (color.RGBA{0x12, 0x12, 0x12, 255}) {
					t.Errorf("canvas %v, want #121212", canvas)
				}
				if box != (color.RGBA{0x3b, 0x3b, 0x3b, 255}) {
					t.Errorf("checkbox %v, want #3b3b3b", box)
				}
				if field != (color.RGBA{0x3b, 0x3b, 0x3b, 255}) {
					t.Errorf("field %v, want #3b3b3b", field)
				}
			} else {
				white := color.RGBA{255, 255, 255, 255}
				if canvas != white || box != white || field != white {
					t.Errorf("light page: canvas %v checkbox %v field %v", canvas, box, field)
				}
			}
		})
	}
}

// TestInternalPagesDark: the internal pages follow prefers-color-scheme
// (color-scheme: light dark plus their own dark rules).
func TestInternalPagesDark(t *testing.T) {
	for _, u := range []string{"about:history", "about:bookmarks", "about:settings", "about:downloads"} {
		for _, dark := range []bool{false, true} {
			prof := profile.OpenInMemory()
			tp := newTestPage(t, false, withProfile(prof), func(c *Config) { c.PrefersDark = dark })
			tp.load(u)
			// bottom left: body background below the content
			c := tp.pixel(5, 590)
			if dark && c != (color.RGBA{32, 33, 36, 255}) || !dark && (c.R < 240 || c.G < 240 || c.B < 240) {
				t.Errorf("%s dark=%v: background %v", u, dark, c)
			}
		}
	}
	// error pages too
	tp := newWebPage(t, func(c *Config) { c.PrefersDark = true })
	tp.load("http://127.0.0.1:1/") // connection refused: error page
	if c := tp.pixel(5, 590); c != (color.RGBA{32, 33, 36, 255}) {
		t.Errorf("error page dark background %v", c)
	}
}
