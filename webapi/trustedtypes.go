package webapi

// Trusted Types (W3C Trusted Types, as shipped by Chromium): the
// trustedTypes factory of windows and workers, TrustedTypePolicy,
// TrustedHTML / TrustedScript / TrustedScriptURL, the "default" policy,
// and the checks the DOM's injection sinks run when the CSP list has
// require-trusted-types-for 'script' (internal/csp/trustedtypes.go
// decides and words the violations; ReportCSP reports them).
//
// A sink takes either a trusted value of its type (whose string is used
// as is) or a plain string. Without require-trusted-types-for a plain
// string is used unchanged. With it, the default policy (if any) turns
// the string into a value; when it cannot (no default policy, no
// callback, a null or undefined result) a violation is reported and an
// enforced policy makes the sink throw a TypeError in Chromium's wording
// (report-only policies let the string through). Exceptions thrown by
// the default policy propagate to the caller.
//
// Script elements keep [[ScriptText]] (ttScriptTextKey): the TrustedScript
// setters (text, textContent, innerText) set it, and "prepare the script
// element" runs TrustedScriptText, which sends script text that differs
// from it (children changed through the DOM) through the default policy.
// Scripts created by a parser count as trusted (their markup went
// through an HTML sink), unless a TrustedScript setter set the slot.
//
// eval and the Function constructors accept TrustedScript arguments
// (HostGetCodeForEval, ttCodeLike) and send plain strings through the
// default policy (ttCheckEval). Not implemented: getTypeMapping and
// fromLiteral (the latter is not exposed by Chromium 156 either).

import (
	"strings"

	"browser/dom"
	"browser/internal/csp"
	"browser/js"
)

// ttKind is a trusted type.
type ttKind uint8

const (
	ttHTML ttKind = iota + 1
	ttScript
	ttScriptURL
)

func (k ttKind) String() string {
	switch k {
	case ttHTML:
		return "TrustedHTML"
	case ttScript:
		return "TrustedScript"
	case ttScriptURL:
		return "TrustedScriptURL"
	}
	return ""
}

// member is the TrustedTypePolicy / options member creating k.
func (k ttKind) member() string {
	switch k {
	case ttHTML:
		return "createHTML"
	case ttScript:
		return "createScript"
	}
	return "createScriptURL"
}

func (k ttKind) message(defaultFailed bool) string {
	switch {
	case k == ttHTML && defaultFailed:
		return csp.TTMessageHTMLDefault
	case k == ttHTML:
		return csp.TTMessageHTML
	case k == ttScript && defaultFailed:
		return csp.TTMessageScriptDefault
	case k == ttScript:
		return csp.TTMessageScript
	case defaultFailed:
		return csp.TTMessageScriptURLDefault
	}
	return csp.TTMessageScriptURL
}

// trustedValue is the host value of a TrustedHTML, TrustedScript or
// TrustedScriptURL object (immutable).
type trustedValue struct {
	kind ttKind
	s    string
}

// ttPolicy is the host value of a TrustedTypePolicy.
type ttPolicy struct {
	name string
	cb   [4]js.Value // by ttKind: the options' callback (undefined: none)
}

// ttState is a global's Trusted Types state.
type ttState struct {
	names     map[string]struct{} // names of the policies created (bounded)
	def       *ttPolicy           // the default policy
	defObj    *js.Object
	factory   *js.Object
	emptyHTML *js.Object
	emptyScr  *js.Object
	depth     int // nested default policy calls
}

const (
	// maxTTPolicyNames bounds the remembered policy names; later names
	// are not recorded (their duplicates are not detected).
	maxTTPolicyNames = 1 << 16
	// maxTTDefaultDepth bounds re-entrant default policy calls (a
	// default policy assigning to a sink); deeper calls fail as if there
	// were no default policy.
	maxTTDefaultDepth = 16
)

// ttScriptTextKey is the user data key of a script element's
// [[ScriptText]] slot (*string).
const ttScriptTextKey = "webapi.ttScriptText"

