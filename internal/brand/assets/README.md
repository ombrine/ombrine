# Ombrine logo: "Rising tide"

A sea-glass fish rises through an ink disc. The disc evokes the initial O
and the shade of the name; the fish's tail fin is copper. The artwork was made for this project and is licensed like the
rest of the repository (Apache-2.0, see LICENSE at the root).

## Files

| File | Use |
|---|---|
| `icon.svg` | App icon source (fish on the ink disc, transparent surround) |
| `favicon-16.svg` | Dedicated 16 px drawing: larger, pixel-aligned eye |
| `icon-mono.svg` | One-ink version: recolour both fills together |
| `icon-macos.svg` | macOS tile, margin included |
| `icon-android-fg.svg`, `icon-android-bg.svg` | Adaptive icon layers: stack at matching bounds, let the launcher mask the background |
| `wordmark.svg`, `wordmark-dark.svg` | Hand-drawn lettering for light and dark surfaces |
| `lockup.svg`, `lockup-dark.svg` | Icon and wordmark side by side |
| `favicon-16.png`, `icon-{24,32,48,64,128,256,512,1024}.png` | App icon renderings (16 px is the favicon drawing) |
| `macos-{16,32,64,128,256,512,1024}.png` | macOS tile renderings (app bundle .icns, Dock) |

`internal/brand/icons.go` embeds them (`brand.IconPNG`, `brand.Icon`,
`brand.MacIconPNG`, `brand.SVG`). The PNGs are renderings of the SVGs
(librsvg); re-render all sizes if a source changes. The `-dark` variants
differ only in the lettering colours (Vellum, i dot in Sea glass).

## Palette

| Colour | Hex | Role |
|---|---|---|
| Ink | `#102B40` | Shade, eye, light-theme lettering |
| Tide | `#248D91` | Wordmark accent (i dot) |
| Sea glass | `#85E6D0` | Fish, dark-theme accent |
| Copper | `#FFB577` | Tail fin |
| Vellum | `#FFF7E6` | Reading surface, dark-theme lettering |

## Usage

- **Small sizes:** use the favicon drawing at 16 px and the full icon from
  24 px up.
- **Spacing:** leave a quarter of the disc diameter clear around standalone
  marks and lockups outside fixed app slots. Keep the lockup at least
  144 px wide and the wordmark at least 112 px wide.
- **Themes:** keep the full-colour fish unchanged. On dark surfaces change
  only the lettering from Ink to Vellum and the i dot from Tide to Sea
  glass. In the one-ink version the whole fish, tail included, is a
  cutout over the disc.
- **Platforms:** the macOS tile includes its margin. On Android the fish
  sits within a centred circle 66% of the canvas width.
