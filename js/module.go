package js

import (
	"sort"

	"browser/js/internal/wtf8"
	"browser/js/syntax"
)

// ModuleHost resolves and fetches ES modules for a Runtime. Both methods
// are called synchronously on the goroutine running the script.
type ModuleHost interface {
	// ResolveModule maps an import specifier, relative to the referrer's
	// URL ("" for host-initiated loads), to a canonical module URL.
	ResolveModule(specifier, referrer string) (url string, err error)
	// LoadModule returns the source text of the module at url.
	LoadModule(url string) (source string, err error)
}

// AsyncModuleHost is an optional extension of ModuleHost for import():
// PrefetchModule starts fetching the module at url (a ResolveModule
// result) and the modules of its static import graph without blocking,
// and calls done on the goroutine that runs the Runtime once they are
// fetched or failed, after which LoadModule returns their sources without
// waiting. It reports false when it cannot (limits), and then must not
// call done: import() loads the graph synchronously as without the
// extension. Without it, import() blocks its job on LoadModule for every
// module of the graph, one after another.
type AsyncModuleHost interface {
	PrefetchModule(url string, done func()) bool
}

// SetModuleHost installs the module loader used by static imports and
// dynamic import(). Without a host, importing other modules fails with a
// TypeError.
func (rt *Runtime) SetModuleHost(h ModuleHost) { rt.moduleHost = h }

type moduleStatus uint8

const (
	modNew moduleStatus = iota
	modLinking
	modLinked
	modEvaluating
	modEvaluated
)

// maxModuleDepth bounds the (Go-recursive) depth of module graphs and
// maxResolveExportVisits bounds total (module, name) visits per ResolveExport.
const (
	maxModuleDepth         = 2000
	maxResolveExportVisits = 100000
)

type moduleRecord struct {
	url       string
	info      *syntax.ModuleInfo
	code      *FuncCode
	env       *Env
	slotOf    map[string]int
	requested map[string]*moduleRecord // specifier -> module
	imports   []importCell
	status    moduleStatus
	linkErr   error
	evalErr   error   // cached evaluation error
	pending   *Object // evaluation promise while top-level await is pending
	done      bool    // evaluation finished (successfully or not)
	ns        *Object // namespace object
	meta      *Object // import.meta
	indirect  []syntax.ExportEntry
	// export indexes for O(1) lookup in resolveExport
	localExportMap map[string]syntax.ExportEntry
	indirectMap    map[string]syntax.ExportEntry
	nsImportOf     map[string]string
	exportCache    map[string]cachedExport
}

type cachedExport struct {
	cell      importCell
	ok        bool
	ambiguous bool
}

// importCell is a resolved import binding: a slot of another module's
// environment, or a namespace object.
type importCell struct {
	env  *Env
	slot int
	ns   *Object
}

func (c *importCell) get() Value {
	if c.ns != nil {
		return c.ns.Value()
	}
	if c.env == nil {
		return empty
	}
	return c.env.slots[c.slot]
}

// RunModule parses, links and evaluates module code. url identifies the
// module (it is the referrer for its imports and the key in the module
// map: running the same url twice evaluates it once). It returns the
// evaluation promise, fulfilled with the module namespace once evaluation
// (including top-level await) completes. Syntax and link errors, and
// exceptions thrown synchronously by the module body, are also returned
// as err.
func (rt *Runtime) RunModule(url, src string) (*Object, error) {
	var p *Object
	_, err := rt.guard(func() (Value, error) {
		m, err := rt.moduleFromSourceTx(url, src, 0, nil)
		if err != nil {
			return Undefined, err
		}
		p, err = rt.linkAndEvaluate(m)
		return Undefined, err
	})
	return p, err
}

// ImportModule loads the module named by specifier (resolved against
// referrer by the module host) and evaluates it, like a dynamic import()
// performed by the host.
func (rt *Runtime) ImportModule(specifier, referrer string) (*Object, error) {
	var p *Object
	_, err := rt.guard(func() (Value, error) {
		m, err := rt.hostLoadTx(specifier, referrer, 0, nil)
		if err != nil {
			return Undefined, err
		}
		p, err = rt.linkAndEvaluate(m)
		return Undefined, err
	})
	return p, err
}