func (w *Window) ttS() *ttState {
	if w.tt == nil {
		w.tt = &ttState{names: map[string]struct{}{}}
	}
	return w.tt
}

// trustedOf returns the string of a trusted value of kind k.
func trustedOf(v js.Value, k ttKind) (string, bool) {
	o := v.Object()
	if o == nil {
		return "", false
	}
	// a trusted value of another same-origin realm passes as well: the
	// brand is the internal slot, not the realm (dataHost sees through
	// the membrane)
	if t, ok := dataHost(o).(*trustedValue); ok && t.kind == k {
		return t.s, true
	}
	return "", false
}

func (w *Window) newTrusted(k ttKind, s string) *js.Object {
	return w.rt.NewHostObject(w.classes[k.String()].JS, &trustedValue{kind: k, s: s})
}

// ttRequired reports whether the global's CSP list has
// require-trusted-types-for 'script' (enforced or report-only).
func (w *Window) ttRequired() bool {
	return w != nil && w.CSPList().RequiresTrustedTypes()
}

// ttApplyDefault runs the default policy's callback for k on s ("Process
// value with a default policy"): ok is false when there is no default
// policy or callback, or the callback returned null or undefined; err is
// an exception the callback threw.
func (w *Window) ttApplyDefault(k ttKind, s, sink string) (out string, ok bool, err error) {
	st := w.ttS()
	if st.def == nil || st.depth >= maxTTDefaultDepth {
		return "", false, nil
	}
	fn := st.def.cb[k]
	if !fn.IsCallable() {
		return "", false, nil
	}
	st.depth++
	v, err := w.rt.Call(fn, js.Undefined, js.String(s), js.String(k.String()), js.String(sink))
	st.depth--
	if err != nil {
		return "", false, err
	}
	if v.IsNullish() {
		return "", false, nil
	}
	str, err := w.rt.ToString(v)
	if err != nil {
		return "", false, err
	}
	return str, true, nil
}

// ttReportSink reports a sink violation for plain string s and returns
// whether the sink may use it (only report-only policies objected).
func (w *Window) ttReportSink(msg, sink, s string, el *dom.Node) bool {
	res := w.CSPList().CheckTrustedTypeSink(msg, sink, s)
	if len(res.Violations) > 0 {
		file, line, col := w.cspScriptLocation()
		w.ReportCSP(res.Violations, el, file, line, col)
	}
	return res.Allowed
}

// ttCompliant implements "Get Trusted Type compliant string" for a plain
// string s reaching sink (Chromium's sample prefix, e.g. "Element
// innerHTML"): it returns the string to use, or throws (errPrefix + the
// message, e.g. "Failed to set the 'innerHTML' property on 'Element': ").
func (w *Window) ttCompliant(c *Call, k ttKind, s, sink, errPrefix string) string {
	if !w.ttRequired() {
		return s
	}
	out, ok, err := w.ttApplyDefault(k, s, sink)
	c.Check(err)
	if ok {
		return out
	}
	msg := k.message(w.ttS().def != nil)
	if w.ttReportSink(msg, sink, s, nil) {
		return s
	}
	c.TypeError("%s", errPrefix+msg)
	return ""
}

// ttValue converts sink argument v of type k: the string of a trusted
// value of that type, else ToString(v) (null as "" when nullEmpty, for
// [LegacyNullToEmptyString]) through ttCompliant.
func (w *Window) ttValue(c *Call, v js.Value, k ttKind, nullEmpty bool, sink, errPrefix string) string {
	if s, ok := trustedOf(v, k); ok {
		return s
	}
	s := ""
	if !(nullEmpty && v.IsNull()) {
		s = w.toStr(v)
	}
	return w.ttCompliant(c, k, s, sink, errPrefix)
}

// ttSetErr and ttExecErr are Chromium's TypeError prefixes of an
// attribute setter and an operation.
func ttSetErr(iface, attr string) string {
	return "Failed to set the '" + attr + "' property on '" + iface + "': "
}

func ttExecErr(iface, op string) string {
	return "Failed to execute '" + op + "' on '" + iface + "': "
}

