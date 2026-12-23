package css

import "sync"

// ::-webkit-scrollbar is a WebKit/Blink pseudo-element styling an
// element's scrollbars. We do not draw custom scrollbars, but the very
// common way of hiding them (horizontal carousels and navs:
// `.nav::-webkit-scrollbar { display: none }`, or width and height 0) is
// honoured as `scrollbar-width: none` on the originating element: no
// scrollbar is painted and its gutter is given back. The synthetic rule
// keeps the selector's specificity and the rule's cascade position.

// scrollbarNoneDecls returns the compiled `scrollbar-width: none`
// (compiled on first use: the property tables are set up by init).
var scrollbarNoneDecls = sync.OnceValue(func() []propDecl {
	return compileOne("scrollbar-width", []ComponentValue{{Token: Token{Type: IdentToken, Value: "none"}}}, false, "")
})

// webkitScrollbarHiders returns, for a style rule that hides
// ::-webkit-scrollbar, its ::-webkit-scrollbar selectors rewritten to
// match the originating elements; nil otherwise.
func webkitScrollbarHiders(r *StyleRule) SelectorList {
	var out SelectorList
	for _, sel := range r.Selectors {
		if sel == nil || !sel.webkitScrollbar || sel.IsShadowPseudo() || len(sel.compounds) == 0 {
			continue
		}
		if out == nil {
			if !hidesScrollbar(r.Decls) {
				return nil
			}
		}
		cp := *sel
		cp.PseudoElement = PseudoNone
		cp.webkitScrollbar = false
		out = append(out, &cp)
	}
	return out
}

// hidesScrollbar reports whether decls (for ::-webkit-scrollbar) hide
// the scrollbar: display: none, or both width and height zero (a single
// zero dimension only hides one direction in Blink; left alone).
func hidesScrollbar(decls []Declaration) bool {
	w0, h0 := false, false
	for i := range decls {
		d := &decls[i]
		v := trimWS(d.Value)
		if len(v) != 1 {
			continue
		}
		switch d.Name {
		case "display":
			if v[0].Type == IdentToken && asciiLower(v[0].Value) == "none" {
				return true
			}
		case "width", "height":
			zero := (v[0].Type == NumberToken || v[0].Type == DimensionToken || v[0].Type == PercentageToken) && v[0].Num == 0
			if d.Name == "width" {
				w0 = zero
			} else {
				h0 = zero
			}
		}
	}
	return w0 && h0
}
