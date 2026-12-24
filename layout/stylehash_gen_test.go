package layout

import (
	"bytes"
	"flag"
	"fmt"
	"go/format"
	"math/rand"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"

	"browser/css"
	"browser/dom"
	"browser/html"
	"browser/style"
)

// hashTestNext is the next element after n in document order.
func hashTestNext(n *dom.Node) *dom.Node {
	for {
		if n.FirstChild != nil {
			n = n.FirstChild
		} else {
			for n != nil && n.NextSibling == nil {
				n = n.Parent
			}
			if n == nil {
				return nil
			}
			n = n.NextSibling
		}
		if n.Type == dom.ElementNode {
			return n
		}
	}
}

// stylehash_gen.go is generated from the computed style types by this
// test: styleHash and the filter hash of hashItem walk the values with
// plain Go code instead of reflection (hashReflect was most of the band
// hashing time on pages that restyle while loading). The generated code
// writes exactly the words hashReflect writes and counts the same steps,
// so hashes are bit-identical. After changing the computed style types
// (or geometryOnly), regenerate it:
//
//	go test ./layout -run TestStyleHashGenerated -gen-stylehash
//
// Until then styleHash notices the stale signature and uses reflection.
var genStyleHash = flag.Bool("gen-stylehash", false, "rewrite stylehash_gen.go")

type hashGen struct {
	names     map[reflect.Type]string
	queue     []reflect.Type
	funcs     bytes.Buffer
	imports   map[string]bool
	zeroTypes []string // expressions of the unexported field types hashed as zero values
	fallback  map[string]bool
}

// ifaceImpls lists the dynamic types generated code hashes without
// reflection for an interface type (others use hashReflect).
var ifaceImpls = map[reflect.Type][]reflect.Type{
	reflect.TypeOf((*css.Image)(nil)).Elem(): {
		reflect.TypeOf((*css.URLImage)(nil)), reflect.TypeOf((*css.LinearGradient)(nil)),
		reflect.TypeOf((*css.RadialGradient)(nil)), reflect.TypeOf((*css.ConicGradient)(nil)),
		reflect.TypeOf((*css.ImageSet)(nil)), reflect.TypeOf((*css.ColorImage)(nil)),
	},
}

// typeNameable reports whether generated code in package layout can
// spell t.
func typeNameable(t reflect.Type) bool {
	if t.Name() != "" {
		return t.PkgPath() == "" || isExported(t.Name())
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Pointer:
		return typeNameable(t.Elem())
	case reflect.Map:
		return typeNameable(t.Key()) && typeNameable(t.Elem())
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			if !t.Field(i).IsExported() || !typeNameable(t.Field(i).Type) {
				return false
			}
		}
		return true
	case reflect.Interface:
		return t.NumMethod() == 0
	}
	return true
}

func isExported(s string) bool { return s != "" && strings.ToUpper(s[:1]) == s[:1] }

func leafKind(k reflect.Kind) bool {
	switch k {
	case reflect.Bool, reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr,
		reflect.Float32, reflect.Float64, reflect.String:
		return true
	}
	return false
}

func (g *hashGen) typeName(t reflect.Type) string {
	g.collectImports(t, map[reflect.Type]bool{})
	return t.String()
}

func (g *hashGen) collectImports(t reflect.Type, seen map[reflect.Type]bool) {
	if seen[t] {
		return
	}
	seen[t] = true
	if t.Name() != "" {
		if p := t.PkgPath(); p != "" && p != "browser/layout" {
			g.imports[p] = true
		}
		return
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array, reflect.Pointer, reflect.Chan:
		g.collectImports(t.Elem(), seen)
	case reflect.Map:
		g.collectImports(t.Key(), seen)
		g.collectImports(t.Elem(), seen)
	case reflect.Struct:
		for i := 0; i < t.NumField(); i++ {
			g.collectImports(t.Field(i).Type, seen)
		}
	}
}

func (g *hashGen) funcFor(t reflect.Type) string {
	if n, ok := g.names[t]; ok {
		return n
	}
	n := fmt.Sprintf("hsg%d", len(g.names))
	g.names[t] = n
	g.queue = append(g.queue, t)
	return n
}

func (g *hashGen) reflectVisit(x string, t reflect.Type, d string) string {
	g.fallback[t.String()] = true
	return "hashReflect(h, reflect.ValueOf(&" + x + ").Elem(), " + d + ")\n"
}

