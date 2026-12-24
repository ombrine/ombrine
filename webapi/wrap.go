package webapi

import (
	"strings"

	"browser/dom"
	"browser/js"
)

// Wrap returns the JS wrapper of n, creating and caching it in n.Wrapper
// so that identity holds (document.body === document.body).
func (w *Window) Wrap(n *dom.Node) js.Value {
	if n == nil {
		return js.Null
	}
	prev, _ := n.Wrapper.(*nodeWrapper)
	for wr, i := prev, 0; wr != nil && i < 8; wr, i = wr.next, i+1 {
		if wr.w == w {
			return wr.obj.Value()
		}
	}
	// A node belongs to one realm, as in browsers: a node of another
	// same-origin window's realm is seen through the membrane, with that
	// realm's prototypes and functions (iframe.contentDocument, nodes
	// moved between frames).
	if prev != nil || n.OwnerDocument != w.doc {
		if w.fr != nil {
			if p := w.fr.nodeProxies[n]; p != nil {
				return p.Value() // also once its realm's window closed
			}
		}
		if hw := homeWindow(n); hw != nil && hw != w && w.sameOriginWith(hw) {
			if o := hw.Wrap(n).Object(); o != nil && o.Host() == n {
				return w.nodeProxy(hw, o, n)
			}
		}
	}
	return w.wrapLocal(n, prev)
}

// homeWindow returns the window whose realm owns n's wrapper: the window
// of its oldest live wrapper, else the window of its node document, else
// the window that first wrapped that document (documents created by
// script). nil if none.
func homeWindow(n *dom.Node) *Window {
	if hw := oldestWrapper(n); hw != nil {
		return hw
	}
	d := n.OwnerDocument
	if n.Type == dom.DocumentNode {
		d = n.AsDocument()
	}
	if d == nil {
		return nil
	}
	if dw, _ := d.Window.(*Window); dw != nil && !dw.closed && dw.doc == d {
		return dw
	}
	if &d.Node != n {
		return oldestWrapper(&d.Node)
	}
	return nil
}

// oldestWrapper returns the window of n's oldest live wrapper.
func oldestWrapper(n *dom.Node) *Window {
	var hw *Window
	l, _ := n.Wrapper.(*nodeWrapper)
	for i := 0; l != nil && i < 8; l, i = l.next, i+1 {
		if !l.w.closed {
			hw = l.w
		}
	}
	return hw
}

// wrapLocal creates w's own wrapper of n (prev is n's wrapper list).
func (w *Window) wrapLocal(n *dom.Node, prev *nodeWrapper) js.Value {
	if n.Type == dom.DocumentNode {
		w.setInterruptHook(n.AsDocument())
	}
	w.noteWrapped(n) // DOM budget (dombudget.go)
	cl := w.classForNode(n)
	var o *js.Object
	if hooks := w.nodeHooks(n); hooks != nil {
		o = w.rt.NewExoticObject(cl.JS, n, hooks)
	} else {
		o = w.rt.NewHostObject(cl.JS, n)
	}
	if cl.hasUnforgeable() {
		cl.applyUnforgeable(o) // Document.location
	}
	if n.Type == dom.ElementNode && n.CEState() == dom.CECustom {
		if def, ok := n.CEDefinition().(*ceDefinition); ok && def.w == w {
			o.SetPrototype(def.proto)
		}
	}
	n.Wrapper = &nodeWrapper{w: w, obj: o, next: livePrev(prev)}
	return o.Value()
}

// nodeWrapper is stored in dom.Node.Wrapper. A node accessed by several
// windows (same-origin frames) has one wrapper per window in a list.
type nodeWrapper struct {
	w    *Window
	obj  *js.Object
	next *nodeWrapper
}

// livePrev drops wrappers of closed windows from a wrapper list.
func livePrev(l *nodeWrapper) *nodeWrapper {
	var out *nodeWrapper
	for i := 0; l != nil && i < 8; l, i = l.next, i+1 {
		if !l.w.closed {
			out = &nodeWrapper{w: l.w, obj: l.obj, next: out}
		}
	}
	return out
}

// setWrapper records o as n's wrapper (constructors such as new Text()).
func (w *Window) setWrapper(n *dom.Node, o *js.Object) {
	o.SetHost(n)
	w.noteWrapped(n) // DOM budget (dombudget.go)
	prev, _ := n.Wrapper.(*nodeWrapper)
	var rest *nodeWrapper
	for wr, i := prev, 0; wr != nil && i < 8; wr, i = wr.next, i+1 {
		if wr.w != w && !wr.w.closed {
			rest = &nodeWrapper{w: wr.w, obj: wr.obj, next: rest}
		}
	}
	n.Wrapper = &nodeWrapper{w: w, obj: o, next: rest}
}

// nodeOf returns the dom.Node behind a JS value (nil if none).
func (w *Window) nodeOf(v js.Value) *dom.Node {
	o := v.Object()
	if o == nil {
		return nil
	}
	n, _ := o.Host().(*dom.Node)
	return n
}

// NodeOf is the exported form of nodeOf.
func (w *Window) NodeOf(v js.Value) *dom.Node { return w.nodeOf(v) }