// ---------------------------------------------------------------------------
// Attributes

// ttEventHandlerAttr reports whether name is an event handler content
// attribute for getAttributeType and the attribute sinks: every handler
// webapi compiles (knownHandler, SMIL onbegin/onend/onrepeat) and
// Element's fullscreen handlers.
func ttEventHandlerAttr(name string) bool {
	if len(name) < 3 || !strings.HasPrefix(name, "on") {
		return false
	}
	typ := name[2:]
	switch typ {
	case "begin", "end", "repeat", "fullscreenchange", "fullscreenerror", "encrypted", "waitingforkey",
		"touchstart", "touchend", "touchmove", "touchcancel":
		return true
	}
	return knownHandler[typ]
}

// ttAttrType is "Get Trusted Type data for attribute": the trusted type
// an attribute (local name, namespace "" = none) of an element (local
// name, namespace) requires, with Chromium's sample prefix; 0 if none.
// Local names are compared as given (the caller lowercases HTML).
func ttAttrType(elLocal, elNS, attr, attrNS string) (ttKind, string) {
	if attrNS == "" && ttEventHandlerAttr(attr) &&
		(elNS == dom.NamespaceHTML || elNS == dom.NamespaceSVG || elNS == dom.NamespaceMathML) {
		return ttScript, "Element " + attr
	}
	switch elNS {
	case dom.NamespaceHTML:
		if attrNS != "" {
			return 0, ""
		}
		switch {
		case elLocal == "iframe" && attr == "srcdoc":
			return ttHTML, "HTMLIFrameElement srcdoc"
		case elLocal == "script" && attr == "src":
			return ttScriptURL, "HTMLScriptElement src"
		case elLocal == "embed" && attr == "src":
			return ttScriptURL, "HTMLEmbedElement src"
		case elLocal == "object" && (attr == "data" || attr == "codebase"):
			return ttScriptURL, "HTMLObjectElement " + attr
		}
	case dom.NamespaceSVG:
		if elLocal == "script" && attr == "href" && (attrNS == "" || attrNS == dom.NamespaceXLink) {
			return ttScriptURL, "SVGScriptElement href"
		}
	}
	return 0, ""
}

// ttAttrValue converts the value argument of an attribute setter
// (setAttribute, setAttributeNS, SVGAnimatedString.baseVal; errPrefix
// from ttExecErr or ttSetErr) for the attribute (local name, namespace)
// of el.
func (w *Window) ttAttrValue(c *Call, el *dom.Node, local, ns string, v js.Value, errPrefix string) string {
	if !w.ttRequired() {
		return w.toStr(v)
	}
	k, sink := ttAttrType(el.LocalName, el.Namespace, local, ns)
	if k == 0 {
		return w.toStr(v)
	}
	return w.ttValue(c, v, k, false, sink, errPrefix)
}

// ttAttrString checks a plain string value of an Attr node set on el
// (setAttributeNode, setNamedItem, Attr.value).
func (w *Window) ttAttrString(c *Call, el *dom.Node, local, ns, s, errPrefix string) string {
	if el == nil {
		return s
	}
	k, sink := ttAttrType(el.LocalName, el.Namespace, local, ns)
	if k == 0 {
		return s
	}
	return w.ttCompliant(c, k, s, sink, errPrefix)
}

// ttSetAttributeValue converts the value argument of
// setAttribute(qname, value) on el.
func (w *Window) ttSetAttributeValue(c *Call, el *dom.Node, qname string, v js.Value) string {
	if !w.ttRequired() {
		return w.toStr(v)
	}
	local, ns := ttSetAttrName(el, qname)
	return w.ttAttrValue(c, el, local, ns, v, ttExecErr("Element", "setAttribute"))
}

// ttSetAttrName returns the local name and namespace setAttribute(qname)
// affects: an existing attribute with that qualified name, else qname
// itself (lowercased on HTML elements of HTML documents) without
// namespace.
func ttSetAttrName(el *dom.Node, qname string) (string, string) {
	qname = lowerIfHTML(el, qname)
	for _, a := range el.Attrs {
		if a.QualifiedName() == qname {
			return a.Name, a.Namespace
		}
	}
	return qname, ""
}

