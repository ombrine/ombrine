package webapi

// Additional uBlock Origin scriptlets covering high-frequency rules from
// uBlock filters, uBlock Privacy, and uBlock Annoyances:
//   - trusted-click-element (Trusted only)
//   - nowebrtc
//   - nofab / prevent-bab / popads-dummy / popads
//   - prevent-refresh
//   - trusted-replace-argument (Trusted only)
//   - trusted-prevent-fetch (Trusted only)
//   - json-edit / json-edit-fetch-response / json-edit-xhr-response

import (
	"regexp"
	"strconv"
	"strings"

	"browser/css"
	"browser/js"
)

// ---------------------------------------------------------------------------
// trusted-click-element (Trusted only)

type clickElemRule struct {
	selectors  []string    // sequence of CSS selectors to click
	extraMatch []clickCond // optional cookie:/localStorage: preconditions
	delayMS    float64
	step       int
	done       bool
	// attrs holds the attributes whose changes may let the rule go on:
	// those its selectors test, and style, hidden and disabled, as a
	// change of visibility may reveal its target (watchesAttr)
	attrs map[string]struct{}
}

func (w *Window) addTrustedClickElement(st *scriptletState, args []string, trusted bool) {
	if !trusted {
		return
	}
	rawSel := strings.TrimSpace(argAt(args, 0))
	if rawSel == "" {
		return
	}
	parts := strings.Split(rawSel, ",")
	var sels []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" || len(sels) >= 16 {
			continue
		}
		if _, err := css.ParseSelector(p); err != nil {
			// If comma belonged inside a single selector list, treat whole rawSel as one selector.
			if _, err2 := css.ParseSelector(rawSel); err2 == nil {
				sels = []string{rawSel}
				break
			}
			return
		}
		sels = append(sels, p)
	}
	if len(sels) == 0 {
		return
	}
	extraMatch := parseClickConds(argAt(args, 1))
	delay := 0.0
	if dRaw := strings.TrimSpace(argAt(args, 2)); dRaw != "" {
		if f, err := strconv.ParseFloat(dRaw, 64); err == nil && f > 0 && f <= 60000 {
			delay = f
		}
	}
	attrs := map[string]struct{}{"style": {}, "hidden": {}, "disabled": {}}
	for _, sel := range sels {
		selectorAttrs(sel, func(name string) { attrs[name] = struct{}{} })
	}
	if st.clickAttrs == nil {
		st.clickAttrs = make(map[string]struct{}, len(attrs))
	}
	for name := range attrs {
		st.clickAttrs[name] = struct{}{}
	}
	st.clickRules = append(st.clickRules, &clickElemRule{
		selectors:  sels,
		extraMatch: extraMatch,
		delayMS:    delay,
		attrs:      attrs,
	})
}

// clickCond is one trusted-click-element precondition, compiled once
// (the rules are checked on every DOM pass).
type clickCond struct {
	neg    bool
	cookie *scriptletMatcher // cookie:pattern
	lsKey  string            // localStorage:key
}

func parseClickConds(raw string) []clickCond {
	var out []clickCond
	// conditions are separated by commas (spaces are accepted too)
	for _, tok := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
		if len(out) >= 16 {
			break
		}
		var c clickCond
		if strings.HasPrefix(tok, "!") && len(tok) > 1 {
			c.neg = true
			tok = tok[1:]
		}
		switch {
		case strings.HasPrefix(tok, "cookie:"):
			c.cookie = compilePattern(tok[7:], false)
		case strings.HasPrefix(tok, "localStorage:"):
			c.lsKey = tok[13:]
		default:
			continue // unknown condition: ignored, as before
		}
		out = append(out, c)
	}
	return out
}