// nodeHooks returns exotic hooks for elements with named/indexed
// properties (form, select). Set by the forms bindings.
func (w *Window) nodeHooks(n *dom.Node) js.HostHooks {
	if w.elementHooks != nil && n.Type == dom.ElementNode {
		return w.elementHooks(n)
	}
	if n.Type == dom.DocumentNode && n.AsDocument() == w.doc && n.AsDocument().IsHTML {
		return &documentHooks{w: w, d: n.AsDocument()}
	}
	return nil
}

// classForNode picks the most specific interface for n.
func (w *Window) classForNode(n *dom.Node) *Class {
	name := "Node"
	switch n.Type {
	case dom.ElementNode:
		name = elementClassName(n)
	case dom.TextNode:
		name = "Text"
	case dom.CDATASectionNode:
		name = "CDATASection"
	case dom.CommentNode:
		name = "Comment"
	case dom.ProcessingInstructionNode:
		name = "ProcessingInstruction"
	case dom.DocumentNode:
		if n.OwnerDocument != nil && n.OwnerDocument.IsHTML {
			name = "HTMLDocument"
		} else if n.OwnerDocument != nil && strings.Contains(n.OwnerDocument.ContentType, "xml") {
			name = "XMLDocument"
		} else {
			name = "Document"
		}
	case dom.DocumentTypeNode:
		name = "DocumentType"
	case dom.DocumentFragmentNode:
		name = "DocumentFragment"
		if n.IsShadowRoot() {
			name = "ShadowRoot"
		}
	}
	if cl := w.classes[name]; cl != nil {
		return cl
	}
	if n.Type == dom.ElementNode {
		if n.IsHTML() {
			return w.classes["HTMLElement"]
		}
		if n.IsSVG() {
			return w.classes["SVGElement"]
		}
		return w.classes["Element"]
	}
	return w.classes["Node"]
}

func elementClassName(n *dom.Node) string {
	switch n.Namespace {
	case dom.NamespaceHTML:
		if c, ok := htmlTagClass[n.LocalName]; ok {
			return c
		}
		if isValidCustomName(n.LocalName) {
			return "HTMLElement"
		}
		return "HTMLUnknownElement"
	case dom.NamespaceSVG:
		if c, ok := svgTagClass[n.LocalName]; ok {
			return c
		}
		return "SVGElement"
	case dom.NamespaceMathML:
		return "MathMLElement"
	}
	return "Element"
}

func isValidCustomName(s string) bool {
	if !strings.Contains(s, "-") || len(s) == 0 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	switch s {
	case "annotation-xml", "color-profile", "font-face", "font-face-src", "font-face-uri", "font-face-format", "font-face-name", "missing-glyph":
		return false
	}
	return true
}

