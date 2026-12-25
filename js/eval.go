package js

import (
	"errors"
	"math/big"
	"strings"

	"browser/js/syntax"
)

// parseBigIntLiteral converts the decimal digit string produced by the
// lexer into a big.Int.
func parseBigIntLiteral(digits string) *big.Int {
	b, ok := new(big.Int).SetString(digits, 10)
	if !ok {
		return new(big.Int)
	}
	return b
}

func (rt *Runtime) convertCompileError(err error) error {
	if se, ok := err.(*syntax.Error); ok {
		if se == syntax.ErrInterrupted {
			return rt.compileInterrupted()
		}
		return rt.syntaxErrorFrom(se)
	}
	return err
}

// newSource creates a source whose parsing and compilation stop when the
// runtime is interrupted (Interrupt, time limit, memory limit).
func (rt *Runtime) newSource(name, src string) *syntax.Source {
	// compiled code (bytecode, constants, line tables) is charged ahead
	rt.alloc(len(src)*8 + 512)
	source := syntax.NewSource(name, src)
	source.Interrupt = rt.compilePoll
	return source
}

func (rt *Runtime) interruptPending() bool { return rt.interruptFlag.Load() == flagInterrupt }

// compilePoll is the interrupt hook of the sources a Runtime compiles
// (polled once per 1024 tokens or syntax tree nodes). Besides the
// interrupt, it charges the transient memory of the compilation: the
// syntax tree and the analysis are reachable from no root, so the walk
// cannot see them, and they cost 40-190 bytes per poll (about 30-160
// bytes per source byte). Between beginCompile and its end the charge is
// held as memory of a running native, so a compilation that does not fit
// the limit is terminated instead of growing the process heap.
func (rt *Runtime) compilePoll() bool {
	if rt.interruptFlag.Load() == flagInterrupt {
		return true
	}
	if rt.memLimit > 0 {
		rt.alloc(1024 * compileBytesPerPoll)
		return rt.interruptFlag.Load() == flagInterrupt
	}
	return false
}

// compileBytesPerPoll is the transient memory charged per poll of the
// parser, analyzer and compiler (about half of what they allocate on real
// bundles: part of it is garbage before the compilation ends).
const compileBytesPerPoll = 32

// beginCompile marks a compilation: until the returned function runs,
// what compilePoll charges counts as memory in flight (released at the
// end, when the syntax tree becomes garbage).
func (rt *Runtime) beginCompile() func() {
	m := &rt.mem
	inNative, inflight := m.inNative, m.inflight
	m.inNative = true
	return func() { m.inNative, m.inflight = inNative, inflight }
}

// compileInterrupted is the error for a parse or compile that was stopped
// through the source's interrupt hook.
func (rt *Runtime) compileInterrupted() error {
	if err := rt.checkInterrupt(); err != nil {
		return err
	}
	return &InterruptedError{Reason: "interrupted"}
}

// compileScript parses and compiles a classic script.
func (rt *Runtime) compileScript(name, src string) (*FuncCode, error) {
	defer rt.beginCompile()()
	source := rt.newSource(name, src)
	key, cache := rt.codeCacheKey(src)
	if cache {
		if code := codeCacheGet(key, src, source); code != nil {
			return code, nil
		}
	}
	prog, err := syntax.ParseScript(source, syntax.ParseOptions{})
	if err != nil {
		return nil, rt.convertCompileError(err)
	}
	code, err := compileProgram(prog, nil)
	if err != nil {
		return nil, rt.convertCompileError(err)
	}
	if cache {
		codeCachePut(key, src, code)
	}
	return code, nil
}

// RunScript compiles and runs a classic script in the global scope. The
// error is a *SyntaxError for early errors, *Exception for uncaught
// exceptions and *InterruptedError for terminations.
func (rt *Runtime) RunScript(name, src string) (Value, error) {
	return rt.guard(func() (Value, error) {
		code, err := rt.compileScript(name, src)
		if err != nil {
			return Undefined, err
		}
		return rt.vm.runCode(code, nil, rt.global.Value(), nil, Undefined)
	})
}

// RunScriptTagged is RunScript with a host tag attached to the script's
// code (and to code it creates with eval or Function). The tag is reported
// by SetUnhandledRejectionTagHandler for promises this code rejects.
func (rt *Runtime) RunScriptTagged(name, src string, tag any) (Value, error) {
	return rt.guard(func() (Value, error) {
		code, err := rt.compileScript(name, src)
		if err != nil {
			return Undefined, err
		}
		code.unit.tag = tag
		return rt.vm.runCode(code, nil, rt.global.Value(), nil, Undefined)
	})
}

// SetTag attaches a host tag to the script's code (see RunScriptTagged).
func (s *Script) SetTag(tag any) {
	if s != nil && s.code != nil && s.code.unit != nil {
		s.code.unit.tag = tag
	}
}

// Script is a compiled classic script that can be run repeatedly.
type Script struct {
	code *FuncCode
	rt   *Runtime
}

// Compile compiles a script without running it.
func (rt *Runtime) Compile(name, src string) (s *Script, err error) {
	_, err = rt.guard(func() (Value, error) {
		code, err := rt.compileScript(name, src)
		if err != nil {
			return Undefined, err
		}
		s = &Script{code: code, rt: rt}
		return Undefined, nil
	})
	return s, err
}