func (w *Window) clickExtraMatchOK(conds []clickCond) bool {
	for _, c := range conds {
		matched := true
		switch {
		case c.cookie != nil:
			matched = w.doc != nil && c.cookie.Match(w.getCookie(w.doc))
		default:
			val := ""
			if s := w.host.Storage(false); s != nil {
				val, _ = s.Get(c.lsKey)
			}
			matched = val != ""
		}
		if c.neg {
			matched = !matched
		}
		if !matched {
			return false
		}
	}
	return true
}

func (w *Window) runClickRules() {
	st := w.scr
	if st == nil || w.doc == nil || len(st.clickRules) == 0 || w.closed {
		return
	}
	root := &w.doc.Node
	for _, r := range st.clickRules {
		if r.done || r.step >= len(r.selectors) {
			continue
		}
		if !w.clickExtraMatchOK(r.extraMatch) {
			r.done = true
			continue
		}
		sel := r.selectors[r.step]
		el, err := root.QuerySelector(sel)
		if err != nil || el == nil {
			continue
		}
		r.step++
		if r.step >= len(r.selectors) {
			r.done = true
		}
		target := el
		clickFn := func() {
			if w.closed || !target.IsConnected() {
				return
			}
			w.Click(target, false) // untrusted, like a script's el.click()
		}
		if r.delayMS > 0 {
			w.addTimer(r.delayMS, false, clickFn)
		} else {
			clickFn()
		}
	}
}

// ---------------------------------------------------------------------------
// nowebrtc

func (w *Window) applyNoWebRTC() {
	stub := w.rt.NewConstructor("RTCPeerConnection", 0, func(rt *js.Runtime, _ js.Value, _ []js.Value, _ *js.Object) (js.Value, error) {
		o := rt.NewObject()
		noop := rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return js.Undefined, nil
		}).Value()
		o.DefineDataProperty("close", noop, true, true, true)
		o.DefineDataProperty("createDataChannel", noop, true, true, true)
		o.DefineDataProperty("createOffer", noop, true, true, true)
		o.DefineDataProperty("setLocalDescription", noop, true, true, true)
		o.DefineDataProperty("addIceCandidate", noop, true, true, true)
		o.DefineDataProperty("addEventListener", noop, true, true, true)
		return o.Value(), nil
	})
	for _, name := range []string{"RTCPeerConnection", "webkitRTCPeerConnection", "mozRTCPeerConnection"} {
		w.global.DefineDataProperty(name, stub.Value(), true, false, true)
	}
}

// ---------------------------------------------------------------------------
// nofab / prevent-bab / popads-dummy / popads

func (w *Window) applyNoFAB() {
	noop := w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
		return js.Undefined, nil
	})
	makeInst := func(rt *js.Runtime) *js.Object {
		o := rt.NewObject()
		selfReturn := func(fn js.NativeFunc) js.Value {
			return rt.NewFunction("", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
				if fn != nil {
					if _, err := fn(rt, this, args); err != nil {
						return js.Undefined, err
					}
				}
				return this, nil
			}).Value()
		}
		o.DefineDataProperty("check", rt.NewFunction("check", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return js.Bool(false), nil
		}).Value(), true, true, true)
		o.DefineDataProperty("emitEvent", selfReturn(nil), true, true, true)
		o.DefineDataProperty("clearEvent", selfReturn(nil), true, true, true)
		o.DefineDataProperty("setOption", selfReturn(nil), true, true, true)
		o.DefineDataProperty("on", selfReturn(func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
			if len(args) >= 2 && !rt.ToBoolean(args[0]) && args[1].IsCallable() {
				_, _ = rt.Call(args[1], js.Undefined)
			}
			return this, nil
		}), true, true, true)
		o.DefineDataProperty("onDetected", selfReturn(nil), true, true, true)
		o.DefineDataProperty("onNotDetected", selfReturn(func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
			if len(args) >= 1 && args[0].IsCallable() {
				_, _ = rt.Call(args[0], js.Undefined)
			}
			return this, nil
		}), true, true, true)
		o.DefineDataProperty("debug", noop.Value(), true, true, true)
		return o
	}
	ctor := w.rt.NewConstructor("FuckAdBlock", 0, func(rt *js.Runtime, _ js.Value, _ []js.Value, _ *js.Object) (js.Value, error) {
		return makeInst(rt).Value(), nil
	})
	inst := makeInst(w.rt)
	for _, c := range []string{"FuckAdBlock", "BlockAdBlock"} {
		w.global.DefineDataProperty(c, ctor.Value(), true, true, true)
	}
	for _, k := range []string{"fuckAdBlock", "blockAdBlock"} {
		w.global.DefineDataProperty(k, inst.Value(), true, true, true)
	}
}

