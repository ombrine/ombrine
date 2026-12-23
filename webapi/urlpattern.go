package webapi

// URLPattern (URL Pattern Standard), including the tentative
// URLPattern.compareComponent and URLPattern.prototype.generate. The
// algorithms live in internal/urlpattern; this file only converts WebIDL
// values. Exposed on Window and Worker (installNetwork runs in both).

import (
	"strings"
	"unicode/utf8"

	"browser/internal/urlpattern"
	"browser/js"
)

// urlPatternHost is the host of a URLPattern object.
type urlPatternHost struct {
	p *urlpattern.Pattern
}

// maxGenerateGroups bounds the record passed to generate().
const maxGenerateGroups = 1 << 16

// usvString converts a JS string (WTF-8: lone surrogates are 3-byte
// sequences ED A0..BF xx) to a scalar value string, replacing each lone
// surrogate and each other invalid byte with U+FFFD (WebIDL USVString).
func usvString(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c == 0xED && i+2 < len(s) && s[i+1] >= 0xA0 && s[i+1] <= 0xBF && s[i+2] >= 0x80 && s[i+2] <= 0xBF {
			b.WriteRune(utf8.RuneError)
			i += 3
			continue
		}
		r, n := utf8.DecodeRuneInString(s[i:])
		b.WriteRune(r)
		i += n
	}
	return b.String()
}

func (c *Call) usv(v js.Value) string { return usvString(c.W.toStr(v)) }

// patternInit converts a value to a URLPatternInit dictionary
// (undefined/null: empty; other non-objects: TypeError).
func (c *Call) patternInit(v js.Value) urlpattern.Init {
	in := urlpattern.Init{}
	if v.IsNullish() {
		return in
	}
	o := v.Object()
	if o == nil {
		c.TypeError("Failed to convert value to 'URLPatternInit'.")
	}
	for _, k := range urlpattern.InitMembers {
		m := c.Get(o, k)
		if !m.IsUndefined() {
			in[k] = c.usv(m)
		}
	}
	return in
}

// patternInput converts a (USVString or URLPatternInit) union.
func (c *Call) patternInput(v js.Value) urlpattern.Input {
	if v.IsNullish() || v.IsObject() {
		return urlpattern.Input{IsInit: true, Init: c.patternInit(v)}
	}
	return urlpattern.Input{Str: c.usv(v)}
}

// patternOptions converts a URLPatternOptions dictionary.
func (c *Call) patternOptions(v js.Value) urlpattern.Options {
	var opts urlpattern.Options
	if v.IsNullish() {
		return opts
	}
	o := v.Object()
	if o == nil {
		c.TypeError("Failed to convert value to 'URLPatternOptions'.")
	}
	opts.IgnoreCase = c.RT.ToBoolean(c.Get(o, "ignoreCase"))
	return opts
}

// patternComponent converts a URLPatternComponent enum value.
func (c *Call) patternComponent(v js.Value) int {
	s := c.W.toStr(v)
	i := urlpattern.ComponentIndex(s)
	if i < 0 {
		c.TypeError("The provided value '%s' is not a valid enum value of type URLPatternComponent.", s)
	}
	return i
}

func (w *Window) newPatternInitObject(in urlpattern.Init) js.Value {
	o := w.rt.NewObject()
	for _, k := range urlpattern.InitMembers {
		if v, ok := in[k]; ok {
			o.DefineDataProperty(k, js.String(v), true, true, true)
		}
	}
	return o.Value()
}

func (w *Window) newPatternResult(r *urlpattern.Result) js.Value {
	res := w.rt.NewObject()
	inputs := make([]js.Value, len(r.Inputs))
	for i, in := range r.Inputs {
		if in.IsInit {
			inputs[i] = w.newPatternInitObject(in.Init)
		} else {
			inputs[i] = js.String(in.Str)
		}
	}
	res.DefineDataProperty("inputs", w.rt.NewArray(inputs...).Value(), true, true, true)
	for i, name := range urlpattern.ComponentNames() {
		cr := r.Components[i]
		co := w.rt.NewObject()
		co.DefineDataProperty("input", js.String(cr.Input), true, true, true)
		groups := w.rt.NewObject()
		for _, g := range cr.Groups {
			v := js.Undefined
			if g.Matched {
				v = js.String(g.Value)
			}
			groups.DefineDataProperty(g.Name, v, true, true, true)
		}
		co.DefineDataProperty("groups", groups.Value(), true, true, true)
		res.DefineDataProperty(name, co.Value(), true, true, true)
	}
	return res.Value()
}

