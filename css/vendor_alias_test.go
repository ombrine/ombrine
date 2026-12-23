package css

import "testing"

// The property names and aliases match Chromium 156's: no -moz-, -o- or
// -ms- aliases and no Safari-only -webkit- properties, which pages use to
// sniff the browser (Leaflet: "'OTransition' in style" means Opera 12, no
// 3D transforms; "@supports (-webkit-touch-callout: none)" means iOS
// Safari on stripe/notion/vercel).
func TestChromiumPropertyNames(t *testing.T) {
	notChrome := []string{
		"-o-transition", "-o-transform", "-o-animation", "-o-animation-name", "-moz-transform", "-moz-transition",
		"-moz-transition-duration", "-moz-animation", "-moz-box-sizing", "-moz-appearance", "-moz-user-select",
		"-moz-column-count", "-moz-columns", "-moz-border-radius", "-moz-box-shadow", "-moz-margin-start",
		"-moz-osx-font-smoothing", "-moz-tab-size", "-ms-transform", "-ms-flex", "-ms-flex-direction",
		"-ms-flex-positive", "-ms-user-select", "-ms-overflow-style", "-ms-filter", "-ms-hyphens",
		"-webkit-touch-callout", "-webkit-overflow-scrolling", "-webkit-hyphens", "-webkit-backdrop-filter",
		"-webkit-text-decoration", "-webkit-text-decoration-line", "-webkit-text-decoration-skip",
		"-webkit-mask-mode", "-webkit-justify-items", "-webkit-justify-self", "-webkit-column-fill",
		"-webkit-box-lines", "-webkit-highlight", "behavior", "speak-as", "font-width", "color-adjust",
		"hanging-punctuation", "word-space-transform", "text-decoration-skip", "mask-border-source",
		"mask-position-x", "mask-position-y",
	}
	for _, n := range notChrome {
		if IsKnownProperty(n) {
			t.Errorf("IsKnownProperty(%q) = true; Chromium has no such property", n)
		}
		if SupportsDeclarationText(n, "initial") {
			t.Errorf("CSS.supports(%q, initial) = true", n)
		}
	}
	chrome := []string{
		"-webkit-transform", "-webkit-transition", "-webkit-animation-name", "-webkit-box-orient",
		"-webkit-line-clamp", "-webkit-user-select", "-webkit-appearance", "-webkit-font-smoothing",
		"-webkit-tap-highlight-color", "-webkit-mask-position-x", "-webkit-justify-content",
		"-webkit-column-count", "-webkit-opacity", "-webkit-writing-mode", "-webkit-logical-width",
		"-webkit-border-before", "-webkit-border-end-color", "-webkit-font-feature-settings",
		"-epub-writing-mode", "-epub-caption-side", "mask-position", "hyphens", "backdrop-filter",
	}
	for _, n := range chrome {
		if !IsKnownProperty(n) {
			t.Errorf("IsKnownProperty(%q) = false; Chromium has it", n)
		}
	}
	// declarations Chromium drops are dropped here too
	if d := ParseDeclarations("-moz-transform: rotate(1deg); -o-transition: none; -webkit-touch-callout: none"); len(d) != 0 {
		t.Errorf("non-Chromium declarations kept: %v", d)
	}
}

func TestSupportsChromiumValues(t *testing.T) {
	for _, c := range []struct {
		cond string
		want bool
	}{
		{"(-webkit-touch-callout: none)", false},
		{"(font: -apple-system-body)", false},
		{"(font: -webkit-small-control)", true},
		{"(font: -webkit-mini-control)", true},
		{"(font: caption)", true},
		{"(-webkit-appearance: -apple-pay-button)", false},
		{"(appearance: push-button)", false},
		{"(appearance: none)", true},
		{"(-webkit-appearance: textfield)", true},
		{"(appearance: base-select)", true},
		{"(-webkit-hyphens: none)", false},
		{"(-webkit-hyphens: none) and (not (margin-trim: block))", false},
		{"not (-webkit-appearance: -apple-pay-button)", true},
		{"at-rule(@media)", true},
		{"at-rule( @supports )", true},
		{"at-rule(@MEDIA)", true},
		{"at-rule(@keyframes)", true},
		{"at-rule(@-webkit-keyframes)", true},
		{"at-rule(@-moz-keyframes)", false},
		{"at-rule(@charset)", false},
		{"at-rule(@foo)", false},
		{"at-rule(media)", false},
		{"at-rule(@media screen)", false},
		{"at-rule(@media) and (color: red)", true},
		{"not at-rule(@foo)", true},
		// legacy value aliases Chromium rejects
		{"(display: -ms-flexbox)", false},
		{"(display: -ms-grid)", false},
		{"(display: -moz-box)", false},
		{"(display: -webkit-box)", true},
		{"(display: -webkit-inline-flex)", true},
		{"(cursor: -moz-grab)", false},
		{"(cursor: hand)", false},
		{"(cursor: -webkit-grab)", true},
		{"(text-align: -moz-center)", false},
		{"(text-align: -webkit-center)", true},
		{"(white-space: -moz-pre-wrap)", false},
		{"(white-space: -webkit-nowrap)", false},
		{"(user-select: -moz-none)", false},
		{"(image-rendering: -moz-crisp-edges)", false},
		{"(image-rendering: -webkit-optimize-contrast)", true},
		{"(overflow: -moz-scrollbars-none)", false},
		{"(overflow: overlay)", true},
		{"(width: -webkit-fill-available)", true},
		{"(width: -webkit-fit-content)", true},
		{"(background-image: -moz-linear-gradient(red, blue))", false},
		{"(background-image: -webkit-linear-gradient(red, blue))", true},
		{"(position: -webkit-sticky)", false},
	} {
		sc, ok := ParseSupportsCondition(c.cond)
		if got := ok && sc.Eval(); got != c.want {
			t.Errorf("@supports %s = %v, want %v", c.cond, got, c.want)
		}
	}
}
