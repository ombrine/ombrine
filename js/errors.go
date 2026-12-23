package js

import (
	"fmt"
	"strconv"

	"browser/js/syntax"
)

// ErrorKind selects a native error constructor.
type ErrorKind int

const (
	GenericError ErrorKind = iota // Error
	TypeError
	RangeError
	ReferenceError
	SyntaxErrorKind
	EvalError
	URIError
	AggregateError
	numErrorKinds
)

var errorKindNames = [...]string{"Error", "TypeError", "RangeError", "ReferenceError", "SyntaxError", "EvalError", "URIError", "AggregateError"}

func (k ErrorKind) String() string {
	if k >= 0 && int(k) < len(errorKindNames) {
		return errorKindNames[k]
	}
	return "Error"
}

// Exception is a thrown JavaScript value.
type Exception struct {
	Value Value
	// Stack is the error's "Name: message\n    at ..." trace. It is
	// formatted lazily: exceptions thrown and caught inside script never
	// pay for it, and it is filled in when the exception is returned by a
	// Runtime API method (or created by Throw / NewError).
	Stack string
	msg   string

	// pending formatting (see materialize)
	lazy   bool
	errObj *Object     // thrown Error object: its stack is reported
	trace  *stackTrace // throw-site stack, when errObj has none
}

// materialize fills in e.Stack.
func (e *Exception) materialize(rt *Runtime) {
	if e == nil || !e.lazy {
		return
	}
	e.lazy = false
	if e.errObj != nil {
		e.Stack = rt.errorStackString(e.errObj)
		e.errObj = nil
	}
	if e.Stack == "" {
		e.Stack = e.msg + "\n" + e.trace.String()
	}
	e.trace = nil
}

func (e *Exception) Error() string {
	if e.msg != "" {
		return e.msg
	}
	return "Uncaught exception"
}

// SyntaxError is returned by RunScript (and compile functions) when the
// source fails to parse. Value holds the equivalent JS SyntaxError object.
type SyntaxError struct {
	Msg   string
	File  string
	Line  int
	Col   int
	Value Value
}

func (e *SyntaxError) Error() string {
	if e.File != "" {
		return fmt.Sprintf("SyntaxError: %s (%s:%d:%d)", e.Msg, e.File, e.Line, e.Col)
	}
	return fmt.Sprintf("SyntaxError: %s (line %d:%d)", e.Msg, e.Line, e.Col)
}

// InterruptedError is returned when a script was terminated by Interrupt,
// a time limit, or the memory limit. It cannot be caught by scripts and
// does not run finally blocks.
type InterruptedError struct {
	Reason any
}

func (e *InterruptedError) Error() string {
	return fmt.Sprintf("script terminated: %v", e.Reason)
}

// isCatchable reports whether err may be caught by script handlers.
func isCatchable(err error) bool {
	_, ok := err.(*Exception)
	return ok
}

// exceptionMessage renders an error value without running user code.
func (rt *Runtime) describeValue(v Value) string {
	switch v.kind {
	case KindObject:
		o := v.obj()
		if o.class == classError {
			name := "Error"
			if nv, ok := lookupDataNoSide(o, wkey("name")); ok && nv.kind == KindString {
				name = nv.str().GoString()
			}
			msg := ""
			if mv, ok := lookupDataNoSide(o, wkey("message")); ok && mv.kind == KindString {
				msg = mv.str().GoString()
			}
			if msg == "" {
				return name
			}
			return name + ": " + msg
		}
		if o.isCallable() {
			return "function"
		}
		if o.class == classArray {
			return "[object Array]"
		}
		return "[object Object]"
	case KindString:
		return v.str().GoString()
	case KindSymbol:
		return v.sym().String()
	}
	s, _ := rt.toStringNoSide(v)
	return s
}

func lookupDataNoSide(o *Object, k PropertyKey) (Value, bool) {
	for depth := 0; o != nil && depth < 100; depth++ {
		if o.ex != nil {
			return Undefined, false
		}
		if v, ok := o.getOwnDataNoSide(k); ok {
			return v, true
		}
		if o.shape.lookup(k) >= 0 {
			return Undefined, false
		}
		o = o.proto
	}
	return Undefined, false
}

func (rt *Runtime) toStringNoSide(v Value) (string, bool) {
	switch v.kind {
	case KindUndefined:
		return "undefined", true
	case KindNull:
		return "null", true
	case KindBool:
		if v.num != 0 {
			return "true", true
		}
		return "false", true
	case KindNumber:
		return numberToString(v.num), true
	case KindString:
		return v.str().GoString(), true
	case KindBigInt:
		return v.big().String(), true
	}
	return "", false
}

// makeException wraps a thrown value.
// The stack is formatted lazily (see Exception.materialize).
func (rt *Runtime) makeException(v Value) *Exception {
	e := &Exception{Value: v, lazy: true}
	e.msg = rt.describeValue(v)
	if v.kind == KindObject && v.obj().class == classError {
		o := v.obj()
		e.errObj = o
		if hasStackNoSide(o) {
			return e
		}
	}
	e.trace = rt.snapshotStack(0)
	return e
}

// hasStackNoSide reports whether errorStackString(o) is non-empty.
func hasStackNoSide(o *Object) bool {
	if st, ok := o.getOwnDataNoSide(wkey("stack")); ok && st.kind == KindString {
		return st.str().n != 0
	}
	_, ok := o.internal.(*errorTrace)
	return ok
}

