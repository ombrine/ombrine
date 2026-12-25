package webapi

import (
	"strconv"
	"strings"
	"sync"
	"unicode"

	"browser/css"
	"browser/dom"
	"browser/internal/origin"
	"browser/js"
	"browser/netload"
	"browser/style"
)

// ---------------------------------------------------------------------------
// CSSStyleDeclaration

// styleDecl hosts a CSSStyleDeclaration: an element's inline style, a
// rule's style, or a (read-only, live) computed style.
type styleDecl struct {
	w        *Window
	el       *dom.Node // inline style owner, or computed style element
	block    *css.DeclarationBlock
	attrText string // style attribute text the block was parsed from
	updating bool
	setText  bool // cssText setter: the attribute is written even when unchanged

	computed bool
	pseudo   css.PseudoElement

	rule *ruleHost // CSSRule.style
}

func (s *styleDecl) readOnly() bool { return s.computed }

// sync returns the block, reparsing the style attribute if it changed.
func (s *styleDecl) sync() *css.DeclarationBlock {
	if s.computed {
		return nil
	}
	if s.rule != nil {
		if s.block == nil {
			s.block = css.ParseDeclarationBlock(declsText(ruleDecls(s.rule.rule)))
			s.block.OnChange = func() { s.rule.setDecls(s.block) }
		}
		return s.block
	}
	cur := s.el.GetAttr("style")
	if s.block == nil || (!s.updating && cur != s.attrText) {
		s.block = css.ParseDeclarationBlock(cur)
		if strings.Contains(cur, "url(") {
			s.block.BaseURL = s.w.nodeBaseURL(s.el)
		}
		if r := s.w.host.Resolver(); r != nil {
			s.block.Memo = r.InlineMemo() // this document's memo only
		}
		s.attrText = cur
		b := s.block
		s.block.OnChange = func() {
			if s.block != b {
				return
			}
			text := b.CssText()
			if text == s.attrText && !s.setText && s.el.HasAttribute("style") {
				// an unchanged value queues no attribute mutation (as
				// in Blink): observers that write the styles they
				// observe must not loop forever
				return
			}
			s.attrText = text
			s.updating = true
			if f := s.w.OnCSSOMStyleWrite; f != nil {
				f(s.el, text)
			}
			s.el.SetAttribute("style", text)
			s.updating = false
		}
	}
	return s.block
}

func declsText(ds []css.Declaration) string {
	var parts []string
	for i := range ds {
		parts = append(parts, ds[i].String())
	}
	return strings.Join(parts, "; ")
}

func ruleDecls(r css.Rule) []css.Declaration {
	switch r := r.(type) {
	case *css.StyleRule:
		return r.Declarations()
	case *css.FontFaceRule:
		return r.Decls
	case *css.PageRule:
		return r.Decls
	case *css.Keyframe:
		return r.Decls
	}
	return nil
}

func (s *styleDecl) computedStyle() *css.ComputedStyle {
	r := s.w.host.Resolver()
	if r == nil || s.el == nil || !s.el.IsConnected() {
		return nil
	}
	get := func() *css.ComputedStyle {
		if s.pseudo != css.PseudoNone {
			return r.PseudoStyle(s.el, s.pseudo)
		}
		return r.Style(s.el)
	}
	cs := get()
	if r.Engine != nil {
		if used, pending := r.Engine.UsesContainerQueries(); used || pending {
			// cq units or @container met a container not laid out yet:
			// lay out (which restyles container dependents) and read again
			s.w.layoutTree()
			cs = get()
		}
	}
	if cs != nil && (cs.Position == css.PositionAbsolute || cs.Position == css.PositionFixed) &&
		(cs.HasAnchorFunctions() || cs.RareResetStyle != nil && len(cs.PositionTryFallbacks) > 0) {
		// anchor positioning: anchor functions and the chosen position
		// option resolve at layout
		if eff := s.w.layoutTree().AnchoredStyle(s.el, s.pseudo); eff != nil {
			cs = eff
		}
	}
	return cs
}

var computedProps []string

func allComputedProps() []string {
	if computedProps == nil {
		for _, p := range css.AllProperties() {
			if !css.IsShorthand(p) && !strings.HasPrefix(p, "--") {
				computedProps = append(computedProps, p)
			}
		}
	}
	return computedProps
}

func (s *styleDecl) length() int {
	if s.computed {
		if s.computedStyle() == nil {
			return 0
		}
		return len(allComputedProps())
	}
	return s.sync().Length()
}

func (s *styleDecl) item(i int) string {
	if s.computed {
		ps := allComputedProps()
		if i < 0 || i >= len(ps) || s.computedStyle() == nil {
			return ""
		}
		return ps[i]
	}
	return s.sync().Item(i)
}

func (s *styleDecl) get(name string) string {
	if s.computed {
		cs := s.computedStyle()
		if cs == nil {
			return ""
		}
		if v, ok := s.usedValue(name); ok {
			return v
		}
		return cs.GetPropertyValue(name)
	}
	return s.sync().GetPropertyValue(name)
}

func (s *styleDecl) priority(name string) string {
	if s.computed {
		return ""
	}
	return s.sync().GetPropertyPriority(name)
}

func (s *styleDecl) checkWritable(c *Call) {
	if s.readOnly() {
		c.DOMError("NoModificationAllowedError", "These styles are computed, and therefore read-only.")
	}
}

// cssPropertyName maps a camelCase / webkit-cased IDL attribute name to a
// CSS property name; "" if it does not name a supported property.
func cssPropertyName(attr string) string {
	if attr == "" || strings.HasPrefix(attr, "--") {
		return ""
	}
	propNameMu.Lock()
	v, ok := propNameCache[attr]
	propNameMu.Unlock()
	if ok {
		return v
	}
	var name string
	switch {
	case attr == "cssFloat":
		name = "float"
	case strings.Contains(attr, "-"):
		if attr == strings.ToLower(attr) && css.IsKnownProperty(attr) {
			name = attr
		}
	default:
		var b strings.Builder
		for i, r := range attr {
			if unicode.IsUpper(r) {
				b.WriteByte('-')
				b.WriteRune(unicode.ToLower(r))
			} else {
				if i == 0 && strings.HasPrefix(attr, "webkit") {
					b.WriteByte('-')
				}
				b.WriteRune(r)
			}
		}
		name = b.String()
		if strings.HasPrefix(name, "-webkit") && !strings.HasPrefix(attr, "webkit") && !strings.HasPrefix(attr, "Webkit") {
			name = ""
		}
		if name != "" && !css.IsKnownProperty(name) {
			name = ""
		}
	}
	propNameMu.Lock()
	if len(propNameCache) < 10000 {
		propNameCache[attr] = name
	}
	propNameMu.Unlock()
	return name
}

// propNameCache is shared by every window (pages run on their own
// goroutines), hence the mutex.
var (
	propNameMu    sync.Mutex
	propNameCache = map[string]string{}
)

// styleHooks exposes indices and CSS property attributes.
type styleHooks struct {
	s *styleDecl
}

func (h *styleHooks) GetOwn(rt *js.Runtime, key js.PropertyKey) (js.Value, bool, error) {
	if key.IsSymbol() {
		return js.Undefined, false, nil
	}
	if i, ok := key.Index(); ok {
		if int(i) < h.s.length() {
			return js.String(h.s.item(int(i))), true, nil
		}
		return js.Undefined, false, nil
	}
	if name := cssPropertyName(key.String()); name != "" {
		// computed styles can cost a lot: interruptible (hostinterrupt.go)
		return h.s.w.hostHook(func() js.Value { return js.String(h.s.get(name)) })
	}
	return js.Undefined, false, nil
}

