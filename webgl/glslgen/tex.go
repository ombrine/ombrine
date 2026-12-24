package glslgen

import (
	"fmt"
	"strings"

	"browser/webgl/sir"
)

// sname returns the emitted sampler of a stage sampler slot.
func (s *stageGen) sname(slot int) string {
	k := s.samp[slot]
	s.usedS[k] = true
	return "_s" + itoa(k)
}

// tex prints a texture instruction: the result goes to a local _r, then
// to the destination registers.
func (s *stageGen) tex(t *sir.TexOp) {
	p := s.p
	if t.Sampler < 0 || t.Sampler >= len(p.Samplers) {
		s.fail(fmt.Errorf("%w: sampler slot %d", ErrInvalid, t.Sampler))
		return
	}
	cnt := 1
	dyn := t.SampIdx != sir.NoReg
	if dyn {
		if t.SampCnt < 1 || t.SampCnt > len(p.Samplers)-t.Sampler {
			s.fail(fmt.Errorf("%w: sampler count %d", ErrInvalid, t.SampCnt))
			return
		}
		cnt = t.SampCnt
	}
	typ := p.Samplers[t.Sampler].Type
	for k := 1; k < cnt; k++ {
		if p.Samplers[t.Sampler+k].Type != typ {
			s.fail(fmt.Errorf("%w: sampler array of mixed types", ErrInvalid))
			return
		}
	}
	si, ok := samplerInfo[typ]
	if !ok {
		s.fail(fmt.Errorf("%w: sampler type %d", ErrInvalid, typ))
		return
	}
	var rt, zero string
	dstF := sir.FileF
	switch {
	case t.Kind == sir.TexSize:
		rt = "ivec" + itoa(si.size)
		dstF = sir.FileI
	case si.shadow:
		rt = "float"
	case si.kind == 'i':
		rt, zero = "ivec4", "ivec4(0)"
		dstF = sir.FileI
	case si.kind == 'u':
		rt, zero = "uvec4", "uvec4(0u)"
		dstF = sir.FileI
	default:
		rt, zero = "vec4", "vec4(0.0)"
	}
	if t.DstF != dstF {
		s.fail(fmt.Errorf("%w: texture destination file", ErrInvalid))
		return
	}
	call := s.texCall(t, si, typ, rt, zero)
	if s.err != nil {
		return
	}
	s.line("{")
	s.depth++
	s.line(rt, " _r;")
	emit := func(slot int) {
		for _, st := range call(s.sname(slot)) {
			s.line(st)
		}
	}
	if cnt == 1 {
		emit(t.Sampler)
	} else {
		// GLSL ES 3.00 forbids dynamic sampler indexing: select the slot.
		s.line("int _k = clamp(", s.i(t.SampIdx), ", 0, ", itoa(cnt-1), ");")
		for k := 0; k < cnt; k++ {
			switch {
			case k == 0:
				s.line("if (_k == 0) {")
			case k == cnt-1:
				s.line("} else {")
			default:
				s.line("} else if (_k == ", itoa(k), ") {")
			}
			s.depth++
			emit(t.Sampler + k)
			s.depth--
		}
		s.line("}")
	}
	for k := 0; k < 4; k++ {
		d := t.Dst[k]
		if d == sir.NoReg {
			continue
		}
		var e string
		switch {
		case t.Kind == sir.TexSize:
			e = "0"
			if k < si.size {
				e = "_r" + swz[k]
			}
		case si.shadow:
			e = [4]string{"_r", "0.0", "0.0", "1.0"}[k]
		case si.kind == 'u':
			e = "int(_r" + swz[k] + ")"
		default:
			e = "_r" + swz[k]
		}
		s.line(s.reg(dstF, d), " = ", e, ";")
	}
	s.depth--
	s.line("}")
}

func vecOf(base string, parts []string) string {
	if len(parts) == 1 {
		return parts[0]
	}
	return base + itoa(len(parts)) + "(" + strings.Join(parts, ", ") + ")"
}

