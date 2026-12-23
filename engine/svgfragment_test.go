package engine

import (
	"image/color"
	"net/http"
	"net/http/httptest"
	"testing"
)

// TestSVGImageFragment: an SVG image URL's fragment naming a <view>
// (sprite.svg#icon) shows that view in <img>, CSS backgrounds and
// mask-image, as in Chromium (franceinfo.fr's icon sprite drew the whole
// sheet).
func TestSVGImageFragment(t *testing.T) {
	const sprite = `<svg xmlns="http://www.w3.org/2000/svg" width="20" height="10" viewBox="0 0 20 10"><view id="red" viewBox="0 0 10 10"/><rect x="0" y="0" width="10" height="10" fill="#ff0000"/><view id="blue" viewBox="10 0 10 10"/><rect x="10" y="0" width="10" height="10" fill="#0000ff"/></svg>`
	const page = `<!doctype html><style>body{margin:0} div,img{position:absolute;top:0;width:40px;height:40px}</style>
<img src="s.svg#blue" style="left:0">
<div style="left:50px;background:url(s.svg#red) 0 0/100% 100%"></div>
<div style="left:100px;background:#00ff00;mask-image:url(s.svg#blue);mask-size:100% 100%;mask-repeat:no-repeat"></div>
<img src="s.svg#svgView(viewBox(10,0,10,10))" style="left:150px">
<img src="s.svg" style="left:200px">`
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/s.svg" {
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Write([]byte(sprite))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		w.Write([]byte(page))
	}))
	t.Cleanup(s.Close)
	tp := newTestPage(t, false, func(c *Config) { c.OnFrame = nil })
	tp.load(s.URL + "/")
	red := color.RGBA{255, 0, 0, 255}
	blue := color.RGBA{0, 0, 255, 255}
	green := color.RGBA{0, 255, 0, 255}
	for _, c := range []struct {
		x, y int
		want color.RGBA
	}{
		{5, 5, blue}, {35, 35, blue}, // img #blue fills the box
		{55, 5, red}, {85, 35, red}, // background #red
		{105, 5, green}, {135, 35, green}, // mask #blue: opaque everywhere
		{155, 5, blue}, {185, 35, blue}, // svgView(viewBox(...))
		{205, 20, red}, {235, 20, blue}, // no fragment: the whole sheet
	} {
		if got := tp.pixel(c.x, c.y); got != c.want {
			t.Errorf("pixel (%d,%d) = %v, want %v", c.x, c.y, got, c.want)
		}
	}
}