// ModuleNamespace returns the namespace object of an already loaded module.
func (rt *Runtime) ModuleNamespace(url string) *Object {
	m := rt.modules[url]
	if m == nil {
		return nil
	}
	return rt.moduleNamespace(m)
}

func (rt *Runtime) linkAndEvaluate(m *moduleRecord) (*Object, error) {
	if err := rt.linkModule(m, 0); err != nil {
		return nil, err
	}
	cap := rt.newNativeCap()
	pend, err := rt.evaluateModule(m, 0)
	if err != nil {
		if !isCatchable(err) {
			return nil, err
		}
		rt.capRejectErr(cap, err)
		rt.markHandled(cap.p)
		return cap.p, err
	}
	ns := rt.moduleNamespace(m)
	if pend == nil {
		rt.capResolve(cap, ns.Value())
		return cap.p, nil
	}
	rt.performThen(pend, Undefined, Undefined, nil, func(v Value, rejected bool) error {
		if rejected {
			return rt.capReject(cap, v)
		}
		return rt.capResolve(cap, ns.Value())
	})
	return cap.p, nil
}

func (rt *Runtime) markHandled(p *Object) {
	if pr := promiseOf(p); pr != nil && !pr.handled {
		pr.handled = true
		rt.removePendingRejection(p)
	}
}

// hostLoad resolves and loads (or finds) a module.
func (rt *Runtime) hostLoad(specifier, referrer string, depth int) (*moduleRecord, error) {
	return rt.hostLoadTx(specifier, referrer, depth, nil)
}

func (rt *Runtime) hostLoadTx(specifier, referrer string, depth int, added *[]string) (*moduleRecord, error) {
	if rt.moduleHost == nil {
		return nil, rt.newError(TypeError, "Cannot import module '%s': module loading is not supported", specifier)
	}
	url, err := rt.moduleHost.ResolveModule(specifier, referrer)
	if err != nil {
		return nil, rt.hostError(err, "Failed to resolve module specifier '%s'", specifier)
	}
	if m := rt.modules[url]; m != nil {
		return m, nil
	}
	src, err := rt.moduleHost.LoadModule(url)
	if err != nil {
		return nil, rt.hostError(err, "Failed to load module '%s'", url)
	}
	return rt.moduleFromSourceTx(url, src, depth, added)
}

func (rt *Runtime) hostError(err error, format string, arg string) error {
	switch err.(type) {
	case *Exception, *InterruptedError, *SyntaxError:
		return err
	}
	return rt.newError(TypeError, format+": %v", arg, err)
}

// moduleFromSource parses and compiles a module and loads its
// dependencies.
func (rt *Runtime) moduleFromSource(url, src string, depth int) (*moduleRecord, error) {
	return rt.moduleFromSourceTx(url, src, depth, nil)
}