// texCall returns the statements assigning _r for one sampler name.
func (s *stageGen) texCall(t *sir.TexOp, si sinfo, typ sir.Type, rt, zero string) func(string) []string {
	unsupported := func(what string) func(string) []string {
		s.fail(fmt.Errorf("%w: %s on %s", ErrUnsupported, what, si.name))
		return nil
	}
	invalid := func(what string) func(string) []string {
		s.fail(fmt.Errorf("%w: TexOp: %s", ErrInvalid, what))
		return nil
	}
	var offs []string
	useOff := t.HasOff && !si.cube // offsets do not apply to cube maps
	if useOff {
		for k := 0; k < si.offDim; k++ {
			o := int(t.Offset[k])
			if o < minOffset || o > maxOffset {
				return unsupported(fmt.Sprintf("texel offset %d", o))
			}
			offs = append(offs, itoa(o))
		}
	}
	switch t.Kind {
	case sir.TexSize:
		l := s.i(t.Lod)
		return func(S string) []string {
			return []string{"_r = (" + l + " >= 0 && " + l + " < 16) ? textureSize(" + S + ", clamp(" + l + ", 0, 15)) : " + rt + "(0);"}
		}
	case sir.TexFetch:
		if si.cube || si.shadow || t.Proj {
			return invalid("texelFetch on " + si.name)
		}
		if len(t.Coord) != si.dims {
			return invalid("coordinate count")
		}
		var cs []string
		for k := 0; k < si.dims; k++ {
			c := s.i(t.Coord[k])
			if useOff && k < len(offs) {
				c = c + " + " + offs[k]
			}
			cs = append(cs, c)
		}
		iv := "ivec" + itoa(si.dims)
		l := s.i(t.Lod)
		cond := "_l < 0 || _l > 15"
		for k := 0; k < si.dims; k++ {
			x := "_c" + swz[k]
			cond += " || " + x + " < 0 || " + x + " >= _z" + swz[k]
		}
		return func(S string) []string {
			return []string{
				iv + " _c = " + iv + "(" + strings.Join(cs, ", ") + ");",
				"int _l = " + l + ";",
				iv + " _z = textureSize(" + S + ", clamp(_l, 0, 15));",
				"_r = texelFetch(" + S + ", clamp(_c, " + iv + "(0), max(_z - 1, " + iv + "(0))), clamp(_l, 0, 15));",
				"if (" + cond + ") _r = " + zero + ";",
			}
		}
	case sir.TexSample, sir.TexSampleBias, sir.TexSampleLod, sir.TexSampleGrad:
	default:
		return invalid("kind")
	}
	want := si.dims
	if t.Proj {
		want++
	}
	if len(t.Coord) != want {
		return invalid("coordinate count")
	}
	w := ""
	if t.Proj {
		w = s.f(t.Coord[want-1])
	}
	comp := func(r sir.Reg) string {
		e := s.f(r)
		if t.Proj {
			e = "(" + e + " / " + w + ")"
		}
		return e
	}
	var parts []string
	for k := 0; k < si.dims; k++ {
		parts = append(parts, comp(t.Coord[k]))
	}
	if si.shadow {
		if t.Ref == sir.NoReg {
			return invalid("missing shadow reference")
		}
		parts = append(parts, comp(t.Ref))
	}
	P := vecOf("vec", parts)
	off := ""
	if useOff {
		off = ", " + vecOf("ivec", offs)
	}
	arrShadow := typ == sir.TSampler2DArrayShadow
	var head, tail string // call = head + S + tail
	switch t.Kind {
	case sir.TexSample, sir.TexSampleBias:
		bias := ""
		if t.Kind == sir.TexSampleBias {
			if !s.frag {
				return invalid("bias in the vertex stage")
			}
			if arrShadow {
				return unsupported("texture bias")
			}
			bias = ", " + s.f(t.Lod)
		}
		if useOff {
			if arrShadow {
				return unsupported("textureOffset")
			}
			head, tail = "textureOffset(", ", "+P+off+bias+")"
		} else {
			head, tail = "texture(", ", "+P+bias+")"
		}
	case sir.TexSampleLod:
		if arrShadow || typ == sir.TSamplerCubeShadow {
			return unsupported("textureLod")
		}
		lod := s.f(t.Lod)
		if useOff {
			head, tail = "textureLodOffset(", ", "+P+", "+lod+off+")"
		} else {
			head, tail = "textureLod(", ", "+P+", "+lod+")"
		}
	case sir.TexSampleGrad:
		if len(t.DPdx) != len(t.DPdy) || len(t.DPdx) < 1 || len(t.DPdx) > 3 {
			return invalid("gradients")
		}
		var dx, dy []string
		for k := 0; k < si.grad; k++ {
			if k < len(t.DPdx) {
				dx = append(dx, s.f(t.DPdx[k]))
				dy = append(dy, s.f(t.DPdy[k]))
			} else {
				dx = append(dx, "0.0")
				dy = append(dy, "0.0")
			}
		}
		g := ", " + P + ", " + vecOf("vec", dx) + ", " + vecOf("vec", dy)
		if useOff {
			head, tail = "textureGradOffset(", g+off+")"
		} else {
			head, tail = "textureGrad(", g+")"
		}
	}
	return func(S string) []string { return []string{"_r = " + head + S + tail + ";"} }
}