// ---------------------------------------------------------------------------
// Script elements

// ttNoteScriptText sets el's [[ScriptText]] (a TrustedScript setter
// changed its text).
func ttNoteScriptText(el *dom.Node, s string) {
	el.SetUserData(ttScriptTextKey, &s)
}

// TrustedScriptText implements the Trusted Types step of "prepare the
// script element" for inline script el with child text content text:
// unless el's [[ScriptText]] equals text (or el came from a parser and no
// TrustedScript setter ran), text goes through the default policy
// ("HTMLScriptElement text" / "SVGScriptElement text"). It returns the
// source to run and false when the script must not run (the violation is
// reported). Loop goroutine.
func (w *Window) TrustedScriptText(el *dom.Node, text string) (string, bool) {
	if w == nil || el == nil || !w.ttRequired() {
		return text, true
	}
	slot, _ := el.UserData(ttScriptTextKey).(*string)
	if slot != nil && *slot == text || slot == nil && (el.ParserInserted() || text == "") {
		return text, true
	}
	sink, what := "HTMLScriptElement text", "HTMLScriptElement"
	if el.Namespace == dom.NamespaceSVG {
		sink, what = "SVGScriptElement text", "SVGScriptElement"
	}
	out, ok, err := w.ttApplyDefault(ttScript, text, sink)
	if err != nil {
		w.reportException(err)
		return "", false
	}
	if ok {
		return out, true
	}
	msg := csp.TTMessageScriptElement
	if w.ttS().def != nil {
		msg = csp.TTMessageScriptElementDflt
	}
	if w.ttReportSink(msg, sink, text, el) {
		return text, true
	}
	w.consoleOut("error", "This document requires 'TrustedScript' assignment. An "+what+" was directly modified and will not be executed.")
	return "", false
}

// TrustedJavaScriptURL implements the Trusted Types step of "evaluate a
// javascript: URL" in this window: src (the URL without "javascript:",
// percent-decoded) is a plain string reaching the "Location href" sink.
// It returns the source to run and false when the navigation must not
// run (the violation is reported; no exception, as in Chromium). Loop
// goroutine.
func (w *Window) TrustedJavaScriptURL(src string) (string, bool) {
	if w == nil || !w.ttRequired() {
		return src, true
	}
	out, ok, err := w.ttApplyDefault(ttScript, src, "Location href")
	if err == nil && ok {
		return out, true
	}
	// an exception in the default policy counts as a failure here (not
	// reported as an error event; Chromium)
	msg := csp.TTMessageJavaScriptURL
	if w.ttS().def != nil {
		msg = csp.TTMessageJavaScriptURLDflt
	}
	return src, w.ttReportSink(msg, "Location href", src, nil)
}

// ---------------------------------------------------------------------------
// eval, Function, string timers

// ttCodeLike is the realm's HostGetCodeForEval (TC39 Dynamic Code Brand
// Checks, shipped by Chromium): eval of a TrustedScript compiles its
// data instead of returning the object. BotGuard (YouTube, Google
// sign-in) tests eval(policy.createScript("1")) === 1 under
// require-trusted-types-for 'script' and fails without it.
func ttCodeLike(o *js.Object) (string, bool) {
	if t, ok := dataHost(o).(*trustedValue); ok && t.kind == ttScript {
		return t.s, true
	}
	return "", false
}

// ttIsTrustedArg reports whether compile argument v is a TrustedScript
// whose data is s (the string the compiler got from it).
func ttIsTrustedArg(v js.Value, s string) bool {
	d, ok := trustedOf(v, ttScript)
	return ok && d == s
}

