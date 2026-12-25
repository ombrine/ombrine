package js

import "strings"

// SetCompileStringsCheck installs the embedder's HostEnsureCanCompileStrings
// hook: fn runs before eval (direct or indirect) and the Function,
// GeneratorFunction, AsyncFunction and AsyncGeneratorFunction constructors
// compile source text in this runtime, and a non-nil error is thrown
// instead (an EvalError from NewError, as browsers do when a Content
// Security Policy or a sandbox forbids code generation from strings).
// nil removes the hook. Scripts run through RunScript are not affected.
// A hook set with SetCompileStringsHook takes precedence.
func (rt *Runtime) SetCompileStringsCheck(fn func() error) {
	rt.compileStringsCheck = fn
}

// CompileKind is the construct compiling source text from a string.
type CompileKind uint8

const (
	CompileDirectEval   CompileKind = iota + 1 // eval(x) called directly
	CompileIndirectEval                        // (0, eval)(x), globalThis.eval(x)
	CompileFunction                            // Function, GeneratorFunction, AsyncFunction, AsyncGeneratorFunction
)

// CompileRequest holds the arguments of HostEnsureCanCompileStrings as
// extended by the TC39 Dynamic Code Brand Checks proposal (shipped by
// Chromium for Trusted Types): the source about to be compiled and the
// original arguments, so the embedder can tell a TrustedScript from a
// plain string.
type CompileRequest struct {
	Kind CompileKind
	// Code is the whole source text compiled: the eval argument, or the
	// assembled function source in parentheses, as V8 hands it to
	// Chromium ("(function anonymous(a,b\n) {\nbody\n})"; the
	// ECMAScript sourceString without the parentheses).
	Code string
	// Body and Params are the body and parameter strings (eval: Body is
	// Code and there are no parameters).
	Body   string
	Params []string
	// BodyArg and ParamArgs are the values these strings came from (the
	// eval argument, or the constructor's last and other arguments;
	// BodyArg is Undefined when the constructor got no arguments).
	BodyArg   Value
	ParamArgs []Value
}

// SetCompileStringsHook installs HostEnsureCanCompileStrings with its
// arguments (see CompileRequest): it replaces SetCompileStringsCheck's
// hook when set. A non-nil error is thrown instead of compiling. nil
// removes it.
func (rt *Runtime) SetCompileStringsHook(fn func(*CompileRequest) error) {
	rt.compileStringsHook = fn
}

// SetCodeLike installs HostGetCodeForEval (TC39 Dynamic Code Brand
// Checks): when eval gets an object, fn says whether it is code-like
// (a TrustedScript in browsers) and gives its source text, which eval
// then compiles; other objects are returned unchanged as the spec
// requires. nil removes the hook.
func (rt *Runtime) SetCodeLike(fn func(o *Object) (string, bool)) {
	rt.codeLike = fn
}

// codeForEval implements HostGetCodeForEval for a non-string eval
// argument.
func (rt *Runtime) codeForEval(x Value) (string, bool) {
	if rt.codeLike == nil || x.kind != KindObject {
		return "", false
	}
	return rt.codeLike(x.obj())
}

func (rt *Runtime) ensureCanCompileStrings(req *CompileRequest) error {
	if rt.compileStringsHook != nil {
		return rt.compileStringsHook(req)
	}
	if rt.compileStringsCheck == nil {
		return nil
	}
	return rt.compileStringsCheck()
}

// evalRequest is the CompileRequest of eval(arg) compiling src.
func evalRequest(direct bool, src string, arg Value) *CompileRequest {
	k := CompileIndirectEval
	if direct {
		k = CompileDirectEval
	}
	return &CompileRequest{Kind: k, Code: src, Body: src, BodyArg: arg}
}

// functionRequest is the CompileRequest of a dynamic function
// constructor called with args (ToString'ed into params and body).
func functionRequest(args []Value, params []string, body string, async, gen, wantCode bool) *CompileRequest {
	prefix := "function"
	switch {
	case async && gen:
		prefix = "async function*"
	case async:
		prefix = "async function"
	case gen:
		prefix = "function*"
	}
	req := &CompileRequest{Kind: CompileFunction, Body: body, Params: params, BodyArg: Undefined}
	if n := len(args); n > 0 {
		req.BodyArg = args[n-1]
		req.ParamArgs = append([]Value(nil), args[:n-1]...) // args may be VM stack slots
	}
	if wantCode {
		// CreateDynamicFunction's sourceString, in parentheses as V8 passes it
		// to Chromium (CSP samples, the Trusted Types default policy input)
		req.Code = "(" + prefix + " anonymous(" + strings.Join(params, ",") + "\n) {\n" + body + "\n})"
	}
	return req
}
