package style

import (
	"fmt"
	"strconv"
	"strings"

	"browser/css"
	"browser/dom"
)

// Presentational hints: attributes that map to CSS at author level with
// specificity zero (WHATWG HTML §15 "presentational hints", SVG 2
// presentation attributes). Installed on the engine by NewResolver.

// svgPresentationProps are SVG 2 presentation attributes mapping to a CSS
// property of the same name.
var svgPresentationProps = map[string]bool{}

func init() {
	for _, p := range []string{
		"alignment-baseline", "baseline-shift", "clip-path", "clip-rule", "color",
		"color-interpolation", "color-interpolation-filters", "cursor", "direction",
		"display", "dominant-baseline", "fill", "fill-opacity", "fill-rule", "filter",
		"flood-color", "flood-opacity", "font-family", "font-size", "font-size-adjust",
		"font-stretch", "font-style", "font-variant", "font-weight", "image-rendering",
		"letter-spacing", "lighting-color", "marker-end", "marker-mid", "marker-start",
		"mask-type", "opacity", "overflow", "paint-order", "pointer-events",
		"shape-rendering", "stop-color", "stop-opacity", "stroke", "stroke-dasharray",
		"stroke-dashoffset", "stroke-linecap", "stroke-linejoin", "stroke-miterlimit",
		"stroke-opacity", "stroke-width", "text-anchor", "text-decoration",
		"text-overflow", "text-rendering", "transform-origin", "unicode-bidi",
		"vector-effect", "visibility", "white-space", "word-spacing", "writing-mode",
		"mix-blend-mode", "isolation",
	} {
		svgPresentationProps[p] = true
	}
}

// svgGeometryProps: geometry properties whose attributes are presentation
// attributes on specific elements.
var svgGeometryProps = map[string][]string{
	"rect":          {"x", "y", "width", "height", "rx", "ry"},
	"circle":        {"cx", "cy", "r"},
	"ellipse":       {"cx", "cy", "rx", "ry"},
	"image":         {"x", "y", "width", "height"},
	"foreignObject": {"x", "y", "width", "height"},
	"svg":           {"x", "y", "width", "height"},
	"symbol":        {"x", "y", "width", "height"},
	"use":           {"x", "y", "width", "height"},
}

var svgLengthProps = map[string]bool{
	"font-size": true, "letter-spacing": true, "word-spacing": true, "baseline-shift": true,
	"stroke-width": true, "stroke-dashoffset": true, "stroke-dasharray": true,
	"x": true, "y": true, "cx": true, "cy": true, "r": true, "rx": true, "ry": true,
	"width": true, "height": true,
}

// hintCache maps the generated CSS text to parsed declarations.
type hintCache struct{ m map[string][]css.Declaration }

func (h *hintCache) parse(s string) []css.Declaration {
	if s == "" {
		return nil
	}
	if d, ok := h.m[s]; ok {
		return d
	}
	if len(h.m) > 8192 {
		h.m = map[string][]css.Declaration{}
	}
	d := css.ParseDeclarations(s)
	h.m[s] = d
	return d
}

// Hints returns the presentational-hint declarations for element n as CSS
// text (exported for tests and for svg, which computes styles of <use>
// instances itself).
func Hints(n *dom.Node) string {
	if n == nil || n.Type != dom.ElementNode {
		return ""
	}
	var b strings.Builder
	switch n.Namespace {
	case dom.NamespaceSVG:
		svgHints(n, &b)
	case dom.NamespaceHTML:
		htmlHints(n, &b)
	}
	return b.String()
}

func decl(b *strings.Builder, prop, val string) {
	val = strings.TrimSpace(val)
	if val == "" || strings.ContainsAny(val, ";{}") {
		return
	}
	b.WriteString(prop)
	b.WriteString(":")
	b.WriteString(val)
	b.WriteString(";")
}

func svgHints(n *dom.Node, b *strings.Builder) {
	geo := svgGeometryProps[n.LocalName]
	for _, a := range n.Attrs {
		if a.Namespace != "" {
			continue
		}
		name := a.Name
		isGeo := false
		for _, g := range geo {
			if g == name {
				isGeo = true
				break
			}
		}
		if !svgPresentationProps[name] && !isGeo {
			continue
		}
		v := strings.TrimSpace(a.Value)
		if svgLengthProps[name] {
			v = addPx(v)
		}
		decl(b, name, v)
	}
}

