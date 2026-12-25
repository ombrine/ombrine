package html

import (
	"strings"

	"browser/dom"
)

var svgAttrAdjust = map[string]string{
	"attributename": "attributeName", "attributetype": "attributeType",
	"basefrequency": "baseFrequency", "baseprofile": "baseProfile", "calcmode": "calcMode",
	"clippathunits": "clipPathUnits", "diffuseconstant": "diffuseConstant",
	"edgemode": "edgeMode", "filterunits": "filterUnits", "glyphref": "glyphRef",
	"gradienttransform": "gradientTransform", "gradientunits": "gradientUnits",
	"kernelmatrix": "kernelMatrix", "kernelunitlength": "kernelUnitLength",
	"keypoints": "keyPoints", "keysplines": "keySplines", "keytimes": "keyTimes",
	"lengthadjust": "lengthAdjust", "limitingconeangle": "limitingConeAngle",
	"markerheight": "markerHeight", "markerunits": "markerUnits", "markerwidth": "markerWidth",
	"maskcontentunits": "maskContentUnits", "maskunits": "maskUnits", "numoctaves": "numOctaves",
	"pathlength": "pathLength", "patterncontentunits": "patternContentUnits",
	"patterntransform": "patternTransform", "patternunits": "patternUnits",
	"pointsatx": "pointsAtX", "pointsaty": "pointsAtY", "pointsatz": "pointsAtZ",
	"preservealpha": "preserveAlpha", "preserveaspectratio": "preserveAspectRatio",
	"primitiveunits": "primitiveUnits", "refx": "refX", "refy": "refY",
	"repeatcount": "repeatCount", "repeatdur": "repeatDur",
	"requiredextensions": "requiredExtensions", "requiredfeatures": "requiredFeatures",
	"specularconstant": "specularConstant", "specularexponent": "specularExponent",
	"spreadmethod": "spreadMethod", "startoffset": "startOffset", "stddeviation": "stdDeviation",
	"stitchtiles": "stitchTiles", "surfacescale": "surfaceScale",
	"systemlanguage": "systemLanguage", "tablevalues": "tableValues", "targetx": "targetX",
	"targety": "targetY", "textlength": "textLength", "viewbox": "viewBox",
	"viewtarget": "viewTarget", "xchannelselector": "xChannelSelector",
	"ychannelselector": "yChannelSelector", "zoomandpan": "zoomAndPan",
}

var svgTagAdjust = map[string]string{
	"altglyph": "altGlyph", "altglyphdef": "altGlyphDef", "altglyphitem": "altGlyphItem",
	"animatecolor": "animateColor", "animatemotion": "animateMotion",
	"animatetransform": "animateTransform", "clippath": "clipPath", "feblend": "feBlend",
	"fecolormatrix": "feColorMatrix", "fecomponenttransfer": "feComponentTransfer",
	"fecomposite": "feComposite", "feconvolvematrix": "feConvolveMatrix",
	"fediffuselighting": "feDiffuseLighting", "fedisplacementmap": "feDisplacementMap",
	"fedistantlight": "feDistantLight", "fedropshadow": "feDropShadow", "feflood": "feFlood",
	"fefunca": "feFuncA", "fefuncb": "feFuncB", "fefuncg": "feFuncG", "fefuncr": "feFuncR",
	"fegaussianblur": "feGaussianBlur", "feimage": "feImage", "femerge": "feMerge",
	"femergenode": "feMergeNode", "femorphology": "feMorphology", "feoffset": "feOffset",
	"fepointlight": "fePointLight", "fespecularlighting": "feSpecularLighting",
	"fespotlight": "feSpotLight", "fetile": "feTile", "feturbulence": "feTurbulence",
	"foreignobject": "foreignObject", "glyphref": "glyphRef",
	"lineargradient": "linearGradient", "radialgradient": "radialGradient",
	"textpath": "textPath",
}

type foreignAttr struct{ prefix, local, ns string }

var foreignAttrAdjust = map[string]foreignAttr{
	"xlink:actuate": {"xlink", "actuate", dom.NamespaceXLink},
	"xlink:arcrole": {"xlink", "arcrole", dom.NamespaceXLink},
	"xlink:href":    {"xlink", "href", dom.NamespaceXLink},
	"xlink:role":    {"xlink", "role", dom.NamespaceXLink},
	"xlink:show":    {"xlink", "show", dom.NamespaceXLink},
	"xlink:title":   {"xlink", "title", dom.NamespaceXLink},
	"xlink:type":    {"xlink", "type", dom.NamespaceXLink},
	"xml:lang":      {"xml", "lang", dom.NamespaceXML},
	"xml:space":     {"xml", "space", dom.NamespaceXML},
	"xmlns":         {"", "xmlns", dom.NamespaceXMLNS},
	"xmlns:xlink":   {"xmlns", "xlink", dom.NamespaceXMLNS},
}

func adjustSVGAttrs(t *token) {
	for i := range t.attrs {
		if v, ok := svgAttrAdjust[t.attrs[i].Name]; ok && t.attrs[i].Namespace == "" {
			t.attrs[i].Name = v
		}
	}
}