// zeroable reports whether the unexported fields of struct t can be
// hashed as zero values: t is comparable and has exported fields to
// rebuild it from.
func zeroable(t reflect.Type) bool {
	if !t.Comparable() || t.Name() == "" || !isExported(t.Name()) {
		return false
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if f.IsExported() && !typeNameable(f.Type) {
			return false
		}
	}
	return true
}

// visit returns statements hashing the addressable expression x of type t
// at depth d (a Go expression), as hashReflect(h, x, d) does.
func (g *hashGen) visit(x string, t reflect.Type, d string) string {
	k := t.Kind()
	switch {
	case leafKind(k):
		s := "h.steps++\n"
		switch k {
		case reflect.Bool:
			s += "if " + x + " {\nh.wb(1)\n} else {\nh.wb(0)\n}\n"
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			s += "h.wu(uint64(int64(" + x + ")))\n"
		case reflect.Float32, reflect.Float64:
			s += "writeF(h, float64(" + x + "))\n"
		case reflect.String:
			s += "h.wu(uint64(len(" + x + ")))\nh.ws(string(" + x + "))\n"
		default:
			s += "h.wu(uint64(" + x + "))\n"
		}
		return s
	case k == reflect.Slice && !typeNameable(t):
		// nil and empty without reflection
		return "if len(" + x + ") == 0 {\nh.steps++\nif " + x + " == nil {\nh.wb(0xfe)\n} else {\nh.wu(0)\n}\n} else {\n" + g.reflectVisit(x, t, d) + "}\n"
	case k == reflect.Struct && typeNameable(t) || k == reflect.Array || k == reflect.Slice || k == reflect.Pointer || k == reflect.Interface:
		if !typeNameable(t) {
			return g.reflectVisit(x, t, d)
		}
		return g.funcFor(t) + "(h, &" + x + ", " + d + ")\n"
	case k == reflect.Struct:
		if t.Name() == "" || !isExported(t.Name()) {
			return g.reflectVisit(x, t, d)
		}
		return g.funcFor(t) + "(h, &" + x + ", " + d + ")\n"
	}
	// maps, functions, channels, complex numbers: counted, not hashed
	return "h.steps++\n"
}

func (g *hashGen) body(t reflect.Type) string {
	var b strings.Builder
	head := "h.steps++\nif depth > reflectMaxDepth || h.steps > reflectBudget {\nh.over = true\nreturn\n}\n"
	deep := "if depth >= reflectMaxDepth {\nh.over = true\nreturn\n}\n"
	switch t.Kind() {
	case reflect.Struct:
		zero := false
		for i := 0; i < t.NumField(); i++ {
			if !t.Field(i).IsExported() {
				zero = true
			}
		}
		if zero {
			if !zeroable(t) {
				g.fallback[t.String()] = true
				return "hashReflect(h, reflect.ValueOf(v).Elem(), depth)\n"
			}
			// the unexported fields are zero when v equals the value
			// rebuilt from its exported fields
			var lit []string
			for i := 0; i < t.NumField(); i++ {
				if f := t.Field(i); f.IsExported() {
					lit = append(lit, f.Name+": v."+f.Name)
				}
			}
			b.WriteString("if *v != (" + g.typeName(t) + "{" + strings.Join(lit, ", ") + "}) {\nhashReflect(h, reflect.ValueOf(v).Elem(), depth)\nreturn\n}\n")
		}
		b.WriteString(head)
		if t.NumField() > 0 {
			b.WriteString(deep)
		}
		for i := 0; i < t.NumField(); i++ {
			f := t.Field(i)
			if !f.IsExported() {
				fmt.Fprintf(&b, "hashZeroField(h, %d, depth+1)\n", len(g.zeroTypes))
				g.zeroTypes = append(g.zeroTypes, fmt.Sprintf("reflect.TypeOf(%s{}).Field(%d).Type", g.typeName(t), i))
				continue
			}
			b.WriteString(g.visit("v."+f.Name, f.Type, "depth+1"))
		}
	case reflect.Array:
		b.WriteString(head)
		if t.Len() > 0 {
			b.WriteString(deep)
			b.WriteString("for i := range v {\n" + g.visit("v[i]", t.Elem(), "depth+1") + "}\n")
		}
	case reflect.Slice:
		b.WriteString(head)
		b.WriteString("if *v == nil {\nh.wb(0xfe)\nreturn\n}\n")
		if t.Elem().Kind() == reflect.Uint8 {
			b.WriteString("h.wu(uint64(len(*v)))\nwsBytes(h, *v)\n")
			break
		}
		b.WriteString("h.wu(uint64(len(*v)))\nif len(*v) == 0 {\nreturn\n}\n" + deep)
		b.WriteString("for i := range *v {\nif h.steps > reflectBudget {\nh.over = true\nreturn\n}\n" + g.visit("(*v)[i]", t.Elem(), "depth+1") + "}\n")
	case reflect.Pointer:
		b.WriteString(head)
		b.WriteString("if *v == nil {\nh.wb(0xfd)\nreturn\n}\n" + deep)
		b.WriteString(g.visit("(**v)", t.Elem(), "depth+1"))
	case reflect.Interface:
		b.WriteString(head)
		b.WriteString("if *v == nil {\nh.wb(0xfc)\nreturn\n}\n")
		impls := ifaceImpls[t]
		if len(impls) > 0 {
			b.WriteString(deep)
			b.WriteString("switch x := (*v).(type) {\n")
			for _, it := range impls {
				fmt.Fprintf(&b, "case %s:\nh.ws(%q)\n%s", g.typeName(it), it.String(), g.visit("x", it, "depth+1"))
			}
			b.WriteString("default:\n")
		}
		b.WriteString("e := reflect.ValueOf(*v)\nh.ws(e.Type().String())\nhashReflect(h, e, depth+1)\n")
		if len(impls) > 0 {
			b.WriteString("}\n")
		}
	}
	return b.String()
}