func (rt *Runtime) moduleFromSourceTx(url, src string, depth int, added *[]string) (*moduleRecord, error) {
	if m := rt.modules[url]; m != nil {
		return m, nil
	}
	if depth > maxModuleDepth {
		return nil, rt.newError(RangeError, "Module graph too deep")
	}
	if err := rt.checkInterrupt(); err != nil {
		return nil, err
	}
	rootTx := added == nil
	if rootTx {
		var tx []string
		added = &tx
	}
	endCompile := rt.beginCompile()
	source := rt.newSource(url, src)
	prog, err := syntax.ParseModule(source)
	if err != nil {
		endCompile()
		return nil, rt.convertCompileError(err)
	}
	code, err := compileModule(prog)
	endCompile()
	if err != nil {
		return nil, rt.convertCompileError(err)
	}
	m := &moduleRecord{url: url, info: prog.Module, code: code, requested: map[string]*moduleRecord{}}
	setModule(code, m)
	desc := code.moduleDesc
	m.env = newEnv(desc, nil)
	m.slotOf = make(map[string]int, len(desc.names))
	for i, n := range desc.names {
		m.slotOf[n] = i
	}
	// local exports of imported bindings are re-exports
	importOf := make(map[string]*syntax.ImportEntry, len(m.info.Imports))
	for i := range m.info.Imports {
		ie := &m.info.Imports[i]
		importOf[ie.LocalName] = ie
		if ie.ImportName == "*" {
			if m.nsImportOf == nil {
				m.nsImportOf = map[string]string{}
			}
			m.nsImportOf[ie.LocalName] = ie.Module
		}
	}
	m.localExportMap = make(map[string]syntax.ExportEntry, len(m.info.LocalExports))
	for _, e := range m.info.LocalExports {
		m.localExportMap[e.ExportName] = e
		if ie := importOf[e.LocalName]; ie != nil && ie.ImportName != "*" {
			m.indirect = append(m.indirect, syntax.ExportEntry{ExportName: e.ExportName, Module: ie.Module, ImportName: ie.ImportName, Pos: e.Pos})
		}
	}
	m.indirect = append(m.indirect, m.info.IndirectExports...)
	m.indirectMap = make(map[string]syntax.ExportEntry, len(m.indirect))
	for _, e := range m.indirect {
		if _, exists := m.indirectMap[e.ExportName]; !exists {
			m.indirectMap[e.ExportName] = e
		}
	}
	if rt.modules == nil {
		rt.modules = map[string]*moduleRecord{}
	}
	rt.modules[url] = m
	*added = append(*added, url)
	for _, req := range m.info.Requests {
		dep, err := rt.hostLoadTx(req.Specifier, url, depth+1, added)
		if err != nil {
			if rootTx {
				// Roll back every module inserted during this failed load graph so
				// cyclic siblings never remain cached pointing to an incomplete module.
				for _, u := range *added {
					delete(rt.modules, u)
				}
			}
			return nil, err
		}
		m.requested[req.Specifier] = dep
	}
	return m, nil
}

// compileModule compiles module code as the body of a synthetic function.
func compileModule(prog *syntax.Program) (fc *FuncCode, err error) {
	f := &syntax.Function{
		Span:         prog.Span,
		Body:         prog.Body,
		Strict:       true,
		Async:        prog.Module.HasTLA,
		SimpleParams: true,
		Source:       prog.Source,
		Kind:         syntax.FuncNormal,
	}
	an, err := analyzeModule(prog, f)
	if err != nil {
		return nil, err
	}
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(*syntax.Error); ok {
				err = e
				return
			}
			panic(r)
		}
	}()
	top := an.scopes[prog]
	c := newCompiler(an, nil, top.fs)
	c.strict = true
	c.scope = top
	code := c.compileFunction(f, "")
	code.source = prog.Source
	pruneLazy(an)
	return code, nil
}

func setModule(fc *FuncCode, m *moduleRecord) {
	fc.module = m
	for _, c := range fc.funcs {
		setModule(c, m)
	}
}

// ---- linking ----

func (rt *Runtime) linkModule(m *moduleRecord, depth int) error {
	if m == nil {
		return rt.newError(TypeError, "Module dependency missing")
	}
	switch m.status {
	case modLinking, modLinked, modEvaluating, modEvaluated:
		return m.linkErr
	}
	if depth > maxModuleDepth {
		return rt.newError(RangeError, "Module graph too deep")
	}
	if err := rt.checkInterrupt(); err != nil {
		return err
	}
	m.status = modLinking
	for _, req := range m.info.Requests {
		if err := rt.linkModule(m.requested[req.Specifier], depth+1); err != nil {
			m.linkErr = err
			return err
		}
	}
	m.imports = make([]importCell, len(m.info.Imports))
	for i, ie := range m.info.Imports {
		if i&255 == 255 {
			if err := rt.checkInterrupt(); err != nil {
				m.linkErr = err
				return err
			}
		}
		dep := m.requested[ie.Module]
		if ie.ImportName == "*" {
			m.imports[i] = importCell{ns: rt.moduleNamespace(dep)}
			continue
		}
		cell, ok, ambiguous := rt.resolveExport(dep, ie.ImportName, nil)
		if err := rt.checkInterrupt(); err != nil {
			m.linkErr = err
			return err
		}
		if !ok {
			m.linkErr = rt.linkError(m, ie.Pos, ie.Module, ie.ImportName, ambiguous)
			return m.linkErr
		}
		m.imports[i] = cell
	}
	// validate indirect exports
	for i, e := range m.indirect {
		if i&255 == 255 {
			if err := rt.checkInterrupt(); err != nil {
				m.linkErr = err
				return err
			}
		}
		if e.ImportName == "*" {
			continue
		}
		if _, ok, ambiguous := rt.resolveExport(m.requested[e.Module], e.ImportName, nil); !ok {
			if err := rt.checkInterrupt(); err != nil {
				m.linkErr = err
				return err
			}
			m.linkErr = rt.linkError(m, e.Pos, e.Module, e.ImportName, ambiguous)
			return m.linkErr
		}
	}
	// hoisted function declarations
	for _, mf := range m.code.moduleFuncs {
		m.env.slots[mf.slot] = rt.makeClosure(m.code.funcs[mf.fn], m.env, nil).Value()
	}
	m.status = modLinked
	return nil
}

