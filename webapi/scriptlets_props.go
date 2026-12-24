package webapi

// Property-trapping and execution-aborting scriptlets:
//   - set-constant / trusted-set-constant
//   - abort-on-property-read (aopr)
//   - abort-on-property-write (aopw)
//   - abort-current-script (acs / acis)
//   - abort-on-stack-trace (aost)

import (
	"encoding/base64"
	"math"
	"strings"
	"weak"

	"browser/js"
)

// Traps and attach records are keyed by weak pointers, and traps are
// held weakly too (the owner keeps its trap alive through the accessor
// functions): a page that keeps assigning fresh objects (a single-page
// app replacing its player response) must not have every old object
// pinned for the document's lifetime. Both maps are also capped.
const (
	maxScriptletTraps  = 4096
	maxScriptletAttach = 8192
)

type propTrapKey struct {
	obj  weak.Pointer[js.Object]
	prop string
}

type attachKey struct {
	rule  int
	obj   weak.Pointer[js.Object]
	prop  string
	depth int
}

// sweepDue rations the sweeps of a full map: one every 64 refusals,
// so a page storing fresh objects in a loop does not pay a scan of
// thousands of entries on each store. full is the map's own count of
// refusals (fullTraps, fullAttach): one map's refusals must not use up
// the other's sweeps.
func sweepDue(full *int) bool {
	*full++
	return *full%64 == 1
}

// attach records that chain rule has handled (obj, prop) with depth
// segments left; false if it already had, or the budget is spent.
func (st *scriptletState) attach(rule int, obj *js.Object, prop string, depth int) bool {
	if st.attached == nil {
		st.attached = make(map[attachKey]struct{}, 8)
	}
	k := attachKey{rule: rule, obj: weak.Make(obj), prop: prop, depth: depth}
	if _, ok := st.attached[k]; ok {
		return false
	}
	if len(st.attached) >= maxScriptletAttach {
		if sweepDue(&st.fullAttach) {
			for k := range st.attached {
				if k.obj.Value() == nil {
					delete(st.attached, k)
				}
			}
		}
		if len(st.attached) >= maxScriptletAttach {
			return false
		}
	}
	st.attached[k] = struct{}{}
	return true
}

// propTrap holds the composable accessor state installed on (obj, prop).
// Multiple scriptlets that traverse the same prefix attach callbacks to
// the same trap instead of overwriting one another's accessors.
type propTrap struct {
	w        *Window
	prop     string
	val      js.Value
	hasVal   bool
	origGet  js.Value // original getter if property was an accessor
	origSet  js.Value // original setter if property was an accessor
	hasOrig  bool
	onGet    []func(rt *js.Runtime, this js.Value, cur js.Value) (js.Value, bool, error)
	onSet    []func(rt *js.Runtime, this js.Value, v js.Value) (js.Value, bool, error)
	onObject []func(child *js.Object) // called whenever an object value is stored
}