// addPx appends "px" to bare numbers in a (possibly comma/space separated)
// length list: SVG attributes allow unitless lengths, CSS does not.
func addPx(v string) string {
	fields := strings.FieldsFunc(v, func(r rune) bool { return r == ' ' || r == ',' || r == '\t' || r == '\n' })
	if len(fields) == 0 {
		return v
	}
	changed := false
	for i, f := range fields {
		if _, err := strconv.ParseFloat(f, 64); err == nil {
			fields[i] = f + "px"
			changed = true
		}
	}
	if !changed {
		return v
	}
	return strings.Join(fields, " ")
}

// ---- HTML ----

func attr(n *dom.Node, name string) (string, bool) { return n.GetAttribute(name) }

func htmlHints(n *dom.Node, b *strings.Builder) {
	ln := n.LocalName
	// align on block-ish elements -> text-align
	switch ln {
	case "p", "div", "h1", "h2", "h3", "h4", "h5", "h6", "caption", "legend":
		if v, ok := attr(n, "align"); ok {
			// div maps to the legacy -webkit- values (as Blink and Gecko
			// do), which also align block-level children.
			pre := ""
			if ln == "div" {
				pre = "-webkit-"
			}
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "left":
				decl(b, "text-align", pre+"left")
			case "right":
				decl(b, "text-align", pre+"right")
			case "center", "middle":
				decl(b, "text-align", pre+"center")
			case "justify":
				decl(b, "text-align", "justify")
			}
		}
	}
	switch ln {
	case "body":
		colorHint(n, "bgcolor", "background-color", b)
		colorHint(n, "text", "color", b)
		urlHint(n, "background", b)
		for _, m := range [][3]string{{"marginheight", "margin-top", "margin-bottom"}, {"topmargin", "margin-top", ""}, {"bottommargin", "margin-bottom", ""}, {"marginwidth", "margin-left", "margin-right"}, {"leftmargin", "margin-left", ""}, {"rightmargin", "margin-right", ""}} {
			if v, ok := attr(n, m[0]); ok {
				if px, ok := parseNonNegInt(v); ok {
					decl(b, m[1], fmt.Sprintf("%dpx", px))
					if m[2] != "" {
						decl(b, m[2], fmt.Sprintf("%dpx", px))
					}
				}
			}
		}
	case "font":
		colorHint(n, "color", "color", b)
		if v, ok := attr(n, "face"); ok {
			decl(b, "font-family", cssFamilyList(v))
		}
		if v, ok := attr(n, "size"); ok {
			if kw := legacyFontSize(v); kw != "" {
				decl(b, "font-size", kw)
			}
		}
	case "basefont":
	case "table":
		colorHint(n, "bgcolor", "background-color", b)
		urlHint(n, "background", b)
		dimHint(n, "width", "width", b, true)
		dimHint(n, "height", "height", b, false)
		if v, ok := attr(n, "cellspacing"); ok {
			if px, ok := parseNonNegInt(v); ok {
				decl(b, "border-spacing", fmt.Sprintf("%dpx", px))
			}
		}
		if v, ok := attr(n, "align"); ok {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "center":
				decl(b, "margin-left", "auto")
				decl(b, "margin-right", "auto")
			case "left":
				decl(b, "float", "left")
			case "right":
				decl(b, "float", "right")
			}
		}
		if bw, ok := tableBorder(n); ok {
			if bw > 0 {
				decl(b, "border-width", fmt.Sprintf("%dpx", bw))
				decl(b, "border-style", "outset")
				if _, has := attr(n, "bordercolor"); !has {
					decl(b, "border-color", "gray")
				}
			}
		}
		colorHint(n, "bordercolor", "border-color", b)
		if v, ok := attr(n, "frame"); ok && false {
			_ = v // frame/rules: TODO
		}
	case "thead", "tbody", "tfoot", "tr", "td", "th", "col", "colgroup":
		colorHint(n, "bgcolor", "background-color", b)
		urlHint(n, "background", b)
		if v, ok := attr(n, "align"); ok {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "left":
				decl(b, "text-align", "-webkit-left")
			case "right":
				decl(b, "text-align", "-webkit-right")
			case "center", "middle":
				decl(b, "text-align", "-webkit-center")
			case "justify":
				decl(b, "text-align", "justify")
			}
		}
		if v, ok := attr(n, "valign"); ok {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "top", "middle", "bottom", "baseline":
				decl(b, "vertical-align", strings.ToLower(strings.TrimSpace(v)))
			}
		}
		if ln == "td" || ln == "th" {
			dimHint(n, "width", "width", b, true)
			dimHint(n, "height", "height", b, false)
			if _, ok := attr(n, "nowrap"); ok {
				if w, has := attr(n, "width"); !has || strings.TrimSpace(w) == "" {
					decl(b, "white-space", "nowrap")
				}
			}
			if t := ancestorTable(n); t != nil {
				if v, ok := attr(t, "cellpadding"); ok {
					if px, ok := parseNonNegInt(v); ok {
						p := fmt.Sprintf("%dpx", px)
						decl(b, "padding", p)
					}
				}
				if bw, ok := tableBorder(t); ok && bw > 0 {
					decl(b, "border-width", "1px")
					decl(b, "border-style", "inset")
					if _, has := attr(t, "bordercolor"); !has {
						decl(b, "border-color", "gray")
					} else {
						colorHint(t, "bordercolor", "border-color", b)
					}
				}
			}
		}
		if ln == "tr" {
			dimHint(n, "height", "height", b, false)
		}
		if ln == "col" || ln == "colgroup" {
			dimHint(n, "width", "width", b, true)
		}
	case "img", "object", "embed", "video", "canvas", "iframe", "input", "picture", "source":
		if ln == "input" {
			if t, _ := attr(n, "type"); !strings.EqualFold(strings.TrimSpace(t), "image") {
				break
			}
		}
		// canvas width/height set its intrinsic (bitmap) size, not CSS
		// width/height; only the aspect-ratio hint below applies to it.
		if ln != "canvas" {
			dimHint(n, "width", "width", b, true)
			dimHint(n, "height", "height", b, true)
		}
		// aspect-ratio from width/height attributes (img, canvas, video, input image)
		if ln == "img" || ln == "canvas" || ln == "video" || ln == "input" {
			wv, wok := attr(n, "width")
			hv, hok := attr(n, "height")
			if wok && hok {
				if w, ok1 := parseDimension(wv); ok1 && !strings.HasSuffix(w, "%") {
					if h, ok2 := parseDimension(hv); ok2 && !strings.HasSuffix(h, "%") {
						decl(b, "aspect-ratio", "auto "+strings.TrimSuffix(w, "px")+" / "+strings.TrimSuffix(h, "px"))
					}
				}
			}
		}
		if ln == "img" || ln == "object" || ln == "embed" || ln == "iframe" || ln == "input" {
			if v, ok := attr(n, "hspace"); ok {
				if d, ok := parseDimension(v); ok {
					decl(b, "margin-left", d)
					decl(b, "margin-right", d)
				}
			}
			if v, ok := attr(n, "vspace"); ok {
				if d, ok := parseDimension(v); ok {
					decl(b, "margin-top", d)
					decl(b, "margin-bottom", d)
				}
			}
			alignReplaced(n, b)
		}
		if ln == "img" || ln == "object" {
			if v, ok := attr(n, "border"); ok {
				if px, ok := parseNonNegInt(v); ok {
					decl(b, "border-width", fmt.Sprintf("%dpx", px))
					decl(b, "border-style", "solid")
				}
			}
		}
		if ln == "iframe" {
			if v, ok := attr(n, "frameborder"); ok && strings.TrimSpace(v) == "0" {
				decl(b, "border", "none")
			}
		}
	case "hr":
		if v, ok := attr(n, "align"); ok {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "left":
				decl(b, "margin-left", "0")
				decl(b, "margin-right", "auto")
			case "right":
				decl(b, "margin-left", "auto")
				decl(b, "margin-right", "0")
			case "center":
				decl(b, "margin-left", "auto")
				decl(b, "margin-right", "auto")
			}
		}
		_, noshade := attr(n, "noshade")
		if v, ok := attr(n, "color"); ok {
			if c, ok := legacyColor(v); ok {
				decl(b, "color", c)
				decl(b, "border-color", c)
				decl(b, "background-color", c)
				decl(b, "border-style", "solid")
			}
		} else if noshade {
			decl(b, "border-color", "gray")
			decl(b, "background-color", "gray")
			decl(b, "border-style", "solid")
		}
		if v, ok := attr(n, "size"); ok {
			if px, ok := parseNonNegInt(v); ok && px > 0 {
				if px == 1 {
					decl(b, "border-bottom-width", "0")
				} else {
					decl(b, "height", fmt.Sprintf("%dpx", px-2))
				}
			}
		}
		dimHint(n, "width", "width", b, true)
	case "ul", "ol", "li", "dir", "menu":
		if v, ok := attr(n, "type"); ok {
			if t := listType(ln, v); t != "" {
				decl(b, "list-style-type", t)
			}
		}
	case "br":
		if v, ok := attr(n, "clear"); ok {
			switch strings.ToLower(strings.TrimSpace(v)) {
			case "left", "right":
				decl(b, "clear", strings.ToLower(strings.TrimSpace(v)))
			case "all", "both":
				decl(b, "clear", "both")
			}
		}
	case "pre", "listing", "xmp":
		if _, ok := attr(n, "wrap"); ok && ln == "pre" {
			decl(b, "white-space", "pre-wrap")
		}
	case "marquee":
		colorHint(n, "bgcolor", "background-color", b)
		dimHint(n, "width", "width", b, true)
		dimHint(n, "height", "height", b, false)
	case "textarea":
		// cols/rows sizing is layout's job (intrinsic size of the control).
	}
	// dir attribute (also mapped by UA sheet via :dir); hidden is in UA sheet.
}