func (rt *Runtime) linkError(m *moduleRecord, pos int, spec, name string, ambiguous bool) error {
	line, col := m.code.source.Position(pos)
	msg := "The requested module '" + spec + "' does not provide an export named '" + name + "'"
	if ambiguous {
		msg = "The requested module '" + spec + "' contains conflicting star exports for name '" + name + "'"
	}
	return &SyntaxError{Msg: msg, File: m.url, Line: line, Col: col, Value: rt.newErrorObject(SyntaxErrorKind, msg).Value()}
}

type resolveKey struct {
	m    *moduleRecord
	name string
}

// resolveExport implements ResolveExport. ok=false with ambiguous=false
// means not found.
func (rt *Runtime) resolveExport(m *moduleRecord, name string, set map[resolveKey]bool) (cell importCell, ok, ambiguous bool) {
	c, ok, amb, _, _ := rt.resolveExportRec(m, name, set, 0)
	return c, ok, amb
}

func (rt *Runtime) resolveExportRec(m *moduleRecord, name string, set map[resolveKey]bool, depth int) (cell importCell, ok, ambiguous, hitCycle, aborted bool) {
	if m == nil {
		return importCell{}, false, false, false, false
	}
	if m.exportCache != nil {
		if ce, hit := m.exportCache[name]; hit {
			return ce.cell, ce.ok, ce.ambiguous, false, false
		}
	}
	if depth > maxModuleDepth {
		return importCell{}, false, false, false, true
	}
	topLevel := set == nil
	if topLevel {
		set = map[resolveKey]bool{}
	}
	k := resolveKey{m, name}
	if set[k] {
		return importCell{}, false, false, true, false
	}
	if len(set) >= maxResolveExportVisits {
		return importCell{}, false, false, false, true
	}
	if len(set)&255 == 255 && rt.interruptFlag.Load() != 0 {
		return importCell{}, false, false, false, true
	}
	set[k] = true
	cache := func(c importCell, ok, amb, cyc bool) (importCell, bool, bool, bool, bool) {
		// Only cache when the result is complete and unaffected by an ancestor's
		// cycle set (top-level calls always start with an empty set).
		if (ok || amb) && (topLevel || !cyc) {
			if m.exportCache == nil {
				m.exportCache = map[string]cachedExport{}
			}
			m.exportCache[name] = cachedExport{cell: c, ok: ok, ambiguous: amb}
		}
		return c, ok, amb, cyc, false
	}
	if e, exists := m.localExportMap[name]; exists {
		if slot, ok := m.slotOf[e.LocalName]; ok {
			return cache(importCell{env: m.env, slot: slot}, true, false, false)
		}
		// a namespace import re-exported as a local binding
		if modSpec, ok := m.nsImportOf[e.LocalName]; ok {
			return cache(importCell{ns: rt.moduleNamespace(m.requested[modSpec])}, true, false, false)
		}
		// local export of an imported binding: handled via m.indirectMap
	}
	if e, exists := m.indirectMap[name]; exists {
		dep := m.requested[e.Module]
		if e.ImportName == "*" {
			return cache(importCell{ns: rt.moduleNamespace(dep)}, true, false, false)
		}
		c, ok, amb, cyc, ab := rt.resolveExportRec(dep, e.ImportName, set, depth+1)
		if ab {
			return importCell{}, false, false, cyc, true
		}
		return cache(c, ok, amb, cyc)
	}
	if name == "default" {
		return importCell{}, false, false, false, false
	}
	var star importCell
	found := false
	anyCycle := false
	for i, e := range m.info.StarExports {
		if i&255 == 255 && rt.interruptFlag.Load() != 0 {
			return importCell{}, false, false, anyCycle, true
		}
		c, ok, amb, cyc, ab := rt.resolveExportRec(m.requested[e.Module], name, set, depth+1)
		if ab {
			return importCell{}, false, false, anyCycle || cyc, true
		}
		if cyc {
			anyCycle = true
		}
		if amb {
			return cache(importCell{}, false, true, anyCycle)
		}
		if !ok {
			continue
		}
		if !found {
			star, found = c, true
		} else if star != c {
			return cache(importCell{}, false, true, anyCycle)
		}
	}
	return cache(star, found, false, anyCycle)
}

