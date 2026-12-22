package svg

import (
	"image/color"
	"testing"
)

// An SVG image without viewBox is laid out at its intrinsic size and scaled
// to the destination per axis (real-site survey: rust-lang/archlinux logos).
func TestImageWithoutViewBoxScaled(t *testing.T) {
	const rect = `<rect width="20" height="10" fill="lime"/>`
	none := color.NRGBA{}
	// 40x20 intrinsic, rendered at 80x80: x scale 2, y scale 4
	img := render(t, `<svg xmlns="http://www.w3.org/2000/svg" width="40" height="20">`+rect+`</svg>`, 80, 80)
	wantPx(t, img, 38, 38, lime, 2)
	wantPx(t, img, 42, 38, none, 2)
	wantPx(t, img, 38, 42, none, 2)
	// with a viewBox, preserveAspectRatio (meet) applies: 80x40 centred
	img = render(t, `<svg xmlns="http://www.w3.org/2000/svg" width="40" height="20" viewBox="0 0 40 20">`+rect+`</svg>`, 80, 80)
	wantPx(t, img, 38, 38, lime, 2)
	wantPx(t, img, 38, 18, none, 2)
	wantPx(t, img, 38, 42, none, 2)
	// only width known: x scaled, y laid out at the destination height
	img = render(t, `<svg xmlns="http://www.w3.org/2000/svg" width="40">`+rect+`</svg>`, 80, 80)
	wantPx(t, img, 38, 8, lime, 2)
	wantPx(t, img, 38, 12, none, 2)
	// no intrinsic size: not scaled
	img = render(t, `<svg xmlns="http://www.w3.org/2000/svg">`+rect+`</svg>`, 80, 80)
	wantPx(t, img, 18, 8, lime, 2)
	wantPx(t, img, 22, 8, none, 2)
}