func alignReplaced(n *dom.Node, b *strings.Builder) {
	v, ok := attr(n, "align")
	if !ok {
		return
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "left":
		decl(b, "float", "left")
	case "right":
		decl(b, "float", "right")
	case "top":
		decl(b, "vertical-align", "top")
	case "middle", "absmiddle", "abscenter":
		decl(b, "vertical-align", "middle")
	case "bottom", "baseline":
		decl(b, "vertical-align", "baseline")
	case "texttop":
		decl(b, "vertical-align", "text-top")
	case "absbottom":
		decl(b, "vertical-align", "bottom")
	}
}

func ancestorTable(n *dom.Node) *dom.Node {
	for p := n.Parent; p != nil; p = p.Parent {
		if p.Type == dom.ElementNode && p.Namespace == dom.NamespaceHTML && p.LocalName == "table" {
			return p
		}
	}
	return nil
}

// tableBorder implements the table border attribute: present but empty or
// unparsable means 1.
func tableBorder(t *dom.Node) (int, bool) {
	v, ok := attr(t, "border")
	if !ok {
		return 0, false
	}
	if px, ok := parseNonNegInt(v); ok {
		return px, true
	}
	return 1, true
}

func colorHint(n *dom.Node, a, prop string, b *strings.Builder) {
	if v, ok := attr(n, a); ok {
		if c, ok := legacyColor(v); ok {
			decl(b, prop, c)
		}
	}
}

