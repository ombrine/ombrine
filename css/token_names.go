package css

import "sync"

var (
	staticNamesOnce sync.Once
	staticNameTab   map[string]string
)

// staticNames returns the shared intern table of common CSS names: every
// property name and alias, the named colors and the keywords, units,
// functions, pseudo-classes and tag names in commonCSSNames. It is built
// once (after package init has registered the properties) and only read
// afterwards, so tokenizers on any goroutine may use it.
func staticNames() map[string]string {
	staticNamesOnce.Do(func() {
		m := make(map[string]string, len(propTable)+len(propAlias)+len(namedColors)+len(commonCSSNames))
		add := func(s string) {
			if len(s) <= 48 {
				m[s] = s
			}
		}
		for _, d := range propTable {
			if d != nil {
				add(d.name)
			}
		}
		for a := range propAlias {
			add(a)
		}
		for c := range namedColors {
			add(c)
		}
		for _, s := range commonCSSNames {
			add(s)
		}
		staticNameTab = m
	})
	return staticNameTab
}

var commonCSSNames = []string{
	// CSS-wide and common keywords
	"inherit", "initial", "unset", "revert", "revert-layer", "important",
	"auto", "none", "normal", "currentColor", "currentcolor", "transparent",
	"block", "inline", "inline-block", "inline-flex", "inline-grid", "flex", "grid", "contents",
	"table", "table-cell", "table-row", "list-item", "flow-root",
	"absolute", "relative", "fixed", "sticky", "static",
	"hidden", "visible", "scroll", "clip", "collapse",
	"solid", "dashed", "dotted", "double", "groove", "ridge", "inset", "outset",
	"center", "left", "right", "top", "bottom", "middle", "baseline", "start", "end",
	"flex-start", "flex-end", "space-between", "space-around", "space-evenly", "stretch",
	"row", "column", "row-reverse", "column-reverse", "wrap", "nowrap", "pre", "pre-wrap", "pre-line",
	"bold", "bolder", "lighter", "italic", "oblique", "small", "medium", "large", "x-large", "smaller", "larger",
	"uppercase", "lowercase", "capitalize", "underline", "overline", "line-through",
	"pointer", "default", "text", "move", "not-allowed", "grab",
	"cover", "contain", "fill", "no-repeat", "repeat", "repeat-x", "repeat-y",
	"border-box", "content-box", "padding-box", "ease", "ease-in", "ease-out", "ease-in-out", "linear",
	"infinite", "alternate", "forwards", "backwards", "both", "running", "paused",
	"ellipsis", "break-word", "anywhere", "keep-all", "break-all", "min-content", "max-content", "fit-content",
	"sans-serif", "serif", "monospace", "system-ui", "cursive", "fantasy",
	"and", "not", "or", "only", "screen", "print", "all", "orientation", "landscape", "portrait",
	"min-width", "max-width", "min-height", "max-height", "prefers-color-scheme", "prefers-reduced-motion",
	"dark", "light", "reduce", "hover", "pointer", "coarse", "fine", "selector", "supports", "layer",
	// at-rule names
	"media", "import", "font-face", "keyframes", "-webkit-keyframes", "charset", "namespace", "page",
	"container", "property", "scope", "starting-style", "font-feature-values", "counter-style",
	// units
	"px", "em", "rem", "ex", "ch", "vh", "vw", "vmin", "vmax", "dvh", "svh", "lvh", "dvw",
	"s", "ms", "deg", "rad", "turn", "grad", "fr", "pt", "pc", "cm", "mm", "in", "q", "x", "dpi", "dppx",
	"cqw", "cqh", "cqi", "cqb", "lh",
	// functions
	"rgb", "rgba", "hsl", "hsla", "hwb", "lab", "lch", "oklab", "oklch", "color", "color-mix",
	"var", "calc", "min", "max", "clamp", "env", "attr", "url", "format", "local", "tech",
	"linear-gradient", "radial-gradient", "conic-gradient", "repeating-linear-gradient", "image-set", "-webkit-image-set",
	"translate", "translateX", "translateY", "translateZ", "translate3d", "scale", "scaleX", "scaleY", "scale3d",
	"rotate", "rotateX", "rotateY", "rotateZ", "rotate3d", "skew", "skewX", "skewY", "matrix", "matrix3d", "perspective",
	"cubic-bezier", "steps", "blur", "brightness", "drop-shadow", "grayscale", "opacity", "saturate", "invert",
	"repeat", "minmax", "fit-content", "counter", "counters", "rect", "inset", "circle", "ellipse", "polygon", "path",
	// pseudo-classes and pseudo-elements
	"hover", "focus", "focus-visible", "focus-within", "active", "visited", "link", "checked", "disabled", "enabled",
	"first-child", "last-child", "only-child", "nth-child", "nth-last-child", "nth-of-type", "first-of-type",
	"last-of-type", "empty", "root", "is", "where", "has", "lang", "dir", "target", "placeholder-shown",
	"before", "after", "placeholder", "selection", "marker", "first-line", "first-letter", "backdrop",
	"-webkit-scrollbar", "-webkit-input-placeholder", "-moz-placeholder", "odd", "even", "of",
	// common tag names
	"html", "body", "div", "span", "a", "p", "ul", "ol", "li", "img", "svg", "input", "button", "select",
	"textarea", "label", "form", "table", "tr", "td", "th", "tbody", "thead", "h1", "h2", "h3", "h4", "h5", "h6",
	"header", "footer", "nav", "main", "section", "article", "aside", "i", "b", "strong", "em", "small", "pre",
	"code", "iframe", "video", "picture", "source", "hr", "br", "figure", "figcaption", "details", "summary", "dialog",
}
