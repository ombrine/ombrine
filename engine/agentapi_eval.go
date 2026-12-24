package engine

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"browser/dom"
	"browser/js"
)

// JavaScript evaluation for agents (Page.AgentEval).

// agentEvalResult is the outcome of an evaluation.
type agentEvalResult struct {
	s   string
	err error
}

// agentEvalRun lets ctx cancellation interrupt the evaluation's script
// while it runs, and only then (js.Runtime interrupts are sticky until
// the next outermost exit).
type agentEvalRun struct {
	mu      sync.Mutex
	rt      *js.Runtime
	running bool
	fired   bool
}

func (r *agentEvalRun) begin(rt *js.Runtime) {
	r.mu.Lock()
	r.rt, r.running = rt, true
	r.mu.Unlock()
}

func (r *agentEvalRun) end() {
	r.mu.Lock()
	r.running = false
	fired, rt := r.fired, r.rt
	r.fired = false
	r.mu.Unlock()
	if fired && rt != nil {
		rt.ClearInterrupt() // a cancellation that came after the script returned
	}
}

func (r *agentEvalRun) interrupt() {
	r.mu.Lock()
	if r.running && r.rt != nil {
		r.rt.Interrupt("evaluation cancelled by the agent")
		r.fired = true
	}
	r.mu.Unlock()
}

// AgentEval evaluates JavaScript in the top document's main realm (with
// el != nil: in the realm of el's document, frames included). src is an
// expression or a function expression (a function is called without
// arguments; statements are accepted too, the value of the last one is
// the result); with el != nil, src must evaluate to a function, which is
// called with the element. A promise result is awaited until ctx expires
// (the page keeps running meanwhile: the loop never waits for it). The
// result is JSON (cycles, functions, DOM nodes and other host objects
// summarized as strings), cut at maxBytes (default 256 KiB) with
// "… (truncated)"; undefined gives "undefined". Exceptions and
// rejections return an error with the message and stack. The script runs
// with the page's normal script time limit; ctx cancellation interrupts
// it. Goroutine-safe.
func (p *Page) AgentEval(ctx context.Context, src string, el *dom.Node, maxBytes int) (string, error) {
	if maxBytes <= 0 {
		maxBytes = 256 << 10
	}
	if len(src) > 1<<20 {
		return "", errors.New("script too long (at most 1 MiB)")
	}
	if strings.TrimSpace(src) == "" {
		return "", errors.New("empty script")
	}
	ch := make(chan agentEvalResult, 1)
	send := func(r agentEvalResult) {
		select {
		case ch <- r:
		default:
		}
	}
	run := &agentEvalRun{}
	stop := context.AfterFunc(ctx, run.interrupt)
	defer stop()
	ok := p.Do(ctx, func(d *Doc) {
		if ctx.Err() != nil {
			return
		}
		defer func() {
			if r := recover(); r != nil {
				run.end()
				send(agentEvalResult{err: fmt.Errorf("internal error: %v", r)})
			}
		}()
		d.agentEval(run, src, el, maxBytes, send)
	})
	if !ok {
		if ctx.Err() != nil {
			select {
			case r := <-ch:
				return r.s, r.err
			default:
			}
			return "", fmt.Errorf("evaluation did not finish: %w", ctx.Err())
		}
		return "", ErrClosed
	}
	select {
	case r := <-ch:
		return r.s, r.err
	case <-ctx.Done():
		return "", fmt.Errorf("timed out waiting for the promise to settle: %w", ctx.Err())
	case <-p.done:
		return "", ErrClosed
	}
}

// agentFuncSrc matches sources that are function expressions (called
// when el is nil).
var agentFuncSrc = regexp.MustCompile(`^\s*(async\s+)?(function\b|\([^()]*\)\s*=>|[A-Za-z_$][\w$]*\s*=>)`)

