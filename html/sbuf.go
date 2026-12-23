package html

import "unicode/utf8"

// sbuf is a reusable byte buffer with the strings.Builder methods the
// tokenizer uses. Unlike a Builder, Reset keeps the buffer (tokens reuse
// it instead of growing a new one each time) and String copies, so the
// result never aliases later writes.
type sbuf struct{ b []byte }

// sbufKeep is the largest buffer Reset keeps (a huge text or attribute
// run is not held on to for the rest of the parse).
const sbufKeep = 64 << 10

func (s *sbuf) WriteRune(r rune) {
	if r < utf8.RuneSelf && r >= 0 {
		s.b = append(s.b, byte(r))
		return
	}
	s.b = utf8.AppendRune(s.b, r)
}

func (s *sbuf) WriteString(x string) { s.b = append(s.b, x...) }

// writeRunes appends rs encoded as UTF-8.
func (s *sbuf) writeRunes(rs []rune) {
	b := s.b
	if free := cap(b) - len(b); free < len(rs) {
		nb := make([]byte, len(b), 2*cap(b)+len(rs))
		copy(nb, b)
		b = nb
	}
	for _, r := range rs {
		if r < utf8.RuneSelf && r >= 0 {
			b = append(b, byte(r))
		} else {
			b = utf8.AppendRune(b, r)
		}
	}
	s.b = b
}

func (s *sbuf) Len() int { return len(s.b) }

func (s *sbuf) Reset() {
	if cap(s.b) > sbufKeep {
		s.b = nil
		return
	}
	s.b = s.b[:0]
}

func (s *sbuf) String() string { return string(s.b) }

// is reports whether the buffer holds x (no allocation).
func (s *sbuf) is(x string) bool { return string(s.b) == x }

// atom returns the buffer as a string, shared with the static table of
// common tag and attribute names when it is one of them (no allocation).
func (s *sbuf) atom() string {
	if len(s.b) <= maxAtomLen {
		if a, ok := atoms[string(s.b)]; ok {
			return a
		}
	}
	return string(s.b)
}

const maxAtomLen = 24

// atoms interns the common HTML tag and attribute names (lower case, as
// the tokenizer produces them): most names of a page cost no allocation.
var atoms = func() map[string]string {
	m := map[string]string{}
	for _, s := range []string{
		// elements
		"a", "abbr", "address", "area", "article", "aside", "audio", "b", "base", "bdi", "bdo", "blockquote",
		"body", "br", "button", "canvas", "caption", "cite", "code", "col", "colgroup", "data", "datalist", "dd",
		"del", "details", "dfn", "dialog", "div", "dl", "dt", "em", "embed", "fieldset", "figcaption", "figure",
		"font", "footer", "form", "h1", "h2", "h3", "h4", "h5", "h6", "head", "header", "hgroup", "hr", "html",
		"i", "iframe", "img", "input", "ins", "kbd", "label", "legend", "li", "link", "main", "map", "mark",
		"menu", "meta", "meter", "nav", "noscript", "object", "ol", "optgroup", "option", "output", "p", "param",
		"picture", "pre", "progress", "q", "rp", "rt", "ruby", "s", "samp", "script", "search", "section",
		"select", "slot", "small", "source", "span", "strong", "style", "sub", "summary", "sup", "table",
		"tbody", "td", "template", "textarea", "tfoot", "th", "thead", "time", "title", "tr", "track", "u",
		"ul", "var", "video", "wbr", "svg", "path", "g", "use", "defs", "symbol", "circle", "rect", "line",
		"polygon", "polyline", "ellipse", "lineargradient", "radialgradient", "stop", "clippath", "mask",
		"math", "center", "nobr", "big", "tt", "strike", "frame", "frameset", "noframes", "image",
		// attributes
		"id", "class", "style", "href", "src", "srcset", "sizes", "alt", "title", "type", "name", "value",
		"rel", "target", "width", "height", "content", "charset", "lang", "dir", "role", "tabindex", "hidden",
		"disabled", "checked", "selected", "readonly", "required", "placeholder", "action", "method", "for",
		"async", "defer", "crossorigin", "integrity", "nonce", "loading", "decoding", "fetchpriority",
		"referrerpolicy", "media", "property", "itemprop", "itemscope", "itemtype", "autocomplete",
		"maxlength", "min", "max", "step", "pattern", "colspan", "rowspan", "border", "cellpadding",
		"cellspacing", "align", "valign", "bgcolor", "color", "face", "size", "spellcheck", "draggable",
		"contenteditable", "aria-label", "aria-hidden", "aria-labelledby", "aria-describedby",
		"aria-expanded", "aria-controls", "aria-haspopup", "aria-live", "aria-current", "aria-selected",
		"aria-disabled", "aria-checked", "aria-pressed", "aria-modal", "aria-atomic", "aria-level",
		"onclick", "onload", "onerror", "onsubmit", "onchange", "onmouseover", "onmouseout", "onfocus",
		"onblur", "onkeydown", "onkeyup", "onmousedown", "onmouseup", "viewbox", "xmlns", "xmlns:xlink",
		"xlink:href", "d", "fill", "stroke", "stroke-width", "transform", "x", "y", "cx", "cy", "r", "rx", "ry",
		"points", "focusable", "data-src", "data-id", "data-action", "data-url", "data-index", "data-value",
		"data-testid", "data-component-type", "data-asin", "data-csa-c-type", "data-csa-c-id",
		"data-csa-c-slot-id", "data-csa-c-content-id", "data-a-badge-color", "data-a-image-name",
		"data-image-latency", "data-image-index", "data-image-load", "data-cel-widget", "data-uuid",
		"data-index", "data-component-id", "data-a-popover", "data-action-type", "data-a-modal",
		"data-ref", "data-hook", "data-feature-name", "data-p", "data-s", "data-a-target", "label",
		"for", "form", "list", "multiple", "novalidate", "enctype", "accept", "accept-charset", "http-equiv",
		"poster", "preload", "autoplay", "controls", "loop", "muted", "playsinline", "download", "ping",
		"datetime", "cite", "open", "start", "reversed", "scope", "headers", "summary", "span", "shape",
		"coords", "usemap", "ismap", "frameborder", "scrolling", "allow", "allowfullscreen", "sandbox",
		"srcdoc", "is", "slot", "part", "exportparts", "inert", "popover", "popovertarget", "enterkeyhint",
		"inputmode", "autofocus", "autocapitalize", "translate", "accesskey", "blocking",
	} {
		if len(s) <= maxAtomLen {
			m[s] = s
		}
	}
	return m
}()