// htmlTagClass maps HTML local names to interface names.
var htmlTagClass = map[string]string{
	"a": "HTMLAnchorElement", "area": "HTMLAreaElement", "audio": "HTMLAudioElement", "base": "HTMLBaseElement",
	"blockquote": "HTMLQuoteElement", "q": "HTMLQuoteElement", "body": "HTMLBodyElement", "br": "HTMLBRElement",
	"button": "HTMLButtonElement", "canvas": "HTMLCanvasElement", "caption": "HTMLTableCaptionElement",
	"col": "HTMLTableColElement", "colgroup": "HTMLTableColElement", "data": "HTMLDataElement",
	"datalist": "HTMLDataListElement", "del": "HTMLModElement", "ins": "HTMLModElement", "details": "HTMLDetailsElement",
	"dialog": "HTMLDialogElement", "div": "HTMLDivElement", "dl": "HTMLDListElement", "embed": "HTMLEmbedElement",
	"fieldset": "HTMLFieldSetElement", "form": "HTMLFormElement", "h1": "HTMLHeadingElement", "h2": "HTMLHeadingElement",
	"h3": "HTMLHeadingElement", "h4": "HTMLHeadingElement", "h5": "HTMLHeadingElement", "h6": "HTMLHeadingElement",
	"head": "HTMLHeadElement", "hr": "HTMLHRElement", "html": "HTMLHtmlElement", "iframe": "HTMLIFrameElement",
	"img": "HTMLImageElement", "input": "HTMLInputElement", "label": "HTMLLabelElement", "legend": "HTMLLegendElement",
	"li": "HTMLLIElement", "link": "HTMLLinkElement", "map": "HTMLMapElement", "menu": "HTMLMenuElement",
	"meta": "HTMLMetaElement", "meter": "HTMLMeterElement", "object": "HTMLObjectElement", "ol": "HTMLOListElement",
	"optgroup": "HTMLOptGroupElement", "option": "HTMLOptionElement", "output": "HTMLOutputElement",
	"p": "HTMLParagraphElement", "param": "HTMLParamElement", "picture": "HTMLPictureElement", "pre": "HTMLPreElement",
	"listing": "HTMLPreElement", "xmp": "HTMLPreElement", "progress": "HTMLProgressElement", "script": "HTMLScriptElement",
	"select": "HTMLSelectElement", "slot": "HTMLSlotElement", "source": "HTMLSourceElement", "span": "HTMLSpanElement",
	"style": "HTMLStyleElement", "table": "HTMLTableElement", "tbody": "HTMLTableSectionElement",
	"thead": "HTMLTableSectionElement", "tfoot": "HTMLTableSectionElement", "td": "HTMLTableCellElement",
	"th": "HTMLTableCellElement", "template": "HTMLTemplateElement", "textarea": "HTMLTextAreaElement",
	"time": "HTMLTimeElement", "title": "HTMLTitleElement", "tr": "HTMLTableRowElement", "track": "HTMLTrackElement",
	"ul": "HTMLUListElement", "video": "HTMLVideoElement", "frameset": "HTMLFrameSetElement", "frame": "HTMLFrameElement",
	"font": "HTMLFontElement", "dir": "HTMLDirectoryElement", "marquee": "HTMLMarqueeElement",
	// plain HTMLElement
	"abbr": "HTMLElement", "address": "HTMLElement", "article": "HTMLElement", "aside": "HTMLElement", "b": "HTMLElement",
	"bdi": "HTMLElement", "bdo": "HTMLElement", "cite": "HTMLElement", "code": "HTMLElement", "dd": "HTMLElement",
	"dfn": "HTMLElement", "dt": "HTMLElement", "em": "HTMLElement", "figcaption": "HTMLElement", "figure": "HTMLElement",
	"footer": "HTMLElement", "header": "HTMLElement", "hgroup": "HTMLElement", "i": "HTMLElement", "kbd": "HTMLElement",
	"main": "HTMLElement", "mark": "HTMLElement", "nav": "HTMLElement", "noscript": "HTMLElement", "rp": "HTMLElement",
	"rt": "HTMLElement", "ruby": "HTMLElement", "s": "HTMLElement", "samp": "HTMLElement", "section": "HTMLElement",
	"small": "HTMLElement", "strong": "HTMLElement", "sub": "HTMLElement", "summary": "HTMLElement", "sup": "HTMLElement",
	"u": "HTMLElement", "var": "HTMLElement", "wbr": "HTMLElement", "search": "HTMLElement", "acronym": "HTMLElement",
	"basefont": "HTMLElement", "big": "HTMLElement", "center": "HTMLElement", "nobr": "HTMLElement", "noembed": "HTMLElement",
	"noframes": "HTMLElement", "plaintext": "HTMLElement", "rb": "HTMLElement", "rtc": "HTMLElement", "strike": "HTMLElement",
	"tt": "HTMLElement", "selectedcontent": "HTMLElement",
}

// svgTagClass maps SVG local names to interface names.
var svgTagClass = map[string]string{
	"svg": "SVGSVGElement", "g": "SVGGElement", "path": "SVGPathElement", "rect": "SVGRectElement",
	"circle": "SVGCircleElement", "ellipse": "SVGEllipseElement", "line": "SVGLineElement",
	"polyline": "SVGPolylineElement", "polygon": "SVGPolygonElement", "text": "SVGTextElement",
	"tspan": "SVGTSpanElement", "textPath": "SVGTextPathElement", "image": "SVGImageElement", "use": "SVGUseElement",
	"defs": "SVGDefsElement", "symbol": "SVGSymbolElement", "title": "SVGTitleElement", "desc": "SVGDescElement",
	"linearGradient": "SVGLinearGradientElement", "radialGradient": "SVGRadialGradientElement", "stop": "SVGStopElement",
	"clipPath": "SVGClipPathElement", "mask": "SVGMaskElement", "pattern": "SVGPatternElement", "marker": "SVGMarkerElement",
	"style": "SVGStyleElement", "script": "SVGScriptElement", "a": "SVGAElement", "foreignObject": "SVGForeignObjectElement",
	"filter": "SVGFilterElement", "switch": "SVGSwitchElement", "metadata": "SVGMetadataElement", "view": "SVGViewElement",
	"animate": "SVGAnimateElement", "set": "SVGSetElement", "animateTransform": "SVGAnimateTransformElement",
	"animateMotion": "SVGAnimateMotionElement", "mpath": "SVGMPathElement",
}