// agentEval runs on the loop.
func (d *Doc) agentEval(run *agentEvalRun, src string, el *dom.Node, maxBytes int, send func(agentEvalResult)) {
	ds := d.ds
	if el != nil {
		ds = d.agentDocOf(el)
		if ds == nil || !el.IsConnected() {
			send(agentEvalResult{err: errors.New("the element was removed from the page")})
			return
		}
	}
	if ds == nil || ds.unloaded {
		send(agentEvalResult{err: errors.New("no document")})
		return
	}
	if agentInternal(ds) {
		send(agentEvalResult{err: errAgentInternal})
		return
	}
	if !ds.scripting {
		send(agentEvalResult{err: errors.New("JavaScript is disabled for this page")})
		return
	}
	w, ok := ds.win.(*webWindow)
	if !ok || w.Closed() {
		send(agentEvalResult{err: errors.New("JavaScript is not available for this page")})
		return
	}
	rt := w.Runtime()
	run.begin(rt)
	defer run.end()
	v, err := w.EvalPrivileged("(" + src + "\n)")
	var se *js.SyntaxError
	if err != nil && errors.As(err, &se) && el == nil {
		// statements: the completion value of a block (lexical
		// declarations stay local to it)
		if v2, err2 := w.EvalPrivileged("{\n" + src + "\n}"); err2 == nil || !errors.As(err2, &se) {
			v, err = v2, err2
		}
	}
	if err != nil {
		send(agentEvalResult{err: agentJSError(rt, err)})
		return
	}
	switch {
	case el != nil:
		if !v.IsCallable() {
			send(agentEvalResult{err: errors.New("with an element the script must be a function, like (el) => el.textContent")})
			return
		}
		v, err = w.CallPrivileged(v, js.Undefined, w.Wrap(el))
	case v.IsCallable() && agentFuncSrc.MatchString(src):
		v, err = w.CallPrivileged(v, js.Undefined)
	}
	if err != nil {
		send(agentEvalResult{err: agentJSError(rt, err)})
		return
	}
	ser := &agentSer{rt: rt, w: w, max: maxBytes}
	if o := v.Object(); o != nil && o.Brand() == js.BrandPromise {
		state, val := rt.PromiseState(o)
		then, terr := o.Get(rt, "then")
		if terr == nil && then.IsCallable() {
			// also marks a rejected promise handled
			onFul := rt.NewFunction("", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
				send(agentEvalResult{s: (&agentSer{rt: rt, w: w, max: maxBytes}).top(agentArg(args))})
				return js.Undefined, nil
			})
			onRej := rt.NewFunction("", 1, func(rt *js.Runtime, this js.Value, args []js.Value) (js.Value, error) {
				send(agentEvalResult{err: agentRejection(rt, agentArg(args))})
				return js.Undefined, nil
			})
			if state == "pending" {
				if _, err := rt.Call(then, v, onFul.Value(), onRej.Value()); err != nil {
					send(agentEvalResult{err: agentJSError(rt, err)})
				}
				return
			}
			_, _ = rt.Call(then, v, js.Undefined, onRej.Value())
		}
		switch state {
		case "fulfilled":
			send(agentEvalResult{s: ser.top(val)})
		case "rejected":
			send(agentEvalResult{err: agentRejection(rt, val)})
		default:
			send(agentEvalResult{err: errors.New("the promise cannot be awaited (its then method is not callable)")})
		}
		return
	}
	send(agentEvalResult{s: ser.top(v)})
}

func agentArg(args []js.Value) js.Value {
	if len(args) == 0 {
		return js.Undefined
	}
	return args[0]
}

// agentMaxErrBytes bounds error texts (message and stack).
const agentMaxErrBytes = 16 << 10

// agentJSError formats a script error: "Name: message" and the stack.
func agentJSError(rt *js.Runtime, err error) error {
	if js.IsInterrupted(err) {
		var ie *js.InterruptedError
		if errors.As(err, &ie) {
			return fmt.Errorf("script terminated: %v", ie.Reason)
		}
		return errors.New("script terminated")
	}
	var se *js.SyntaxError
	if errors.As(err, &se) {
		msg := "SyntaxError: " + se.Msg
		if se.Line > 0 {
			msg += fmt.Sprintf(" (line %d, column %d)", se.Line, se.Col)
		}
		return errors.New(agentCutBytes(msg, agentMaxErrBytes))
	}
	var ex *js.Exception
	if errors.As(err, &ex) {
		s := ex.Stack
		if s == "" {
			s = ex.Error()
		}
		if !strings.Contains(s, ":") && !ex.Value.IsUndefined() {
			s = "Uncaught " + agentPrimitiveString(rt, ex.Value)
		}
		return errors.New(agentCutBytes(s, agentMaxErrBytes))
	}
	return errors.New(agentCutBytes(err.Error(), agentMaxErrBytes))
}