// ttCheckEval is the Trusted Types part of checkCompileStringsReq (Trusted
// Types' EnsureCSPDoesNotBlockStringCompilation, steps 1-2, as Chromium):
// source compiled by eval or a Function constructor passes when every
// argument it came from is a TrustedScript with that text; otherwise the
// whole source goes through the default policy, whose result must be
// the same text, and without one a violation is reported and an enforced
// policy refuses compilation (EvalError, Chromium's wording). req may be
// nil (a hook without arguments: no default policy, no sample). Loop
// goroutine.
func (w *Window) ttCheckEval(req *js.CompileRequest) error {
	if !w.ttRequired() {
		return nil
	}
	sink, code := "eval", ""
	if req != nil {
		code = req.Code
		if req.Kind == js.CompileFunction {
			sink = "Function"
		}
		trusted := ttIsTrustedArg(req.BodyArg, req.Body) && len(req.ParamArgs) == len(req.Params)
		for i := 0; trusted && i < len(req.ParamArgs); i++ {
			trusted = ttIsTrustedArg(req.ParamArgs[i], req.Params[i])
		}
		if trusted {
			return nil
		}
		out, ok, err := w.ttApplyDefault(ttScript, code, sink)
		if err != nil {
			return err
		}
		if ok {
			if out == code {
				return nil
			}
			return w.rt.NewError(js.EvalError, "%s", csp.TTMessageEvalError)
		}
	}
	if sink == "Function" {
		// Chromium's sample drops V8's "(function anonymous" prefix
		code = strings.TrimPrefix(code, "(function anonymous")
	}
	if w.ttReportSink(ttScript.message(w.ttS().def != nil), sink, code, nil) {
		return nil
	}
	return w.rt.NewError(js.EvalError, "%s", csp.TTMessageEvalError)
}

// evalBlockedMessage is the message of the EvalError for eval or a
// Function constructor that the CSP directive d blocks. Chromium words it
// as a Trusted Types refusal in a document that enforces Trusted Types,
// also when the source got past the default policy (as measured in
// Chromium 156).
func (w *Window) evalBlockedMessage(d string) string {
	if w.CSPList().EnforcesTrustedTypes() {
		return csp.TTMessageEvalError
	}
	return cspEvalErrorMessage(d)
}

// ttTimerSource converts a string timer handler (setTimeout(string))
// to the source to compile.
func (w *Window) ttTimerSource(c *Call, v js.Value, op string) string {
	iface := "Window"
	if w.wk != nil {
		iface = "WorkerGlobalScope"
	}
	return w.ttValue(c, v, ttScript, false, iface+" "+op, ttExecErr(iface, op))
}

// ---------------------------------------------------------------------------
// Bindings

// ttPropertyTypes are getPropertyType's element-specific properties of
// HTML elements.
var ttPropertyTypes = map[[2]string]ttKind{
	{"iframe", "srcdoc"}:      ttHTML,
	{"script", "innerText"}:   ttScript,
	{"script", "text"}:        ttScript,
	{"script", "textContent"}: ttScript,
	{"script", "src"}:         ttScriptURL,
	{"embed", "src"}:          ttScriptURL,
	{"object", "data"}:        ttScriptURL,
	{"object", "codebase"}:    ttScriptURL,
}