// svgClasses lists SVG interfaces with their parents (in definition order).
var svgClasses = [][2]string{
	{"SVGElement", "Element"}, {"SVGGraphicsElement", "SVGElement"}, {"SVGGeometryElement", "SVGGraphicsElement"},
	{"SVGSVGElement", "SVGGraphicsElement"}, {"SVGGElement", "SVGGraphicsElement"}, {"SVGPathElement", "SVGGeometryElement"},
	{"SVGRectElement", "SVGGeometryElement"}, {"SVGCircleElement", "SVGGeometryElement"},
	{"SVGEllipseElement", "SVGGeometryElement"}, {"SVGLineElement", "SVGGeometryElement"},
	{"SVGPolylineElement", "SVGGeometryElement"}, {"SVGPolygonElement", "SVGGeometryElement"},
	{"SVGTextContentElement", "SVGGraphicsElement"}, {"SVGTextPositioningElement", "SVGTextContentElement"},
	{"SVGTextElement", "SVGTextPositioningElement"}, {"SVGTSpanElement", "SVGTextPositioningElement"},
	{"SVGTextPathElement", "SVGTextContentElement"}, {"SVGImageElement", "SVGGraphicsElement"},
	{"SVGUseElement", "SVGGraphicsElement"}, {"SVGDefsElement", "SVGGraphicsElement"}, {"SVGSymbolElement", "SVGGraphicsElement"},
	{"SVGTitleElement", "SVGElement"}, {"SVGDescElement", "SVGElement"}, {"SVGGradientElement", "SVGElement"},
	{"SVGLinearGradientElement", "SVGGradientElement"}, {"SVGRadialGradientElement", "SVGGradientElement"},
	{"SVGStopElement", "SVGElement"}, {"SVGClipPathElement", "SVGElement"}, {"SVGMaskElement", "SVGElement"},
	{"SVGPatternElement", "SVGElement"}, {"SVGMarkerElement", "SVGElement"}, {"SVGStyleElement", "SVGElement"},
	{"SVGScriptElement", "SVGElement"}, {"SVGAElement", "SVGGraphicsElement"},
	{"SVGForeignObjectElement", "SVGGraphicsElement"}, {"SVGFilterElement", "SVGElement"},
	{"SVGSwitchElement", "SVGGraphicsElement"}, {"SVGMetadataElement", "SVGElement"}, {"SVGViewElement", "SVGElement"},
	{"SVGAnimationElement", "SVGElement"}, {"SVGAnimateElement", "SVGAnimationElement"},
	{"SVGSetElement", "SVGAnimationElement"}, {"SVGAnimateTransformElement", "SVGAnimationElement"},
	{"SVGAnimateMotionElement", "SVGAnimationElement"}, {"SVGMPathElement", "SVGElement"},
}