// agentRejection formats a promise rejection reason.
func agentRejection(rt *js.Runtime, v js.Value) error {
	if o := v.Object(); o != nil && o.Brand() == js.BrandError {
		msg := agentPrimitiveString(rt, v)
		if st, err := o.Get(rt, "stack"); err == nil && st.IsString() {
			s := st.StringValue()
			if !strings.HasPrefix(s, msg) {
				s = msg + "\n" + s
			}
			return errors.New(agentCutBytes(s, agentMaxErrBytes))
		}
		return errors.New(agentCutBytes(msg, agentMaxErrBytes))
	}
	return errors.New(agentCutBytes("Uncaught (in promise) "+(&agentSer{rt: rt, max: 4096}).top(v), agentMaxErrBytes))
}

// agentPrimitiveString is String(v), never failing (script may run:
// toString of objects).
func agentPrimitiveString(rt *js.Runtime, v js.Value) string {
	if v.IsSymbol() {
		return "Symbol()"
	}
	s, err := rt.ToString(v)
	if err != nil {
		if o := v.Object(); o != nil && o.IsFunction() {
			return "function"
		}
		return "[object]"
	}
	return s
}

// agentSer serializes a JS value to JSON-like text, bounded in output
// size, depth and visited properties, without failing: cycles become
// "[Circular]", functions "[function]", DOM nodes and other host or
// built-in objects their String(v) ("[object HTMLDivElement]"),
// throwing getters "[error: ...]".
type agentSer struct {
	rt     *js.Runtime
	w      *webWindow // nil: no DOM node detection
	b      strings.Builder
	max    int
	visits int
	path   []*js.Object
	full   bool
}

const (
	agentSerMaxDepth  = 64
	agentSerMaxVisits = 200000
)

// top serializes a result: primitives as JSON (undefined as
// "undefined", NaN and Infinity as themselves), non-JSON values as a
// short description.
func (s *agentSer) top(v js.Value) string {
	switch {
	case v.IsUndefined():
		return "undefined"
	case v.IsNumber():
		f := v.Float()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return agentPrimitiveString(s.rt, v)
		}
	case v.IsBigInt():
		return agentPrimitiveString(s.rt, v) + "n"
	case v.IsSymbol():
		return "Symbol()"
	}
	if o := v.Object(); o != nil {
		if d, ok := s.describe(o, v); ok {
			return agentCutBytes(d, s.max)
		}
	}
	s.value(v, 0)
	out := s.b.String()
	if s.full || len(out) > s.max {
		return agentCutBytes(out, max(s.max-len(" (truncated)"), 16)) + " (truncated)"
	}
	return out
}

// describe returns the description of objects that are not serialized
// as JSON objects (ok false for plain objects, arrays, proxies).
func (s *agentSer) describe(o *js.Object, v js.Value) (string, bool) {
	switch o.Brand() {
	case js.BrandOrdinary, js.BrandArray, js.BrandProxy:
		return "", false
	case js.BrandFunction:
		return "[function]", true
	case js.BrandError:
		msg := agentPrimitiveString(s.rt, v)
		return msg, true
	case js.BrandDate:
		if fn, err := o.Get(s.rt, "toISOString"); err == nil && fn.IsCallable() {
			if r, err := s.rt.Call(fn, v); err == nil && r.IsString() {
				return r.StringValue(), true
			}
		}
		return "Invalid Date", true
	case js.BrandBoolean, js.BrandNumber, js.BrandString, js.BrandBigInt, js.BrandSymbol, js.BrandRegExp:
		return agentCutBytes(agentPrimitiveString(s.rt, v), 4096), true
	case js.BrandPromise:
		return "[object Promise]", true
	}
	// host objects (DOM nodes, window, ...), Map, Set, typed arrays and
	// other built-ins: Object.prototype.toString's tag
	str := agentPrimitiveString(s.rt, v)
	if !strings.HasPrefix(str, "[object ") || len(str) > 200 {
		str = "[object " + agentBrandName(o.Brand()) + "]"
	}
	return str, true
}

func agentBrandName(b js.Brand) string {
	switch b {
	case js.BrandMap:
		return "Map"
	case js.BrandSet:
		return "Set"
	case js.BrandWeakMap:
		return "WeakMap"
	case js.BrandWeakSet:
		return "WeakSet"
	case js.BrandArrayBuffer:
		return "ArrayBuffer"
	case js.BrandTypedArray:
		return "TypedArray"
	case js.BrandDataView:
		return "DataView"
	}
	return "Object"
}