func urlHint(n *dom.Node, a string, b *strings.Builder) {
	v, ok := attr(n, a)
	if !ok || strings.TrimSpace(v) == "" {
		return
	}
	u := strings.TrimSpace(v)
	if d := n.OwnerDocument; d != nil {
		if r, ok := d.ResolveURL(u); ok {
			u = r
		}
	}
	decl(b, "background-image", `url("`+strings.NewReplacer(`"`, `%22`, "\n", "", "\\", "%5C").Replace(u)+`")`)
}

// dimHint maps a "dimension attribute" (HTML: non-negative number with
// optional %).
func dimHint(n *dom.Node, a, prop string, b *strings.Builder, allowPct bool) {
	v, ok := attr(n, a)
	if !ok {
		return
	}
	d, ok := parseDimension(v)
	if !ok || (!allowPct && strings.HasSuffix(d, "%")) {
		return
	}
	decl(b, prop, d)
}

// parseDimension implements "rules for parsing dimension values": leading
// digits (and fraction), optional %, returns CSS text.
func parseDimension(s string) (string, bool) {
	s = strings.TrimLeft(s, " \t\n\f\r")
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return "", false
	}
	j := i
	if j < len(s) && s[j] == '.' {
		k := j + 1
		for k < len(s) && s[k] >= '0' && s[k] <= '9' {
			k++
		}
		if k > j+1 {
			j = k
		}
	}
	num := s[:j]
	f, err := strconv.ParseFloat(num, 64)
	if err != nil || f > 1e7 {
		return "", false
	}
	if j < len(s) && s[j] == '%' {
		return num + "%", true
	}
	if f == 0 {
		// zero is a valid dimension for width/height (but not for some hints); keep it
		return "0px", true
	}
	return num + "px", true
}