func (w *Window) applyPreventBAB(st *scriptletState) {
	// Defuse BlockAdBlock signatures in setTimeout and eval.
	w.addTimerFilter(st, []string{"/blockadblock|fuckadblock|babasbm|getComputedStyle.*bait/i"}, false)
	w.addNoEvalIf(st, []string{"/babasbm|blockadblock|fuckadblock/i"})
}

func (w *Window) applyPopAdsDummy(st *scriptletState) {
	w.addSetConstant(st, []string{"PopAds", "emptyObj"}, false)
	w.addSetConstant(st, []string{"popns", "emptyObj"}, false)
}

func (w *Window) applyPopAds(st *scriptletState) {
	w.addAbortOnProperty(st, []string{"PopAds"}, false, true)
	w.addAbortOnProperty(st, []string{"popns"}, false, true)
}

// ---------------------------------------------------------------------------
// prevent-refresh (refresh-defuser)

func (w *Window) runPreventRefresh() {
	if w.doc == nil || w.scr == nil || !w.scr.preventRefresh {
		return
	}
	nodes, err := w.doc.Node.QuerySelectorAll(`meta[http-equiv]`)
	if err != nil {
		return
	}
	if len(nodes) > maxDOMScriptletNodes {
		nodes = nodes[:maxDOMScriptletNodes]
	}
	for _, el := range nodes {
		if strings.EqualFold(strings.TrimSpace(el.GetAttr("http-equiv")), "refresh") {
			el.RemoveAttribute("http-equiv")
			el.RemoveAttribute("content")
		}
	}
}

// ---------------------------------------------------------------------------
// trusted-replace-argument (Trusted only)

