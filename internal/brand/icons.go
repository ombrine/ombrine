package brand

import (
	"bytes"
	"embed"
	"image"
	"image/png"
	"slices"
	"strconv"
)

// The product's logo, "Rising tide" (assets/README.md): PNG renderings
// of the app icon for window, taskbar and file icons, the macOS tile for
// the app bundle and the Dock, and the SVG sources. Each group is its own
// embed.FS so that a binary only carries the groups it uses (the linker
// drops unreferenced variables).

//go:embed assets/favicon-16.png assets/icon-*.png
var iconFS embed.FS

//go:embed assets/macos-*.png
var macFS embed.FS

//go:embed assets/*.svg
var svgFS embed.FS

var (
	iconSizes    = []int{16, 24, 32, 48, 64, 128, 256, 512, 1024}
	macIconSizes = []int{16, 32, 64, 128, 256, 512, 1024}
)

// IconSizes returns the sizes, in pixels and ascending, of the app icon
// PNGs (IconPNG).
func IconSizes() []int { return slices.Clone(iconSizes) }

// MacIconSizes returns the sizes, ascending, of the macOS tile PNGs
// (MacIconPNG).
func MacIconSizes() []int { return slices.Clone(macIconSizes) }

// IconPNG returns the app icon as a size×size PNG, or nil if size is not
// one of IconSizes. 16 is the dedicated favicon drawing (larger eye,
// pixel-aligned); from 24 up it is the full icon. The fish sits on a
// round ink disc with a transparent surround.
func IconPNG(size int) []byte {
	if !slices.Contains(iconSizes, size) {
		return nil
	}
	name := "assets/icon-" + strconv.Itoa(size) + ".png"
	if size == 16 {
		name = "assets/favicon-16.png"
	}
	b, err := iconFS.ReadFile(name)
	if err != nil {
		return nil
	}
	return b
}

// MacIconPNG returns the macOS app tile (rounded square with its margin,
// as macOS icons are drawn) as a size×size PNG, or nil if size is not one
// of MacIconSizes.
func MacIconPNG(size int) []byte {
	if !slices.Contains(macIconSizes, size) {
		return nil
	}
	b, err := macFS.ReadFile("assets/macos-" + strconv.Itoa(size) + ".png")
	if err != nil {
		return nil
	}
	return b
}

// Icon returns the app icon decoded at exactly size×size, or nil if size
// is not one of IconSizes.
func Icon(size int) image.Image { return decode(IconPNG(size)) }

// MacIcon returns the macOS tile decoded at size×size, or nil.
func MacIcon(size int) image.Image { return decode(MacIconPNG(size)) }

// IconAtLeast returns the smallest app icon of at least size pixels (the
// largest one if size is bigger than all), for callers that scale it down
// to a size between the listed ones.
func IconAtLeast(size int) image.Image {
	for _, n := range iconSizes {
		if n >= size {
			return Icon(n)
		}
	}
	return Icon(iconSizes[len(iconSizes)-1])
}

// SVG returns one of the logo's SVG sources by name, or nil:
//
//	icon            the app icon (fish on the ink disc), 1024 units
//	favicon-16      the 16 px drawing
//	icon-mono       one-ink version (both fills recoloured together)
//	icon-macos      macOS tile with its margin
//	icon-android-fg, icon-android-bg  adaptive icon layers
//	wordmark, wordmark-dark  the lettering (Ink; Vellum for dark surfaces)
//	lockup, lockup-dark      icon and wordmark side by side
func SVG(name string) []byte {
	b, err := svgFS.ReadFile("assets/" + name + ".svg")
	if err != nil {
		return nil
	}
	return b
}

func decode(b []byte) image.Image {
	if b == nil {
		return nil
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		return nil
	}
	return img
}