// htmlClasses lists HTML interfaces with parents and reflected attributes
// (see reflect.go for the spec syntax).
var htmlClasses = []struct {
	name, parent string
	attrs        []string
}{
	{"HTMLUnknownElement", "HTMLElement", nil},
	{"HTMLAnchorElement", "HTMLElement", []string{"target", "download", "ping", "rel", "relList=rel:tokens", "hreflang", "type", "referrerPolicy=referrerpolicy:enum:|no-referrer|no-referrer-when-downgrade|same-origin|origin|strict-origin|origin-when-cross-origin|strict-origin-when-cross-origin|unsafe-url::", "coords", "charset", "name", "rev", "shape"}},
	{"HTMLAreaElement", "HTMLElement", []string{"alt", "coords", "shape", "target", "download", "ping", "rel", "relList=rel:tokens", "referrerPolicy=referrerpolicy:enum:|no-referrer|no-referrer-when-downgrade|same-origin|origin|strict-origin|origin-when-cross-origin|strict-origin-when-cross-origin|unsafe-url::", "noHref=nohref:bool", "hreflang", "type"}},
	{"HTMLMediaElement", "HTMLElement", []string{"src:url", "crossOrigin=crossorigin:nenum:anonymous|use-credentials::anonymous", "preload:enum:none|metadata|auto:metadata:auto", "loading:enum:lazy|eager:eager:eager", "autoplay:bool", "loop:bool", "controls:bool", "defaultMuted=muted:bool"}},
	{"HTMLAudioElement", "HTMLMediaElement", nil},
	{"HTMLVideoElement", "HTMLMediaElement", []string{"width:ulong:0", "height:ulong:0", "poster:url", "playsInline=playsinline:bool"}},
	{"HTMLBaseElement", "HTMLElement", []string{"target"}},
	{"HTMLQuoteElement", "HTMLElement", []string{"cite:url"}},
	{"HTMLBodyElement", "HTMLElement", []string{"text:lnull", "link:lnull", "vLink=vlink:lnull", "aLink=alink:lnull", "bgColor=bgcolor:lnull", "background"}},
	{"HTMLBRElement", "HTMLElement", []string{"clear"}},
	{"HTMLButtonElement", "HTMLElement", []string{"disabled:bool", "name", "type:enum:submit|reset|button:submit:submit", "value", "formAction=formaction:formurl", "formEnctype=formenctype:enum:application/x-www-form-urlencoded|multipart/form-data|text/plain::application/x-www-form-urlencoded", "formMethod=formmethod:enum:get|post|dialog::get", "formNoValidate=formnovalidate:bool", "formTarget=formtarget", "autofocus:bool", "popoverTargetAction=popovertargetaction"}},
	{"HTMLCanvasElement", "HTMLElement", nil},
	{"HTMLTableCaptionElement", "HTMLElement", []string{"align"}},
	{"HTMLTableColElement", "HTMLElement", []string{"span:ulongclamp:1:1:1000", "align", "ch=char", "chOff=charoff", "vAlign=valign", "width"}},
	{"HTMLDataElement", "HTMLElement", []string{"value"}},
	{"HTMLDataListElement", "HTMLElement", nil},
	{"HTMLModElement", "HTMLElement", []string{"cite:url", "dateTime=datetime"}},
	{"HTMLDetailsElement", "HTMLElement", []string{"open:bool", "name"}},
	{"HTMLDialogElement", "HTMLElement", []string{"open:bool"}},
	{"HTMLDivElement", "HTMLElement", []string{"align"}},
	{"HTMLDListElement", "HTMLElement", []string{"compact:bool"}},
	{"HTMLEmbedElement", "HTMLElement", []string{"src:url", "type", "width", "height", "align", "name"}},
	{"HTMLFieldSetElement", "HTMLElement", []string{"disabled:bool", "name"}},
	{"HTMLFormElement", "HTMLElement", []string{"acceptCharset=accept-charset", "autocomplete:enum:on|off:on:on", "enctype:enum:application/x-www-form-urlencoded|multipart/form-data|text/plain:application/x-www-form-urlencoded:application/x-www-form-urlencoded", "encoding=enctype:enum:application/x-www-form-urlencoded|multipart/form-data|text/plain:application/x-www-form-urlencoded:application/x-www-form-urlencoded", "method:enum:get|post|dialog:get:get", "name", "noValidate=novalidate:bool", "target", "rel", "relList=rel:tokens"}},
	{"HTMLHeadingElement", "HTMLElement", []string{"align"}},
	{"HTMLHeadElement", "HTMLElement", nil},
	{"HTMLHRElement", "HTMLElement", []string{"align", "color", "noShade=noshade:bool", "size", "width"}},
	{"HTMLHtmlElement", "HTMLElement", []string{"version"}},
	{"HTMLIFrameElement", "HTMLElement", []string{"src:url", "srcdoc", "name", "sandbox:tokens", "allow", "allowFullscreen=allowfullscreen:bool", "width", "height", "referrerPolicy=referrerpolicy:enum:|no-referrer|no-referrer-when-downgrade|same-origin|origin|strict-origin|origin-when-cross-origin|strict-origin-when-cross-origin|unsafe-url::", "loading:enum:lazy|eager:eager:eager", "align", "scrolling", "frameBorder=frameborder", "longDesc=longdesc:url", "marginHeight=marginheight:lnull", "marginWidth=marginwidth:lnull"}},
	{"HTMLImageElement", "HTMLElement", []string{"alt", "src:url", "srcset", "sizes", "crossOrigin=crossorigin:nenum:anonymous|use-credentials::anonymous", "useMap=usemap", "isMap=ismap:bool", "referrerPolicy=referrerpolicy:enum:|no-referrer|no-referrer-when-downgrade|same-origin|origin|strict-origin|origin-when-cross-origin|strict-origin-when-cross-origin|unsafe-url::", "decoding:enum:sync|async|auto:auto:auto", "loading:enum:lazy|eager:eager:eager", "fetchPriority=fetchpriority:enum:high|low|auto:auto:auto", "name", "align", "border:lnull", "hspace:ulong:0", "vspace:ulong:0", "longDesc=longdesc:url", "lowsrc:url"}},
	{"HTMLInputElement", "HTMLElement", []string{"accept", "alt", "autocomplete", "defaultChecked=checked:bool", "dirName=dirname", "disabled:bool", "formAction=formaction:formurl", "formEnctype=formenctype:enum:application/x-www-form-urlencoded|multipart/form-data|text/plain::application/x-www-form-urlencoded", "formMethod=formmethod:enum:get|post|dialog::get", "formNoValidate=formnovalidate:bool", "formTarget=formtarget", "height:ulong:0", "max", "maxLength=maxlength:longnn:-1", "min", "minLength=minlength:longnn:-1", "multiple:bool", "name", "pattern", "placeholder", "readOnly=readonly:bool", "required:bool", "size:ulongpos:20", "src:url", "step", "switch:bool", "type:enum:hidden|text|search|tel|url|email|password|date|month|week|time|datetime-local|number|range|color|checkbox|radio|file|submit|image|reset|button:text:text", "defaultValue=value", "width:ulong:0", "align", "useMap=usemap", "autofocus:bool", "popoverTargetAction=popovertargetaction"}},
	{"HTMLLabelElement", "HTMLElement", []string{"htmlFor=for"}},
	{"HTMLLegendElement", "HTMLElement", []string{"align"}},
	{"HTMLLIElement", "HTMLElement", []string{"value:long:0", "type"}},
	{"HTMLLinkElement", "HTMLElement", []string{"href:url", "crossOrigin=crossorigin:nenum:anonymous|use-credentials::anonymous", "rel", "relList=rel:tokens", "as:enum:fetch|audio|document|embed|font|image|manifest|object|report|script|sharedworker|style|track|video|worker|xslt::", "media", "hreflang", "type", "sizes:tokens", "integrity", "referrerPolicy=referrerpolicy:enum:|no-referrer|no-referrer-when-downgrade|same-origin|origin|strict-origin|origin-when-cross-origin|strict-origin-when-cross-origin|unsafe-url::", "disabled:bool", "imageSrcset=imagesrcset", "imageSizes=imagesizes", "charset", "rev", "target", "fetchPriority=fetchpriority:enum:high|low|auto:auto:auto", "blocking:tokens"}},
	{"HTMLMapElement", "HTMLElement", []string{"name"}},
	{"HTMLMenuElement", "HTMLElement", []string{"compact:bool"}},
	{"HTMLMetaElement", "HTMLElement", []string{"name", "httpEquiv=http-equiv", "content", "media", "scheme"}},
	{"HTMLMeterElement", "HTMLElement", []string{"value:double:0", "min:double:0", "max:double:1", "low:double:0", "high:double:0", "optimum:double:0.5"}},
	{"HTMLObjectElement", "HTMLElement", []string{"data:url", "type", "name", "useMap=usemap", "width", "height", "align", "archive", "code", "declare:bool", "hspace:ulong:0", "standby", "vspace:ulong:0", "codeBase=codebase:url", "codeType=codetype", "border:lnull"}},
	{"HTMLOListElement", "HTMLElement", []string{"reversed:bool", "start:long:1", "type", "compact:bool"}},
	{"HTMLOptGroupElement", "HTMLElement", []string{"disabled:bool", "label"}},
	{"HTMLOptionElement", "HTMLElement", []string{"disabled:bool", "defaultSelected=selected:bool"}},
	{"HTMLOutputElement", "HTMLElement", []string{"htmlFor=for:tokens", "name"}},
	{"HTMLParagraphElement", "HTMLElement", []string{"align"}},
	{"HTMLParamElement", "HTMLElement", []string{"name", "value", "type", "valueType=valuetype"}},
	{"HTMLPictureElement", "HTMLElement", nil},
	{"HTMLPreElement", "HTMLElement", []string{"width:long:0"}},
	{"HTMLProgressElement", "HTMLElement", nil},
	{"HTMLScriptElement", "HTMLElement", []string{"src:url", "type", "noModule=nomodule:bool", "defer:bool", "crossOrigin=crossorigin:nenum:anonymous|use-credentials::anonymous", "integrity", "referrerPolicy=referrerpolicy:enum:|no-referrer|no-referrer-when-downgrade|same-origin|origin|strict-origin|origin-when-cross-origin|strict-origin-when-cross-origin|unsafe-url::", "charset", "event", "htmlFor=for", "fetchPriority=fetchpriority:enum:high|low|auto:auto:auto", "blocking:tokens"}},
	{"HTMLSelectElement", "HTMLElement", []string{"autocomplete", "disabled:bool", "multiple:bool", "name", "required:bool", "size:ulong:0", "autofocus:bool"}},
	{"HTMLSlotElement", "HTMLElement", []string{"name"}},
	{"HTMLSourceElement", "HTMLElement", []string{"src:url", "type", "srcset", "sizes", "media", "width:ulong:0", "height:ulong:0"}},
	{"HTMLSpanElement", "HTMLElement", nil},
	{"HTMLStyleElement", "HTMLElement", []string{"media", "type", "blocking:tokens"}},
	{"HTMLTableElement", "HTMLElement", []string{"align", "border", "frame", "rules", "summary", "width", "bgColor=bgcolor:lnull", "cellPadding=cellpadding:lnull", "cellSpacing=cellspacing:lnull"}},
	{"HTMLTableSectionElement", "HTMLElement", []string{"align", "ch=char", "chOff=charoff", "vAlign=valign"}},
	{"HTMLTableCellElement", "HTMLElement", []string{"colSpan=colspan:ulongclamp:1:1:1000", "rowSpan=rowspan:ulongclamp:1:0:65534", "headers", "scope:enum:row|col|rowgroup|colgroup::", "abbr", "align", "axis", "height", "width", "ch=char", "chOff=charoff", "noWrap=nowrap:bool", "vAlign=valign", "bgColor=bgcolor:lnull"}},
	{"HTMLTemplateElement", "HTMLElement", []string{"shadowRootMode=shadowrootmode:enum:open|closed::"}},
	{"HTMLTextAreaElement", "HTMLElement", []string{"autocomplete", "cols:ulongfb:20", "dirName=dirname", "disabled:bool", "maxLength=maxlength:longnn:-1", "minLength=minlength:longnn:-1", "name", "placeholder", "readOnly=readonly:bool", "required:bool", "rows:ulongfb:2", "wrap", "autofocus:bool"}},
	{"HTMLTimeElement", "HTMLElement", []string{"dateTime=datetime"}},
	{"HTMLTitleElement", "HTMLElement", nil},
	{"HTMLTableRowElement", "HTMLElement", []string{"align", "ch=char", "chOff=charoff", "vAlign=valign", "bgColor=bgcolor:lnull"}},
	{"HTMLTrackElement", "HTMLElement", []string{"kind:enum:subtitles|captions|descriptions|chapters|metadata:subtitles:metadata", "src:url", "srclang", "label", "default:bool"}},
	{"HTMLUListElement", "HTMLElement", []string{"compact:bool", "type"}},
	{"HTMLFrameSetElement", "HTMLElement", []string{"cols", "rows"}},
	{"HTMLFrameElement", "HTMLElement", []string{"name", "scrolling", "src:url", "frameBorder=frameborder", "longDesc=longdesc:url", "noResize=noresize:bool", "marginHeight=marginheight:lnull", "marginWidth=marginwidth:lnull"}},
	{"HTMLFontElement", "HTMLElement", []string{"color:lnull", "face", "size"}},
	{"HTMLDirectoryElement", "HTMLElement", []string{"compact:bool"}},
	{"HTMLMarqueeElement", "HTMLElement", []string{"behavior", "bgColor=bgcolor", "direction", "height", "hspace:ulong:0", "loop:long:-1", "scrollAmount=scrollamount:ulong:6", "scrollDelay=scrolldelay:ulong:85", "trueSpeed=truespeed:bool", "vspace:ulong:0", "width"}},
}