// ensurePropTrap installs (or returns an existing) composable accessor
// trap on (owner, prop). Returns nil if the property is non-configurable.
func (w *Window) ensurePropTrap(st *scriptletState, owner *js.Object, prop string) *propTrap {
	if owner == nil || prop == "" {
		return nil
	}
	if st.traps == nil {
		st.traps = make(map[propTrapKey]weak.Pointer[propTrap], 8)
	}
	key := propTrapKey{obj: weak.Make(owner), prop: prop}
	if wt, ok := st.traps[key]; ok {
		if t := wt.Value(); t != nil {
			return t
		}
		delete(st.traps, key) // the page redefined the property: trap again
	}
	if len(st.traps) >= maxScriptletTraps {
		if sweepDue(&st.fullTraps) {
			for k, wt := range st.traps {
				if k.obj.Value() == nil || wt.Value() == nil {
					delete(st.traps, k)
				}
			}
		}
		if len(st.traps) >= maxScriptletTraps {
			return nil
		}
	}
	desc, exists, err := owner.GetOwnProperty(w.rt, js.StrKey(prop))
	if err != nil {
		return nil
	}
	if exists && !desc.Configurable {
		return nil
	}
	enum := true
	if exists {
		enum = desc.Enumerable
	}
	t := &propTrap{
		w:    w,
		prop: prop,
		val:  js.Undefined,
	}
	if exists {
		if desc.HasGet || desc.HasSet {
			t.hasOrig = true
			t.origGet = desc.Get
			t.origSet = desc.Set
		} else if desc.HasValue {
			t.val = desc.Value
			t.hasVal = true
		}
	} else {
		// Preserve inherited prototype methods/accessors (e.g. document.createElement)
		// so trapping a property on an instance does not shadow it with undefined.
		for p, depth := owner.Prototype(), 0; p != nil && depth < maxScriptletChainDepth; p, depth = p.Prototype(), depth+1 {
			pd, pok, perr := p.GetOwnProperty(w.rt, js.StrKey(prop))
			if perr != nil {
				break
			}
			if pok {
				if pd.HasGet || pd.HasSet {
					t.hasOrig = true
					t.origGet = pd.Get
					t.origSet = pd.Set
				} else if pd.HasValue {
					t.val = pd.Value
					t.hasVal = true
				}
				break
			}
		}
	}

	getter := w.rt.NewFunction("", 0, func(rt *js.Runtime, this js.Value, _ []js.Value) (js.Value, error) {
		cur := t.val
		if t.hasOrig {
			if t.origGet.IsCallable() {
				v, err := rt.Call(t.origGet, this)
				if err != nil {
					return js.Undefined, err
				}
				cur = v
			} else {
				cur = js.Undefined
			}
		}
		for _, fn := range t.onGet {
			v, override, err := fn(rt, this, cur)
			if err != nil {
				return js.Undefined, err
			}
			if override {
				cur = v
			}
		}
		return cur, nil
	})
	setter := w.rt.NewFunction("", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
		var v js.Value = js.Undefined
		if len(args) > 0 {
			v = args[0]
		}
		store := true
		for _, fn := range t.onSet {
			nv, keep, err := fn(rt, this, v)
			if err != nil {
				return js.Undefined, err
			}
			if !keep {
				store = false
			} else {
				v = nv
			}
		}
		if store {
			if t.hasOrig {
				if t.origSet.IsCallable() {
					if _, err := rt.Call(t.origSet, this, v); err != nil {
						return js.Undefined, err
					}
				}
			} else {
				t.val = v
				t.hasVal = true
			}
			if v.IsObject() && len(t.onObject) > 0 {
				child := v.Object()
				for _, cb := range t.onObject {
					cb(child)
				}
			}
		}
		return js.Undefined, nil
	})

	ok, err := owner.DefineOwnProperty(w.rt, js.StrKey(prop), js.PropertyDescriptor{
		Get:             getter.Value(),
		HasGet:          true,
		Set:             setter.Value(),
		HasSet:          true,
		Enumerable:      enum,
		HasEnumerable:   true,
		Configurable:    true,
		HasConfigurable: true,
	})
	if err != nil || !ok {
		return nil
	}
	st.traps[key] = weak.Make(t)
	return t
}

// chainProperty walks (or traps) segments starting at owner and calls
// leaf(targetObj, lastSegment) whenever the final parent object exists
// or is later assigned. Each call is one rule: leaf runs at most once
// per target object, however often the page stores that object.
func (w *Window) chainProperty(st *scriptletState, owner *js.Object, segs []string, leaf func(target *js.Object, prop string)) {
	st.chains++
	w.chainFrom(st, st.chains, owner, segs, leaf)
}

