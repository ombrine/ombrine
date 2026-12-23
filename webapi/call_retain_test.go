package webapi

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestCallNotRetained enforces the rule of Window.newCall: Call records are
// recycled when the binding returns, so no *Call (nor a closure using one)
// may outlive the native call. A closure that captures a *Call is accepted
// only when it is called on the spot: invoked immediately, passed to one of
// the synchronous helpers below, or stored in a local variable that is only
// ever called. Anything else (a closure handed to a task queue, a promise
// reaction, a goroutine; a *Call stored in a field) must copy the fields it
// needs first.
func TestCallNotRetained(t *testing.T) {
	syncCallee := map[string]bool{
		"promiseCall": true, "iterate": true, "ceReactions": true, "hostHook": true,
		"Descendants": true, "Walk": true, "Slice": true, "SliceStable": true,
		"SortFunc": true, "SortStableFunc": true, "IndexFunc": true, "ContainsFunc": true,
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		af, err := parser.ParseFile(fset, f, src, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range checkCallRetention(fset, af, syncCallee) {
			t.Error(e)
		}
	}
}

func isCallPtrType(e ast.Expr) bool {
	s, ok := e.(*ast.StarExpr)
	if !ok {
		return false
	}
	id, ok := s.X.(*ast.Ident)
	return ok && id.Name == "Call"
}

func checkCallRetention(fset *token.FileSet, af *ast.File, syncCallee map[string]bool) []string {
	var errs []string
	errorf := func(format string, args ...any) { errs = append(errs, fmt.Sprintf(format, args...)) }
	// *Call parameters and receivers of every function.
	callObjs := map[*ast.Object]bool{}
	addParams := func(fl *ast.FieldList) {
		if fl == nil {
			return
		}
		for _, fld := range fl.List {
			if isCallPtrType(fld.Type) {
				for _, n := range fld.Names {
					if n.Obj != nil {
						callObjs[n.Obj] = true
					}
				}
			}
		}
	}
	ast.Inspect(af, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncDecl:
			addParams(x.Recv)
			addParams(x.Type.Params)
		case *ast.FuncLit:
			addParams(x.Type.Params)
		case *ast.TypeSpec:
			// a *Call struct field would keep the record; dictReader
			// (subtle_alg.go) lives only during the call that builds it
			if st, ok := x.Type.(*ast.StructType); ok && x.Name.Name != "dictReader" {
				for _, fld := range st.Fields.List {
					if isCallPtrType(fld.Type) {
						errorf("%s: struct field of type *Call (Call records are recycled)", fset.Position(fld.Pos()))
					}
				}
			}
		}
		return true
	})
	topLevel := map[*ast.Object]bool{}
	for _, d := range af.Decls {
		if gd, ok := d.(*ast.GenDecl); ok {
			for _, sp := range gd.Specs {
				if vs, ok := sp.(*ast.ValueSpec); ok {
					for _, n := range vs.Names {
						topLevel[n.Obj] = true
					}
				}
			}
		}
	}
	isC := func(e ast.Expr) bool {
		id, ok := e.(*ast.Ident)
		return ok && id.Obj != nil && callObjs[id.Obj]
	}
	// captures reports whether fl uses a *Call declared outside it (its
	// own *Call parameters, and those of nested literals, are fresh per
	// call).
	captures := func(fl *ast.FuncLit) bool {
		own := map[*ast.Object]bool{}
		ast.Inspect(fl, func(m ast.Node) bool {
			if f, ok := m.(*ast.FuncLit); ok && f.Type.Params != nil {
				for _, fld := range f.Type.Params.List {
					for _, n := range fld.Names {
						own[n.Obj] = true
					}
				}
			}
			return true
		})
		found := false
		ast.Inspect(fl.Body, func(m ast.Node) bool {
			if id, ok := m.(*ast.Ident); ok && isC(id) && !own[id.Obj] {
				found = true
			}
			return !found
		})
		return found
	}
	// closures that are fine: immediately invoked, arguments of
	// synchronous helpers, or locals only ever called.
	ok := map[*ast.FuncLit]bool{}
	localFn := map[*ast.Object]*ast.FuncLit{}
	ast.Inspect(af, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.CallExpr:
			if fl, isFL := x.Fun.(*ast.FuncLit); isFL {
				ok[fl] = true
			}
			name := ""
			switch f := x.Fun.(type) {
			case *ast.Ident:
				name = f.Name
			case *ast.SelectorExpr:
				name = f.Sel.Name
			}
			if syncCallee[name] {
				for _, a := range x.Args {
					if fl, isFL := a.(*ast.FuncLit); isFL {
						ok[fl] = true
					}
				}
			}
		case *ast.AssignStmt:
			if len(x.Lhs) == len(x.Rhs) {
				for i, r := range x.Rhs {
					if fl, isFL := r.(*ast.FuncLit); isFL {
						if id, isID := x.Lhs[i].(*ast.Ident); isID && id.Obj != nil {
							localFn[id.Obj] = fl
						}
					}
				}
			}
		}
		return true
	})
	// a local closure variable is fine when every other use is a call
	badUse := map[*ast.Object]bool{}
	var walk func(n ast.Node, calledPos bool)
	walk = func(n ast.Node, calledPos bool) {
		ast.Inspect(n, func(m ast.Node) bool {
			switch x := m.(type) {
			case *ast.CallExpr:
				if id, isID := x.Fun.(*ast.Ident); isID {
					_ = id // called: fine
				} else {
					walk(x.Fun, false)
				}
				for _, a := range x.Args {
					walk(a, false)
				}
				return false
			case *ast.AssignStmt:
				for _, r := range x.Rhs {
					walk(r, false)
				}
				for _, l := range x.Lhs {
					if _, isID := l.(*ast.Ident); !isID {
						walk(l, false)
					}
				}
				return false
			case *ast.Ident:
				if x.Obj != nil && localFn[x.Obj] != nil {
					badUse[x.Obj] = true
				}
			}
			return true
		})
	}
	walk(af, false)
	for obj, fl := range localFn {
		if !badUse[obj] {
			ok[fl] = true
		}
	}
	ast.Inspect(af, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.FuncLit:
			if !ok[x] && captures(x) {
				errorf("%s: closure captures a *Call but may outlive the binding call (Call records are recycled: copy the fields you need)", fset.Position(x.Pos()))
			}
		case *ast.GoStmt:
			if fl, isFL := x.Call.Fun.(*ast.FuncLit); isFL && captures(fl) {
				errorf("%s: goroutine captures a *Call", fset.Position(x.Pos()))
			}
		case *ast.AssignStmt:
			for i, r := range x.Rhs {
				if isC(r) {
					if i < len(x.Lhs) {
						if id, isID := x.Lhs[i].(*ast.Ident); isID && (id.Name == "_" || id.Obj != nil && !topLevel[id.Obj]) {
							continue // a local variable
						}
					}
					errorf("%s: *Call stored outside a local variable", fset.Position(r.Pos()))
				}
			}
		case *ast.SendStmt:
			if isC(x.Value) {
				errorf("%s: *Call sent on a channel", fset.Position(x.Pos()))
			}
		}
		return true
	})
	return errs
}

func TestCallNotRetainedSelfCheck(t *testing.T) {
	src := `package webapi
type keep struct{ c *Call }
func f(c *Call) {
	get := func() int { return len(c.Args) }
	_ = get()
	later(func() { _ = c.This })
	promiseCall(func() { _ = c.This })
	g := func() { _ = c }
	later(g)
	go func() { _ = c }()
	globalCall = c
	_ = func(c *Call) { _ = c }
}
`
	fset := token.NewFileSet()
	af, err := parser.ParseFile(fset, "x.go", src, 0)
	if err != nil {
		t.Fatal(err)
	}
	errs := checkCallRetention(fset, af, map[string]bool{"promiseCall": true})
	want := []string{"x.go:2:", "x.go:6:", "x.go:8:", "x.go:10:", "x.go:11:"}
	got := strings.Join(errs, "\n")
	for _, w := range want {
		if !strings.Contains(got, w) {
			t.Errorf("missing finding at %s; got:\n%s", w, got)
		}
	}
	if len(errs) != len(want) {
		t.Errorf("got %d findings, want %d:\n%s", len(errs), len(want), got)
	}
}