// documentHooks implements the HTML Document named properties (forms,
// images, embeds, objects and iframes by name; images/objects by id).
type documentHooks struct {
	w *Window
	d *dom.Document
}

// isNamedCandidate reports whether n can be a Document named property.
func isNamedCandidate(n *dom.Node) bool {
	if n.Type != dom.ElementNode || !n.IsHTML() {
		return false
	}
	switch n.LocalName {
	case "form", "iframe", "embed", "img", "object":
		return true
	}
	return false
}

// noteNamedMutation keeps the named-property index up to date. The index
// is maintained incrementally: every element touched by a record (the
// added and removed subtrees, or the target of an id/name attribute
// change) is reconciled against its current state, so the cost is
// proportional to the mutation, never to the document. Reconciling reads
// the current tree rather than the record, which keeps the index correct
// when records arrive out of order (observers that mutate during
// delivery).
func (w *Window) noteNamedMutation(rec dom.MutationRecord) {
	idx := w.named
	if idx == nil || w.namedDirty || w.doc == nil || !w.doc.IsHTML {
		return
	}
	switch rec.Type {
	case dom.MutationAttributes:
		if rec.AttributeNamespace == "" && (rec.AttributeName == "id" || rec.AttributeName == "name") && rec.Target != nil {
			idx.reconcile(rec.Target, rec.Target.Root() == &w.doc.Node)
		}
	case dom.MutationChildList:
		// removals first so that a node moved within one record ends up
		// indexed
		for _, list := range [2][]*dom.Node{rec.RemovedNodes, rec.AddedNodes} {
			for _, r := range list {
				if r.Type == dom.ElementNode {
					idx.reconcileSubtree(r, r.Root() == &w.doc.Node)
				}
			}
		}
	}
}