func (w *Window) chainFrom(st *scriptletState, rule int, owner *js.Object, segs []string, leaf func(target *js.Object, prop string)) {
	if owner == nil || len(segs) == 0 || len(segs) > maxScriptletChainDepth {
		return
	}
	if !st.attach(rule, owner, segs[0], len(segs)) {
		return
	}
	if len(segs) == 1 {
		leaf(owner, segs[0])
		return
	}
	seg := segs[0]
	rest := segs[1:]

	// Check whether owner already holds an object at seg (without
	// needlessly failing on getters).
	desc, exists, err := owner.GetOwnProperty(w.rt, js.StrKey(seg))
	if err == nil && exists {
		if desc.HasValue && desc.Value.IsObject() {
			w.chainFrom(st, rule, desc.Value.Object(), rest, leaf)
			// Also install a trap if configurable so reassignments to
			// owner[seg] keep applying the chain.
			if desc.Configurable {
				if t := w.ensurePropTrap(st, owner, seg); t != nil {
					t.onObject = append(t.onObject, func(child *js.Object) {
						w.chainFrom(st, rule, child, rest, leaf)
					})
				}
			}
			return
		}
		if (desc.HasGet || desc.HasSet) && !desc.Configurable {
			// Non-configurable accessor (e.g. window.document): read it
			// directly and continue chaining into the returned object.
			if v, gerr := owner.Get(w.rt, seg); gerr == nil && v.IsObject() {
				w.chainFrom(st, rule, v.Object(), rest, leaf)
			}
			return
		}
	}

	// Property does not exist yet or is currently non-object (or already
	// trapped): attach a continuation to its trap.
	t := w.ensurePropTrap(st, owner, seg)
	if t == nil {
		// Fallback for inherited or non-configurable host objects.
		if v, gerr := owner.Get(w.rt, seg); gerr == nil && v.IsObject() {
			w.chainFrom(st, rule, v.Object(), rest, leaf)
		}
		return
	}
	// If the trap already has an object value, apply immediately too.
	if t.hasVal && t.val.IsObject() {
		w.chainFrom(st, rule, t.val.Object(), rest, leaf)
	} else if t.hasOrig && t.origGet.IsCallable() {
		if v, gerr := w.rt.Call(t.origGet, owner.Value()); gerr == nil && v.IsObject() {
			w.chainFrom(st, rule, v.Object(), rest, leaf)
		}
	}
	t.onObject = append(t.onObject, func(child *js.Object) {
		w.chainFrom(st, rule, child, rest, leaf)
	})
}

func splitPropChain(chain string) []string {
	chain = strings.TrimSpace(chain)
	if chain == "" {
		return nil
	}
	// Strip optional leading "window." / "globalThis." / "self."
	for _, pfx := range []string{"window.", "globalThis.", "self."} {
		if strings.HasPrefix(chain, pfx) {
			chain = chain[len(pfx):]
			break
		}
	}
	parts := strings.Split(chain, ".")
	if len(parts) == 0 || len(parts) > maxScriptletChainDepth {
		return nil
	}
	for _, p := range parts {
		if p == "" {
			return nil
		}
	}
	return parts
}

// ---------------------------------------------------------------------------
// set-constant / trusted-set-constant

func (w *Window) addSetConstant(st *scriptletState, args []string, trusted bool) bool {
	segs := splitPropChain(argAt(args, 0))
	if len(segs) == 0 {
		return true
	}
	rawVal := argAt(args, 1)
	if rawVal == "" && len(args) < 2 {
		return true
	}

	// Determine optional modifier (3rd positional arg or named "as" arg).
	asMode := ""
	if len(args) >= 3 {
		switch args[2] {
		case "asFunction":
			asMode = "function"
		case "asCallback":
			asMode = "callback"
		default:
			named := parseNamedArgs(args, 2)
			if v, ok := named["as"]; ok {
				asMode = v
			}
		}
	}

	ruleName := "set-constant"
	if trusted {
		ruleName = "trusted-set-constant"
	}

	// Defence in depth: report executable URL/HTML property sinks before
	// checking the fixed vocabulary.
	if trusted && isExecutableSetConstantSinkRaw(segs, rawVal) {
		w.skipExecutableScriptlet(ruleName)
		return false
	}

	var val js.Value
	var ok bool
	if asMode == "json" {
		if !trusted || !isAllowedTrustedJSON(rawVal, false) {
			w.skipDisallowedScriptlet(ruleName)
			return false
		}
		parsed, err := w.rt.JSONParse(rawVal)
		if err != nil {
			w.skipDisallowedScriptlet(ruleName)
			return false
		}
		val, ok = parsed, true
	} else {
		val, ok = w.parseConstantValue(rawVal, trusted)
		if !ok {
			w.skipDisallowedScriptlet(ruleName)
			return false
		}
	}
	if trusted && isExecutableSetConstantSink(segs, val) {
		w.skipExecutableScriptlet(ruleName)
		return false
	}
	if asMode != "json" {
		val = w.wrapConstantAs(val, asMode)
	}

	// Type guard matches uBO's anti-breakage behaviour: if cValue is a
	// non-nullish constant (outside trusted-set-constant) and the site
	// assigns a value of a different JS typeof, abort the override and
	// let the site's value take over.
	checkType := !trusted && !val.IsUndefined() && !val.IsNull()
	wantType := jsTypeOf(val)

	w.chainProperty(st, w.global, segs, func(target *js.Object, prop string) {
		t := w.ensurePropTrap(st, target, prop)
		if t == nil {
			return
		}
		aborted := false
		// Check existing value if already defined and non-nullish.
		if checkType && t.hasVal && !t.val.IsUndefined() && !t.val.IsNull() && jsTypeOf(t.val) != wantType {
			return
		}
		t.onGet = append(t.onGet, func(_ *js.Runtime, _ js.Value, cur js.Value) (js.Value, bool, error) {
			if aborted {
				return cur, false, nil
			}
			return val, true, nil
		})
		t.onSet = append(t.onSet, func(_ *js.Runtime, _ js.Value, v js.Value) (js.Value, bool, error) {
			if aborted {
				return v, true, nil
			}
			if checkType && !v.IsUndefined() && !v.IsNull() && jsTypeOf(v) != wantType {
				aborted = true
				return v, true, nil
			}
			// Ignore the write and keep returning the constant.
			return v, false, nil
		})
	})
	return true
}