func (w *Window) installTrustedTypes() {
	win := w.classes["Window"]
	if win == nil {
		return
	}
	st := w.ttS()
	// TrustedHTML, TrustedScript, TrustedScriptURL
	for _, k := range []ttKind{ttHTML, ttScript, ttScriptURL} {
		cl := w.DefineClass(k.String(), "", ttIllegal(k.String()), 0)
		str := func(c *Call) js.Value { return Str(HostAs[*trustedValue](c).s) }
		cl.Method("toJSON", 0, str)
		cl.Method("toString", 0, str)
	}
	st.emptyHTML = w.newTrusted(ttHTML, "")
	st.emptyScr = w.newTrusted(ttScript, "")

	// TrustedTypePolicy
	pc := w.DefineClass("TrustedTypePolicy", "", ttIllegal("TrustedTypePolicy"), 0)
	pc.Getter("name", func(c *Call) js.Value { return Str(HostAs[*ttPolicy](c).name) })
	for _, k := range []ttKind{ttHTML, ttScript, ttScriptURL} {
		pc.Method(k.member(), 1, func(c *Call) js.Value {
			p := HostAs[*ttPolicy](c)
			c.Need(1)
			in := c.Str(0)
			fn := p.cb[k]
			if !fn.IsCallable() {
				c.TypeError("Failed to execute '%s' on 'TrustedTypePolicy': Policy %s's TrustedTypePolicyOptions did not specify a '%s' member.",
					k.member(), p.name, k.member())
			}
			args := make([]js.Value, 0, len(c.Args))
			args = append(args, Str(in))
			if len(c.Args) > 1 {
				args = append(args, c.Args[1:]...)
			}
			v := c.Call(fn, js.Undefined, args...)
			s := ""
			if !v.IsNullish() {
				s = w.toStr(v)
			}
			return w.newTrusted(k, s).Value()
		})
	}

	// TrustedTypePolicyFactory
	fc := w.DefineClass("TrustedTypePolicyFactory", "", ttIllegal("TrustedTypePolicyFactory"), 0)
	fc.Method("createPolicy", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.Str(0)
		p := &ttPolicy{name: name}
		if o := c.Arg(1); !o.IsNullish() {
			oo := o.Object()
			if oo == nil {
				c.TypeError("Failed to execute 'createPolicy' on 'TrustedTypePolicyFactory': The provided value is not of type 'TrustedTypePolicyOptions'.")
			}
			for _, k := range []ttKind{ttHTML, ttScript, ttScriptURL} { // lexicographic order
				v := c.Get(oo, k.member())
				if v.IsUndefined() {
					continue
				}
				if !v.IsCallable() {
					c.TypeError("Failed to execute 'createPolicy' on 'TrustedTypePolicyFactory': Failed to read the '%s' property from 'TrustedTypePolicyOptions': The given value is not a function.", k.member())
				}
				p.cb[k] = v
			}
		}
		_, dup := st.names[name]
		if l := w.CSPList(); !l.Empty() {
			res := l.CheckTrustedTypePolicy(name, dup)
			if len(res.Violations) > 0 {
				file, line, col := w.cspScriptLocation()
				w.ReportCSP(res.Violations, nil, file, line, col)
			}
			if !res.Allowed {
				if res.DuplicateRefused() {
					c.TypeError("Failed to execute 'createPolicy' on 'TrustedTypePolicyFactory': Policy with name \"%s\" already exists.", name)
				}
				c.TypeError("Failed to execute 'createPolicy' on 'TrustedTypePolicyFactory': Policy \"%s\" disallowed.", name)
			}
		}
		if name == "default" && st.def != nil {
			c.TypeError("Failed to execute 'createPolicy' on 'TrustedTypePolicyFactory': Policy with name \"default\" already exists.")
		}
		if _, exists := st.names[name]; !exists && len(st.names) >= maxTTPolicyNames {
			c.TypeError("Failed to execute 'createPolicy' on 'TrustedTypePolicyFactory': Policy limit exceeded.")
		}
		st.names[name] = struct{}{}
		o := w.rt.NewHostObject(pc.JS, p)
		if name == "default" {
			st.def, st.defObj = p, o
		}
		return o.Value()
	})
	is := func(k ttKind) Fn {
		return func(c *Call) js.Value {
			_, ok := trustedOf(c.Arg(0), k)
			return Bool(ok)
		}
	}
	fc.Method("isHTML", 1, is(ttHTML))
	fc.Method("isScript", 1, is(ttScript))
	fc.Method("isScriptURL", 1, is(ttScriptURL))
	fc.Getter("emptyHTML", func(c *Call) js.Value { return st.emptyHTML.Value() })
	fc.Getter("emptyScript", func(c *Call) js.Value { return st.emptyScr.Value() })
	nsArg := func(c *Call, i int) string {
		s, ok := c.NullableStr(i)
		if !ok {
			return ""
		}
		return s
	}
	typeName := func(k ttKind) js.Value {
		if k == 0 {
			return js.Null
		}
		return Str(k.String())
	}
	fc.Method("getAttributeType", 2, func(c *Call) js.Value {
		c.Need(2)
		tag, attr := strings.ToLower(c.Str(0)), strings.ToLower(c.Str(1))
		elNS, attrNS := nsArg(c, 2), nsArg(c, 3)
		if elNS == "" {
			elNS = dom.NamespaceHTML
		}
		k, _ := ttAttrType(tag, elNS, attr, attrNS)
		return typeName(k)
	})
	fc.Method("getPropertyType", 2, func(c *Call) js.Value {
		c.Need(2)
		tag, prop := strings.ToLower(c.Str(0)), c.Str(1)
		elNS := nsArg(c, 2)
		if elNS == "" {
			elNS = dom.NamespaceHTML
		}
		if prop == "innerHTML" || prop == "outerHTML" {
			return typeName(ttHTML)
		}
		if elNS != dom.NamespaceHTML {
			return js.Null
		}
		return typeName(ttPropertyTypes[[2]string{tag, prop}])
	})
	fc.Getter("defaultPolicy", func(c *Call) js.Value {
		if st.defObj == nil {
			return js.Null
		}
		return st.defObj.Value()
	})
	st.factory = w.rt.NewHostObject(fc.JS, st)
	win.Getter("trustedTypes", func(c *Call) js.Value { return st.factory.Value() })

	if w.wk == nil && w.doc != nil {
		w.installTrustedTypeSinks()
	}
}