// exportedNames implements GetExportedNames.
func (rt *Runtime) exportedNames(m *moduleRecord, seen map[*moduleRecord]bool) []string {
	if m == nil || seen[m] {
		return nil
	}
	seen[m] = true
	var names []string
	for _, e := range m.info.LocalExports {
		names = append(names, e.ExportName)
	}
	for _, e := range m.info.IndirectExports {
		names = append(names, e.ExportName)
	}
	for _, e := range m.info.StarExports {
		for _, n := range rt.exportedNames(m.requested[e.Module], seen) {
			if n != "default" {
				names = append(names, n)
			}
		}
	}
	return names
}

// ---- namespace objects ----

type nsExotic struct {
	names []string // sorted by UTF-16 code units
	cells map[string]importCell
}

func (rt *Runtime) moduleNamespace(m *moduleRecord) *Object {
	if m.ns != nil {
		return m.ns
	}
	ex := &nsExotic{cells: map[string]importCell{}}
	o := &Object{shape: rt.emptyShape, class: classObject, flags: ofNonExtensible}
	o.setExotic(ex)
	m.ns = o
	o.setOwn(SymKey(SymToStringTag), String("Module"), 0)
	seen := map[string]bool{}
	for _, n := range rt.exportedNames(m, map[*moduleRecord]bool{}) {
		if seen[n] {
			continue
		}
		seen[n] = true
		if c, ok, _ := rt.resolveExport(m, n, nil); ok {
			ex.cells[n] = c
			ex.names = append(ex.names, n)
		}
	}
	sort.Slice(ex.names, func(i, j int) bool {
		return compareUnits(wtf8.ToUTF16(ex.names[i]), wtf8.ToUTF16(ex.names[j])) < 0
	})
	return o
}

func compareUnits(a, b []uint16) int {
	for i := 0; i < len(a) && i < len(b); i++ {
		if a[i] != b[i] {
			if a[i] < b[i] {
				return -1
			}
			return 1
		}
	}
	return len(a) - len(b)
}

func (n *nsExotic) lookup(rt *Runtime, k PropertyKey) (Value, bool, error) {
	if k.sym != nil {
		return Undefined, false, nil
	}
	c, ok := n.cells[k.name]
	if !ok {
		return Undefined, false, nil
	}
	v := c.get()
	if v.kind == kindEmpty {
		return Undefined, true, rt.referenceError("Cannot access '%s' before initialization", k.String())
	}
	return v, true, nil
}

func (n *nsExotic) getOwn(rt *Runtime, o *Object, k PropertyKey) (PropertyDescriptor, bool, error) {
	if k.sym != nil {
		d, ok := o.ordinaryGetOwn(k)
		return d, ok, nil
	}
	v, ok, err := n.lookup(rt, k)
	if !ok || err != nil {
		return PropertyDescriptor{}, false, err
	}
	return dataDesc(v, true, true, false), true, nil
}

func (n *nsExotic) defineOwn(rt *Runtime, o *Object, k PropertyKey, d PropertyDescriptor) (bool, error) {
	if k.sym != nil {
		return rt.ordinaryDefineOwn(o, k, d)
	}
	cur, ok, err := n.getOwn(rt, o, k)
	if err != nil || !ok {
		return false, err
	}
	if d.HasConfigurable && d.Configurable || d.HasEnumerable && !d.Enumerable || d.isAccessor() || d.HasWritable && !d.Writable {
		return false, nil
	}
	if d.HasValue {
		return sameValue(d.Value, cur.Value), nil
	}
	return true, nil
}