func (w *Window) parseConstantValue(raw string, trusted bool) (js.Value, bool) {
	switch raw {
	case "undefined":
		return js.Undefined, true
	case "false":
		return js.Bool(false), true
	case "true":
		return js.Bool(true), true
	case "null":
		return js.Null, true
	case "", "''", "emptyStr":
		return js.String(""), true
	case "emptyObj":
		return w.rt.NewObject().Value(), true
	case "emptyArr":
		return w.rt.NewArray().Value(), true
	case "NaN":
		return js.Number(math.NaN()), true
	case "noopFunc":
		return w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return js.Undefined, nil
		}).Value(), true
	case "noopCallbackFunc":
		inner := w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return js.Undefined, nil
		}).Value()
		return w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return inner, nil
		}).Value(), true
	case "trueFunc":
		return w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return js.Bool(true), nil
		}).Value(), true
	case "falseFunc":
		return w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return js.Bool(false), nil
		}).Value(), true
	case "throwFunc":
		return w.rt.NewFunction("", 0, func(rt *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return js.Undefined, rt.Throw(js.String(""))
		}).Value(), true
	case "noopPromiseResolve":
		return w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return w.ResolvedPromise(js.String("{}")), nil
		}).Value(), true
	case "noopPromiseReject":
		return w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			p, _, reject := w.NewPromise()
			reject(js.Undefined)
			return p.Value(), nil
		}).Value(), true
	case "yes":
		return js.String("yes"), true
	case "no":
		return js.String("no"), true
	}

	// Canonical decimal integer within [-1, 32767] (uBO documented limit).
	if n, ok := isScriptletVocabInt(raw); ok {
		return js.Number(float64(n)), true
	}

	if !trusted {
		return js.Undefined, false
	}

	// Trusted variants may choose any word in the fixed vocabulary, or a
	// bounded JSON value whose every string leaf (keys excluded) is in the
	// fixed vocabulary. Free-form list text is never accepted.
	if scriptletVocabWords[strings.ToLower(raw)] {
		return js.String(raw), true
	}
	if strings.HasPrefix(raw, "json:") {
		payload := raw[5:]
		if !isAllowedTrustedJSON(payload, false) {
			return js.Undefined, false
		}
		if v, err := w.rt.JSONParse(payload); err == nil {
			return v, true
		}
		return js.Undefined, false
	}
	if len(raw) > 0 && (raw[0] == '{' || raw[0] == '[') && isAllowedTrustedJSON(raw, false) {
		return js.String(raw), true
	}
	return js.Undefined, false
}