func generateStyleHash() []byte {
	g := &hashGen{names: map[reflect.Type]string{}, imports: map[string]bool{"reflect": true, "browser/css": true}, fallback: map[string]bool{}}
	var top strings.Builder
	useRV := false
	for _, p := range stylePlan() {
		fs := planFields(p)
		f := fs[len(fs)-1]
		if !f.IsExported() {
			// a few scalars: read with reflection
			x := "rv"
			for i, gf := range fs {
				x += fmt.Sprintf(".Field(%d)", p[i])
				if gf.Type.Kind() == reflect.Pointer && i < len(fs)-1 {
					x += ".Elem()"
				}
			}
			fmt.Fprintf(&top, "hashReflect(h, %s, 2)\n", x)
			useRV = true
			continue
		}
		x := "cs"
		for _, gf := range fs {
			x += "." + gf.Name
		}
		top.WriteString(g.visit(x, f.Type, "2"))
	}
	filt := g.funcFor(reflect.TypeOf([]css.FilterFunc(nil)))
	for len(g.queue) > 0 {
		t := g.queue[0]
		g.queue = g.queue[1:]
		fmt.Fprintf(&g.funcs, "\nfunc %s(h *hasher, v *%s, depth int) {\n%s}\n", g.names[t], g.typeName(t), g.body(t))
	}
	var b bytes.Buffer
	b.WriteString("// Code generated by TestStyleHashGenerated (go test ./layout -run TestStyleHashGenerated -gen-stylehash); DO NOT EDIT.\n\npackage layout\n\nimport (\n")
	var imps []string
	for p := range g.imports {
		imps = append(imps, p)
	}
	sort.Strings(imps)
	for _, p := range imps {
		fmt.Fprintf(&b, "\t%q\n", p)
	}
	b.WriteString(")\n\n")
	fmt.Fprintf(&b, "const styleHashGenSig = %#x\n\n", styleHashSignature())
	var fb []string
	for n := range g.fallback {
		fb = append(fb, n)
	}
	sort.Strings(fb)
	fmt.Fprintf(&b, "// Types hashed with reflection: %s.\n\n", strings.Join(fb, ", "))
	b.WriteString("// hashZeroTypes are the unexported field types hashZeroField hashes\n// (zero values).\nfunc hashZeroTypes() []reflect.Type {\n\treturn []reflect.Type{\n")
	for _, z := range g.zeroTypes {
		b.WriteString("\t\t" + z + ",\n")
	}
	b.WriteString("\t}\n}\n\n")
	b.WriteString("// styleHashGen is hashReflect over the stylePlan fields of cs (depth 2).\nfunc styleHashGen(h *hasher, cs *css.ComputedStyle) {\n")
	if useRV {
		b.WriteString("rv := reflect.ValueOf(cs).Elem()\n")
	}
	b.WriteString(top.String())
	b.WriteString("}\n\n// filtersHashGen is hashReflect(h, reflect.ValueOf(*f), 0).\nfunc filtersHashGen(h *hasher, f *[]css.FilterFunc) {\n\t" + filt + "(h, f, 0)\n}\n")
	b.Write(g.funcs.Bytes())
	out, err := format.Source(b.Bytes())
	if err != nil {
		panic(fmt.Sprintf("%v\n%s", err, b.Bytes()))
	}
	return out
}