func (h *styleHooks) SetOwn(rt *js.Runtime, key js.PropertyKey, v js.Value) (bool, error) {
	if key.IsSymbol() {
		return false, nil
	}
	if _, ok := key.Index(); ok {
		return true, nil
	}
	name := cssPropertyName(key.String())
	if name == "" {
		return false, nil
	}
	if h.s.readOnly() {
		return true, h.s.w.toJSError(DOMErr("NoModificationAllowedError", "Failed to set the '"+key.String()+"' property on 'CSSStyleDeclaration': These styles are computed, and therefore read-only."))
	}
	val := ""
	if !v.IsNull() {
		str, err := rt.ToString(v)
		if err != nil {
			return true, err
		}
		val = str
	}
	// [CEReactions] (CSSStyleProperties named setters): the style
	// attribute change reaches attributeChangedCallback before returning
	h.s.w.ceReactions(func() { h.s.setProperty(name, val, "") })
	return true, nil
}

func (h *styleHooks) Delete(rt *js.Runtime, key js.PropertyKey) (bool, error) {
	if key.IsSymbol() {
		return false, nil
	}
	if cssPropertyName(key.String()) != "" {
		return true, nil
	}
	return false, nil
}

func (h *styleHooks) OwnKeys(rt *js.Runtime) []js.PropertyKey {
	n := h.s.length()
	if n > 100000 {
		n = 100000
	}
	keys := make([]js.PropertyKey, n)
	for i := range keys {
		keys[i] = js.StrKey(strconv.Itoa(i))
	}
	return keys
}

func (s *styleDecl) setProperty(name, value, prio string) {
	b := s.sync()
	if s.el != nil && b.BaseURL == "" && strings.Contains(value, "url(") {
		b.BaseURL = s.w.nodeBaseURL(s.el)
	}
	if strings.TrimSpace(value) == "" {
		b.RemoveProperty(name)
		return
	}
	b.SetProperty(name, value, prio)
}

func (w *Window) newStyleDecl(s *styleDecl) *js.Object {
	return w.rt.NewExoticObject(w.classes["CSSStyleDeclaration"].JS, s, &styleHooks{s})
}

// inlineStyle returns the element's style object (cached).
func (w *Window) inlineStyle(el *dom.Node) js.Value {
	return w.cachedObject(el, "webapi.style", func() js.Value {
		return w.newStyleDecl(&styleDecl{w: w, el: el}).Value()
	})
}

// inlineStyleMixin adds ElementCSSInlineStyle.style.
func (w *Window) inlineStyleMixin(cl *Class) {
	cl.PutForwards("style", func(c *Call) js.Value { return w.inlineStyle(c.Node()) }, "cssText")
	cl.Getter("attributeStyleMap", func(c *Call) js.Value { return js.Undefined })
}

// ComputedStyle returns window.getComputedStyle(el) as a Go value for tests.
func (w *Window) computedDecl(el *dom.Node, pseudo css.PseudoElement) js.Value {
	return w.newStyleDecl(&styleDecl{w: w, el: el, computed: true, pseudo: pseudo}).Value()
}

func parsePseudo(s string) (css.PseudoElement, bool) {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return css.PseudoNone, true
	}
	switch s {
	case "::before", ":before":
		return css.PseudoBefore, true
	case "::after", ":after":
		return css.PseudoAfter, true
	case "::first-line", ":first-line":
		return css.PseudoFirstLine, true
	case "::first-letter", ":first-letter":
		return css.PseudoFirstLetter, true
	case "::marker":
		return css.PseudoMarker, true
	case "::placeholder":
		return css.PseudoPlaceholder, true
	case "::selection":
		return css.PseudoSelection, true
	case "::backdrop":
		return css.PseudoBackdrop, true
	case "::file-selector-button":
		return css.PseudoFileSelectorButton, true
	}
	return css.PseudoNone, false
}

func (w *Window) installCSSOM() {
	sd := w.DefineClass("CSSStyleDeclaration", "", nil, 0)
	sh := func(c *Call) *styleDecl { return HostAs[*styleDecl](c) }
	sd.Prop("cssText", func(c *Call) js.Value {
		s := sh(c)
		if s.computed {
			return Str("")
		}
		return Str(s.sync().CssText())
	}, func(c *Call, v js.Value) {
		s := sh(c)
		s.checkWritable(c)
		b := s.sync()
		s.setText = true
		b.SetCssText(w.toStr(v))
		s.setText = false
	})
	sd.Getter("length", func(c *Call) js.Value { return Int(sh(c).length()) })
	sd.Method("item", 1, func(c *Call) js.Value { c.Need(1); return Str(sh(c).item(int(c.ULong(0)))) })
	sd.Method("getPropertyValue", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.Str(0)
		if !strings.HasPrefix(name, "--") {
			name = strings.ToLower(name)
		}
		return Str(sh(c).get(name))
	})
	sd.Method("getPropertyPriority", 1, func(c *Call) js.Value {
		c.Need(1)
		name := c.Str(0)
		if !strings.HasPrefix(name, "--") {
			name = strings.ToLower(name)
		}
		return Str(sh(c).priority(name))
	})
	sd.Method("setProperty", 2, func(c *Call) js.Value {
		c.Need(2)
		s := sh(c)
		s.checkWritable(c)
		name := c.Str(0)
		if !strings.HasPrefix(name, "--") {
			name = strings.ToLower(name)
			if !css.IsKnownProperty(name) {
				return js.Undefined
			}
		}
		val := ""
		if !c.Arg(1).IsNull() {
			val = c.Str(1)
		}
		prio := strings.ToLower(c.StrOr(2, ""))
		if prio != "" && prio != "important" {
			return js.Undefined
		}
		s.setProperty(name, val, prio)
		return js.Undefined
	})
	sd.Method("removeProperty", 1, func(c *Call) js.Value {
		c.Need(1)
		s := sh(c)
		s.checkWritable(c)
		name := c.Str(0)
		if !strings.HasPrefix(name, "--") {
			name = strings.ToLower(name)
		}
		return Str(s.sync().RemoveProperty(name))
	})
	sd.Getter("parentRule", func(c *Call) js.Value {
		if r := sh(c).rule; r != nil {
			return w.ruleObject(r.rule, r.sheet, r.parent)
		}
		return js.Null
	})
	// CSS2Properties: cssFloat as an accessor too (it is not hyphenated)
	sd.Prop("cssFloat", func(c *Call) js.Value { return Str(sh(c).get("float")) }, func(c *Call, v js.Value) {
		s := sh(c)
		s.checkWritable(c)
		s.setProperty("float", w.toStr(v), "")
	})

	w.classes["Window"].Method("getComputedStyle", 1, func(c *Call) js.Value {
		c.Need(1)
		el := c.ElementArg(0)
		// CSSOM: a null/undefined pseudoElt, the empty string or a string
		// not starting with ":" means the element itself.
		p := css.PseudoNone
		if a := c.Arg(1); !a.IsNull() && !a.IsUndefined() {
			if s := c.Str(1); strings.HasPrefix(s, ":") {
				var ok bool
				if p, ok = parsePseudo(s); !ok {
					p = css.PseudoUnsupported
				}
			}
		}
		return w.computedDecl(el, p)
	})

	w.installStyleSheets()

	// CSS namespace
	cssNS := w.rt.NewObject()
	def := func(name string, n int, fn Fn) {
		// errors name the namespace like an interface ("Failed to
		// execute 'escape' on 'CSS'")
		f := w.rt.NewFunction(name, n, w.wrapFn("CSS."+name, fn))
		cssNS.DefineDataProperty(name, f.Value(), true, true, true)
	}
	def("supports", 1, func(c *Call) js.Value {
		c.Need(1)
		if len(c.Args) >= 2 {
			return Bool(css.SupportsDeclarationText(strings.TrimSpace(c.Str(0)), c.Str(1)))
		}
		cond := c.Str(0)
		if sc, ok := css.ParseSupportsCondition(cond); ok {
			return Bool(sc.Eval())
		}
		if sc, ok := css.ParseSupportsCondition("(" + cond + ")"); ok {
			return Bool(sc.Eval())
		}
		return Bool(false)
	})
	def("escape", 1, func(c *Call) js.Value { c.Need(1); return Str(cssEscape(c.Str(0))) })
	def("registerProperty", 1, func(c *Call) js.Value { return js.Undefined })
	w.global.DefineDataProperty("CSS", cssNS.Value(), true, false, true)
	w.setToStringTag(cssNS, "CSS")

	// MediaQueryList / matchMedia
	w.installMatchMedia()
}