func (w *Window) wrapConstantAs(v js.Value, mode string) js.Value {
	switch mode {
	case "function":
		return w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return v, nil
		}).Value()
	case "callback":
		inner := w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return v, nil
		}).Value()
		return w.rt.NewFunction("", 0, func(_ *js.Runtime, _ js.Value, _ []js.Value) (js.Value, error) {
			return inner, nil
		}).Value()
	case "resolved":
		return w.ResolvedPromise(v)
	case "rejected":
		p, _, reject := w.NewPromise()
		reject(v)
		return p.Value()
	case "json":
		if v.IsString() {
			if parsed, err := w.rt.JSONParse(v.StringValue()); err == nil {
				return parsed
			}
		}
	}
	return v
}

func isDecimalInt(s string) bool {
	if s == "" {
		return false
	}
	i := 0
	if s[0] == '-' {
		if len(s) == 1 {
			return false
		}
		i = 1
	}
	for ; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func jsTypeOf(v js.Value) string {
	switch {
	case v.IsUndefined():
		return "undefined"
	case v.IsNull():
		return "object"
	case v.IsBool():
		return "boolean"
	case v.IsNumber():
		return "number"
	case v.IsString():
		return "string"
	case v.IsCallable():
		return "function"
	case v.IsObject():
		return "object"
	default:
		return "other"
	}
}

// ---------------------------------------------------------------------------
// abort-on-property-read / abort-on-property-write

func (w *Window) addAbortOnProperty(st *scriptletState, args []string, onRead, onWrite bool) {
	segs := splitPropChain(argAt(args, 0))
	if len(segs) == 0 {
		return
	}
	magic := st.magic
	w.chainProperty(st, w.global, segs, func(target *js.Object, prop string) {
		t := w.ensurePropTrap(st, target, prop)
		if t == nil {
			return
		}
		if onRead {
			t.onGet = append(t.onGet, func(rt *js.Runtime, _ js.Value, _ js.Value) (js.Value, bool, error) {
				return js.Undefined, false, rt.NewError(js.ReferenceError, "%s", magic)
			})
		}
		if onWrite {
			t.onSet = append(t.onSet, func(rt *js.Runtime, _ js.Value, _ js.Value) (js.Value, bool, error) {
				return js.Undefined, false, rt.NewError(js.ReferenceError, "%s", magic)
			})
		}
	})
}

// ---------------------------------------------------------------------------
// abort-current-script (acs / acis)

func (w *Window) addAbortCurrentScript(st *scriptletState, args []string) {
	segs := splitPropChain(argAt(args, 0))
	if len(segs) == 0 {
		return
	}
	needleRaw := argAt(args, 1)
	ctxRaw := argAt(args, 2)
	needle := compilePattern(needleRaw, true)
	var ctxMatcher *scriptletMatcher
	if ctxRaw != "" {
		ctxMatcher = compilePattern(ctxRaw, false)
	}
	magic := st.magic

	// uBO semantics: only an HTML script element counts; the context
	// pattern tests its resolved src URL (empty for inline scripts) and
	// the needle its text: an inline script's source, and for an
	// external script its text content if any, else the decoded body
	// of a data: URL, else "" (a needle matching "" still matches).
	shouldAbortNow := func() bool {
		el := w.currentScript
		if el == nil || !el.IsHTMLElement("script") {
			return false
		}
		srcAttr, hasSrc := el.GetAttribute("src")
		if ctxMatcher != nil {
			target := ""
			if hasSrc {
				target = w.reflectURL(el, "src")
			}
			if !ctxMatcher.Match(target) {
				return false
			}
		}
		if needleRaw == "" {
			return true
		}
		text := ""
		if !hasSrc {
			text = w.curScriptSrc
			if text == "" {
				text = el.TextContent()
			}
		} else if text = el.TextContent(); strings.TrimSpace(text) == "" {
			text = ""
			if isDataURL(srcAttr) {
				text = decodeDataURLText(srcAttr)
			}
		}
		return needle.Match(text)
	}

	// The answer depends only on the running script, so it is computed
	// once per script run: matching a large bundle's text on every
	// trapped access would be quadratic.
	var lastRun uint64
	var lastAbort, haveLast bool
	shouldAbort := func() bool {
		if haveLast && lastRun == w.curScriptRun {
			return lastAbort
		}
		lastRun, haveLast = w.curScriptRun, true
		lastAbort = shouldAbortNow()
		return lastAbort
	}

	w.chainProperty(st, w.global, segs, func(target *js.Object, prop string) {
		t := w.ensurePropTrap(st, target, prop)
		if t == nil {
			return
		}
		t.onGet = append(t.onGet, func(rt *js.Runtime, _ js.Value, cur js.Value) (js.Value, bool, error) {
			if shouldAbort() {
				return js.Undefined, false, rt.NewError(js.ReferenceError, "%s", magic)
			}
			return cur, false, nil
		})
		t.onSet = append(t.onSet, func(rt *js.Runtime, _ js.Value, v js.Value) (js.Value, bool, error) {
			if shouldAbort() {
				return js.Undefined, false, rt.NewError(js.ReferenceError, "%s", magic)
			}
			return v, true, nil
		})
	})
}

func isDataURL(s string) bool {
	s = strings.TrimSpace(s)
	return len(s) >= 5 && strings.EqualFold(s[:5], "data:")
}

// maxDataURLTextInput bounds the data: URL body decodeDataURLText reads.
const maxDataURLTextInput = 1 << 20

// decodeDataURLText is the text of a data: URL as uBO's
// abort-current-script reads it: the body after the first comma,
// base64-decoded when the header ends in ";base64", else
// percent-decoded. Bad input is tolerated (invalid base64 yields the
// bytes decoded before the error, a stray '%' is kept as is), and only
// the first maxDataURLTextInput bytes of the body are read.
func decodeDataURLText(s string) string {
	s = strings.TrimSpace(s)
	comma := strings.IndexByte(s, ',')
	if comma < 0 {
		return ""
	}
	header, body := s[:comma], s[comma+1:]
	if len(body) > maxDataURLTextInput {
		body = body[:maxDataURLTextInput]
	}
	if h := strings.TrimSpace(header); len(h) >= 7 && strings.EqualFold(h[len(h)-7:], ";base64") {
		// atob ignores ASCII whitespace and accepts missing padding
		clean := make([]byte, 0, len(body))
		for i := 0; i < len(body); i++ {
			switch c := body[i]; c {
			case ' ', '\t', '\n', '\f', '\r', '=':
			default:
				clean = append(clean, c)
			}
		}
		out := make([]byte, base64.RawStdEncoding.DecodedLen(len(clean)))
		n, _ := base64.RawStdEncoding.Decode(out, clean)
		return string(out[:n])
	}
	return percentDecodeLenient(body)
}

// percentDecodeLenient decodes %XX escapes, keeping malformed ones.
func percentDecodeLenient(s string) string {
	if strings.IndexByte(s, '%') < 0 {
		return s
	}
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		if s[i] == '%' && i+2 < len(s) && isHexDigit(s[i+1]) && isHexDigit(s[i+2]) {
			b = append(b, unhexDigit(s[i+1])<<4|unhexDigit(s[i+2]))
			i += 2
			continue
		}
		b = append(b, s[i])
	}
	return string(b)
}

