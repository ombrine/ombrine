// Package syntax is the JavaScript front end used by package js: the
// lexer (NewSource, NewLexer), the parser producing the AST defined in
// ast.go, and early errors.
//
// Entry points: ParseScript and ParseModule parse whole programs;
// ParseModuleRequests lists a module's imports without building its body;
// ParseFunctionParts builds a function from the Function constructor's
// pieces; ReparseFunction parses the body of a lazily compiled function
// when it first runs. Recursion is bounded by MaxDepth and long parses can
// be interrupted, so hostile input yields errors, never panics or hangs.
package syntax