func parseNonNegInt(s string) (int, bool) {
	s = strings.TrimLeft(s, " \t\n\f\r")
	if strings.HasPrefix(s, "+") {
		s = s[1:]
	}
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return 0, false
	}
	v, err := strconv.Atoi(s[:i])
	if err != nil || v > 1e6 {
		return 0, false
	}
	return v, true
}

func cssFamilyList(face string) string {
	var out []string
	for _, f := range strings.Split(face, ",") {
		f = strings.TrimSpace(f)
		if f == "" {
			continue
		}
		f = strings.Trim(f, `"'`)
		out = append(out, strconv.Quote(f))
	}
	return strings.Join(out, ", ")
}

// legacyFontSize implements "rules for parsing a legacy font size".
func legacyFontSize(s string) string {
	s = strings.TrimSpace(s)
	mode := 0
	if strings.HasPrefix(s, "+") {
		mode, s = 1, s[1:]
	} else if strings.HasPrefix(s, "-") {
		mode, s = -1, s[1:]
	}
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i == 0 {
		return ""
	}
	v, err := strconv.Atoi(s[:i])
	if err != nil {
		v = 7
	}
	switch mode {
	case 1:
		v = 3 + v
	case -1:
		v = 3 - v
	}
	if v > 7 {
		v = 7
	}
	if v < 1 {
		v = 1
	}
	return [...]string{"", "x-small", "small", "medium", "large", "x-large", "xx-large", "xxx-large"}[v]
}

func listType(el, v string) string {
	switch v { // case-sensitive for a/A/i/I
	case "1":
		return "decimal"
	case "a":
		return "lower-alpha"
	case "A":
		return "upper-alpha"
	case "i":
		return "lower-roman"
	case "I":
		return "upper-roman"
	}
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "none":
		return "none"
	case "disc":
		return "disc"
	case "circle":
		return "circle"
	case "square":
		return "square"
	}
	return ""
}

// legacyColor implements the HTML "rules for parsing a legacy color value",
// returning a CSS color string.
func legacyColor(input string) (string, bool) {
	s := strings.Trim(input, " \t\n\f\r")
	if s == "" || strings.EqualFold(s, "transparent") {
		return "", false
	}
	if c, ok := namedColorOK(s); ok {
		return c, true
	}
	r := []rune(s)
	if len(r) == 4 && r[0] == '#' && isHex(r[1]) && isHex(r[2]) && isHex(r[3]) {
		return string(r), true
	}
	// replace non-BMP with "00"
	var t []rune
	for _, c := range r {
		if c > 0xFFFF {
			t = append(t, '0', '0')
		} else {
			t = append(t, c)
		}
	}
	if len(t) > 128 {
		t = t[:128]
	}
	if len(t) > 0 && t[0] == '#' {
		t = t[1:]
	}
	for i, c := range t {
		if !isHex(c) {
			t[i] = '0'
		}
	}
	for len(t) == 0 || len(t)%3 != 0 {
		t = append(t, '0')
	}
	l := len(t) / 3
	comp := [3][]rune{t[:l], t[l : 2*l], t[2*l:]}
	if l > 8 {
		for i := range comp {
			comp[i] = comp[i][l-8:]
		}
		l = 8
	}
	for l > 2 {
		if comp[0][0] == '0' && comp[1][0] == '0' && comp[2][0] == '0' {
			for i := range comp {
				comp[i] = comp[i][1:]
			}
			l--
		} else {
			break
		}
	}
	if l > 2 {
		for i := range comp {
			comp[i] = comp[i][:2]
		}
	}
	var out strings.Builder
	out.WriteByte('#')
	for _, c := range comp {
		if len(c) == 1 {
			out.WriteRune('0')
		}
		out.WriteString(string(c))
	}
	return out.String(), true
}

func isHex(c rune) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func namedColorOK(s string) (string, bool) {
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z') {
			return "", false
		}
	}
	if _, ok := css.ParseColor(s); ok {
		return strings.ToLower(s), true
	}
	return "", false
}