func (w *Window) addTrustedReplaceArgument(st *scriptletState, args []string, trusted bool) bool {
	if !trusted {
		return true
	}
	rawChain := strings.TrimSpace(argAt(args, 0))
	posStr := strings.TrimSpace(argAt(args, 1))
	rawVal := argAt(args, 2)
	if rawChain == "" || posStr == "" {
		return true
	}
	segs := splitPropChain(rawChain)
	if !validScriptletPropChain(segs) {
		w.skipDisallowedScriptlet("trusted-replace-argument")
		return false
	}
	pos, err := strconv.Atoi(posStr)
	if err != nil || pos < 0 || pos > 32 {
		return true
	}
	named := parseNamedArgs(args, 3)
	var cond *scriptletMatcher
	if named != nil && named["condition"] != "" {
		cond = compilePattern(named["condition"], false)
	}
	// Defence in depth: check statically blocked executable sinks first.
	blockedRaw, checkSetAttr := isExecutableArgSink(segs, pos, js.String(rawVal), rawVal)
	if blockedRaw {
		w.skipExecutableScriptlet("trusted-replace-argument")
		return false
	}

	var (
		isReplMode bool
		replRe     *regexp.Regexp
		replStr    string
		replAll    bool
		replVal    js.Value
	)
	if strings.HasPrefix(rawVal, "repl:") {
		re, rs, all, ok := parseReplaceArgPattern(rawVal)
		if !ok {
			w.skipDisallowedScriptlet("trusted-replace-argument")
			return false
		}
		isReplMode, replRe, replStr, replAll = true, re, rs, all
		// setTimeout/setInterval arg 0 with a string result is an executable sink.
		leaf0 := segs[len(segs)-1]
		if (leaf0 == "setTimeout" || leaf0 == "setInterval") && pos == 0 {
			w.skipExecutableScriptlet("trusted-replace-argument")
			return false
		}
	} else {
		v, ok := w.parseConstantValue(rawVal, true)
		if !ok {
			w.skipDisallowedScriptlet("trusted-replace-argument")
			return false
		}
		replVal = v
		blocked, checkAttr2 := isExecutableArgSink(segs, pos, replVal, rawVal)
		if blocked {
			w.skipExecutableScriptlet("trusted-replace-argument")
			return false
		}
		checkSetAttr = checkSetAttr || checkAttr2
	}

	leaf := segs[len(segs)-1]
	skippedExec := false
	w.chainProperty(st, w.global, segs, func(target *js.Object, prop string) {
		orig, err := target.Get(w.rt, prop)
		if err != nil || !orig.IsCallable() {
			return
		}
		// Reject aliases to blocked executable functions by runtime name too.
		if orig.IsObject() {
			if nv, nerr := orig.Object().Get(w.rt, "name"); nerr == nil && nv.IsString() {
				fnName := nv.StringValue()
				if isAlwaysBlockedArgFuncName(fnName) ||
					((fnName == "setTimeout" || fnName == "setInterval") && pos == 0 && (isReplMode || (!replVal.IsUndefined() && !replVal.IsNull() && !replVal.IsCallable()))) {
					if !skippedExec {
						skippedExec = true
						w.skipExecutableScriptlet("trusted-replace-argument")
					}
					return
				}
				if fnName == "setAttribute" || fnName == "setAttributeNS" {
					checkSetAttr = true
					leaf = fnName
				}
			}
		}
		wrapped := w.rt.NewFunction(prop, 0, func(rt *js.Runtime, this js.Value, callArgs []js.Value) (js.Value, error) {
			if pos < len(callArgs) {
				argStr := rt.ToGoString(callArgs[pos])
				if cond == nil || cond.Match(argStr) {
					nextVal := replVal
					if isReplMode {
						nextStr, ok := replaceBoundedLiteral(replRe, argStr, replStr, replAll)
						if !ok || nextStr == argStr {
							return rt.Call(orig, this, callArgs...)
						}
						nextVal = js.String(nextStr)
					}
					cp := append([]js.Value(nil), callArgs...)
					cp[pos] = nextVal
					if checkSetAttr {
						nameIdx, valIdx := 0, 1
						if leaf == "setAttributeNS" {
							nameIdx, valIdx = 1, 2
						}
						if valIdx < len(cp) {
							el := w.nodeOf(this)
							if isExecutableAttrSink(el, rt.ToGoString(cp[nameIdx]), rt.ToGoString(cp[valIdx])) {
								if !skippedExec {
									skippedExec = true
									w.skipExecutableScriptlet("trusted-replace-argument")
								}
								return rt.Call(orig, this, callArgs...)
							}
						}
					}
					return rt.Call(orig, this, cp...)
				}
			}
			return rt.Call(orig, this, callArgs...)
		})
		target.DefineDataProperty(prop, wrapped.Value(), true, true, true)
	})
	return true
}

// ---------------------------------------------------------------------------
// json-edit / json-edit-fetch-response / json-edit-xhr-response
//
// Supports the common uBO jsonq pruning/filtering forms used in filter
// lists (including m.youtube.com's `..itemSectionRenderer.contents.*[?.adSlotRenderer]`):
//   - recursive descent `..key`
//   - dotted segments `.key` and wildcards `.*` / `.[]`
//   - filter-and-remove predicates `[?.subpath]` and `[?.subpath==val]`

type jsonEditSeg struct {
	recursive  bool
	wildcard   bool
	key        string
	filterPath prunePath // non-nil for [?.subpath] predicate
}

type jsonEditRule struct {
	segs       []jsonEditSeg
	props      []propMatchCond
	stackRaw   string
	stackMatch *scriptletMatcher
}

