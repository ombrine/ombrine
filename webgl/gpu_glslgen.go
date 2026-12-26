package webgl

import (
	"strings"

	"browser/webgl/glsl"
	"browser/webgl/glslgen"
)

// The GLSL ES 3.00 translator of GPU mode.
func init() {
	gpuEmit = func(l *glsl.Linked) (*gpuShader, error) {
		p, err := glslgen.Emit(l, &glslgen.Options{DrawBuffers: maxDrawBuffers})
		if err != nil {
			// the first line only (no internal details in loss messages)
			msg, _, _ := strings.Cut(err.Error(), "\n")
			return nil, emitError(msg)
		}
		sh := &gpuShader{VS: p.VS, FS: p.FS, UniformVec4: p.UniformVec4, Blocks: p.Blocks, TFVaryings: p.TFVaryings}
		for _, s := range p.Samplers {
			sh.Samplers = append(sh.Samplers, gpuSamplerSlot{Word: s.Word, Type: s.Type})
		}
		return sh, nil
	}
}

type emitError string

func (e emitError) Error() string { return string(e) }