func (h *documentHooks) named(name string) []*dom.Node {
	if name == "" {
		return nil
	}
	return h.w.namedIndex().lookup(false, name)
}

func (h *documentHooks) GetOwn(rt *js.Runtime, key js.PropertyKey) (js.Value, bool, error) {
	if key.IsSymbol() {
		return js.Undefined, false, nil
	}
	ns := h.named(key.String())
	switch len(ns) {
	case 0:
		return js.Undefined, false, nil
	case 1:
		return h.w.Wrap(ns[0]), true, nil
	}
	return h.w.namedCollection(key.String(), false), true, nil
}

// namedCollection returns the live HTMLCollection of the document's
// elements named name (Document or Window named properties with more than
// one element).
func (w *Window) namedCollection(name string, win bool) js.Value {
	return w.liveCollection(&w.doc.Node, func(n *dom.Node) bool {
		if n.Type != dom.ElementNode {
			return false
		}
		k := namedKeysOf(n)
		if win {
			return k.win[0] == name || k.win[1] == name
		}
		return k.doc[0] == name || k.doc[1] == name
	})
}

func (h *documentHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	return false, nil
}

func (h *documentHooks) Delete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	return false, nil
}

func (h *documentHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey { return nil }

// namedKeys are the names under which one element is a Document (doc)
// and Window (win) named property; "" marks an unused slot.
type namedKeys struct {
	doc, win [2]string
}

// namedKeysOf computes the named-property keys of element n.
func namedKeysOf(n *dom.Node) namedKeys {
	var k namedKeys
	k.win[0] = n.ID()
	if n.IsHTML() {
		switch n.LocalName {
		case "form", "iframe", "embed":
			k.doc[0] = n.GetAttr("name")
			k.win[1] = k.doc[0]
		case "img":
			k.doc[0] = n.GetAttr("name")
			k.win[1] = k.doc[0]
			if n.HasAttribute("name") {
				k.doc[1] = k.win[0]
			}
		case "object":
			k.doc[0] = n.GetAttr("name")
			k.doc[1] = k.win[0]
			k.win[1] = k.doc[0]
		}
	}
	if k.doc[1] == k.doc[0] {
		k.doc[1] = ""
	}
	if k.win[1] == k.win[0] {
		k.win[1] = ""
	}
	return k
}

// namedIndexT indexes the Document and Window named properties: the
// elements under each name (unordered) and, per element, its names.
type namedIndexT struct {
	doc, win map[string][]*dom.Node
	nodes    map[*dom.Node]namedKeys // reverse index
}

// namedIndex returns the named-property index of the window's document,
// building it on first use.
func (w *Window) namedIndex() *namedIndexT {
	if w.named != nil && !w.namedDirty {
		return w.named
	}
	idx := &namedIndexT{
		doc: map[string][]*dom.Node{}, win: map[string][]*dom.Node{},
		nodes: map[*dom.Node]namedKeys{},
	}
	w.named, w.namedDirty = idx, false
	if w.doc == nil || !w.doc.IsHTML {
		return idx
	}
	idx.reconcileSubtree(&w.doc.Node, true)
	return idx
}

// reconcileSubtree reconciles every element of the subtree rooted at r
// (not entering shadow trees or template contents); inDoc says whether r
// is in the document tree.
func (idx *namedIndexT) reconcileSubtree(r *dom.Node, inDoc bool) {
	r.Walk(func(n *dom.Node) bool {
		if n.Type == dom.ElementNode {
			idx.reconcile(n, inDoc)
		}
		return true
	})
}

// reconcile updates the entries of element n to its current keys (none
// when it is not in the document tree).
func (idx *namedIndexT) reconcile(n *dom.Node, inDoc bool) {
	var k namedKeys
	if inDoc {
		k = namedKeysOf(n)
	}
	old, had := idx.nodes[n]
	if old == k {
		return
	}
	for i := range old.doc {
		if old.doc[i] != "" && old.doc[i] != k.doc[0] && old.doc[i] != k.doc[1] {
			namedListRemove(idx.doc, old.doc[i], n)
		}
		if old.win[i] != "" && old.win[i] != k.win[0] && old.win[i] != k.win[1] {
			namedListRemove(idx.win, old.win[i], n)
		}
	}
	for i := range k.doc {
		if k.doc[i] != "" && (!had || (k.doc[i] != old.doc[0] && k.doc[i] != old.doc[1])) {
			idx.doc[k.doc[i]] = append(idx.doc[k.doc[i]], n)
		}
		if k.win[i] != "" && (!had || (k.win[i] != old.win[0] && k.win[i] != old.win[1])) {
			idx.win[k.win[i]] = append(idx.win[k.win[i]], n)
		}
	}
	if k == (namedKeys{}) {
		delete(idx.nodes, n)
	} else {
		idx.nodes[n] = k
	}
}

// namedListRemove removes n from m[key] (swapping in the last element).
func namedListRemove(m map[string][]*dom.Node, key string, n *dom.Node) {
	l := m[key]
	for i, x := range l {
		if x != n {
			continue
		}
		if len(l) == 1 {
			delete(m, key)
			return
		}
		last := len(l) - 1
		l[i] = l[last]
		l[last] = nil
		m[key] = l[:last]
		return
	}
}

// lookup returns the elements named key (win selects the Window index), in
// no particular order: callers use the single element or build a live
// collection. The result must not be modified.
func (idx *namedIndexT) lookup(win bool, key string) []*dom.Node {
	if win {
		return idx.win[key]
	}
	return idx.doc[key]
}

// windowPropertiesHooks implements the Window named properties object
// (the prototype of Window.prototype): elements by id, and embed, form,
// iframe, img and object elements by name.
type windowPropertiesHooks struct {
	w *Window
}

func (h *windowPropertiesHooks) GetOwn(rt *js.Runtime, key js.PropertyKey) (js.Value, bool, error) {
	if key.IsSymbol() {
		return js.Undefined, false, nil
	}
	name := key.String()
	if name == "" {
		return js.Undefined, false, nil
	}
	// properties further up the chain (EventTarget.prototype,
	// Object.prototype) win over named properties
	if h.w.eventTargetProto != nil {
		if ok, _ := h.w.eventTargetProto.Has(rt, name); ok {
			return js.Undefined, false, nil
		}
	}
	if idx, ok := key.Index(); ok {
		if els := h.w.frameElements(); int(idx) < len(els) {
			return h.w.frameWindowValue(els[idx]), true, nil
		}
		return js.Undefined, false, nil
	}
	ns := h.w.namedIndex().lookup(true, name)
	// a child navigable whose target name (the frame's name attribute)
	// is name yields its WindowProxy; an iframe matched by id is the
	// element, and one matched only by name is not a named element
	isFrame := func(n *dom.Node) bool { return n.IsHTMLElement("iframe") || n.IsHTMLElement("frame") }
	byNameOnly := 0
	for _, n := range ns {
		if !isFrame(n) || n.GetAttr("name") != name {
			continue
		}
		if v := h.w.frameWindowValue(n); !v.IsNull() {
			return v, true, nil
		}
		if n.GetAttr("id") != name {
			byNameOnly++
		}
	}
	if byNameOnly > 0 {
		kept := make([]*dom.Node, 0, len(ns)-byNameOnly)
		for _, n := range ns {
			if !isFrame(n) || n.GetAttr("id") == name {
				kept = append(kept, n)
			}
		}
		ns = kept
	}
	switch len(ns) {
	case 0:
		return js.Undefined, false, nil
	case 1:
		return h.w.Wrap(ns[0]), true, nil
	}
	return h.w.namedCollection(name, true), true, nil
}

func (h *windowPropertiesHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	return false, nil
}

func (h *windowPropertiesHooks) Delete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	return false, nil
}

func (h *windowPropertiesHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey { return nil }