func parseJSONEditQuery(raw string) []jsonEditSeg {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > maxScriptletPatternLen {
		return nil
	}
	// Strip optional leading '$' (JSONPath root) or '+'.
	raw = strings.TrimPrefix(raw, "$")
	var out []jsonEditSeg
	i := 0
	n := len(raw)
	for i < n && len(out) < maxPruneSegs {
		rec := false
		if strings.HasPrefix(raw[i:], "..") {
			rec = true
			i += 2
		} else if raw[i] == '.' {
			i++
		}
		if i >= n {
			break
		}
		if raw[i] == '[' {
			end := strings.IndexByte(raw[i:], ']')
			if end < 0 {
				break
			}
			inner := strings.TrimSpace(raw[i+1 : i+end])
			i += end + 1
			if inner == "" || inner == "*" {
				out = append(out, jsonEditSeg{recursive: rec, wildcard: true})
			} else if strings.HasPrefix(inner, "?") {
				sub := strings.TrimPrefix(strings.TrimSpace(inner[1:]), ".")
				if fp := parseOnePrunePath(sub); len(fp) > 0 {
					out = append(out, jsonEditSeg{recursive: rec, filterPath: fp})
				}
			}
			continue
		}
		start := i
		for i < n && raw[i] != '.' && raw[i] != '[' {
			i++
		}
		tok := raw[start:i]
		if tok == "*" {
			out = append(out, jsonEditSeg{recursive: rec, wildcard: true})
		} else if tok != "" {
			out = append(out, jsonEditSeg{recursive: rec, key: tok})
		}
	}
	return out
}

func (w *Window) addJSONEdit(st *scriptletState, args []string, kind string) {
	segs := parseJSONEditQuery(argAt(args, 0))
	if len(segs) == 0 {
		return
	}
	named := parseNamedArgs(args, 1)
	propsRaw := ""
	stackRaw := ""
	if named != nil {
		propsRaw = named["propsToMatch"]
		stackRaw = named["stackToMatch"]
	}
	var stackMatch *scriptletMatcher
	if stackRaw != "" {
		stackMatch = compilePattern(stackRaw, false)
	}
	r := &jsonEditRule{
		segs:       segs,
		props:      parsePropsToMatch(propsRaw),
		stackRaw:   stackRaw,
		stackMatch: stackMatch,
	}
	switch kind {
	case "parse":
		st.jsonEdit = append(st.jsonEdit, r)
	case "fetch":
		st.jsonEditFetch = append(st.jsonEditFetch, r)
	case "xhr":
		st.jsonEditXHR = append(st.jsonEditXHR, r)
	}
}

func (w *Window) applyJSONEditRule(root js.Value, r *jsonEditRule) bool {
	if !root.IsObject() || len(r.segs) == 0 {
		return false
	}
	if r.stackMatch != nil && !w.matchStack(r.stackMatch, r.stackRaw) {
		return false
	}
	pc := &pruneCtx{rt: w.rt, visited: make(map[*js.Object]bool, 16)}
	pc.editAt(root.Object(), r.segs, 0)
	return pc.modified
}

func (pc *pruneCtx) editAt(o *js.Object, segs []jsonEditSeg, depth int) {
	if o == nil || len(segs) == 0 || depth > maxPruneDepth {
		return
	}
	if !pc.enter(o) {
		return
	}
	defer pc.leave(o)

	seg := segs[0]
	rest := segs[1:]

	if seg.recursive {
		// Try matching at current object first (as non-recursive), then
		// descend into all child objects/arrays.
		nonRec := seg
		nonRec.recursive = false
		pc.editAtStep(o, nonRec, rest, depth)
		if o.IsArray() {
			n := pc.arrayLen(o)
			for i := 0; i < n && pc.step(); i++ {
				v, err := o.Index(pc.rt, i)
				if err != nil {
					pc.stop()
					return
				}
				if v.IsObject() {
					pc.editAt(v.Object(), segs, depth+1)
				}
			}
		} else if keys := pc.ownKeys(o); keys != nil {
			for _, k := range keys {
				if !pc.step() {
					break
				}
				if v, ok := safeGetOwnProp(pc.rt, o, k.String()); ok && v.IsObject() {
					pc.editAt(v.Object(), segs, depth+1)
				}
			}
		}
		return
	}
	pc.editAtStep(o, seg, rest, depth)
}