func (w *Window) installURLPattern() {
	cl := w.DefineClass("URLPattern", "", func(c *Call) js.Value {
		var (
			input   urlpattern.Input
			base    string
			hasBase bool
			opts    urlpattern.Options
		)
		// Overload resolution: (input, baseURL, options) or (input, options).
		switch {
		case len(c.Args) >= 3:
			input = c.patternInput(c.Arg(0))
			base, hasBase = c.usv(c.Arg(1)), true
			opts = c.patternOptions(c.Arg(2))
		case len(c.Args) == 2 && !c.Arg(1).IsNullish() && !c.Arg(1).IsObject():
			input = c.patternInput(c.Arg(0))
			base, hasBase = c.usv(c.Arg(1)), true
		default:
			input = c.patternInput(c.Arg(0))
			opts = c.patternOptions(c.Arg(1))
		}
		var (
			p   *urlpattern.Pattern
			err error
		)
		opts.Interrupt = w.hostInterrupted // Stop / script time limit (hostinterrupt.go)
		if input.IsInit {
			if hasBase {
				c.TypeError("Failed to construct 'URLPattern': a baseURL must not be provided with a URLPatternInit input.")
			}
			p, err = urlpattern.NewFromInit(input.Init, opts)
		} else {
			p, err = urlpattern.NewFromString(input.Str, base, hasBase, opts)
		}
		if err != nil {
			c.TypeError("Failed to construct 'URLPattern': %s", err.Error())
		}
		c.This.Object().SetHost(&urlPatternHost{p: p})
		return js.Undefined
	}, 0)
	ph := func(c *Call) *urlpattern.Pattern { return HostAs[*urlPatternHost](c).p }
	match := func(c *Call) *urlpattern.Result {
		p := ph(c)
		input := c.patternInput(c.Arg(0))
		base, hasBase := "", c.Has(1)
		if hasBase {
			base = c.usv(c.Arg(1))
		}
		r, err := p.Match(input, base, hasBase)
		if err != nil {
			c.TypeError("%s", err.Error())
		}
		return r
	}
	cl.Method("test", 0, func(c *Call) js.Value { return Bool(match(c) != nil) })
	cl.Method("exec", 0, func(c *Call) js.Value {
		r := match(c)
		if r == nil {
			return js.Null
		}
		return w.newPatternResult(r)
	})
	for i, name := range urlpattern.ComponentNames() {
		cl.Getter(name, func(c *Call) js.Value { return Str(ph(c).PatternString(i)) })
	}
	cl.Getter("hasRegExpGroups", func(c *Call) js.Value { return Bool(ph(c).HasRegExpGroups()) })
	cl.Method("generate", 2, func(c *Call) js.Value {
		p := ph(c)
		c.Need(2)
		comp := c.patternComponent(c.Arg(0))
		o := c.Arg(1).Object()
		if o == nil {
			c.TypeError("Failed to execute 'generate' on 'URLPattern': The provided value is not of type 'record'.")
		}
		keys, err := o.EnumerableOwnKeys(c.RT)
		c.Check(err)
		if len(keys) > maxGenerateGroups {
			c.TypeError("Failed to execute 'generate' on 'URLPattern': too many groups.")
		}
		groups := make(map[string]string, len(keys))
		for _, k := range keys {
			v, err := o.GetKey(c.RT, k)
			c.Check(err)
			groups[usvString(k.String())] = c.usv(v)
		}
		s, gerr := p.Generate(comp, func(n string) (string, bool) { v, ok := groups[n]; return v, ok })
		if gerr != nil {
			c.TypeError("Failed to execute 'generate' on 'URLPattern': %s", gerr.Error())
		}
		return Str(s)
	})
	cl.Static("compareComponent", 3, func(c *Call) js.Value {
		c.Need(3)
		comp := c.patternComponent(c.Arg(0))
		l, ok1 := ArgHost[*urlPatternHost](c, 1)
		r, ok2 := ArgHost[*urlPatternHost](c, 2)
		if !ok1 || !ok2 {
			c.TypeError("Failed to execute 'compareComponent' on 'URLPattern': parameter is not of type 'URLPattern'.")
		}
		return Int(urlpattern.CompareComponent(comp, l.p, r.p))
	})
}