func (n *nsExotic) has(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	if k.sym != nil {
		_, ok := o.ordinaryGetOwn(k)
		return ok, nil
	}
	_, ok := n.cells[k.name]
	return ok, nil
}

func (n *nsExotic) get(rt *Runtime, o *Object, k PropertyKey, recv Value) (Value, error) {
	if k.sym != nil {
		d, ok := o.ordinaryGetOwn(k)
		if !ok {
			return Undefined, nil
		}
		return d.Value, nil
	}
	v, _, err := n.lookup(rt, k)
	return v, err
}

func (n *nsExotic) set(rt *Runtime, o *Object, k PropertyKey, v Value, recv Value) (bool, error) {
	return false, nil
}

func (n *nsExotic) del(rt *Runtime, o *Object, k PropertyKey) (bool, error) {
	if k.sym != nil {
		return o.ordinaryDelete(k), nil
	}
	_, ok := n.cells[k.name]
	return !ok, nil
}

func (n *nsExotic) keys(rt *Runtime, o *Object) ([]PropertyKey, error) {
	ks := make([]PropertyKey, 0, len(n.names)+1)
	for _, name := range n.names {
		ks = append(ks, PropertyKey{name: name})
	}
	for _, k := range o.ordinaryOwnKeys() {
		if k.sym != nil {
			ks = append(ks, k)
		}
	}
	return ks, nil
}

// ---- evaluation ----

// evaluateModule evaluates m after its dependencies. It returns a pending
// promise if evaluation awaits (top-level await somewhere in the graph).
func (rt *Runtime) evaluateModule(m *moduleRecord, depth int) (*Object, error) {
	switch m.status {
	case modEvaluated:
		if m.evalErr != nil {
			return nil, m.evalErr
		}
		if !m.done {
			return m.pending, nil
		}
		return nil, nil
	case modEvaluating:
		return nil, nil // cycle
	}
	if depth > maxModuleDepth {
		return nil, rt.newError(RangeError, "Module graph too deep")
	}
	m.status = modEvaluating
	var waits []*Object
	for _, req := range m.info.Requests {
		p, err := rt.evaluateModule(m.requested[req.Specifier], depth+1)
		if err != nil {
			if isCatchable(err) {
				m.status, m.evalErr, m.done = modEvaluated, err, true
			} else {
				m.status = modLinked
			}
			return nil, err
		}
		if p != nil {
			waits = append(waits, p)
		}
	}
	if len(waits) == 0 {
		return rt.runModuleBody(m)
	}
	// wait for asynchronous dependencies, then run the body
	m.status = modEvaluated
	cap := rt.newNativeCap()
	m.pending = cap.p
	remaining := len(waits)
	failed := false
	for _, w := range waits {
		rt.performThen(w, Undefined, Undefined, nil, func(v Value, rejected bool) error {
			if failed {
				return nil
			}
			if rejected {
				failed = true
				m.evalErr, m.done = rt.makeException(v), true
				rt.capReject(cap, v)
				rt.markHandled(cap.p)
				return nil
			}
			remaining--
			if remaining > 0 {
				return nil
			}
			m.status = modEvaluating
			p, err := rt.runModuleBody(m)
			if err != nil {
				if !isCatchable(err) {
					return err
				}
				rt.capRejectErr(cap, err)
				rt.markHandled(cap.p)
				return nil
			}
			if p == nil {
				return rt.capResolve(cap, Undefined)
			}
			m.done = false
			m.pending = cap.p
			rt.performThen(p, Undefined, Undefined, nil, func(v Value, rejected bool) error {
				if rejected {
					rt.capReject(cap, v)
					rt.markHandled(cap.p)
					return nil
				}
				return rt.capResolve(cap, Undefined)
			})
			return nil
		})
	}
	return cap.p, nil
}