// cssEscape implements CSS.escape.
func cssEscape(s string) string {
	var b strings.Builder
	r := []rune(s)
	for i, ch := range r {
		switch {
		case ch == 0:
			b.WriteRune('\uFFFD')
		case (ch >= 1 && ch <= 0x1f) || ch == 0x7f,
			i == 0 && ch >= '0' && ch <= '9',
			i == 1 && ch >= '0' && ch <= '9' && r[0] == '-':
			b.WriteString("\\" + strconv.FormatInt(int64(ch), 16) + " ")
		case i == 0 && ch == '-' && len(r) == 1:
			b.WriteString("\\-")
		case ch >= 0x80 || ch == '-' || ch == '_' || (ch >= '0' && ch <= '9') || (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z'):
			b.WriteRune(ch)
		default:
			b.WriteByte('\\')
			b.WriteRune(ch)
		}
	}
	return b.String()
}

// ---------------------------------------------------------------------------
// Style sheets and rules

type sheetHost struct {
	w           *Window
	sheet       *css.Stylesheet
	owner       *dom.Node // <style>/<link> (nil for constructed sheets)
	rulesObj    *js.Object
	ownerRule   *ruleHost // @import
	constructed bool
	// inert: the sheet of a <style> in a document without a browsing
	// context (inertStyleSheet); it styles nothing, so rule changes
	// never restyle this window's document
	inert bool
	title string
	// fetched is decided once, when the sheet object is created: the
	// sheet was parsed from a fetched response (<link> or @import), so
	// its rules are readable only if the host's provenance record for
	// this sheet object says it is origin-clean. provDone/provClean cache
	// that record once known.
	fetched   bool
	provDone  bool
	provClean bool
}

type ruleHost struct {
	w        *Window
	rule     css.Rule
	sheet    *sheetHost
	parent   *ruleHost
	style    *js.Object
	rulesObj *js.Object
}

// container returns the rule list containing h.rule.
func (h *ruleHost) container() *[]css.Rule {
	if h.parent != nil {
		return childRules(h.parent.rule)
	}
	if h.sheet != nil {
		return &h.sheet.sheet.Rules
	}
	return nil
}

func childRules(r css.Rule) *[]css.Rule {
	switch r := r.(type) {
	case *css.MediaRule:
		return &r.Rules
	case *css.SupportsRule:
		return &r.Rules
	case *css.LayerBlockRule:
		return &r.Rules
	case *css.ContainerRule:
		return &r.Rules
	case *css.StyleRule:
		return &r.Rules
	}
	return nil
}

// setDecls replaces the rule with one re-parsed with the block's
// declarations (the css package keeps compiled declarations private).
func (h *ruleHost) setDecls(b *css.DeclarationBlock) {
	var src string
	switch r := h.rule.(type) {
	case *css.StyleRule:
		inner := ""
		for _, c := range r.Rules {
			inner += " " + c.CSSText()
		}
		src = r.SelectorText + " { " + b.CssText() + inner + " }"
	case *css.PageRule:
		src = "@page " + r.Selector + " { " + b.CssText() + " }"
	case *css.FontFaceRule:
		src = "@font-face { " + b.CssText() + " }"
	case *css.Keyframe:
		h.replaceKeyframe(r.KeyText, b.CssText())
		return
	default:
		return
	}
	h.replaceWith(src)
}

func (h *ruleHost) replaceWith(src string) bool {
	var sheet *css.Stylesheet
	if h.sheet != nil {
		sheet = h.sheet.sheet
	}
	nr, ok := css.ParseNestedRule(src, sheet, nestParent(h.parent))
	if !ok || nr.Type() != h.rule.Type() {
		return false
	}
	list := h.container()
	if list == nil {
		return false
	}
	for i, r := range *list {
		if r == h.rule {
			old := h.rule
			(*list)[i] = nr
			if sr, ok := nr.(*css.StyleRule); ok && h.parent != nil {
				if pr, ok := h.parent.rule.(*css.StyleRule); ok {
					sr.Parent = pr
				}
			}
			w := h.w
			if o := w.ruleObjs[h.rule]; o != nil {
				delete(w.ruleObjs, h.rule)
				w.ruleObjs[nr] = o
			}
			h.rule = nr
			w.rulesChanged(h.sheet, h.parent, old, nr)
			return true
		}
	}
	return false
}

// nestParent is the style rule that rules in h's rule list are nested
// in (through nested group rules), or nil at the top level.
func nestParent(h *ruleHost) *css.StyleRule {
	for i := 0; h != nil && i < 64; h, i = h.parent, i+1 {
		if sr, ok := h.rule.(*css.StyleRule); ok {
			return sr
		}
	}
	return nil
}

func (h *ruleHost) replaceKeyframe(keyText, decls string) {
	if h.parent == nil {
		return
	}
	kr, ok := h.parent.rule.(*css.KeyframesRule)
	if !ok {
		return
	}
	nr, ok := css.ParseRule("@keyframes x { "+keyText+" { "+decls+" } }", nil)
	if !ok {
		return
	}
	nk, ok := nr.(*css.KeyframesRule)
	if !ok || len(nk.Keyframes) != 1 {
		return
	}
	for i, k := range kr.Keyframes {
		if css.Rule(k) == h.rule {
			kr.Keyframes[i] = nk.Keyframes[0]
			if o := h.w.ruleObjs[h.rule]; o != nil {
				delete(h.w.ruleObjs, h.rule)
				h.w.ruleObjs[nk.Keyframes[0]] = o
			}
			h.rule = nk.Keyframes[0]
			h.w.rulesChanged(h.parent.sheet, h.parent.parent, kr)
			return
		}
	}
}

// cssomChanged makes style resolution pick up CSSOM mutations.
func (w *Window) cssomChanged() {
	if w.doc != nil {
		w.doc.BumpVersion()
	}
	if r := w.host.Resolver(); r != nil {
		r.Invalidate()
	}
	w.host.RequestRender()
}

// rulesChanged makes style resolution pick up rules inserted into or
// removed from sheet (CSSOM), in the rule list of parent (nil: the
// sheet's own list): the resolver restyles only what those rules can
// affect when it can (style.Resolver.NoteRulesChanged), everything
// otherwise (cssomChanged).
func (w *Window) rulesChanged(sheet *sheetHost, parent *ruleHost, rules ...css.Rule) {
	if sheet != nil && sheet.inert {
		return
	}
	r := w.host.Resolver()
	if r == nil || w.doc == nil || sheet == nil || !plainRuleList(parent) {
		w.cssomChanged()
		return
	}
	if sheet.constructed && !r.SheetInEffect(sheet.sheet) || sheet.owner != nil && !sheet.owner.IsConnected() {
		// a sheet no document uses (yet): its rules apply nowhere; a
		// later adoption or insertion re-collects the sheets
		return
	}
	if r.NoteRulesChanged(sheet.sheet, rules) {
		w.host.RequestRender()
		return
	}
	w.cssomChanged()
}

// plainRuleList reports whether the rule list of p (nil: a sheet's own)
// sits inside conditional group rules only: rules inserted there apply
// to their own subjects (not to a parent selector's, as nested rules do).
func plainRuleList(p *ruleHost) bool {
	for n := 0; p != nil; p, n = p.parent, n+1 {
		if n > 64 {
			return false
		}
		switch p.rule.(type) {
		case *css.MediaRule, *css.SupportsRule, *css.ContainerRule, *css.LayerBlockRule:
		default:
			return false
		}
	}
	return true
}

func (w *Window) sheetObject(s *css.Stylesheet, owner *dom.Node, ownerRule *ruleHost) js.Value {
	if s == nil {
		return js.Null
	}
	if o := w.sheetObjs[s]; o != nil {
		if h, ok := o.Host().(*sheetHost); ok && owner != nil {
			h.owner = owner
		}
		return o.Value()
	}
	h := &sheetHost{w: w, sheet: s, owner: owner, ownerRule: ownerRule}
	// anything that is not the very sheet parsed from an inline
	// <style>'s text counts as fetched (fail closed)
	h.fetched = ownerRule != nil || owner == nil || !w.inlineSheet(s, owner)
	h.originClean() // record the provenance now if the host knows it
	o := w.rt.NewHostObject(w.classes["CSSStyleSheet"].JS, h)
	w.sheetObjs[s] = o
	return o.Value()
}

var ruleClassNames = map[css.RuleType]string{
	css.StyleRuleType: "CSSStyleRule", css.ImportRuleType: "CSSImportRule", css.MediaRuleType: "CSSMediaRule",
	css.FontFaceRuleType: "CSSFontFaceRule", css.PageRuleType: "CSSPageRule", css.KeyframesRuleType: "CSSKeyframesRule",
	css.KeyframeRuleType: "CSSKeyframeRule", css.NamespaceRuleType: "CSSNamespaceRule",
}

func (w *Window) ruleObject(r css.Rule, sheet *sheetHost, parent *ruleHost) js.Value {
	if r == nil {
		return js.Null
	}
	if o := w.ruleObjs[r]; o != nil {
		return o.Value()
	}
	name := ruleClassNames[r.Type()]
	switch r.(type) {
	case *css.SupportsRule:
		name = "CSSSupportsRule"
	case *css.LayerBlockRule:
		name = "CSSLayerBlockRule"
	case *css.ContainerRule:
		name = "CSSContainerRule"
	case *css.LayerStatementRule:
		name = "CSSLayerStatementRule"
	}
	if name == "" {
		name = "CSSRule"
	}
	h := &ruleHost{w: w, rule: r, sheet: sheet, parent: parent}
	var o *js.Object
	if name == "CSSKeyframesRule" {
		// supports indexed properties: rule[i] is its i-th keyframe rule
		frames := func() []*css.Keyframe {
			if kr, ok := h.rule.(*css.KeyframesRule); ok {
				return kr.Keyframes
			}
			return nil
		}
		o = w.NewList(w.classes[name], h, &ListHooks{
			Length: func() int { return len(frames()) },
			Item: func(i int) js.Value {
				if l := frames(); i >= 0 && i < len(l) {
					return w.ruleObject(l[i], sheet, h)
				}
				return js.Undefined
			},
		})
	} else {
		o = w.rt.NewHostObject(w.classes[name].JS, h)
	}
	if len(w.ruleObjs) > 100000 {
		w.ruleObjs = map[css.Rule]*js.Object{}
	}
	w.ruleObjs[r] = o
	return o.Value()
}

// ruleList creates a live CSSRuleList over list().
func (w *Window) ruleList(sheet *sheetHost, parent *ruleHost, list func() []css.Rule) js.Value {
	return w.NewList(w.classes["CSSRuleList"], &lenHost{func() int { return len(list()) }}, &ListHooks{
		Length: func() int { return len(list()) },
		Item: func(i int) js.Value {
			l := list()
			if i < 0 || i >= len(l) {
				return js.Null
			}
			return w.ruleObject(l[i], sheet, parent)
		},
	}).Value()
}

// insertRule parses rule and inserts it into list at index.
func (w *Window) insertRule(c *Call, sheet *sheetHost, parent *ruleHost, list *[]css.Rule, src string, index int) int {
	if index < 0 || index > len(*list) {
		if parent != nil {
			c.DOMError("IndexSizeError", "the index "+strconv.Itoa(index)+" must be less than or equal to the length of the rule list.")
		}
		c.DOMError("IndexSizeError", "The index provided ("+strconv.Itoa(index)+") is larger than the maximum index ("+strconv.Itoa(len(*list))+").")
	}
	var s *css.Stylesheet
	if sheet != nil {
		s = sheet.sheet
	}
	r, ok := css.ParseNestedRule(src, s, nestParent(parent))
	if !ok {
		if parent != nil {
			c.DOMError("SyntaxError", "the rule '"+src+"' is invalid and cannot be parsed.")
		}
		c.DOMError("SyntaxError", "Failed to parse the rule '"+src+"'.")
	}
	if r.Type() == css.ImportRuleType && sheet != nil && sheet.constructed {
		c.DOMError("SyntaxError", "Can't insert @import rules into a constructed stylesheet.")
	}
	*list = append(*list, nil)
	copy((*list)[index+1:], (*list)[index:])
	(*list)[index] = r
	if parent == nil && s != nil {
		s.RegisterRule(r)
	}
	w.rulesChanged(sheet, parent, r)
	return index
}

func (w *Window) deleteRule(c *Call, sheet *sheetHost, parent *ruleHost, list *[]css.Rule, index int) {
	if index < 0 || index >= len(*list) {
		// Blink's texts (CSSStyleSheet, CSSGroupingRule)
		switch {
		case parent != nil:
			c.DOMError("IndexSizeError", "the index "+strconv.Itoa(index)+" is greated than the length of the rule list.")
		case len(*list) == 0:
			c.DOMError("IndexSizeError", "Style sheet is empty (length 0).")
		}
		c.DOMError("IndexSizeError", "The index provided ("+strconv.Itoa(index)+") is larger than the maximum index ("+strconv.Itoa(len(*list)-1)+").")
	}
	r := (*list)[index]
	*list = append((*list)[:index], (*list)[index+1:]...)
	w.rulesChanged(sheet, parent, r)
}

// docSheetsCache memoizes documentSheets: document.styleSheets reads
// (length, then each index, often in a loop) would otherwise walk the
// document twice per access. The result depends only on the document
// (Version), the resolver's sheet set (SheetsGeneration) and the URL the
// link hrefs resolve against.
type docSheetsCache struct {
	ok     bool
	res    *style.Resolver
	doc    *dom.Document
	ver    uint64
	key    uint64 // style.Resolver.SheetsKey
	gen    uint64
	url    string
	sheets []style.SheetOwner
}

// documentSheets returns the document's style sheets in order, each with
// the owner node the resolver took it from (style.SheetOwners: never
// paired by position). The slice is shared: callers must not modify it.
func (w *Window) documentSheets() []style.SheetOwner {
	r := w.host.Resolver()
	if r == nil || w.doc == nil || r.Doc != w.doc {
		// the resolver styles another document: none of its sheets
		// belongs to this one
		return nil
	}
	c := &w.docSheets
	url := w.doc.URL
	// key: the resolver's sheet lists did not change (style.SheetsKey),
	// whatever else the document's mutations did
	key := r.SheetsKey()
	if c.ok && c.res == r && c.doc == w.doc && (c.ver == w.doc.Version || key != 0 && c.key == key) && c.gen == r.SheetsGeneration() && c.url == url {
		return c.sheets
	}
	s := r.SheetOwners()
	*c = docSheetsCache{ok: true, res: r, doc: w.doc, ver: w.doc.Version, key: key, gen: r.SheetsGeneration(), url: url, sheets: s}
	return s
}

func (w *Window) sheetForNode(n *dom.Node) js.Value {
	if !n.IsConnected() {
		return js.Null
	}
	if d := n.OwnerDocument; d != nil && d != w.doc && d.Window == nil {
		return w.inertStyleSheet(n)
	}
	if n.ContainingShadowRoot() != nil {
		// a shadow tree's own sheet (not among the document's)
		if r := w.host.Resolver(); r != nil && w.doc != nil && r.Doc == w.doc {
			return w.sheetObject(r.ShadowStyleSheet(n), n, nil)
		}
		return js.Null
	}
	for _, o := range w.documentSheets() {
		if o.Node == n {
			return w.sheetObject(o.Sheet, n, nil)
		}
	}
	return js.Null
}

// maxInertSheets bounds the sheets kept for <style> elements of documents
// without a browsing context (scripts may create one such document per
// call: Closure's safe-CSS helpers parse a rule through a fresh
// createHTMLDocument each time).
const maxInertSheets = 32

type inertSheet struct {
	node  *dom.Node
	text  string
	sheet *css.Stylesheet
}

// inertStyleSheet is the sheet of a connected <style> in a document
// without a browsing context (createHTMLDocument, DOMParser, XHR
// documents). Browsers create its CSSStyleSheet like any other, so
// scripts can insertRule and read cssRules there (sanitizers do), though
// nothing is styled or fetched: <link> sheets stay null. The sheet is
// parsed from the element's child text and kept while the text is
// unchanged (a new text makes a new sheet, as for a <style> in a
// rendered document).
func (w *Window) inertStyleSheet(n *dom.Node) js.Value {
	if !n.IsHTMLElement("style") && !(n.IsSVG() && n.LocalName == "style") {
		return js.Null
	}
	if t, ok := n.GetAttribute("type"); ok && t != "" && !strings.EqualFold(strings.TrimSpace(t), "text/css") {
		return js.Null
	}
	text := n.ChildTextContent()
	for i := range w.inertSheets {
		e := &w.inertSheets[i]
		if e.node != n {
			continue
		}
		if e.text == text {
			return w.sheetObjs[e.sheet].Value()
		}
		delete(w.sheetObjs, e.sheet)
		w.inertSheets = append(w.inertSheets[:i], w.inertSheets[i+1:]...)
		break
	}
	if len(w.inertSheets) >= maxInertSheets {
		delete(w.sheetObjs, w.inertSheets[0].sheet)
		w.inertSheets = append(w.inertSheets[:0], w.inertSheets[1:]...)
	}
	s := css.ParseStylesheet(text, n.OwnerDocument.URL, css.OriginAuthor)
	if m, ok := n.GetAttribute("media"); ok {
		s.Media = css.ParseMediaQueryList(m)
	}
	h := &sheetHost{w: w, sheet: s, owner: n, inert: true}
	o := w.rt.NewHostObject(w.classes["CSSStyleSheet"].JS, h)
	w.sheetObjs[s] = o
	w.inertSheets = append(w.inertSheets, inertSheet{node: n, text: text, sheet: s})
	return o.Value()
}

// inlineSheet reports whether s is the sheet parsed from the text of the
// <style> element n (decided by identity in the resolver, never from n's
// tag or position).
func (w *Window) inlineSheet(s *css.Stylesheet, n *dom.Node) bool {
	r := w.host.Resolver()
	return r != nil && r.InlineSheet(s, n)
}

// originClean reports whether a style sheet's rules may be read
// (cssRules). Inline <style> and constructed sheets are clean. A sheet
// parsed from a fetched response (<link>, @import, at any depth) is clean
// only if the host recorded, for this sheet object, a response that was
// same-origin with the document's effective origin across all redirects
// or passed the CORS check of a crossorigin request. The decision never
// consults the owner's current state (href, crossorigin): a sheet object
// kept across an href change keeps the provenance of its own bytes.
// Unknown provenance is not clean.
func (h *sheetHost) originClean() bool {
	if h.constructed || !h.fetched {
		return true
	}
	if h.provDone {
		return h.provClean
	}
	if sp, ok := h.w.host.(StyleSheetProvenancer); ok {
		clean, known := sp.StyleSheetOriginClean(h.sheet)
		if known {
			h.provDone, h.provClean = true, clean
		}
		return known && clean
	}
	// hosts without provenance records: only a <link>'s own same-origin
	// URL, decided once
	if h.ownerRule != nil || h.owner == nil {
		return false
	}
	u, err := netload.ParseURL(h.owner.ResolveURLAttr("href"))
	clean := err == nil && (u.Scheme == "data" || origin.SameOriginURL(h.w.effOrigin(), u))
	h.provDone, h.provClean = true, clean
	return clean
}

func (w *Window) installStyleSheets() {
	w.sheetObjs = map[*css.Stylesheet]*js.Object{}
	w.ruleObjs = map[css.Rule]*js.Object{}

	ss := w.DefineClass("StyleSheet", "", nil, 0)
	shh := func(c *Call) *sheetHost { return HostAs[*sheetHost](c) }
	ss.Getter("type", func(c *Call) js.Value { return Str("text/css") })
	ss.Getter("href", func(c *Call) js.Value {
		h := shh(c)
		if h.owner != nil && h.owner.LocalName == "link" {
			return Str(h.owner.ResolveURLAttr("href"))
		}
		if h.ownerRule != nil {
			if ir, ok := h.ownerRule.rule.(*css.ImportRule); ok {
				return Str(ir.URL)
			}
		}
		return js.Null
	})
	ss.Getter("ownerNode", func(c *Call) js.Value {
		if n := shh(c).owner; n != nil {
			return w.Wrap(n)
		}
		return js.Null
	})
	ss.Getter("parentStyleSheet", func(c *Call) js.Value {
		if r := shh(c).ownerRule; r != nil && r.sheet != nil {
			return w.sheetObject(r.sheet.sheet, r.sheet.owner, r.sheet.ownerRule)
		}
		return js.Null
	})
	ss.Getter("title", func(c *Call) js.Value {
		h := shh(c)
		if h.owner != nil {
			if t, ok := h.owner.GetAttribute("title"); ok && t != "" {
				return Str(t)
			}
		}
		return js.Null
	})
	ss.PutForwards("media", func(c *Call) js.Value {
		h := shh(c)
		return w.mediaList(&h.sheet.Media, func(text string) {
			if h.owner != nil {
				h.owner.SetAttribute("media", text)
			}
			// all of the sheet's rules start or stop applying
			w.rulesChanged(h, nil, h.sheet.Rules...)
		})
	}, "mediaText")
	ss.Prop("disabled", func(c *Call) js.Value { return Bool(shh(c).sheet.Disabled) }, func(c *Call, v js.Value) {
		h := shh(c)
		if d := w.toBool(v); d != h.sheet.Disabled {
			h.sheet.Disabled = d
			w.rulesChanged(h, nil, h.sheet.Rules...)
		}
	})

	cs := w.DefineClass("CSSStyleSheet", "StyleSheet", func(c *Call) js.Value {
		h := &sheetHost{w: w, sheet: &css.Stylesheet{BaseURL: w.baseURL().String(), Origin: css.OriginAuthor}, constructed: true}
		if o := c.Obj(0); o != nil {
			if m := c.Get(o, "media"); !m.IsUndefined() {
				h.sheet.Media = css.ParseMediaQueryList(w.toStr(m))
			}
			if d := c.Get(o, "disabled"); !d.IsUndefined() {
				h.sheet.Disabled = w.toBool(d)
			}
		}
		c.This.Object().SetHost(h)
		w.sheetObjs[h.sheet] = c.This.Object()
		return js.Undefined
	}, 0)
	checkOrigin := func(c *Call, h *sheetHost) {
		if !h.originClean() {
			c.DOMError("SecurityError", "Failed to read the 'cssRules' property from 'CSSStyleSheet': Cannot access rules")
		}
	}
	rules := func(c *Call) js.Value {
		h := shh(c)
		checkOrigin(c, h)
		return w.cachedSheetRules(h)
	}
	cs.Getter("cssRules", rules)
	cs.Getter("rules", rules)
	cs.Getter("ownerRule", func(c *Call) js.Value {
		if r := shh(c).ownerRule; r != nil {
			return w.ruleObject(r.rule, r.sheet, r.parent)
		}
		return js.Null
	})
	cs.Method("insertRule", 1, func(c *Call) js.Value {
		c.Need(1)
		h := shh(c)
		checkOrigin(c, h)
		return Int(w.insertRule(c, h, nil, &h.sheet.Rules, c.Str(0), int(c.ULong(1))))
	})
	cs.Method("deleteRule", 1, func(c *Call) js.Value {
		c.Need(1)
		h := shh(c)
		checkOrigin(c, h)
		w.deleteRule(c, h, nil, &h.sheet.Rules, int(c.ULong(0)))
		return js.Undefined
	})
	cs.Method("addRule", 0, func(c *Call) js.Value {
		h := shh(c)
		checkOrigin(c, h)
		sel := c.StrOr(0, "undefined")
		block := c.StrOr(1, "undefined")
		idx := len(h.sheet.Rules)
		if c.Has(2) {
			idx = int(c.ULong(2))
		}
		w.insertRule(c, h, nil, &h.sheet.Rules, sel+" { "+block+" }", idx)
		return Int(-1)
	})
	cs.Method("removeRule", 0, func(c *Call) js.Value {
		h := shh(c)
		checkOrigin(c, h)
		w.deleteRule(c, h, nil, &h.sheet.Rules, int(c.ULongOr(0, 0)))
		return js.Undefined
	})
	replace := func(c *Call, text string) {
		h := shh(c)
		if !h.constructed {
			c.DOMError("NotAllowedError", "Can't call replace on non-constructed CSSStyleSheets.")
		}
		ns := css.ParseStylesheet(text, h.sheet.BaseURL, css.OriginAuthor)
		var kept []css.Rule
		for _, r := range ns.Rules {
			if r.Type() != css.ImportRuleType {
				kept = append(kept, r)
			}
		}
		old := h.sheet.Rules
		h.sheet.Rules = kept
		h.sheet.Namespaces = ns.Namespaces
		h.sheet.DefaultNamespace = ns.DefaultNamespace
		w.rulesChanged(h, nil, append(old[:len(old):len(old)], kept...)...)
	}
	cs.Method("replaceSync", 1, func(c *Call) js.Value { c.Need(1); replace(c, c.Str(0)); return js.Undefined })
	cs.PromiseMethod("replace", 1, func(c *Call) js.Value {
		c.Need(1)
		replace(c, c.Str(0))
		return w.ResolvedPromise(c.This)
	})

	ssl := w.DefineClass("StyleSheetList", "", nil, 0)
	ssl.Getter("length", func(c *Call) js.Value { return Int(HostAs[*lenHost](c).n()) })
	w.copyArrayMethods(ssl)
	ssl.Method("item", 1, func(c *Call) js.Value {
		c.Need(1)
		sheets := w.documentSheets()
		i := int(c.ULong(0))
		if i >= len(sheets) {
			return js.Null
		}
		return w.sheetObject(sheets[i].Sheet, sheets[i].Node, nil)
	})
	w.classes["Document"].Getter("styleSheets", func(c *Call) js.Value {
		if w.styleSheetList == nil {
			w.styleSheetList = w.NewList(ssl, &lenHost{func() int { return len(w.documentSheets()) }}, &ListHooks{
				Length: func() int { return len(w.documentSheets()) },
				Item: func(i int) js.Value {
					sheets := w.documentSheets()
					if i < 0 || i >= len(sheets) {
						return js.Null
					}
					return w.sheetObject(sheets[i].Sheet, sheets[i].Node, nil)
				},
			})
		}
		return w.styleSheetList.Value()
	})
	sheetGetter := func(cl *Class) {
		cl.Getter("sheet", func(c *Call) js.Value { return w.sheetForNode(c.Node()) })
	}
	sheetGetter(w.classes["HTMLStyleElement"])
	sheetGetter(w.classes["HTMLLinkElement"])
	if cl := w.classes["SVGStyleElement"]; cl != nil {
		sheetGetter(cl)
	}

	crl := w.DefineClass("CSSRuleList", "", nil, 0)
	crl.Getter("length", func(c *Call) js.Value { return Int(HostAs[*lenHost](c).n()) })
	w.copyArrayMethods(crl)
	crl.Method("item", 1, func(c *Call) js.Value {
		c.Need(1)
		v, err := c.This.Object().GetKey(c.RT, js.StrKey(strconv.Itoa(int(c.ULong(0)))))
		c.Check(err)
		if v.IsUndefined() {
			return js.Null
		}
		return v
	})

	// CSSRule hierarchy
	rule := w.DefineClass("CSSRule", "", nil, 0)
	rh := func(c *Call) *ruleHost { return HostAs[*ruleHost](c) }
	for k, v := range map[string]float64{"STYLE_RULE": 1, "CHARSET_RULE": 2, "IMPORT_RULE": 3, "MEDIA_RULE": 4,
		"FONT_FACE_RULE": 5, "PAGE_RULE": 6, "KEYFRAMES_RULE": 7, "KEYFRAME_RULE": 8, "MARGIN_RULE": 9,
		"NAMESPACE_RULE": 10, "COUNTER_STYLE_RULE": 11, "SUPPORTS_RULE": 12, "FONT_FEATURE_VALUES_RULE": 14} {
		rule.Const(k, v)
	}
	rule.Prop("cssText", func(c *Call) js.Value { return Str(rh(c).rule.CSSText()) }, func(c *Call, v js.Value) {})
	rule.Getter("type", func(c *Call) js.Value {
		t := int(rh(c).rule.Type())
		if _, ok := rh(c).rule.(*css.SupportsRule); ok {
			t = 12
		}
		if t > 14 {
			t = 0
		}
		return Int(t)
	})
	rule.Getter("parentRule", func(c *Call) js.Value {
		if p := rh(c).parent; p != nil {
			return w.ruleObject(p.rule, p.sheet, p.parent)
		}
		return js.Null
	})
	rule.Getter("parentStyleSheet", func(c *Call) js.Value {
		if s := rh(c).sheet; s != nil {
			return w.sheetObject(s.sheet, s.owner, s.ownerRule)
		}
		return js.Null
	})
	styleOf := func(c *Call) js.Value {
		h := rh(c)
		if h.style == nil {
			h.style = w.newStyleDecl(&styleDecl{w: w, rule: h})
		}
		return h.style.Value()
	}
	grouping := w.DefineClass("CSSGroupingRule", "CSSRule", nil, 0)
	grouping.Getter("cssRules", func(c *Call) js.Value {
		h := rh(c)
		return w.cachedRuleList(h)
	})
	grouping.Method("insertRule", 1, func(c *Call) js.Value {
		c.Need(1)
		h := rh(c)
		list := childRules(h.rule)
		if list == nil {
			c.DOMError("HierarchyRequestError", "This rule cannot contain rules.")
		}
		return Int(w.insertRule(c, h.sheet, h, list, c.Str(0), int(c.ULongOr(1, 0))))
	})
	grouping.Method("deleteRule", 1, func(c *Call) js.Value {
		c.Need(1)
		h := rh(c)
		list := childRules(h.rule)
		if list == nil {
			c.DOMError("HierarchyRequestError", "This rule cannot contain rules.")
		}
		w.deleteRule(c, h.sheet, h, list, int(c.ULong(0)))
		return js.Undefined
	})
	sr := w.DefineClass("CSSStyleRule", "CSSGroupingRule", nil, 0)
	sr.Prop("selectorText", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.StyleRule); ok {
			return Str(r.SelectorText)
		}
		return Str("")
	}, func(c *Call, v js.Value) {
		h := rh(c)
		r, ok := h.rule.(*css.StyleRule)
		if !ok {
			return
		}
		sel := w.toStr(v)
		if _, err := css.ParseSelector(sel); err != nil {
			return
		}
		body := declsText(r.Declarations())
		for _, cr := range r.Rules {
			body += " " + cr.CSSText()
		}
		h.replaceWith(sel + " { " + body + " }")
	})
	sr.PutForwards("style", styleOf, "cssText")
	sr.Prop("styleMap", func(c *Call) js.Value { return js.Undefined }, nil)

	cond := w.DefineClass("CSSConditionRule", "CSSGroupingRule", nil, 0)
	cond.Getter("conditionText", func(c *Call) js.Value {
		switch r := rh(c).rule.(type) {
		case *css.MediaRule:
			return Str(r.Media.String())
		case *css.SupportsRule:
			return Str(r.ConditionText)
		case *css.ContainerRule:
			return Str(r.ConditionText)
		}
		return Str("")
	})
	mr := w.DefineClass("CSSMediaRule", "CSSConditionRule", nil, 0)
	mr.PutForwards("media", func(c *Call) js.Value {
		h := rh(c)
		if r, ok := h.rule.(*css.MediaRule); ok {
			return w.mediaList(&r.Media, func(string) { w.rulesChanged(h.sheet, h.parent, r) })
		}
		return js.Null
	}, "mediaText")
	mr.Getter("matches", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.MediaRule); ok {
			return Bool(r.Media.Matches(w.mediaEnv()))
		}
		return Bool(false)
	})
	w.DefineClass("CSSSupportsRule", "CSSConditionRule", nil, 0)
	cr := w.DefineClass("CSSContainerRule", "CSSConditionRule", nil, 0)
	cr.Getter("containerName", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.ContainerRule); ok {
			return Str(r.Name)
		}
		return Str("")
	})
	lb := w.DefineClass("CSSLayerBlockRule", "CSSGroupingRule", nil, 0)
	lb.Getter("name", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.LayerBlockRule); ok {
			return Str(strings.Join(r.Name, "."))
		}
		return Str("")
	})
	w.DefineClass("CSSLayerStatementRule", "CSSRule", nil, 0)
	ir := w.DefineClass("CSSImportRule", "CSSRule", nil, 0)
	ir.Getter("href", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.ImportRule); ok {
			return Str(r.Href)
		}
		return Str("")
	})
	ir.PutForwards("media", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.ImportRule); ok {
			return w.mediaList(&r.Media, func(string) { w.cssomChanged() })
		}
		return js.Null
	}, "mediaText")
	ir.Getter("styleSheet", func(c *Call) js.Value {
		h := rh(c)
		if r, ok := h.rule.(*css.ImportRule); ok && r.Sheet != nil {
			return w.sheetObject(r.Sheet, nil, h)
		}
		return js.Null
	})
	ir.Getter("layerName", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.ImportRule); ok && r.HasLayer {
			return Str(strings.Join(r.Layer, "."))
		}
		return js.Null
	})
	ir.Getter("supportsText", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.ImportRule); ok && r.SupportsText != "" {
			return Str(r.SupportsText)
		}
		return js.Null
	})
	w.DefineClass("CSSFontFaceRule", "CSSRule", nil, 0).PutForwards("style", styleOf, "cssText")
	pr := w.DefineClass("CSSPageRule", "CSSGroupingRule", nil, 0)
	pr.PutForwards("style", styleOf, "cssText")
	pr.Prop("selectorText", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.PageRule); ok {
			return Str(r.Selector)
		}
		return Str("")
	}, func(c *Call, v js.Value) {})
	kr := w.DefineClass("CSSKeyframesRule", "CSSRule", nil, 0)
	kfs := func(h *ruleHost) []css.Rule {
		r, ok := h.rule.(*css.KeyframesRule)
		if !ok {
			return nil
		}
		out := make([]css.Rule, len(r.Keyframes))
		for i, k := range r.Keyframes {
			out[i] = k
		}
		return out
	}
	kr.Prop("name", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.KeyframesRule); ok {
			return Str(r.Name)
		}
		return Str("")
	}, func(c *Call, v js.Value) {
		h := rh(c)
		if r, ok := h.rule.(*css.KeyframesRule); ok {
			old := &css.KeyframesRule{Name: r.Name}
			r.Name = w.toStr(v)
			w.rulesChanged(h.sheet, h.parent, old, r)
		}
	})
	kr.Getter("cssRules", func(c *Call) js.Value {
		h := rh(c)
		return w.ruleList(h.sheet, h, func() []css.Rule { return kfs(h) })
	})
	kr.Getter("length", func(c *Call) js.Value { return Int(len(kfs(rh(c)))) })
	kr.Method("findRule", 1, func(c *Call) js.Value {
		h := rh(c)
		key := normalizeKeyText(c.Str(0))
		l := kfs(h)
		for i := len(l) - 1; i >= 0; i-- {
			if normalizeKeyText(l[i].(*css.Keyframe).KeyText) == key {
				return w.ruleObject(l[i], h.sheet, h)
			}
		}
		return js.Null
	})
	kr.Method("appendRule", 1, func(c *Call) js.Value {
		c.Need(1)
		h := rh(c)
		r, ok := h.rule.(*css.KeyframesRule)
		if !ok {
			return js.Undefined
		}
		nr, ok := css.ParseRule("@keyframes x { "+c.Str(0)+" }", nil)
		if ok {
			if nk, ok := nr.(*css.KeyframesRule); ok && len(nk.Keyframes) == 1 {
				r.Keyframes = append(r.Keyframes, nk.Keyframes[0])
				w.rulesChanged(h.sheet, h.parent, r)
			}
		}
		return js.Undefined
	})
	kr.Method("deleteRule", 1, func(c *Call) js.Value {
		c.Need(1)
		h := rh(c)
		r, ok := h.rule.(*css.KeyframesRule)
		if !ok {
			return js.Undefined
		}
		key := normalizeKeyText(c.Str(0))
		for i := len(r.Keyframes) - 1; i >= 0; i-- {
			if normalizeKeyText(r.Keyframes[i].KeyText) == key {
				r.Keyframes = withoutAt(r.Keyframes, i)
				w.rulesChanged(h.sheet, h.parent, r)
				break
			}
		}
		return js.Undefined
	})
	kf := w.DefineClass("CSSKeyframeRule", "CSSRule", nil, 0)
	kf.Prop("keyText", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.Keyframe); ok {
			return Str(r.KeyText)
		}
		return Str("")
	}, func(c *Call, v js.Value) {
		h := rh(c)
		if r, ok := h.rule.(*css.Keyframe); ok {
			h.replaceKeyframe(w.toStr(v), declsText(r.Decls))
		}
	})
	kf.PutForwards("style", styleOf, "cssText")
	nr := w.DefineClass("CSSNamespaceRule", "CSSRule", nil, 0)
	nr.Getter("namespaceURI", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.NamespaceRule); ok {
			return Str(r.URI)
		}
		return Str("")
	})
	nr.Getter("prefix", func(c *Call) js.Value {
		if r, ok := rh(c).rule.(*css.NamespaceRule); ok {
			return Str(r.Prefix)
		}
		return Str("")
	})

	// MediaList
	ml := w.DefineClass("MediaList", "", nil, 0)
	mlh := func(c *Call) *mediaListHost { return HostAs[*mediaListHost](c) }
	ml.Prop("mediaText", func(c *Call) js.Value { return Str(mlh(c).list.String()) }, func(c *Call, v js.Value) {
		h := mlh(c)
		s := ""
		if !v.IsNull() {
			s = w.toStr(v)
		}
		*h.list = css.ParseMediaQueryList(s)
		h.changed(h.list.String())
	})
	ml.Getter("length", func(c *Call) js.Value { return Int(len(*mlh(c).list)) })
	ml.Method("item", 1, func(c *Call) js.Value {
		h := mlh(c)
		i := int(c.ULong(0))
		if i >= len(*h.list) {
			return js.Null
		}
		return Str(css.MediaQueryList{(*h.list)[i]}.String())
	})
	ml.Method("appendMedium", 1, func(c *Call) js.Value {
		c.Need(1)
		h := mlh(c)
		m := css.ParseMediaQueryList(c.Str(0))
		if len(m) != 1 {
			return js.Undefined
		}
		ms := m.String()
		for _, q := range *h.list {
			if (css.MediaQueryList{q}).String() == ms {
				return js.Undefined
			}
		}
		*h.list = append(*h.list, m[0])
		h.changed(h.list.String())
		return js.Undefined
	})
	ml.Method("deleteMedium", 1, func(c *Call) js.Value {
		c.Need(1)
		h := mlh(c)
		ms := css.ParseMediaQueryList(c.Str(0)).String()
		out := (*h.list)[:0]
		found := false
		for _, q := range *h.list {
			if (css.MediaQueryList{q}).String() == ms {
				found = true
				continue
			}
			out = append(out, q)
		}
		if !found {
			c.DOMError("NotFoundError", "Failed to delete '"+c.Str(0)+"'.")
		}
		*h.list = out
		h.changed(h.list.String())
		return js.Undefined
	})
	ml.Method("toString", 0, func(c *Call) js.Value { return Str(mlh(c).list.String()) })
	w.copyArrayMethods(ml)
}