// Throw returns an error that throws v into script.
func (rt *Runtime) Throw(v Value) error {
	e := rt.makeException(v)
	e.materialize(rt)
	return e
}

// NewError creates a throwable error of the given kind.
func (rt *Runtime) NewError(kind ErrorKind, format string, args ...any) error {
	err := rt.newError(kind, format, args...)
	err.materialize(rt)
	return err
}

// newError is NewError with the Exception's stack left unformatted.
func (rt *Runtime) newError(kind ErrorKind, format string, args ...any) *Exception {
	msg := format
	if len(args) > 0 {
		msg = fmt.Sprintf(format, args...)
	}
	if kind < 0 || kind >= numErrorKinds {
		kind = GenericError
	}
	o := rt.newErrorObject(kind, msg)
	return rt.makeException(o.Value())
}

func (rt *Runtime) typeError(format string, args ...any) error {
	return rt.newError(TypeError, format, args...)
}

func (rt *Runtime) rangeError(format string, args ...any) error {
	return rt.newError(RangeError, format, args...)
}

func (rt *Runtime) referenceError(format string, args ...any) error {
	return rt.newError(ReferenceError, format, args...)
}

// newErrorObject creates an Error instance with message and stack.
func (rt *Runtime) newErrorObject(kind ErrorKind, msg string) *Object {
	o := rt.newObjectProto(rt.errorProtos[kind])
	o.class = classError
	o.setOwn(wkey("message"), String(msg), pWritable|pConfigurable)
	rt.attachStack(o)
	return o
}

// errorTrace holds the call stack captured when an Error was created; the
// "stack" accessor on Error.prototype renders it lazily.
type errorTrace struct {
	trace *stackTrace
}

func (rt *Runtime) attachStack(o *Object) {
	o.internal = &errorTrace{trace: rt.snapshotStack(0)}
}

// errorStackString renders the stack of an error object without running
// user code.
func (rt *Runtime) errorStackString(o *Object) string {
	if st, ok := o.getOwnDataNoSide(wkey("stack")); ok && st.kind == KindString {
		return st.str().GoString()
	}
	if t, ok := o.internal.(*errorTrace); ok {
		head := rt.describeValue(o.Value())
		trace := t.trace.String()
		if trace == "" {
			return head
		}
		return head + "\n" + trace
	}
	return ""
}

func (rt *Runtime) syntaxErrorFrom(e *syntax.Error) *SyntaxError {
	o := rt.newErrorObject(SyntaxErrorKind, e.Msg)
	return &SyntaxError{Msg: e.Msg, File: e.File, Line: e.Line, Col: e.Col, Value: o.Value()}
}

// syntaxErrorException converts a parse error into a throwable JS SyntaxError.
func (rt *Runtime) syntaxErrorException(err error) error {
	switch e := err.(type) {
	case *syntax.Error:
		if e == syntax.ErrInterrupted {
			return rt.compileInterrupted()
		}
		msg := e.Msg
		return rt.newError(SyntaxErrorKind, "%s", msg)
	case *SyntaxError:
		return rt.makeException(e.Value)
	}
	return err
}

// maxStackFrames bounds the frames recorded per stack trace.
const maxStackFrames = 50

// stackFrame is one recorded call frame: its code and the pc it was at.
type stackFrame struct {
	code *FuncCode
	pc   int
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

// snapshotStack records the current JS call stack, innermost first,
// skipping the innermost skip frames.
func (rt *Runtime) snapshotStack(skip int) *stackTrace {
	frames := rt.vm.frames
	n := 0
	for i := len(frames) - 1; i >= 0 && n < maxStackFrames+skip; i-- {
		if frames[i].code != nil {
			n++
		}
	}
	n -= skip
	if n <= 0 {
		return &stackTrace{done: true}
	}
	t := &stackTrace{frames: make([]stackFrame, 0, n)}
	for i := len(frames) - 1; i >= 0 && len(t.frames) < n; i-- {
		f := frames[i]
		if f.code == nil {
			continue
		}
		if skip > 0 {
			skip--
			continue
		}
		t.frames = append(t.frames, stackFrame{code: f.code, pc: f.pc})
	}
	return t
}

// String formats the trace; a nil trace formats as "".
func (t *stackTrace) String() string {
	if t == nil {
		return ""
	}
	if t.done {
		return t.s
	}
	var b []byte
	for i, fr := range t.frames {
		if i > 0 {
			b = append(b, '\n')
		}
		code := fr.code
		line, col := code.position(fr.pc)
		file := ""
		if code.source != nil {
			file = code.source.Name
		}
		b = append(b, "    at "...)
		if !code.isTopLevel {
			name := code.name
			if name == "" {
				name = "<anonymous>"
			}
			b = append(b, name...)
			b = append(b, " ("...)
		}
		b = append(b, file...)
		b = append(b, ':')
		b = strconv.AppendInt(b, int64(line), 10)
		b = append(b, ':')
		b = strconv.AppendInt(b, int64(col), 10)
		if !code.isTopLevel {
			b = append(b, ')')
		}
	}
	t.s, t.done, t.frames = string(b), true, nil
	return t.s
}

// captureStack renders the current JS call stack.
func (rt *Runtime) captureStack(skip int) string {
	return rt.snapshotStack(skip).String()
}