func (pc *pruneCtx) editAtStep(o *js.Object, seg jsonEditSeg, rest []jsonEditSeg, depth int) {
	if len(seg.filterPath) > 0 {
		// Filter-and-remove matching entries from array or object.
		if o.IsArray() {
			// As in pruneAt's [-]: too long for the budget, or cut short
			// by it, and the array is left as it was.
			n := pc.arrayLen(o)
			if n <= 0 {
				return
			}
			kept := make([]js.Value, 0, keptCap(n))
			removed := false
			for i := 0; i < n; i++ {
				if !pc.step() {
					return
				}
				v, err := o.Index(pc.rt, i)
				if err != nil {
					pc.stop()
					return
				}
				hit := false
				if v.IsObject() {
					sub := pc.sub()
					hit = sub.pathExists(v.Object(), seg.filterPath, depth+1)
					pc.absorb(sub)
				}
				if hit && len(rest) == 0 {
					removed = true
				} else {
					if hit && len(rest) > 0 && v.IsObject() {
						pc.editAt(v.Object(), rest, depth+1)
					}
					kept = append(kept, v)
				}
			}
			if pc.cut {
				return
			}
			if removed {
				for i, v := range kept {
					_ = o.Set(pc.rt, itoaSmall(i), v)
				}
				_ = o.Set(pc.rt, "length", js.Number(float64(len(kept))))
				pc.modified = true
			}
			return
		}
		if keys := pc.ownKeys(o); keys != nil {
			for _, k := range keys {
				if !pc.step() {
					break
				}
				ks := k.String()
				v, ok := safeGetOwnProp(pc.rt, o, ks)
				if !ok || !v.IsObject() {
					continue
				}
				sub := pc.sub()
				hit := sub.pathExists(v.Object(), seg.filterPath, depth+1)
				pc.absorb(sub)
				if hit {
					if len(rest) == 0 {
						if del, derr := o.Delete(pc.rt, ks); derr == nil && del {
							pc.modified = true
						}
					} else {
						pc.editAt(v.Object(), rest, depth+1)
					}
				}
			}
		}
		return
	}

	if seg.wildcard {
		// Look ahead: if next segment is a filterPath, apply it directly to o!
		if len(rest) > 0 && len(rest[0].filterPath) > 0 && !rest[0].recursive {
			pc.editAtStep(o, rest[0], rest[1:], depth)
			return
		}
		if o.IsArray() {
			n := pc.arrayLen(o)
			for i := 0; i < n && pc.step(); i++ {
				v, err := o.Index(pc.rt, i)
				if err != nil {
					pc.stop()
					return
				}
				if v.IsObject() {
					pc.editAt(v.Object(), rest, depth+1)
				}
			}
		} else if keys := pc.ownKeys(o); keys != nil {
			for _, k := range keys {
				if !pc.step() {
					break
				}
				if v, ok := safeGetOwnProp(pc.rt, o, k.String()); ok && v.IsObject() {
					pc.editAt(v.Object(), rest, depth+1)
				}
			}
		}
		return
	}

	// Plain key segment.
	if len(rest) == 0 {
		if del, err := o.Delete(pc.rt, seg.key); err == nil && del {
			pc.modified = true
		}
		return
	}
	if v, ok := safeGetOwnProp(pc.rt, o, seg.key); ok && v.IsObject() {
		pc.editAt(v.Object(), rest, depth+1)
	}
}