func normalizeKeyText(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "from":
		return "0%"
	case "to":
		return "100%"
	}
	return s
}

type mediaListHost struct {
	list    *css.MediaQueryList
	changed func(text string)
}

func (w *Window) mediaList(l *css.MediaQueryList, changed func(string)) js.Value {
	h := &mediaListHost{list: l, changed: changed}
	return w.NewList(w.classes["MediaList"], h, &ListHooks{
		Length: func() int { return len(*l) },
		Item: func(i int) js.Value {
			if i < 0 || i >= len(*l) {
				return js.Undefined
			}
			return Str(css.MediaQueryList{(*l)[i]}.String())
		},
	}).Value()
}

func (w *Window) cachedSheetRules(h *sheetHost) js.Value {
	if h.rulesObj == nil {
		h.rulesObj = w.ruleList(h, nil, func() []css.Rule { return h.sheet.Rules }).Object()
	}
	return h.rulesObj.Value()
}

func (w *Window) cachedRuleList(h *ruleHost) js.Value {
	if h.rulesObj == nil {
		h.rulesObj = w.ruleList(h.sheet, h, func() []css.Rule {
			if l := childRules(h.rule); l != nil {
				return *l
			}
			return nil
		}).Object()
	}
	return h.rulesObj.Value()
}