func isHexDigit(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

func unhexDigit(c byte) byte {
	switch {
	case c >= '0' && c <= '9':
		return c - '0'
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10
	default:
		return c - 'A' + 10
	}
}

// ---------------------------------------------------------------------------
// abort-on-stack-trace (aost)

func (w *Window) addAbortOnStackTrace(st *scriptletState, args []string) {
	segs := splitPropChain(argAt(args, 0))
	needleRaw := argAt(args, 1)
	if len(segs) == 0 || needleRaw == "" {
		return
	}
	needle := compilePattern(needleRaw, false)
	if needle.invalid {
		return
	}
	magic := st.magic

	w.chainProperty(st, w.global, segs, func(target *js.Object, prop string) {
		t := w.ensurePropTrap(st, target, prop)
		if t == nil {
			return
		}
		t.onGet = append(t.onGet, func(rt *js.Runtime, _ js.Value, cur js.Value) (js.Value, bool, error) {
			if w.matchStack(needle, needleRaw) {
				return js.Undefined, false, rt.NewError(js.ReferenceError, "%s", magic)
			}
			return cur, false, nil
		})
		t.onSet = append(t.onSet, func(rt *js.Runtime, _ js.Value, v js.Value) (js.Value, bool, error) {
			if w.matchStack(needle, needleRaw) {
				return js.Undefined, false, rt.NewError(js.ReferenceError, "%s", magic)
			}
			return v, true, nil
		})
	})
}