func adjustMathMLAttrs(t *token) {
	for i := range t.attrs {
		if t.attrs[i].Name == "definitionurl" && t.attrs[i].Namespace == "" {
			t.attrs[i].Name = "definitionURL"
		}
	}
}

func adjustForeignAttrs(t *token) {
	for i := range t.attrs {
		a := &t.attrs[i]
		if a.Namespace != "" {
			continue
		}
		if f, ok := foreignAttrAdjust[a.Name]; ok {
			a.Prefix, a.Name, a.Namespace = f.prefix, f.local, f.ns
		}
	}
}

var breakoutTags = map[string]bool{
	"b": true, "big": true, "blockquote": true, "body": true, "br": true, "center": true,
	"code": true, "dd": true, "div": true, "dl": true, "dt": true, "em": true, "embed": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true, "head": true,
	"hr": true, "i": true, "img": true, "li": true, "listing": true, "menu": true, "meta": true,
	"nobr": true, "ol": true, "p": true, "pre": true, "ruby": true, "s": true, "small": true,
	"span": true, "strong": true, "strike": true, "sub": true, "sup": true, "table": true,
	"tt": true, "u": true, "ul": true, "var": true,
}

// foreignContent implements the rules for parsing tokens in foreign content.
func (p *Parser) foreignContent(t *token) bool {
	switch t.typ {
	case tkChars:
		s := t.data
		if strings.IndexByte(s, 0) >= 0 {
			p.parseError("unexpected-null-character")
			if p.framesetOK && !isAllWS(stripNUL(s)) {
				p.framesetOK = false
			}
			s = strings.ReplaceAll(s, "\x00", "\uFFFD")
		} else if p.framesetOK && !isAllWS(s) {
			p.framesetOK = false
		}
		p.insertText(s)
		return false
	case tkComment:
		p.insertComment(t.data, nil)
		return false
	case tkPI:
		p.insertPI(t, nil)
		return false
	case tkDoctype:
		p.parseError("unexpected-doctype")
		return false
	case tkStartTag:
		breakout := breakoutTags[t.name]
		if t.name == "font" {
			for _, a := range t.attrs {
				if a.Name == "color" || a.Name == "face" || a.Name == "size" {
					breakout = true
				}
			}
		}
		if breakout {
			return p.foreignBreakout(t)
		}
		acn := p.adjustedCurrentNode()
		ns := acn.Namespace
		if ns == dom.NamespaceMathML {
			adjustMathMLAttrs(t)
		}
		if ns == dom.NamespaceSVG {
			if v, ok := svgTagAdjust[t.name]; ok {
				t.name = v
			}
			adjustSVGAttrs(t)
		}
		adjustForeignAttrs(t)
		if t.selfClosing {
			t.ackSelf = true
			el := p.insertElementForToken(t, ns, true)
			if el == nil {
				return false
			}
			if t.name == "script" && ns == dom.NamespaceSVG {
				if p.fragment {
					el.SetScriptAlreadyStarted(true)
				} else {
					el.SetParserInserted(true)
				}
				script := p.pop()
				p.runScript(script)
				return false
			}
			p.pop()
			return false
		}
		el := p.insertElementForToken(t, ns, true)
		if el != nil && ns == dom.NamespaceSVG && t.name == "script" {
			if p.fragment {
				el.SetScriptAlreadyStarted(true)
			} else {
				el.SetParserInserted(true)
			}
		}
		return false
	case tkEndTag:
		if t.name == "br" || t.name == "p" {
			return p.foreignBreakout(t)
		}
		cn := p.currentNode()
		if t.name == "script" && cn.Is(dom.NamespaceSVG, "script") {
			script := p.pop()
			p.runScript(script)
			return false
		}
		i := len(p.oe) - 1
		node := p.oe[i]
		if dom.ASCIILower(node.LocalName) != t.name {
			p.parseError("unexpected-end-tag")
		}
		if isHTML(node, "template") {
			if t.name == "template" {
				return p.inHeadMode(t)
			}
			return false
		}
		for {
			if i == 0 {
				return false
			}
			if dom.ASCIILower(node.LocalName) == t.name {
				p.popUntilNode(node)
				return false
			}
			i--
			node = p.oe[i]
			if node.Namespace != dom.NamespaceHTML {
				continue
			}
			if isHTML(node, "template") {
				if t.name == "template" {
					return p.inHeadMode(t)
				}
				return false
			}
			return p.processIn(p.mode, t)
		}
	}
	return false
}

func (p *Parser) foreignBreakout(t *token) bool {
	p.parseError("unexpected-html-element-in-foreign-content")
	for len(p.oe) > 1 {
		n := p.currentNode()
		if n.Namespace == dom.NamespaceHTML || isMathMLTextIntegrationPoint(n) || p.isHTMLIntegrationPoint(n) {
			break
		}
		p.pop()
	}
	return p.processIn(p.mode, t)
}
