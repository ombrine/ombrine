package js

// SetCompileStringsCheck installs the embedder's HostEnsureCanCompileStrings
// hook: fn runs before eval (direct or indirect) and the Function,
// GeneratorFunction, AsyncFunction and AsyncGeneratorFunction constructors
// compile source text in this runtime, and a non-nil error is thrown
// instead (an EvalError from NewError, as browsers do when a Content
// Security Policy or a sandbox forbids code generation from strings).
// nil removes the hook. Scripts run through RunScript are not affected.
func (rt *Runtime) SetCompileStringsCheck(fn func() error) {
	rt.compileStringsCheck = fn
}

func (rt *Runtime) ensureCanCompileStrings() error {
	if rt.compileStringsCheck == nil {
		return nil
	}
	return rt.compileStringsCheck()
}
