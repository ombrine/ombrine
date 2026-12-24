package glsl

import (
	"fmt"
	"runtime/debug"
	"strings"

	"browser/webgl/sir"
)

// debugPanics makes internal panics propagate (tests and fuzzing) instead
// of being reported as an internal compiler error.
var debugPanics = false

func (u *unit) limits() *Limits { return u.lim }

func compileShader(sh *Shader, src string) {
	log := &logger{}
	stage := stVertex
	if sh.Stage == sir.Fragment {
		stage = stFragment
	}
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(bailout); !ok {
				if debugPanics {
					panic(r)
				}
				log.errorf(pos{}, "", "internal compiler error: %v", r)
				_ = debug.Stack
			}
			sh.OK = false
			sh.unit = nil
		}
		sh.Log = log.String()
	}()
	if sh.Stage != sir.Vertex && sh.Stage != sir.Fragment {
		log.fatalf(pos{}, "", "invalid shader stage")
	}
	if len(src) > sh.opts.Limits.MaxSourceBytes {
		log.fatalf(pos{}, "", "shader source too long")
	}
	if i := strings.IndexByte(src, 0); i >= 0 {
		// NUL is outside the GLSL ES character set everywhere, comments
		// included. (Other non-ASCII bytes are allowed in comments, as the
		// WebGL conformance suite requires.)
		log.fatalf(pos{line: 1 + strings.Count(src[:i], "\n")}, "\\0", "invalid character")
	}
	p := newPP(src, &sh.opts, stage, log)
	toks := p.run()
	sh.Version = p.version
	if log.errors > 0 {
		panic(bailout{})
	}
	maxIdent := p.maxIdent()
	ltoks := convertTokens(toks, p.version, maxIdent, log)
	c := newChecker(ltoks, p.version, stage, &sh.opts, p.extensions, p.invariantAll, log)
	c.u.lim = &sh.opts.Limits
	c.u.opts = &sh.opts
	u := c.translationUnit()
	validate(c, u)
	if log.errors > 0 {
		panic(bailout{})
	}
	sh.OK = true
	sh.unit = u
}

// fold computes the constant value of e if all its operands are constant.
func (c *checker) fold(e *expr) {
	for _, a := range e.args {
		if a.cv == nil {
			return
		}
	}
	if e.t.containsSampler() || e.t.isVoid() || e.t.blk != nil {
		return
	}
	if e.t.scalars() > c.lim.MaxVariableScalars {
		return
	}
	c.nfold++
	if c.lowC == nil {
		c.lowC = newConstLowerer(c.layCache())
	}
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(notConst); !ok {
				panic(r)
			}
		}
	}()
	v := c.lowC.expr(e)
	if len(v) != e.t.scalars() {
		return
	}
	cv := make([]uint32, len(v))
	for i, s := range v {
		if !s.k {
			return
		}
		cv[i] = s.c
	}
	e.cv = cv
}

func (c *checker) layCache() map[layoutKey]*tlayout {
	if c.lay == nil {
		c.lay = map[layoutKey]*tlayout{}
	}
	return c.lay
}

// errorAt is a helper for validation errors (fatal).
func (c *checker) errorAt(p pos, tok string, format string, args ...any) {
	c.log.fatalf(p, tok, "%s", fmt.Sprintf(format, args...))
}