// ttIllegal is the constructor of a non-constructible interface, with
// Chromium's message.
func ttIllegal(iface string) Fn {
	return func(c *Call) js.Value {
		c.TypeError("Failed to construct '%s': Illegal constructor", iface)
		return js.Undefined
	}
}

// installTrustedTypeSinks replaces the reflected attributes whose setters
// are Trusted Types sinks (script.src, iframe.srcdoc, embed.src,
// object.data) and the script text setters.
func (w *Window) installTrustedTypeSinks() {
	urlProp := func(iface, attr string, k ttKind) {
		cl := w.classes[iface]
		if cl == nil {
			return
		}
		sink, errp := iface+" "+attr, ttSetErr(iface, attr)
		cl.Prop(attr, func(c *Call) js.Value {
			if k == ttHTML {
				return Str(c.Node().GetAttr(attr))
			}
			return Str(w.reflectURL(c.Node(), attr))
		}, func(c *Call, v js.Value) {
			c.Node().SetAttribute(attr, w.ttValue(c, v, k, false, sink, errp))
		})
	}
	urlProp("HTMLScriptElement", "src", ttScriptURL)
	urlProp("HTMLIFrameElement", "srcdoc", ttHTML)
	urlProp("HTMLEmbedElement", "src", ttScriptURL)
	urlProp("HTMLObjectElement", "data", ttScriptURL)
	// HTMLObjectElement.codeBase reflects the "codebase" attribute.
	if cl := w.classes["HTMLObjectElement"]; cl != nil {
		sink, errp := "HTMLObjectElement codeBase", ttSetErr("HTMLObjectElement", "codeBase")
		cl.Prop("codeBase", func(c *Call) js.Value {
			return Str(w.reflectURL(c.Node(), "codebase"))
		}, func(c *Call, v js.Value) {
			c.Node().SetAttribute("codebase", w.ttValue(c, v, ttScriptURL, false, sink, errp))
		})
	}
}

// ttScriptTextSetter converts a value assigned to a script text property
// (text, textContent, innerText) of an HTML script element and records
// [[ScriptText]].
func (w *Window) ttScriptTextSetter(c *Call, el *dom.Node, v js.Value, prop string, nullEmpty bool) string {
	s := w.ttValue(c, v, ttScript, nullEmpty, "HTMLScriptElement "+prop, ttSetErr("HTMLScriptElement", prop))
	ttNoteScriptText(el, s)
	return s
}

// isHTMLScript reports whether el is an HTML script element (whose text
// setters are TrustedScript sinks).
func isHTMLScript(el *dom.Node) bool {
	return el != nil && el.Type == dom.ElementNode && el.Namespace == dom.NamespaceHTML && el.LocalName == "script"
}
