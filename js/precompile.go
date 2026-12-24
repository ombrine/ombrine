package js

import (
	"errors"
	"fmt"

	"browser/js/syntax"
)

// Off-thread compilation. A page's external scripts can be parsed and
// compiled on worker goroutines while the runtime's goroutine does other
// work (Chrome does this for async and defer scripts): compilation needs
// no Runtime, and its result does not depend on timing. The runtime then
// adopts the compiled code (RunPrecompiled), which charges it to the
// runtime's memory budget and connects it to the runtime's interrupt
// state (lazily compiled functions are compiled on the runtime's
// goroutine when first called).

// PrecompiledScript is a classic script compiled by PrecompileScript.
type PrecompiledScript struct {
	name, src string
	body      *funcBody // shared by the runs (see shareCode)
	err       error     // *syntax.Error for early errors
}

// PrecompileOptions configures PrecompileScript.
type PrecompileOptions struct {
	// CodeCachePartition, when set, looks the script up in (and adds it
	// to) the code cache (see Runtime.SetCodeCachePartition).
	CodeCachePartition string
	// Interrupt, when set, is polled while compiling; returning true
	// abandons the compilation (Err reports it).
	Interrupt func() bool
}

// PrecompileScript parses and compiles a classic script. It may be called
// on any goroutine, concurrently with runtimes running script.
func PrecompileScript(name, src string, opts PrecompileOptions) (p *PrecompiledScript) {
	p = &PrecompiledScript{name: name, src: src}
	defer func() {
		// runs on a worker goroutine, where a panic would take the
		// process down: an internal error fails this script only
		if r := recover(); r != nil {
			p.body, p.err = nil, fmt.Errorf("js: internal error compiling %s: %v", name, r)
		}
	}()
	source := syntax.NewSource(name, src)
	source.Interrupt = opts.Interrupt
	var key ccKey
	cache := false
	if opts.CodeCachePartition != "" && len(src) >= codeCacheMin {
		key = ccKey{part: opts.CodeCachePartition, hash: hashSource(src), n: len(src)}
		cache = true
		if body, text := codeCacheLookup(key, src); body != nil {
			p.body, p.src = body, text
			return p
		}
	}
	prog, err := syntax.ParseScript(source, syntax.ParseOptions{})
	var code *FuncCode
	if err == nil {
		code, err = compileProgram(prog, nil)
	}
	if err != nil {
		p.err = err
		return p
	}
	// every run gets its own instance of the code, and the instances
	// share its body and its lazy stubs. code itself never runs.
	shareCode(code, &lazyShare{}, true)
	if cache {
		codeCacheStore(key, src, code, true) // shares them with the cache entry instead
	}
	p.body = code.funcBody
	return p
}

// Err returns the script's early error (a *syntax.Error), if any, or
// syntax.ErrInterrupted if the compilation was interrupted.
func (p *PrecompiledScript) Err() error { return p.err }

// RunPrecompiled runs a precompiled script in the global scope, like
// RunScript(name, src) with the name and text it was compiled from. A
// script can be run any number of times, in any runtimes (each run gets
// its own copy of the code, which costs ~1% of compiling it).
func (rt *Runtime) RunPrecompiled(p *PrecompiledScript) (Value, error) {
	return rt.RunPrecompiledTagged(p, nil)
}

// RunPrecompiledTagged is RunPrecompiled with a host tag (see
// RunScriptTagged).
func (rt *Runtime) RunPrecompiledTagged(p *PrecompiledScript, tag any) (Value, error) {
	if p == nil {
		return Undefined, errors.New("js: RunPrecompiled called with a nil script")
	}
	return rt.guard(func() (Value, error) {
		code, err := rt.adoptPrecompiled(p)
		if err != nil {
			return Undefined, err
		}
		code.unit.tag = tag
		return rt.vm.runCode(code, nil, rt.global.Value(), nil, Undefined)
	})
}

func (rt *Runtime) adoptPrecompiled(p *PrecompiledScript) (*FuncCode, error) {
	if p.err != nil {
		if p.err == syntax.ErrInterrupted {
			// interrupted off-thread (not by this runtime): compile here
			return rt.compileScript(p.name, p.src)
		}
		rt.alloc(len(p.src) + 512)
		return nil, rt.convertCompileError(p.err)
	}
	// compiled code (bytecode, constants, line tables) is charged as
	// compileScript charges it. Every run gets its own instance: p stays
	// pristine, so it can be run again, in any runtime.
	rt.alloc(len(p.src)*8 + 512)
	source := syntax.NewSource(p.name, p.src)
	source.Interrupt = rt.compilePoll // (lazy compilations of its functions)
	return newInstance(p.body, source, &codeUnit{}), nil
}
