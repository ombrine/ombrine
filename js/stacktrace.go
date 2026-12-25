package js

import (
	"strconv"
	"strings"
)

// Call-stack capture and the "stack" property of errors.
//
// The layout and the text follow V8, which scripts rely on (and which
// they can tell apart from other engines): every error object has an own
// accessor property "stack" (one shared getter/setter pair with empty
// names); the frames are recorded when the error is created, at most
// Error.stackTraceLimit of them, and the text is built when the property
// is first read, in the format of V8's CallSite serialization:
//
//	    at fn (file:line:col)                plain call
//	    at file:line:col                     anonymous function, top level
//	    at Type.fn [as alias] (file:l:c)     method call: receiver type name
//	    at new Fn (file:l:c)                 construct call
//	    at Array.map (<anonymous>)           builtin
//	    at fn (eval at g (file:l:c), <anonymous>:1:5)
//
// Recording is cheap (the frames' functions, receivers and pcs); names,
// positions and strings are only computed for stacks that are read.

// nativeRec is a builtin function being run (see Runtime.natives).
type nativeRec struct {
	fn        *Object
	this      Value
	depth     int32 // len(vm.frames) when it was called
	construct bool
}

// posFuncStart is the position key of a function's start.
const posFuncStart = -1

// posParamStart is the position key of the start of a function's
// parameters (V8's function position: where its prologue reports).
const posParamStart = -2

// stackFrame flags
const (
	sfConstruct uint8 = 1 << iota
	sfAsync
)

// stackFrame is one recorded call frame.
type stackFrame struct {
	fn    *Object   // the function; nil for script and eval code
	code  *FuncCode // nil for a builtin
	this  Value
	pos   int32 // key of the source position (FuncCode.positionKey)
	flags uint8
}

// stackTrace is a call stack recorded cheaply when an error is created.
// String formats it ("    at fn (file:line:col)" lines) on first use and
// caches the result, so errors whose stack is never read cost no source
// position lookups or string formatting.
type stackTrace struct {
	frames []stackFrame
	s      string
	done   bool
}

// maxStackFrames bounds the frames recorded per stack trace, whatever
// Error.stackTraceLimit says.
const maxStackFrames = 1024

// defaultStackLimit is the initial Error.stackTraceLimit.
const defaultStackLimit = 10

// stackTraceLimit returns the number of frames to record: the value of
// the own data property Error.stackTraceLimit when it is a number (as V8,
// which reads it without running getters), ok=false otherwise (no stack
// is recorded then: "stack" reads as undefined).
func (rt *Runtime) stackTraceLimit() (int, bool) {
	ec := rt.errorCtors[GenericError]
	if ec == nil {
		return defaultStackLimit, true
	}
	v, ok := ec.getOwnDataNoSide(wkey("stackTraceLimit"))
	if !ok || v.kind != KindNumber {
		return 0, false
	}
	f := v.num
	switch {
	case f != f || f <= 0:
		return 0, true
	case f >= maxStackFrames:
		return maxStackFrames, true
	}
	return int(f), true
}