func TestStyleHashGenerated(t *testing.T) {
	want := generateStyleHash()
	if *genStyleHash {
		if err := os.WriteFile("stylehash_gen.go", want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile("stylehash_gen.go")
	if err != nil || !bytes.Equal(got, want) {
		t.Fatalf("stylehash_gen.go is stale (styleHash falls back to reflection): run go test ./layout -run TestStyleHashGenerated -gen-stylehash")
	}
	if !styleHashGenOK() {
		t.Fatalf("generated signature does not match the style types")
	}
}

// styleHashReflect is styleHash's word stream computed with reflection
// (the implementation the generated code replaced).
func styleHashReflect(cs *css.ComputedStyle) (uint64, bool) {
	var h hasher
	h.reset()
	v0 := reflect.ValueOf(cs).Elem()
	for _, path := range stylePlan() {
		hashReflect(&h, planField(v0, path), 2)
	}
	return h.Sum64(), h.over
}

func styleHashGenerated(cs *css.ComputedStyle) (uint64, bool) {
	if !styleHashGenOK() {
		panic("stylehash_gen.go is stale")
	}
	var h hasher
	h.reset()
	styleHashGen(&h, cs)
	if h.steps > reflectBudget {
		h.over = true
	}
	return h.Sum64(), h.over
}

// randomize sets random values in v (depth bounded), returning whether
// anything was set.
func randomize(rng *rand.Rand, v reflect.Value, depth int) bool {
	if depth > 6 || !v.CanSet() {
		return false
	}
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(rng.Intn(2) == 0)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(int64(rng.Intn(7)) - 3)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64, reflect.Uintptr:
		v.SetUint(uint64(rng.Intn(5)))
	case reflect.Float32, reflect.Float64:
		fs := []float64{0, 1, -1, 0.5, 12, 1e300}
		v.SetFloat(fs[rng.Intn(len(fs))])
	case reflect.String:
		ss := []string{"", "a", "serif", "longer string value", "x"}
		v.SetString(ss[rng.Intn(len(ss))])
	case reflect.Struct:
		ok := false
		for i := 0; i < v.NumField(); i++ {
			if rng.Intn(3) == 0 {
				ok = randomize(rng, v.Field(i), depth+1) || ok
			}
		}
		return ok
	case reflect.Array:
		if v.Len() == 0 {
			return false
		}
		return randomize(rng, v.Index(rng.Intn(v.Len())), depth+1)
	case reflect.Slice:
		switch rng.Intn(4) {
		case 0:
			v.Set(reflect.Zero(v.Type()))
		case 1:
			v.Set(reflect.MakeSlice(v.Type(), 0, 0))
		default:
			n := rng.Intn(4)
			s := reflect.MakeSlice(v.Type(), n, n)
			for i := 0; i < n; i++ {
				randomize(rng, s.Index(i), depth+1)
			}
			v.Set(s)
		}
	case reflect.Pointer:
		if rng.Intn(3) == 0 {
			v.Set(reflect.Zero(v.Type()))
		} else {
			p := reflect.New(v.Type().Elem())
			if !v.IsNil() {
				p.Elem().Set(v.Elem())
			}
			randomize(rng, p.Elem(), depth+1)
			v.Set(p)
		}
	default:
		return false
	}
	return true
}

func randomStyle(rng *rand.Rand, base *css.ComputedStyle) *css.ComputedStyle {
	c := base.Clone() // (its own groups)
	v := reflect.ValueOf(c).Elem()
	for k := rng.Intn(12); k >= 0; k-- {
		grp := styleGroup(v, rng.Intn(2)) // InheritedStyle or ResetStyle
		i := rng.Intn(grp.NumField())
		f := grp.Field(i)
		if grp.Type().Field(i).Anonymous && f.Kind() == reflect.Pointer {
			// a sub-group of ResetStyle (never nil): one of its fields
			if f.IsNil() {
				continue
			}
			f = f.Elem()
			f = f.Field(rng.Intn(f.NumField()))
		}
		randomize(rng, f, 0)
	}
	if rng.Intn(4) == 0 {
		rv := reflect.ValueOf(&c.RareResetStyle).Elem()
		randomize(rng, rv, 0)
	}
	return c
}

// The generated hash is the reflective one, bit for bit, over random
// styles; so equal hashes mean exactly what they meant before.
func TestStyleHashGenMatchesReflect(t *testing.T) {
	if !styleHashGenOK() {
		t.Skip("stylehash_gen.go is stale (TestStyleHashGenerated)")
	}
	rng := rand.New(rand.NewSource(7))
	bases := []*css.ComputedStyle{css.InitialStyle()}
	// real styles of a page too
	doc := html.ParseString(cardsPage(5)+`<p style="filter:blur(2px) drop-shadow(1px 2px 3px red);transform:rotate(3deg);clip-path:circle(40%);background:linear-gradient(red,blue),url(x.png);box-shadow:0 0 3px #000;mask:url(m.svg)">x</p><p style="color:oklch(50% 0.1 200);background-color:color(display-p3 1 0 0);border-color:color-mix(in srgb, currentcolor 30%, red);outline:2px solid lab(50 20 30);text-decoration:underline wavy hsl(10 50% 50% / .5);list-style-image:linear-gradient(red,blue);background-image:radial-gradient(red,blue),conic-gradient(red,blue),image-set(url(a.png) 1x)">y</p>`, html.ParseOptions{})
	r := style.NewResolver(doc)
	for n := doc.DocumentElement(); n != nil; n = hashTestNext(n) {
		if cs := r.Style(n); cs != nil {
			bases = append(bases, cs)
		}
	}
	seen := map[uint64]uint64{}
	for i := 0; i < 20000; i++ {
		cs := randomStyle(rng, bases[rng.Intn(len(bases))])
		h1, o1 := styleHashReflect(cs)
		h2, o2 := styleHashGenerated(cs)
		if o1 != o2 || !o1 && h1 != h2 {
			t.Fatalf("style %d: reflect %x over=%v, generated %x over=%v", i, h1, o1, h2, o2)
		}
		seen[h1]++
	}
	if len(seen) < 1000 {
		t.Fatalf("random styles too similar: %d distinct hashes", len(seen))
	}
	// equality: copies hash equal, any hashed field change differs
	for _, b := range bases {
		c := *b
		h1, _ := styleHashGenerated(b)
		h2, _ := styleHashGenerated(&c)
		if h1 != h2 {
			t.Fatalf("copy hashes differ")
		}
	}
	// filters
	for i := 0; i < 2000; i++ {
		var fs []css.FilterFunc
		randomize(rng, reflect.ValueOf(&fs).Elem(), 0)
		var a, b hasher
		a.reset()
		b.reset()
		hashReflect(&a, reflect.ValueOf(fs), 0)
		filtersHashGen(&b, &fs)
		if b.steps > reflectBudget {
			b.over = true
		}
		if a.over != b.over || !a.over && a.Sum64() != b.Sum64() {
			t.Fatalf("filters %d differ", i)
		}
	}
}

// Values past the depth and step bounds are marked over by both.
func TestStyleHashGenBounds(t *testing.T) {
	if !styleHashGenOK() {
		t.Skip("stale")
	}
	cs := *css.InitialStyle()
	big := make([]string, reflectBudget+10)
	cs.FontFamily = big // geometry only: not hashed; use a hashed slice field instead
	v := reflect.ValueOf(&cs).Elem()
	set := false
	for _, p := range stylePlan() {
		f := planField(v, p)
		if f.Kind() == reflect.Slice && f.Type().Elem().Kind() == reflect.Struct && f.CanSet() {
			f.Set(reflect.MakeSlice(f.Type(), reflectBudget/2, reflectBudget/2))
			set = true
			break
		}
	}
	if !set {
		t.Skip("no hashed slice of structs")
	}
	_, o1 := styleHashReflect(&cs)
	_, o2 := styleHashGenerated(&cs)
	if !o1 || !o2 {
		t.Fatalf("over: reflect %v generated %v", o1, o2)
	}
}

func BenchmarkStyleHash(b *testing.B) {
	doc := html.ParseString(cardsPage(20), html.ParseOptions{})
	r := style.NewResolver(doc)
	var styles []*css.ComputedStyle
	for n := doc.DocumentElement(); n != nil; n = hashTestNext(n) {
		if cs := r.Style(n); cs != nil {
			styles = append(styles, cs)
		}
	}
	for _, mode := range []string{"reflect", "generated"} {
		b.Run(mode, func(b *testing.B) {
			for i := 0; i < b.N; i++ {
				cs := styles[i%len(styles)]
				if mode == "reflect" {
					styleHashReflect(cs)
				} else {
					styleHashGenerated(cs)
				}
			}
		})
	}
}