// runModuleBody executes the module's code.
func (rt *Runtime) runModuleBody(m *moduleRecord) (*Object, error) {
	fn := rt.makeClosure(m.code, m.env, nil)
	res, err := rt.call(fn, Undefined, nil)
	m.status = modEvaluated
	if err != nil {
		if isCatchable(err) {
			m.evalErr, m.done = err, true
		} else {
			m.status = modLinked
		}
		return nil, err
	}
	if !m.code.isAsync {
		m.done = true
		return nil, nil
	}
	p := res.Object()
	switch st, v := rt.PromiseState(p); st {
	case "fulfilled":
		m.done = true
		return nil, nil
	case "rejected":
		rt.markHandled(p)
		m.evalErr, m.done = rt.makeException(v), true
		return nil, m.evalErr
	}
	m.pending = p
	rt.performThen(p, Undefined, Undefined, nil, func(v Value, rejected bool) error {
		m.done = true
		if rejected {
			m.evalErr = rt.makeException(v)
		}
		return nil
	})
	return p, nil
}

// ---- import() and import.meta ----

// dynamicImport implements import(specifier).
func (rt *Runtime) dynamicImport(code *FuncCode, spec, options Value) Value {
	cap := rt.newNativeCap()
	referrer := codeReferrer(code)
	s, err := rt.toString(spec)
	if err == nil && options.kind != KindUndefined && options.kind != KindObject {
		err = rt.newError(TypeError, "The second argument of import() must be an object")
	}
	if err != nil {
		rt.capRejectErr(cap, err)
		return cap.promise
	}
	specifier := s.GoString()
	load := func() error {
		m, err := rt.hostLoadTx(specifier, referrer, 0, nil)
		if err == nil {
			err = rt.linkModule(m, 0)
		}
		var pend *Object
		if err == nil {
			pend, err = rt.evaluateModule(m, 0)
		}
		if err != nil {
			if !isCatchable(err) {
				if _, ok := err.(*SyntaxError); !ok {
					return err
				}
				err = rt.syntaxErrorValue(err.(*SyntaxError))
			}
			return rt.capRejectErr(cap, err)
		}
		ns := rt.moduleNamespace(m)
		if pend == nil {
			return rt.capResolve(cap, ns.Value())
		}
		rt.performThen(pend, Undefined, Undefined, nil, func(v Value, rejected bool) error {
			if rejected {
				return rt.capReject(cap, v)
			}
			return rt.capResolve(cap, ns.Value())
		})
		return nil
	}
	rt.enqueue(func() error {
		// HostLoadImportedModule is asynchronous: with a host that can
		// fetch ahead, the graph is fetched while the event loop runs
		// and loaded (from the host's cache) in a later job
		if ah, ok := rt.moduleHost.(AsyncModuleHost); ok {
			if url, err := rt.moduleHost.ResolveModule(specifier, referrer); err == nil && rt.modules[url] == nil {
				if ah.PrefetchModule(url, func() { rt.enqueue(load) }) {
					return nil
				}
			}
		}
		return load()
	})
	return cap.promise
}

// codeReferrer is the URL import() in code resolves against: its module's,
// the creating script's or module's for eval and Function code (HTML: the
// active script, which ECMA-262 CreateDynamicFunction and PerformEval
// record as [[ScriptOrModule]]), else its own script's name.
func codeReferrer(code *FuncCode) string {
	switch {
	case code == nil:
		return ""
	case code.module != nil:
		return code.module.url
	case code.unit != nil && code.unit.referrer != "":
		return code.unit.referrer
	case code.source != nil:
		return code.source.Name
	}
	return ""
}

// activeReferrer is codeReferrer of the running code (the caller of eval
// or of the Function constructor); "" with no script on the stack.
func (rt *Runtime) activeReferrer() string {
	if n := len(rt.vm.frames); n > 0 {
		return codeReferrer(rt.vm.frames[n-1].code)
	}
	return ""
}

// syntaxErrorValue converts a compile-time SyntaxError into a throwable
// SyntaxError exception.
func (rt *Runtime) syntaxErrorValue(se *SyntaxError) error {
	return rt.syntaxErrorException(se)
}

func (rt *Runtime) importMeta(code *FuncCode) Value {
	m := code.module
	if m == nil {
		return Undefined
	}
	if m.meta == nil {
		o := rt.newObjectProto(nil)
		o.setOwn(wkey("url"), String(m.url), pWritable|pEnumerable|pConfigurable)
		m.meta = o
	}
	return m.meta.Value()
}