// snapshotStack records the current call stack, innermost first: at most
// limit frames, leaving out the innermost skip visible frames (and, when
// until is set, every frame down to and including the innermost call of
// that function: none are left when it is not on the stack).
func (rt *Runtime) snapshotStack(skip int, until *Object, limit int) *stackTrace {
	if limit <= 0 {
		return &stackTrace{done: true}
	}
	if limit > maxStackFrames {
		limit = maxStackFrames
	}
	frames := rt.vm.frames
	nat := rt.natives
	ni := len(nat) - 1
	for ni >= 0 && int(nat[ni].depth) > len(frames) {
		ni-- // stale (a panic unwound past its call)
	}
	n := len(frames) + ni + 1
	if n > limit+skip && until == nil {
		n = limit + skip
	}
	if n > limit && n > 16 {
		n = limit
	}
	t := &stackTrace{frames: make([]stackFrame, 0, n)}
	var oldest *frame // the outermost script frame recorded
	for i := len(frames) - 1; i >= -1; i-- {
		// builtins called by frame i+1's caller, i.e. running above frame i
		for ni >= 0 && int(nat[ni].depth) > i {
			r := &nat[ni]
			ni--
			if until != nil {
				if r.fn == until {
					until = nil
				}
				continue
			}
			if fd := r.fn.fn; fd == nil || fd.noFrame {
				continue
			}
			if skip > 0 {
				skip--
				continue
			}
			var fl uint8
			if r.construct {
				fl = sfConstruct
			}
			fr := stackFrame{fn: r.fn, this: r.this, flags: fl}
			if fd := r.fn.fn; fd.kind == fkClosure {
				// a constructor whose frame is not set up yet
				fr.code, fr.pos = fd.code, posFuncStart
			}
			t.frames = append(t.frames, fr)
			if len(t.frames) >= limit {
				return t
			}
		}
		if i < 0 {
			break
		}
		f := frames[i]
		if f.code == nil {
			continue
		}
		if until != nil {
			if f.fn == until {
				until = nil
			}
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		var key int
		if i+1 < len(frames) && !frames[i+1].entry {
			key = f.pc - 1 // f.pc is the return address of a call instruction
		} else {
			key = f.code.positionKey(f.pc)
		}
		var fl uint8
		if f.construct {
			fl = sfConstruct
		}
		t.frames = append(t.frames, stackFrame{fn: f.fn, code: f.code, this: f.this, pos: int32(key), flags: fl})
		if len(t.frames) >= limit {
			return t
		}
		oldest = f
	}
	if oldest != nil {
		for _, f := range frames {
			if f.code != nil {
				if f == oldest { // no script frame below it
					rt.appendAsyncFrames(t, oldest, limit)
				}
				break
			}
		}
	}
	if len(t.frames) == 0 {
		t.frames, t.done = nil, true
	}
	return t
}

// appendAsyncFrames adds V8's "async" frames: when the outermost frame
// is an async function resumed after an await (nothing synchronous below
// it), the async functions awaiting its promise, and those awaiting
// theirs, each at its suspended await.
func (rt *Runtime) appendAsyncFrames(t *stackTrace, f *frame, limit int) {
	g := f.gen
	if g == nil || !g.async || g.isAG || !f.entry {
		return
	}
	for len(t.frames) < limit && g.cap != nil {
		p := promiseOf(g.cap.p)
		if p == nil || p.state != promisePending {
			return
		}
		var next *generator
		for _, r := range p.reactions {
			if w, ok := r.ref.(*generator); ok && w.async && !w.isAG && w.frame != nil && w.frame.code != nil {
				next = w
				break
			}
		}
		if next == nil {
			return
		}
		wf := next.frame
		key := wf.code.positionKey(wf.pc - 1)
		t.frames = append(t.frames, stackFrame{fn: wf.fn, code: wf.code, this: wf.this, pos: int32(key), flags: sfAsync})
		g = next
	}
}

// stackOverflowIn is the RangeError of a call of the script function fn
// that would exceed the call depth. V8 detects the overflow in the
// callee's prologue, so its trace starts with a frame of fn at the start
// of the function; ours, raised at the call site, gets that frame too.
func (rt *Runtime) stackOverflowIn(fn *Object, this Value, construct bool) error {
	err := rt.rangeError("Maximum call stack size exceeded")
	exc, ok := err.(*Exception)
	if !ok || exc.Value.kind != KindObject || fn.fn == nil || fn.fn.code == nil {
		return err
	}
	d := errorDataOf(exc.Value.obj())
	if d == nil || d.trace == nil || d.trace.done {
		return err
	}
	limit, _ := rt.stackTraceLimit()
	if limit > maxStackFrames {
		limit = maxStackFrames
	}
	fr := stackFrame{fn: fn, code: fn.fn.code, this: this, pos: posParamStart}
	if construct {
		fr.flags = sfConstruct
	}
	tr := d.trace
	tr.frames = append(tr.frames, stackFrame{})
	copy(tr.frames[1:], tr.frames)
	tr.frames[0] = fr
	if len(tr.frames) > limit {
		tr.frames = tr.frames[:limit]
	}
	return err
}

// snapshotThrowSite records the stack for a thrown value that has no
// stack of its own (reported with the uncaught exception).
func (rt *Runtime) snapshotThrowSite() *stackTrace {
	limit, ok := rt.stackTraceLimit()
	if !ok || limit < defaultStackLimit {
		limit = defaultStackLimit
	}
	return rt.snapshotStack(0, nil, limit)
}

// String formats the trace; a nil trace formats as "".
func (t *stackTrace) String() string {
	if t == nil {
		return ""
	}
	if t.done {
		return t.s
	}
	return t.format(nil)
}

// maxStackText bounds the formatted byte length of a stack trace and
// maxStackName bounds individual names in eval origins so huge function
// names or sourceURLs multiplied by up to maxStackFrames cannot cause OOM.
const (
	maxStackText       = 256 << 10
	maxStackName       = 256
	maxEvalOriginDepth = 32
	maxEvalOriginLen   = 1024
)

// truncWTF8Bytes truncates canonical WTF-8 b to at most limit bytes on a
// code point boundary so wtf8.Len16 and wtf8.DecodeRune stay in sync.
func truncWTF8Bytes(b []byte, limit int) []byte {
	if len(b) <= limit {
		return b
	}
	n := limit
	for n > 0 && b[n]&0xC0 == 0x80 {
		n--
	}
	return b[:n]
}

// truncWTF8 truncates canonical WTF-8 s to at most limit bytes on a
// code point boundary.
func truncWTF8(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	n := limit
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// format builds the text and caches it (rt may be nil: receiver type and
// method names then use what needs no runtime).
func (t *stackTrace) format(rt *Runtime) string {
	if t == nil {
		return ""
	}
	if t.done {
		return t.s
	}
	b := make([]byte, 0, min(64*len(t.frames), maxStackText))
	for i := range t.frames {
		if len(b) >= maxStackText {
			break
		}
		if i > 0 {
			b = append(b, '\n')
		}
		b = append(b, "    at "...)
		b = t.frames[i].appendTo(b, rt)
		if len(b) > maxStackText {
			b = truncWTF8Bytes(b, maxStackText)
			break
		}
	}
	t.s, t.done, t.frames = string(b), true, nil
	if rt != nil && len(t.s) > 0 {
		rt.alloc(len(t.s))
	}
	return t.s
}

// isEvalCode reports whether the frame runs code compiled by eval or the
// Function constructor.
func (fr *stackFrame) isEvalCode() bool {
	return fr.code != nil && fr.code.unit != nil && fr.code.unit.eval != nil
}

// isToplevel is V8's CallSite.isToplevel: the receiver is the global
// object, undefined or null.
func (fr *stackFrame) isToplevel(rt *Runtime) bool {
	if fr.code != nil && fr.code.isTopLevel {
		return true // script and eval code
	}
	switch fr.this.kind {
	case KindUndefined, KindNull, kindEmpty:
		return true
	case KindObject:
		o := fr.this.obj()
		if rt != nil {
			return o == rt.global
		}
	}
	return false
}

// funcName is V8's CallSite.getFunctionName: the function's "name" when
// it is a string data property, else the name its code was compiled with
// (its own or the one inferred from the assignment it appeared in), and
// "eval" for anonymous eval code. "" means none.
func (fr *stackFrame) funcName() string {
	name, inferred := "", ""
	if c := fr.code; c != nil {
		name, inferred = c.name, c.inferredName()
	}
	debug := name
	if debug == "" {
		debug = inferred
	}
	if fn := fr.fn; fn != nil && fn.isCallable() && (fr.code == nil || !fr.code.isTopLevel) {
		if v, ok := lookupDataNoSide(fn, wkey("name")); ok && v.kind == KindString {
			s := v.str().GoString()
			switch {
			case fr.code == nil:
				debug = s
			case s == name:
				// untouched: the compiled name applies
			case name == "" && s == "anonymous" && fr.isEvalCode():
				// what the Function constructor names its functions
			default:
				debug = s
			}
		}
	}
	if debug == "" && fr.isEvalCode() {
		return "eval"
	}
	return debug
}

// appendTo appends the frame as V8 serializes a CallSite.
func (fr *stackFrame) appendTo(b []byte, rt *Runtime) []byte {
	if fr.flags&sfAsync != 0 {
		b = append(b, "async "...)
	}
	fname := fr.funcName()
	switch {
	case fr.flags&sfConstruct != 0:
		b = append(b, "new "...)
		if fname != "" {
			b = append(b, fname...)
		} else {
			b = append(b, "<anonymous>"...)
		}
	case !fr.isToplevel(rt):
		b = fr.appendMethodCall(b, rt, fname)
	case fname != "":
		b = append(b, fname...)
	default:
		return fr.appendLocation(b, rt)
	}
	b = append(b, " ("...)
	b = fr.appendLocation(b, rt)
	return append(b, ')')
}

// appendMethodCall is V8's AppendMethodCall: "Type.fn [as method]".
func (fr *stackFrame) appendMethodCall(b []byte, rt *Runtime, fname string) []byte {
	typeName := receiverTypeName(rt, fr.this)
	method := fr.methodName(rt)
	if fname != "" {
		if typeName != "" && fname != typeName && isIdentName(fname) {
			b = append(b, typeName...)
			b = append(b, '.')
		}
		b = append(b, fname...)
		if method != "" && !endsWithMethodName(fname, method) {
			b = append(b, " [as "...)
			b = append(b, method...)
			b = append(b, ']')
		}
		return b
	}
	if typeName != "" {
		b = append(b, typeName...)
		b = append(b, '.')
	}
	if method != "" {
		return append(b, method...)
	}
	return append(b, "<anonymous>"...)
}

// endsWithMethodName reports whether fname is method or ends with it
// after a '.' or a space ("o.f", "get x").
func endsWithMethodName(fname, method string) bool {
	if fname == method {
		return true
	}
	if !strings.HasSuffix(fname, method) || len(fname) == len(method) {
		return false
	}
	c := fname[len(fname)-len(method)-1]
	return c == '.' || c == ' '
}

// appendLocation is V8's AppendFileLocation.
func (fr *stackFrame) appendLocation(b []byte, rt *Runtime) []byte {
	code := fr.code
	if code == nil {
		return append(b, "<anonymous>"...)
	}
	name := code.scriptName()
	if eo := code.evalOrigin(); eo != nil {
		if su := code.sourceURL(); su != "" {
			name = su
		} else {
			b = eo.appendTo(b, rt)
			b = append(b, ", "...)
			name = ""
		}
	}
	if name == "" {
		name = "<anonymous>"
	}
	b = append(b, name...)
	return appendLineCol(b, code, int(fr.pos))
}

func appendLineCol(b []byte, code *FuncCode, key int) []byte {
	if line, col := code.positionAt(key); line > 0 {
		b = append(b, ':')
		b = strconv.AppendInt(b, int64(line), 10)
		b = append(b, ':')
		b = strconv.AppendInt(b, int64(col), 10)
	}
	return b
}

// sourceURL returns the name a "//# sourceURL=" comment gives the script
// of fc ("" if none).
func (fc *FuncCode) sourceURL() string {
	u := fc.unit
	if u == nil || fc.source == nil {
		return ""
	}
	if !u.sourceURLDone {
		u.sourceURL, u.sourceURLDone = findSourceURL(fc.source.Text), true
	}
	return u.sourceURL
}

// scriptName is the script name shown in stack frames: its sourceURL
// comment, else the name it was compiled with.
func (fc *FuncCode) scriptName() string {
	if fc.source == nil {
		return ""
	}
	if su := fc.sourceURL(); su != "" {
		return su
	}
	return fc.source.Name
}

// findSourceURL returns the value of the last "//# sourceURL=" (or
// "//@ sourceURL=") comment of src.
func findSourceURL(src string) string {
	const magic = "sourceURL="
	for end := len(src); end > 0; {
		i := strings.LastIndex(src[:end], magic)
		if i < 0 {
			return ""
		}
		end = i
		if i < 4 || src[i-4:i-1] != "//#" && src[i-4:i-1] != "//@" || src[i-1] != ' ' && src[i-1] != '\t' {
			continue
		}
		v := src[i+len(magic):]
		if j := strings.IndexAny(v, "\n\r"); j >= 0 {
			v = v[:j]
		}
		v = strings.TrimRight(v, " \t")
		if v == "" || strings.ContainsAny(v, " \t\"'") {
			return ""
		}
		return v
	}
	return ""
}

// evalOrigin describes where eval / Function code was created.
type evalOrigin struct {
	fnName    string    // name of the calling function ("" = anonymous)
	code      *FuncCode // calling code (nil: called from outside script)
	pos       int32     // its position key
	sourceURL string    // //# sourceURL= of the eval code
	s         string    // formatted (cached)
}

// appendTo appends "eval at fn (file:line:col)", V8's FormatEvalOrigin,
// iteratively with bounded depth and length to prevent recursion/O(N^2) blowup.
func (eo *evalOrigin) appendTo(b []byte, rt *Runtime) []byte {
	if eo.s == "" {
		var sb []byte
		closes := 0
		cur := eo
		for depth := 0; cur != nil && depth < maxEvalOriginDepth && len(sb) < maxEvalOriginLen; depth++ {
			sb = append(sb, "eval at "...)
			if cur.fnName != "" {
				sb = append(sb, truncWTF8(cur.fnName, maxStackName)...)
			} else {
				sb = append(sb, "<anonymous>"...)
			}
			c := cur.code
			if c == nil {
				break
			}
			sb = append(sb, " ("...)
			closes++
			if outer := c.evalOrigin(); outer != nil && c.sourceURL() == "" {
				if depth+1 >= maxEvalOriginDepth || len(sb) >= maxEvalOriginLen {
					sb = append(sb, "..."...)
					break
				}
				cur = outer
				continue
			}
			sb = append(sb, truncWTF8(c.scriptName(), maxStackName)...)
			sb = appendLineCol(sb, c, int(cur.pos))
			break
		}
		for i := 0; i < closes; i++ {
			sb = append(sb, ')')
		}
		eo.s = string(sb)
	}
	return append(b, eo.s...)
}

// newEvalOrigin records the script frame calling eval (or, with ctor
// set, the Function constructor) now.
func (rt *Runtime) newEvalOrigin(ctor bool) *evalOrigin {
	eo := &evalOrigin{}
	frames := rt.vm.frames
	for i := len(frames) - 1; i >= 0; i-- {
		f := frames[i]
		if f.code == nil {
			continue
		}
		eo.code = f.code
		if i+1 < len(frames) && !frames[i+1].entry {
			eo.pos = int32(f.pc - 1)
		} else {
			eo.pos = int32(f.code.positionKey(f.pc))
		}
		if !ctor && !f.code.isTopLevel {
			eo.fnName = f.code.name
		}
		break
	}
	return eo
}

// evalOrigin returns the origin of eval / Function code, nil for code of
// scripts and modules.
func (fc *FuncCode) evalOrigin() *evalOrigin {
	if fc == nil || fc.unit == nil {
		return nil
	}
	return fc.unit.eval
}

// receiverTypeName is V8's CallSite.getTypeName for a receiver that is
// not the global object: "Proxy", the name of a function, or the
// constructor name of an object (JSReceiver::GetConstructorName). It runs
// no script.
func receiverTypeName(rt *Runtime, this Value) string {
	switch this.kind {
	case KindBool:
		return "Boolean"
	case KindNumber:
		return "Number"
	case KindString:
		return "String"
	case KindSymbol:
		return "Symbol"
	case KindBigInt:
		return "BigInt"
	case KindObject:
	default:
		return ""
	}
	o := this.obj()
	if _, ok := o.ex.(*proxyHandler); ok {
		return "Proxy"
	}
	if o.isCallable() {
		if n := functionDebugName(o); n != "" {
			return n
		}
	}
	return constructorName(o)
}

// functionDebugName is V8's JSFunction::GetDebugName: the "name" data
// property when it is a string, else the compiled name.
func functionDebugName(fn *Object) string {
	fr := stackFrame{fn: fn}
	if fn.fn != nil {
		fr.code = fn.fn.code
	}
	n := fr.funcName()
	if n == "eval" && fr.code != nil && fr.code.name == "" {
		return ""
	}
	return n
}

// constructorName is V8's JSReceiver::GetConstructorName: the name of the
// function that constructed o as far as it can be told (a generator
// object's function; the "constructor" found on the prototype chain), a
// Symbol.toStringTag string, or the class name.
func constructorName(o *Object) string {
	if g, ok := o.internal.(*generator); ok && g != nil && g.frame != nil && g.frame.fn != nil && (o.class == classGenerator || o.class == classAsyncGenerator) {
		if n := functionDebugName(g.frame.fn); n != "" {
			return n
		}
	}
	tagKey, ctorKey := SymKey(SymToStringTag), wkey("constructor")
	for cur, depth := o, 0; cur != nil && depth < 1000; cur, depth = cur.proto, depth+1 {
		if cur.ex != nil {
			if _, ok := cur.ex.(*proxyHandler); ok {
				break
			}
		}
		if v, ok := cur.getOwnDataNoSide(tagKey); ok && v.kind == KindString {
			return v.str().GoString()
		}
		if cur == o {
			continue
		}
		if v, ok := cur.getOwnDataNoSide(ctorKey); ok && v.kind == KindObject && v.obj().isCallable() {
			if n := functionDebugName(v.obj()); n != "" && n != "Object" {
				return n
			}
		}
	}
	return classDisplayName(o)
}

// classDisplayName is V8's JSReceiver::class_name.
func classDisplayName(o *Object) string {
	switch o.class {
	case classArray:
		return "Array"
	case classFunction:
		return "Function"
	case classError:
		return "Error"
	case classBoolean:
		return "Boolean"
	case classNumber:
		return "Number"
	case classString:
		return "String"
	case classSymbol:
		return "Symbol"
	case classBigInt:
		return "BigInt"
	case classDate:
		return "Date"
	case classRegExp:
		return "RegExp"
	case classMap:
		return "Map"
	case classSet:
		return "Set"
	case classWeakMap:
		return "WeakMap"
	case classWeakSet:
		return "WeakSet"
	case classWeakRef:
		return "WeakRef"
	case classFinalizationRegistry:
		return "FinalizationRegistry"
	case classPromise:
		return "Promise"
	case classArguments:
		return "Arguments"
	case classArrayBuffer:
		return "ArrayBuffer"
	case classDataView:
		return "DataView"
	case classGenerator:
		return "Generator"
	case classAsyncGenerator:
		return "AsyncGenerator"
	}
	if o.isCallable() {
		return "Function"
	}
	return "Object"
}

// methodScanBudget bounds the properties methodName looks at.
const methodScanBudget = 20000

// methodName is V8's CallSite.getMethodName: the key under which the
// receiver (or an object on its prototype chain) holds the function, "" if
// none or ambiguous. It runs no script.
func (fr *stackFrame) methodName(rt *Runtime) string {
	fn := fr.fn
	if fn == nil {
		return ""
	}
	var recv *Object
	switch fr.this.kind {
	case KindObject:
		recv = fr.this.obj()
	case KindUndefined, KindNull, kindEmpty:
		return ""
	default:
		if rt == nil {
			return ""
		}
		recv = rt.primitiveProto(fr.this)
	}
	if recv == nil {
		return ""
	}
	name := ""
	if c := fr.code; c != nil {
		name = c.name
		if name == "" {
			if inf := c.inferredName(); inf != "" {
				name = inf[strings.LastIndexByte(inf, '.')+1:]
			}
		}
	} else if v, ok := fn.getOwnDataNoSide(wkey("name")); ok && v.kind == KindString {
		name = v.str().GoString()
	}
	if strings.HasPrefix(name, "get ") || strings.HasPrefix(name, "set ") {
		name = name[4:]
	}
	holds := func(o *Object, s int) bool {
		f := o.shape.props[s].flags
		if f&pDeleted != 0 || s >= len(o.slots) {
			return false
		}
		if f&pAccessor != 0 {
			if f&pLazy != 0 {
				return false
			}
			a, ok := o.slots[s].ref.(*accessor)
			return ok && (a.get == fn || a.set == fn)
		}
		v := o.slots[s]
		return v.kind == KindObject && v.ref == any(fn)
	}
	if name != "" {
		k := wkey(name)
		for cur, depth := recv, 0; cur != nil && depth < 1000; cur, depth = cur.proto, depth+1 {
			if cur.ex != nil {
				if _, ok := cur.ex.(*proxyHandler); ok {
					break
				}
			}
			if s := cur.shape.lookup(k); s >= 0 {
				if holds(cur, s) {
					return name
				}
				break
			}
		}
	}
	found, budget := "", methodScanBudget
	for cur, depth := recv, 0; cur != nil && depth < 1000; cur, depth = cur.proto, depth+1 {
		if cur.ex != nil {
			break // proxies, host objects with their own property model
		}
		props := cur.shape.props
		for s := range props {
			if budget--; budget < 0 {
				return ""
			}
			p := &props[s]
			if p.key.sym != nil || p.flags&pEnumerable == 0 || p.flags&pDeleted != 0 {
				continue
			}
			if !holds(cur, s) {
				continue
			}
			if _, isIdx := arrayIndex(p.key.name); isIdx {
				continue
			}
			if found != "" {
				return "" // ambiguous
			}
			found = p.key.name
		}
	}
	return found
}

// primitiveProto returns the prototype a primitive's property lookups
// start at.
func (rt *Runtime) primitiveProto(v Value) *Object {
	switch v.kind {
	case KindString:
		return rt.stringProto
	case KindNumber:
		return rt.numberProto
	case KindBool:
		return rt.booleanProto
	case KindSymbol:
		return rt.symbolProto
	case KindBigInt:
		return rt.bigintProto
	}
	return nil
}

// ---- the "stack" property ----

// errorData is the stack state of an object: the internal slot of Error
// instances, and of any object Error.captureStackTrace was applied to
// (V8 keeps the same under a private symbol).
type errorData struct {
	trace    *stackTrace // recorded frames, until formatted
	val      Value       // the formatted (or assigned) value
	msg      *jsString   // the message the error was created with (nil: none)
	captured bool        // frames were recorded (else "stack" reads undefined)
	done     bool        // val is final
	busy     bool        // formatting: re-entrant reads see undefined
}

// capturedStackKey is the private slot where Error.captureStackTrace
// keeps the errorData of a non-error object; script cannot name it.
var capturedStackKey = &privateName{desc: "[[ErrorStack]]"}

// errorDataOf returns o's own stack state, nil if it has none.
func errorDataOf(o *Object) *errorData {
	if d, ok := o.internal.(*errorData); ok {
		return d
	}
	if o.x != nil && len(o.x.priv) != 0 {
		if i := o.findPriv(capturedStackKey); i >= 0 {
			d, _ := o.x.priv[i].value.ref.(*errorData)
			return d
		}
	}
	return nil
}

// setErrorData attaches d to o.
func setErrorData(o *Object, d *errorData) {
	if o.class == classError {
		if _, ok := o.internal.(*errorData); ok || o.internal == nil {
			o.internal = d
			return
		}
	}
	if i := o.findPriv(capturedStackKey); i >= 0 {
		o.x.priv[i].value = Value{kind: kindInternal, ref: d}
		return
	}
	o.ext().priv = append(o.ext().priv, privEntry{name: capturedStackKey, value: Value{kind: kindInternal, ref: d}})
}

// stackAccessors returns the getter and setter every "stack" property
// shares.
func (rt *Runtime) stackAccessors() (get, set *Object) {
	if rt.stackGet == nil {
		rt.stackGet = rt.newNativeFunc("", 0, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if this.kind != KindObject {
				return Undefined, nil
			}
			return rt.errorStackValue(this.obj())
		})
		rt.stackSet = rt.newNativeFunc("", 1, func(rt *Runtime, this Value, args []Value, _ *Object) (Value, error) {
			if this.kind != KindObject {
				return Undefined, nil
			}
			if d := errorDataOf(this.obj()); d != nil {
				d.val, d.done, d.captured, d.trace = arg(args, 0), true, true, nil
			}
			return Undefined, nil
		})
		rt.stackGet.fn.noFrame, rt.stackSet.fn.noFrame = true, true
	}
	return rt.stackGet, rt.stackSet
}

// defineStackAccessor gives o its own "stack" accessor (configurable, not
// enumerable). o must be extensible and have no "stack" property yet.
func (rt *Runtime) defineStackAccessor(o *Object) {
	get, set := rt.stackAccessors()
	o.setOwnAccessor(wkey("stack"), get, set, pConfigurable)
}

// attachStack records the current call stack on the new error o and
// defines its "stack" property. With until set, the frames down to and
// including that function's are left out (the constructors of the error).
func (rt *Runtime) attachStack(o *Object, msg *jsString, until *Object) {
	d := &errorData{msg: msg}
	if limit, ok := rt.stackTraceLimit(); ok {
		d.captured = true
		d.trace = rt.snapshotStack(0, until, limit)
	} else {
		d.done = true
	}
	o.internal = d
	rt.defineStackAccessor(o)
}

// errorStackValue is the "stack" getter: the value assigned to it, or the
// text built from the recorded frames (once: the first read fixes it). It
// may run script (the name and message of the header, Error.prepareStackTrace).
func (rt *Runtime) errorStackValue(o *Object) (Value, error) {
	d := errorDataOf(o)
	if d == nil || d.busy {
		return Undefined, nil
	}
	if d.done {
		return d.val, nil
	}
	if !d.captured {
		d.done = true
		return Undefined, nil
	}
	d.busy = true
	v, err := rt.formatErrorStack(o, d)
	d.busy = false
	if err != nil {
		return Undefined, err
	}
	if !d.done { // not assigned meanwhile
		d.val, d.done, d.trace = v, true, nil
	}
	return d.val, nil
}

// formatErrorStack builds the stack text of o: its header (name and
// message as Error.prototype.toString joins them, with the message the
// error was created with rather than its current one) and the frames.
func (rt *Runtime) formatErrorStack(o *Object, d *errorData) (Value, error) {
	if v, handled, err := rt.callPrepareStackTrace(o, d); handled || err != nil {
		return v, err
	}
	head, err := rt.errorHeader(o, d.msg)
	if err != nil {
		exc, ok := err.(*Exception)
		if !ok {
			return Undefined, err
		}
		head = newFlatString("<error: " + rt.describeValue(exc.Value) + ">")
	}
	if tr := d.trace.format(rt); tr != "" {
		head = concatStrings(head, newFlatString("\n"+tr))
	}
	return strVal(head), nil
}

// errorHeader is Error.prototype.toString's algorithm on o with msg (when
// not nil) taking the place of its "message".
func (rt *Runtime) errorHeader(o *Object, msg *jsString) (*jsString, error) {
	nv, err := o.getV(rt, wkey("name"))
	if err != nil {
		return nil, err
	}
	name := newFlatString("Error")
	if nv.kind != KindUndefined {
		if name, err = rt.toString(nv); err != nil {
			return nil, err
		}
	}
	if msg == nil {
		mv, err := o.getV(rt, wkey("message"))
		if err != nil {
			return nil, err
		}
		msg = emptyString
		if mv.kind != KindUndefined {
			if msg, err = rt.toString(mv); err != nil {
				return nil, err
			}
		}
	}
	if name.n == 0 {
		return msg, nil
	}
	if msg.n == 0 {
		return name, nil
	}
	return concatStrings(concatStrings(name, newFlatString(": ")), msg), nil
}

// errorToString is Error.prototype.toString's algorithm on o: "name:
// message", with name defaulting to "Error" and either part dropped when
// empty. It may run user code (getters, toString).
func (rt *Runtime) errorToString(o *Object) (*jsString, error) {
	return rt.errorHeader(o, nil)
}

// stackAccessorIntact reports whether o's own "stack" is still the
// accessor defineStackAccessor installed.
func (rt *Runtime) stackAccessorIntact(o *Object) bool {
	if rt.stackGet == nil {
		return false
	}
	s := o.shape.lookup(wkey("stack"))
	if s < 0 || o.shape.props[s].flags&pAccessor == 0 || s >= len(o.slots) {
		return false
	}
	a, ok := o.slots[s].ref.(*accessor)
	return ok && a.get == rt.stackGet
}

// errorStackString renders the stack of an error object without running
// user code ("" if it has none).
func (rt *Runtime) errorStackString(o *Object) string {
	if st, ok := o.getOwnDataNoSide(wkey("stack")); ok {
		if st.kind == KindString {
			return st.str().GoString()
		}
		return ""
	}
	d := errorDataOf(o)
	if d == nil || !rt.stackAccessorIntact(o) {
		return ""
	}
	if d.done {
		if d.val.kind == KindString {
			return d.val.str().GoString()
		}
		return ""
	}
	if !d.captured {
		return ""
	}
	head := rt.describeError(o, d.msg)
	if trace := d.trace.format(rt); trace != "" {
		return head + "\n" + trace
	}
	return head
}

// hasStackNoSide reports whether errorStackString(o) is non-empty.
func (rt *Runtime) hasStackNoSide(o *Object) bool {
	if st, ok := o.getOwnDataNoSide(wkey("stack")); ok {
		return st.kind == KindString && st.str().n != 0
	}
	d := errorDataOf(o)
	if d == nil || !rt.stackAccessorIntact(o) {
		return false
	}
	if d.done {
		return d.val.kind == KindString && d.val.str().n != 0
	}
	return d.captured
}

// describeError is the header of an error's stack built without running
// user code.
func (rt *Runtime) describeError(o *Object, msg *jsString) string {
	name := "Error"
	if nv, ok := lookupDataNoSide(o, wkey("name")); ok && nv.kind == KindString {
		name = nv.str().GoString()
	}
	m := ""
	if msg != nil {
		m = msg.GoString()
	} else if mv, ok := lookupDataNoSide(o, wkey("message")); ok && mv.kind == KindString {
		m = mv.str().GoString()
	}
	switch {
	case name == "":
		return m
	case m == "":
		return name
	}
	return name + ": " + m
}

// captureStackTrace implements Error.captureStackTrace(target, ctorOpt).
// Like V8 it records the frames only and installs an own "stack" accessor
// that formats them on first read, so libraries that call it from every
// error constructor pay no source-position lookups unless the stack is
// read. Frames above and including the topmost call of ctorOpt are left
// out (none are left when ctorOpt is not on the stack).
func (rt *Runtime) captureStackTrace(args []Value) (Value, error) {
	t := arg(args, 0)
	if t.kind != KindObject {
		return Undefined, rt.typeError("invalid_argument")
	}
	o := t.obj()
	if _, ok := o.ex.(*proxyHandler); ok {
		return Undefined, rt.typeError("invalid_argument")
	}
	var until *Object
	skip := 1 // Error.captureStackTrace itself
	if f := arg(args, 1); f.kind == KindObject && f.obj().isCallable() {
		until, skip = f.obj(), 0
	}
	return Undefined, rt.captureStackOn(o, skip, until)
}

// captureStackOn records the current stack on o and (re)defines its own
// "stack" accessor.
func (rt *Runtime) captureStackOn(o *Object, skip int, until *Object) error {
	if !rt.stackAccessorIntact(o) {
		if !o.extensible() {
			return rt.typeError("Cannot define property stack, object is not extensible")
		}
		get, set := rt.stackAccessors()
		if err := rt.definePropertyOrThrow(o, wkey("stack"), PropertyDescriptor{
			Get: get.Value(), Set: set.Value(), Configurable: true,
			HasGet: true, HasSet: true, HasEnumerable: true, HasConfigurable: true}); err != nil {
			return err
		}
	}
	d := &errorData{}
	if old := errorDataOf(o); old != nil {
		d.msg = old.msg
	}
	if limit, ok := rt.stackTraceLimit(); ok {
		d.captured = true
		d.trace = rt.snapshotStack(skip, until, limit)
	} else {
		d.done = true
	}
	setErrorData(o, d)
	return nil
}

// CaptureStackTrace gives o an own "stack" property holding the current
// call stack, as Error.captureStackTrace(o) does: host objects that are
// errors to script (DOMException) call it when they are created. The
// first line of the text is built from o's "name" and "message" when the
// property is first read.
func (rt *Runtime) CaptureStackTrace(o *Object) {
	if o == nil {
		return
	}
	if _, ok := o.ex.(*proxyHandler); ok {
		return
	}
	if err := rt.captureStackOn(o, 0, nil); err != nil {
		_ = err // not extensible or "stack" not configurable: left as is
	}
}

// SetStackMessage makes the first line of the "stack" of the error o show
// msg instead of its message: V8 fixes that line when the error is
// created, and hosts complete the message of some errors afterwards (the
// "Failed to execute 'f' on 'I': " context of Web IDL bindings).
func (rt *Runtime) SetStackMessage(o *Object, msg string) {
	if o == nil {
		return
	}
	if d := errorDataOf(o); d != nil && !d.done {
		d.msg = newFlatString(msg)
	}
}

// truncateNatives drops the records of builtins that did not return (a Go
// panic unwound past them).
func (rt *Runtime) truncateNatives(n int) {
	if n < len(rt.natives) {
		clear(rt.natives[n:])
		rt.natives = rt.natives[:n]
	}
}

// markHiddenFrames flags the builtins that leave no frame in a stack
// trace: the ones V8 implements as tail calls into their target or
// without a frame of their own.
func (rt *Runtime) markHiddenFrames() {
	hide := func(o *Object, names ...string) {
		for _, n := range names {
			if o == nil {
				return
			}
			if v, ok := o.getOwnDataNoSide(wkey(n)); ok && v.kind == KindObject && v.obj().fn != nil {
				v.obj().fn.noFrame = true
			}
		}
	}
	hide(rt.functionProto, "call", "apply")
	// RegExp.prototype[@@replace] and the like run as part of the String
	// method that dispatches to them
	if rp := rt.regexpProto; rp != nil {
		for _, sym := range []*Symbol{SymReplace, SymMatch, SymMatchAll, SymSearch, SymSplit} {
			if v, ok := rp.getOwnDataNoSide(SymKey(sym)); ok && v.kind == KindObject && v.obj().fn != nil {
				v.obj().fn.noFrame = true
			}
		}
	}
	hide(rt.global, "Array", "Proxy")
	if v, ok := rt.global.getOwnDataNoSide(wkey("Reflect")); ok && v.kind == KindObject {
		hide(v.obj(), "apply", "construct")
	}
}
