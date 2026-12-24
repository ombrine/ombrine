package webapi

import (
	"errors"
	"testing"

	"browser/platform/gpu/proto"
	"browser/webgl"
)

type gpuPolicyHost struct {
	Host
	use bool
}

func (h gpuPolicyHost) WebGLUseGPU() bool { return h.use }

func TestWebGLGPUPolicyPlumbing(t *testing.T) {
	oldA, oldO := webglGPUAvailable, webglGPUOpen
	t.Cleanup(func() { webglGPUAvailable, webglGPUOpen = oldA, oldO })
	var opened []string
	webglGPUAvailable = func() (bool, string) { return true, "" }
	webglGPUOpen = func(version int, flags proto.ContextFlag, width, height int, site string) (proto.Conn, error) {
		opened = append(opened, site)
		if flags&proto.FlagAntialias != 0 {
			t.Error("antialias requested")
		}
		return nil, errors.New("no helper")
	}
	w := &Window{}
	a := webgl.DefaultAttributes()
	a.Antialias = true
	// no policy: software, the helper is not asked
	if w.glOpenGPU(webgl.WebGL2, a, 4, 4) != nil || len(opened) != 0 {
		t.Fatal("GPU used without a policy")
	}
	w.host = gpuPolicyHost{use: false}
	if w.glOpenGPU(webgl.WebGL2, a, 4, 4) != nil || len(opened) != 0 {
		t.Fatal("GPU used against the policy")
	}
	w.host = gpuPolicyHost{use: true}
	if w.glOpenGPU(webgl.WebGL2, a, 4, 4) != nil {
		t.Fatal("failed open returned a connection")
	}
	if webgl.GPUSupported() != (len(opened) == 1) {
		t.Fatalf("open calls %d (translator linked: %v)", len(opened), webgl.GPUSupported())
	}
}
