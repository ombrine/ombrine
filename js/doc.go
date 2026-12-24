// Package js is the browser's JavaScript engine: a modern ECMAScript
// implementation (conformance measured with test262, see TEST262.md) with
// its own parser (package js/syntax), a bytecode compiler and virtual
// machine, the object model, promises and jobs, modules, Proxy/Reflect,
// typed arrays, Intl, and regular expressions through package js/regexp.
//
// It owns no browser knowledge: the DOM bindings live in package webapi,
// which uses the embedding API defined here. Entry points: New returns a
// Runtime (one realm, one goroutine at a time); RunScript, Compile and
// RunModule run code; Call and Construct invoke functions; RunJobs drains
// microtasks; DefineClass, NewHostObject and NewExoticObject expose Go
// objects; Interrupt, SetTimeLimit and SetMemoryLimit bound runaway
// scripts. Call depth is bounded, so scripts get a RangeError instead of
// overflowing the Go stack. The contract is in ARCHITECTURE.md ("js").
package js