func (s *agentSer) write(str string) {
	if s.full {
		return
	}
	if s.b.Len()+len(str) > s.max {
		s.full = true
		room := s.max - s.b.Len()
		if room > 0 {
			s.b.WriteString(agentCutBytes(str, room))
		}
		return
	}
	s.b.WriteString(str)
}

// value writes v as JSON.
func (s *agentSer) value(v js.Value, depth int) {
	if s.full {
		return
	}
	s.visits++
	if s.visits > agentSerMaxVisits {
		s.full = true
		return
	}
	switch {
	case v.IsUndefined(), v.IsNull():
		s.write("null")
		return
	case v.IsBool():
		s.write(strconv.FormatBool(v.BoolValue()))
		return
	case v.IsNumber():
		f := v.Float()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			s.write("null")
			return
		}
		s.write(agentPrimitiveString(s.rt, v))
		return
	case v.IsString():
		s.write(agentJSONQuote(v.StringValue()))
		return
	case v.IsBigInt():
		s.write(agentJSONQuote(agentPrimitiveString(s.rt, v) + "n"))
		return
	case v.IsSymbol():
		s.write(`"Symbol()"`)
		return
	}
	o := v.Object()
	if o == nil {
		s.write("null")
		return
	}
	if d, ok := s.describe(o, v); ok {
		s.write(agentJSONQuote(d))
		return
	}
	for _, x := range s.path {
		if x == o {
			s.write(`"[Circular]"`)
			return
		}
	}
	if depth >= agentSerMaxDepth {
		s.write(`"[Object]"`)
		return
	}
	// toJSON (as JSON.stringify)
	if tj, err := o.Get(s.rt, "toJSON"); err == nil && tj.IsCallable() {
		r, err := s.rt.Call(tj, v)
		if err != nil {
			s.write(agentJSONQuote("[error: " + agentCutBytes(agentErrText(err), 200) + "]"))
			return
		}
		if ro := r.Object(); ro == nil || ro != o {
			s.value(r, depth+1)
			return
		}
	}
	s.path = append(s.path, o)
	defer func() { s.path = s.path[:len(s.path)-1] }()
	if o.IsArray() {
		s.write("[")
		n := o.Len()
		for i := 0; i < n && !s.full; i++ {
			if i > 0 {
				s.write(",")
			}
			x, err := o.Index(s.rt, i)
			if err != nil {
				s.write(agentJSONQuote("[error: " + agentCutBytes(agentErrText(err), 200) + "]"))
				continue
			}
			s.value(x, depth+1)
		}
		s.write("]")
		return
	}
	keys, err := o.Keys(s.rt)
	if err != nil {
		s.write(agentJSONQuote("[error: " + agentCutBytes(agentErrText(err), 200) + "]"))
		return
	}
	s.write("{")
	first := true
	for _, k := range keys {
		if s.full {
			break
		}
		x, err := o.Get(s.rt, k)
		if err == nil && (x.IsUndefined() || x.IsSymbol()) {
			continue // as JSON.stringify
		}
		if !first {
			s.write(",")
		}
		first = false
		s.write(agentJSONQuote(k))
		s.write(":")
		if err != nil {
			s.write(agentJSONQuote("[error: " + agentCutBytes(agentErrText(err), 200) + "]"))
			continue
		}
		s.value(x, depth+1)
	}
	s.write("}")
}

func agentErrText(err error) string {
	var ex *js.Exception
	if errors.As(err, &ex) {
		return ex.Error()
	}
	return err.Error()
}

// agentJSONQuote quotes s as a JSON string (no HTML escaping; lone
// surrogates and invalid UTF-8 become U+FFFD).
func agentJSONQuote(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"':
			b.WriteString(`\"`)
		case r == '\\':
			b.WriteString(`\\`)
		case r == '\n':
			b.WriteString(`\n`)
		case r == '\r':
			b.WriteString(`\r`)
		case r == '\t':
			b.WriteString(`\t`)
		case r < 0x20 || r == 0x2028 || r == 0x2029:
			fmt.Fprintf(&b, `\u%04x`, r)
		case r == utf8.RuneError:
			b.WriteRune('\uFFFD')
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}