// Run executes a compiled script.
func (s *Script) Run() (Value, error) {
	if s == nil || s.rt == nil || s.code == nil {
		return Undefined, errors.New("js: Run called on a nil Script")
	}
	rt := s.rt
	return rt.guard(func() (Value, error) {
		return rt.vm.runCode(s.code, nil, rt.global.Value(), nil, Undefined)
	})
}

// compileEval compiles eval code. Errors are thrown as SyntaxError.
func (rt *Runtime) compileEval(src string, arg Value, ctx *evalContext) (*FuncCode, error) {
	if err := rt.ensureCanCompileStrings(evalRequest(ctx.direct, src, arg)); err != nil {
		return nil, err
	}
	defer rt.beginCompile()()
	source := rt.newSource("eval", src)
	opts := syntax.ParseOptions{
		Strict:             ctx.strict,
		IsEval:             true,
		AllowNewTarget:     ctx.inFunction,
		AllowSuperProperty: ctx.inMethod,
		AllowSuperCall:     ctx.inDerivedCtor,
		InClassFieldInit:   ctx.inFieldInit,
		PrivateNames:       ctx.privateNames,
	}
	prog, err := syntax.ParseScript(source, opts)
	if err != nil {
		return nil, rt.syntaxErrorException(err)
	}
	code, err := compileProgram(prog, ctx)
	if err != nil {
		return nil, rt.syntaxErrorException(err)
	}
	code.unit.tag = rt.activeScriptTag()
	code.unit.referrer = rt.activeReferrer()
	code.unit.eval = rt.newEvalOrigin(false)
	return code, nil
}

// indirectEval implements PerformEval for indirect calls.
func (rt *Runtime) indirectEval(x Value) (Value, error) {
	var src string
	if x.kind == KindString {
		s := x.str()
		if s.nb >= 1<<16 {
			if err := rt.chargeMem(s.nb); err != nil {
				return Undefined, err
			}
		}
		src = s.flat()
	} else if s, ok := rt.codeForEval(x); ok {
		src = s // HostGetCodeForEval: a code-like object (TrustedScript)
	} else {
		return x, nil
	}
	code, err := rt.compileEval(src, x, &evalContext{})
	if err != nil {
		return Undefined, err
	}
	return rt.vm.runCode(code, nil, rt.global.Value(), nil, Undefined)
}

// createDynamicFunction implements the Function / GeneratorFunction /
// AsyncFunction constructors.
func (rt *Runtime) createDynamicFunction(args []Value, nt *Object, async, gen bool) (Value, error) {
	var jss []*jsString
	totalBytes := 0
	for _, a := range args {
		s, err := rt.toString(a)
		if err != nil {
			return Undefined, err
		}
		if s.nb > MaxStringLength*3 || totalBytes > MaxStringLength*3-s.nb {
			return Undefined, rt.rangeError("Invalid string length")
		}
		totalBytes += s.nb
		if totalBytes >= 1<<16 {
			if err := rt.chargeMem(s.nb * 3); err != nil {
				return Undefined, err
			}
		}
		jss = append(jss, s)
	}
	if totalBytes > 0 {
		if err := rt.chargeMem(totalBytes + 512); err != nil {
			return Undefined, err
		}
	}
	var params []string
	body := ""
	for i, s := range jss {
		if i == len(jss)-1 {
			body = s.GoString()
		} else {
			params = append(params, s.GoString())
		}
	}
	if rt.compileStringsHook != nil || rt.compileStringsCheck != nil {
		if err := rt.ensureCanCompileStrings(functionRequest(args, params, body, async, gen, rt.compileStringsHook != nil)); err != nil {
			return Undefined, err
		}
	}
	endCompile := rt.beginCompile()
	fn, err := syntax.ParseFunctionPartsInterruptible("anonymous", strings.Join(params, ","), body, async, gen, rt.compilePoll)
	if err != nil {
		endCompile()
		return Undefined, rt.syntaxErrorException(err)
	}
	fn.Name = nil
	fexpr := &syntax.FunctionExpr{Span: fn.Span, Func: fn}
	prog := &syntax.Program{Span: fn.Span, Body: []syntax.Stmt{&syntax.ExprStmt{Span: fn.Span, X: fexpr}}, Source: fn.Source}
	code, err := compileProgram(prog, nil)
	endCompile()
	if err != nil {
		return Undefined, rt.syntaxErrorException(err)
	}
	code.unit.tag = rt.activeScriptTag()
	code.unit.referrer = rt.activeReferrer()
	code.unit.eval = rt.newEvalOrigin(true)
	v, err := rt.vm.runCode(code, nil, rt.global.Value(), nil, Undefined)
	if err != nil {
		return Undefined, err
	}
	fo := v.obj()
	rt.setFunctionName(fo, wkey("anonymous"), "")
	if nt != nil {
		def := rt.functionProto
		switch {
		case async && gen:
			def = rt.asyncGeneratorFunctionProto
		case gen:
			def = rt.generatorFunctionProto
		case async:
			def = rt.asyncFunctionProto
		}
		p, err := rt.getPrototypeFromCtor(nt, def)
		if err != nil {
			return Undefined, err
		}
		fo.proto = p
	}
	return v, nil
}