// mediaEnv returns the media environment for matchMedia and rules.
func (w *Window) mediaEnv() *css.MediaEnv {
	vw, vh := w.host.Viewport()
	si := w.screenInfo() // screen.go
	sw, sh := float64(si.Width), float64(si.Height)
	env := css.MediaEnv{}
	if h, ok := w.host.(MediaEnvHost); ok {
		env = h.MediaEnv() // user preferences (color scheme, reduced motion, …)
	}
	env.Width, env.Height, env.DPR, env.ScreenWidth, env.ScreenHeight = vw, vh, w.dpr(), sw, sh
	return &env
}

// MediaEnvHost may be implemented by a Host to supply the user-preference
// part of the media environment (prefers-color-scheme, …) so matchMedia
// agrees with style sheets. Viewport, DPR and screen size come from the
// Window itself.
type MediaEnvHost interface {
	MediaEnv() css.MediaEnv
}

// ---------------------------------------------------------------------------
// matchMedia

type mediaQueryList struct {
	Target
	query   string
	list    css.MediaQueryList
	matches bool
}

func (w *Window) installMatchMedia() {
	mq := w.DefineClass("MediaQueryList", "EventTarget", nil, 0)
	mh := func(c *Call) *mediaQueryList { return HostAs[*mediaQueryList](c) }
	mq.Getter("media", func(c *Call) js.Value { return Str(mh(c).list.String()) })
	mq.Getter("matches", func(c *Call) js.Value {
		m := mh(c)
		return Bool(m.list.Matches(w.mediaEnv()))
	})
	mq.Method("addListener", 1, func(c *Call) js.Value {
		if fn := c.Arg(0); fn.IsCallable() {
			m := mh(c)
			m.Listeners().Add(&dom.Listener{Type: "change", Callback: fn.Object()})
		}
		return js.Undefined
	})
	mq.Method("removeListener", 1, func(c *Call) js.Value {
		if fn := c.Arg(0); fn.IsCallable() {
			m := mh(c)
			m.Listeners().Remove("change", fn.Object(), false)
		}
		return js.Undefined
	})
	mq.Handlers("change")
	w.classes["Window"].Method("matchMedia", 1, func(c *Call) js.Value {
		c.Need(1)
		q := c.Str(0)
		m := &mediaQueryList{query: q, list: css.ParseMediaQueryList(q)}
		m.matches = m.list.Matches(w.mediaEnv())
		o := w.rt.NewHostObject(mq.JS, m)
		m.SetJSObject(o)
		if len(w.mediaLists) < 10000 {
			w.mediaLists = append(w.mediaLists, m)
		}
		return o.Value()
	})
}

// EvaluateMediaQueries re-evaluates matchMedia() lists (call after a
// viewport or DPR change, e.g. at each rendering update) and fires change
// events for lists whose result changed.
func (w *Window) EvaluateMediaQueries() {
	env := w.mediaEnv()
	for _, m := range w.mediaLists {
		now := m.list.Matches(env)
		if now == m.matches {
			continue
		}
		m.matches = now
		if m.Listeners().Len() == 0 && m.handlers == nil {
			continue
		}
		w.FireEventData(m, "change", "MediaQueryListEvent", false, false, &EventData{Media: m.list.String(), Matches: now})
	}
}

// lenHost is the host of simple list objects exposing a length.
type lenHost struct{ n func() int }
