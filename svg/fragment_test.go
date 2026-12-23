package svg

import (
	"image/color"
	"testing"
)

const fragSprite = `<svg xmlns="http://www.w3.org/2000/svg" width="20" height="10" viewBox="0 0 20 10">
<style>.s{display:none}.s:target{display:inline}</style>
<view id="red" viewBox="0 0 10 10"/><rect x="0" y="0" width="10" height="10" fill="#ff0000"/>
<view id="blue" viewBox="10 0 10 10"/><rect x="10" y="0" width="10" height="10" fill="#0000ff"/>
<g id="stack" class="s"><rect x="0" y="0" width="20" height="10" fill="#00ff00"/></g>
</svg>`

// TestApplyFragment: an SVG image URL's fragment selects a <view>
// (sprite.svg#icon), an svgView(...) specification, or a :target element,
// as in Chromium.
func TestApplyFragment(t *testing.T) {
	red := color.NRGBA{255, 0, 0, 255}
	blue := color.NRGBA{0, 0, 255, 255}
	green := color.NRGBA{0, 255, 0, 255}
	for _, tc := range []struct {
		frag        string
		left, right color.NRGBA
	}{
		{"", red, blue},
		{"blue", blue, blue},
		{"red", red, red},
		{"svgView(viewBox(10,0,10,10))", blue, blue},
		{"svgView(viewBox(10%200%2010%2010);preserveAspectRatio(none))", blue, blue},
		{"svgView(viewBox(10,0,10))", red, blue}, // malformed: ignored
		{"svgView(bogus(1))", red, blue},         // unknown item: ignored
		{"stack", green, green},                  // :target
		{"nosuch", red, blue},
	} {
		doc := parseSVG(t, fragSprite)
		ApplyFragment(doc, tc.frag)
		img := RenderDocument(doc, 20, 20, nil)
		if l, r := px(img, 5, 10), px(img, 15, 10); l != tc.left || r != tc.right {
			t.Errorf("#%s: left %v right %v, want %v %v", tc.frag, l, r, tc.left, tc.right)
		}
	}
	// a view without preserveAspectRatio resets the root's to the default;
	// with one, it overrides the root's
	doc := parseSVG(t, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10" preserveAspectRatio="none"><view id="v" viewBox="0 0 10 10"/><view id="w" viewBox="0 0 10 10" preserveAspectRatio="xMinYMin"/><rect width="10" height="10" fill="#0000ff"/></svg>`)
	ApplyFragment(doc, "v")
	if img := RenderDocument(doc, 40, 20, nil); px(img, 5, 10) == blue || px(img, 15, 10) != blue {
		t.Errorf("#v: want xMidYMid meet (blue only in the middle square)")
	}
	doc = parseSVG(t, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10" preserveAspectRatio="none"><view id="w" viewBox="0 0 10 10" preserveAspectRatio="xMinYMin"/><rect width="10" height="10" fill="#0000ff"/></svg>`)
	ApplyFragment(doc, "w")
	if img := RenderDocument(doc, 40, 20, nil); px(img, 5, 10) != blue || px(img, 25, 10) == blue {
		t.Errorf("#w: want xMinYMin meet (blue only in the left square)")
	}
}
