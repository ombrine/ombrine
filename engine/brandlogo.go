package engine

import (
	htmltemplate "html/template"
	"strings"

	"browser/internal/brand"
)

// The product logo on the brand surfaces (about:welcome, about:version):
// the lockup (icon and wordmark) inlined as SVG from internal/brand, so
// it needs no fetch and follows the page's colour scheme. Following the
// logo's notes (internal/brand/assets/README.md) only the lettering
// changes in dark mode: Ink to Vellum, the i dot Tide to Sea glass; the
// fish and its disc stay as drawn.
//
// The welcome page also takes its accents from the logo's palette
// (welcomepage.go); the general browser chrome and the other internal
// pages keep theirs (proposal for the chrome: ui/TODO.md).

// logoLockup is the lockup as inline SVG: class "logo" on the root,
// "wm" on the wordmark group and "dot" on the i dot, for brandCSS.
var logoLockup = htmltemplate.HTML(inlineLockup(brand.SVG("lockup")))

// Lockup size on the pages: 48 px high (the lockup's aspect ratio is
// 728:150, so 233 px wide, above the 144 px minimum width).
const (
	logoLockupW = "233"
	logoLockupH = "48"
)

func inlineLockup(src []byte) string {
	s := strings.TrimSpace(string(src))
	if !strings.HasPrefix(s, "<svg ") {
		return ""
	}
	// Inline SVG needs no namespace declaration (and the pages carry no
	// URL at all). The logo is decorative: the pages' headings name the
	// product.
	s = strings.Replace(s, ` xmlns="http://www.w3.org/2000/svg"`, "", 1)
	s = strings.Replace(s, "<svg ", `<svg class="logo" aria-hidden="true" width="`+logoLockupW+`" height="`+logoLockupH+`" `, 1)
	s = strings.Replace(s, `<g transform="translate(172 14)">`, `<g transform="translate(172 14)" class="wm">`, 1)
	s = strings.Replace(s, `<path fill="#248D91"`, `<path class="dot" fill="#248D91"`, 1)
	return s
}

// brandCSS styles the logo; the space around it is a quarter of the
// disc's diameter (the logo's clear space).
const brandCSS = `
.brand{margin:0 0 20px;padding:12px 0}
svg.logo{display:block;width:233px;height:48px}
svg.logo .wm path{fill:#102B40}
svg.logo .wm path.dot{fill:#248D91}
@media (prefers-color-scheme: dark){
:root svg.logo .wm path{fill:#FFF7E6}
:root svg.logo .wm path.dot{fill:#85E6D0}
}
`
