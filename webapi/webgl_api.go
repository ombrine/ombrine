package webapi

import (
	"strconv"
	"strings"

	"browser/dom"
	"browser/js"
	"browser/webgl"
)

// WebGL interface objects: WebGLRenderingContext, WebGL2RenderingContext,
// the WebGL object classes, WebGLActiveInfo, WebGLShaderPrecisionFormat,
// WebGLContextEvent and the extension objects.

type glFn func(c *Call, h *glHost, g *webgl.Context) js.Value

// glExtHost is the host of an extension object.
// glExtHost backs an extension object; lost is set when the context was
// restored without the extension being requested again (its methods then
// do nothing, and creators return invalid objects).
type glExtHost struct {
	h    *glHost
	lost bool
}

var glObjectClasses = []string{"WebGLBuffer", "WebGLFramebuffer", "WebGLProgram", "WebGLRenderbuffer", "WebGLShader",
	"WebGLTexture", "WebGLQuery", "WebGLSampler", "WebGLSync", "WebGLTransformFeedback", "WebGLVertexArrayObject"}

func (w *Window) installWebGL() {
	w.DefineClass("WebGLObject", "", nil, 0)
	for _, n := range glObjectClasses {
		w.DefineClass(n, "WebGLObject", nil, 0)
	}
	w.HiddenClass("WebGLVertexArrayObjectOES", "WebGLObject")
	w.DefineClass("WebGLUniformLocation", "", nil, 0)

	ai := w.DefineClass("WebGLActiveInfo", "", nil, 0)
	aih := func(c *Call) *webgl.ActiveInfo { return HostAs[*webgl.ActiveInfo](c) }
	ai.Getter("size", func(c *Call) js.Value { return Int(int(aih(c).Size)) })
	ai.Getter("type", func(c *Call) js.Value { return Num(float64(aih(c).Type)) })
	ai.Getter("name", func(c *Call) js.Value { return Str(aih(c).Name) })

	spf := w.DefineClass("WebGLShaderPrecisionFormat", "", nil, 0)
	sph := func(c *Call) *webgl.ShaderPrecisionFormat { return HostAs[*webgl.ShaderPrecisionFormat](c) }
	spf.Getter("rangeMin", func(c *Call) js.Value { return Int(int(sph(c).RangeMin)) })
	spf.Getter("rangeMax", func(c *Call) js.Value { return Int(int(sph(c).RangeMax)) })
	spf.Getter("precision", func(c *Call) js.Value { return Int(int(sph(c).Precision)) })

	w.installGLContextEvent()

	gl1 := w.DefineClass("WebGLRenderingContext", "", nil, 0)
	gl2 := w.DefineClass("WebGL2RenderingContext", "", nil, 0)
	for _, k := range webgl.Constants {
		gl2.Const(k.Name, float64(k.Value))
		if !k.WebGL2 {
			gl1.Const(k.Name, float64(k.Value))
		}
	}
	gl2.Const("TIMEOUT_IGNORED", -1) // GLint64, not in the uint32 table
	wrap := func(name string, req int, fn glFn) Fn {
		return func(c *Call) js.Value {
			h := HostAs[*glHost](c)
			c.Need(req)
			return fn(c, h, h.ctx)
		}
	}
	both := func(name string, req int, fn glFn) {
		f := wrap(name, req, fn)
		gl1.Method(name, req, f)
		gl2.Method(name, req, f)
	}
	only2 := func(name string, req int, fn glFn) { gl2.Method(name, req, wrap(name, req, fn)) }
	getter := func(name string, fn func(h *glHost) js.Value) {
		f := func(c *Call) js.Value { return fn(HostAs[*glHost](c)) }
		gl1.Getter(name, f)
		gl2.Getter(name, f)
	}
	w.installGLAttributes(gl1, gl2, getter)
	w.installGLBase(both)
	w.installGLOverloads(both)
	w.installGL2(only2)
	w.installGLExtensions()
}

func (w *Window) installGLContextEvent() {
	cl := w.DefineClass("WebGLContextEvent", "Event", func(c *Call) js.Value {
		c.Need(1)
		e := dom.NewEvent(c.Str(0), false, false)
		e.Interface = "WebGLContextEvent"
		e.TimeStamp = w.nowMS()
		d := &EventData{wrapper: c.This.Object(), wrapperW: w}
		e.Detail = d
		dict := c.Arg(1).Object()
		if !c.Arg(1).IsNullish() && dict == nil {
			c.TypeError("Failed to construct 'WebGLContextEvent': The provided value is not of type 'WebGLContextEventInit'.")
		}
		w.initEventDict(c, e, dict)
		if dict != nil {
			if v := c.Get(dict, "statusMessage"); !v.IsUndefined() {
				d.Message = w.toStr(v)
			}
		}
		c.This.Object().SetHost(e)
		return js.Undefined
	}, 1)
	cl.Getter("statusMessage", func(c *Call) js.Value {
		if d := eventData(HostAs[*dom.Event](c)); d != nil {
			return Str(d.Message)
		}
		return Str("")
	})
}

func (w *Window) installGLAttributes(gl1, gl2 *Class, getter func(string, func(h *glHost) js.Value)) {
	getter("canvas", func(h *glHost) js.Value {
		if h.s.node != nil {
			return w.Wrap(h.s.node)
		}
		if h.s.offObj != nil {
			return h.s.offObj.Value()
		}
		return js.Null
	})
	getter("drawingBufferWidth", func(h *glHost) js.Value { x, _ := h.ctx.DrawingBufferSize(); return Int(x) })
	getter("drawingBufferHeight", func(h *glHost) js.Value { _, y := h.ctx.DrawingBufferSize(); return Int(y) })
	cs := func(get func(h *glHost) *string) (Fn, SetFn) {
		return func(c *Call) js.Value { return Str(*get(HostAs[*glHost](c))) },
			func(c *Call, v js.Value) {
				h := HostAs[*glHost](c)
				s := w.toStr(v)
				if s != "srgb" && s != "display-p3" {
					return // invalid enum values are ignored for attributes
				}
				*get(h) = s
			}
	}
	g, s := cs(func(h *glHost) *string { return &h.colorSpace })
	gl1.Prop("drawingBufferColorSpace", g, s)
	gl2.Prop("drawingBufferColorSpace", g, s)
	g, s = cs(func(h *glHost) *string { return &h.unpackCS })
	gl1.Prop("unpackColorSpace", g, s)
	gl2.Prop("unpackColorSpace", g, s)
}

// installGLBase defines the WebGLRenderingContextBase members whose
// signature is the same in WebGL 1 and 2.
func (w *Window) installGLBase(both func(string, int, glFn)) {
	u := js.Undefined
	both("getContextAttributes", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		if g.IsContextLost() {
			return js.Null
		}
		a := g.Attributes()
		o := c.RT.NewObject()
		set := func(k string, v js.Value) { _ = o.Set(c.RT, k, v) }
		set("alpha", Bool(a.Alpha))
		set("antialias", Bool(a.Antialias))
		set("depth", Bool(a.Depth))
		set("desynchronized", Bool(a.Desynchronized))
		set("failIfMajorPerformanceCaveat", Bool(a.FailIfMajorPerformanceCaveat))
		set("powerPreference", Str(a.PowerPreference))
		set("premultipliedAlpha", Bool(a.PremultipliedAlpha))
		set("preserveDrawingBuffer", Bool(a.PreserveDrawingBuffer))
		set("stencil", Bool(a.Stencil))
		set("xrCompatible", Bool(a.XRCompatible))
		return o.Value()
	})
	both("isContextLost", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { return Bool(g.IsContextLost()) })
	both("getSupportedExtensions", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		l := g.GetSupportedExtensions()
		if l == nil {
			return js.Null
		}
		return w.StrArray(l)
	})
	both("getExtension", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.extension(c.Str(0))
	})
	both("makeXRCompatible", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		p, resolve, _ := w.NewPromise()
		resolve(js.Undefined)
		return p.Value()
	})
	both("activeTexture", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.ActiveTexture(c.glEnum(0)); return u })
	both("attachShader", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.AttachShader(glObj[*webgl.Program](c, 0, "WebGLProgram", false), glObj[*webgl.Shader](c, 1, "WebGLShader", false))
		return u
	})
	both("bindAttribLocation", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		p := glObj[*webgl.Program](c, 0, "WebGLProgram", false)
		g.BindAttribLocation(p, c.glEnum(1), c.Str(2))
		return u
	})
	both("bindBuffer", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BindBuffer(c.glEnum(0), glObj[*webgl.Buffer](c, 1, "WebGLBuffer", true))
		return u
	})
	both("bindFramebuffer", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BindFramebuffer(c.glEnum(0), glObj[*webgl.Framebuffer](c, 1, "WebGLFramebuffer", true))
		return u
	})
	both("bindRenderbuffer", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BindRenderbuffer(c.glEnum(0), glObj[*webgl.Renderbuffer](c, 1, "WebGLRenderbuffer", true))
		return u
	})
	both("bindTexture", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BindTexture(c.glEnum(0), glObj[*webgl.Texture](c, 1, "WebGLTexture", true))
		return u
	})
	both("blendColor", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BlendColor(c.glFloat(0), c.glFloat(1), c.glFloat(2), c.glFloat(3))
		return u
	})
	both("blendEquation", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.BlendEquation(c.glEnum(0)); return u })
	both("blendEquationSeparate", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BlendEquationSeparate(c.glEnum(0), c.glEnum(1))
		return u
	})
	both("blendFunc", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.BlendFunc(c.glEnum(0), c.glEnum(1)); return u })
	both("blendFuncSeparate", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BlendFuncSeparate(c.glEnum(0), c.glEnum(1), c.glEnum(2), c.glEnum(3))
		return u
	})
	both("checkFramebufferStatus", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Num(float64(g.CheckFramebufferStatus(c.glEnum(0))))
	})
	both("clear", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.Clear(c.glEnum(0)); return u })
	both("clearColor", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.ClearColor(c.glFloat(0), c.glFloat(1), c.glFloat(2), c.glFloat(3))
		return u
	})
	both("clearDepth", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.ClearDepth(c.glFloat(0)); return u })
	both("clearStencil", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.ClearStencil(c.glInt(0)); return u })
	both("colorMask", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.ColorMask(c.Bool(0), c.Bool(1), c.Bool(2), c.Bool(3))
		return u
	})
	both("compileShader", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.CompileShader(glObj[*webgl.Shader](c, 0, "WebGLShader", false))
		return u
	})
	both("copyTexImage2D", 8, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.CopyTexImage2D(c.glEnum(0), c.glInt(1), c.glEnum(2), c.glInt(3), c.glInt(4), c.glInt(5), c.glInt(6), c.glInt(7))
		return u
	})
	both("copyTexSubImage2D", 8, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.CopyTexSubImage2D(c.glEnum(0), c.glInt(1), c.glInt(2), c.glInt(3), c.glInt(4), c.glInt(5), c.glInt(6), c.glInt(7))
		return u
	})
	both("createBuffer", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { return h.glValue(g.CreateBuffer(), false) })
	both("createFramebuffer", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.CreateFramebuffer(), false)
	})
	both("createProgram", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { return h.glValue(g.CreateProgram(), false) })
	both("createRenderbuffer", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.CreateRenderbuffer(), false)
	})
	both("createShader", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.CreateShader(c.glEnum(0)), false)
	})
	both("createTexture", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { return h.glValue(g.CreateTexture(), false) })
	both("cullFace", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.CullFace(c.glEnum(0)); return u })
	both("deleteBuffer", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteBuffer(glObj[*webgl.Buffer](c, 0, "WebGLBuffer", true))
		return u
	})
	both("deleteFramebuffer", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteFramebuffer(glObj[*webgl.Framebuffer](c, 0, "WebGLFramebuffer", true))
		return u
	})
	both("deleteProgram", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteProgram(glObj[*webgl.Program](c, 0, "WebGLProgram", true))
		return u
	})
	both("deleteRenderbuffer", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteRenderbuffer(glObj[*webgl.Renderbuffer](c, 0, "WebGLRenderbuffer", true))
		return u
	})
	both("deleteShader", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteShader(glObj[*webgl.Shader](c, 0, "WebGLShader", true))
		return u
	})
	both("deleteTexture", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteTexture(glObj[*webgl.Texture](c, 0, "WebGLTexture", true))
		return u
	})
	both("depthFunc", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.DepthFunc(c.glEnum(0)); return u })
	both("depthMask", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.DepthMask(c.Bool(0)); return u })
	both("depthRange", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DepthRange(c.glFloat(0), c.glFloat(1))
		return u
	})
	both("detachShader", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DetachShader(glObj[*webgl.Program](c, 0, "WebGLProgram", false), glObj[*webgl.Shader](c, 1, "WebGLShader", false))
		return u
	})
	both("disable", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.Disable(c.glEnum(0)); return u })
	both("disableVertexAttribArray", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DisableVertexAttribArray(c.glEnum(0))
		return u
	})
	both("drawArrays", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DrawArrays(c.glEnum(0), c.glInt(1), c.glInt(2))
		return u
	})
	both("drawElements", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DrawElements(c.glEnum(0), c.glInt(1), c.glEnum(2), c.glInt64(3))
		return u
	})
	both("enable", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.Enable(c.glEnum(0)); return u })
	both("enableVertexAttribArray", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.EnableVertexAttribArray(c.glEnum(0))
		return u
	})
	both("finish", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.Finish(); return u })
	both("flush", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.Flush(); return u })
	both("framebufferRenderbuffer", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.FramebufferRenderbuffer(c.glEnum(0), c.glEnum(1), c.glEnum(2), glObj[*webgl.Renderbuffer](c, 3, "WebGLRenderbuffer", true))
		return u
	})
	both("framebufferTexture2D", 5, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.FramebufferTexture2D(c.glEnum(0), c.glEnum(1), c.glEnum(2), glObj[*webgl.Texture](c, 3, "WebGLTexture", true), c.glInt(4))
		return u
	})
	both("frontFace", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.FrontFace(c.glEnum(0)); return u })
	both("generateMipmap", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.GenerateMipmap(c.glEnum(0)); return u })
	both("getActiveAttrib", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetActiveAttrib(glObj[*webgl.Program](c, 0, "WebGLProgram", false), c.glEnum(1)), false)
	})
	both("getActiveUniform", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetActiveUniform(glObj[*webgl.Program](c, 0, "WebGLProgram", false), c.glEnum(1)), false)
	})
	both("getAttachedShaders", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		l, ok := g.GetAttachedShaders(glObj[*webgl.Program](c, 0, "WebGLProgram", false))
		if !ok {
			return js.Null
		}
		vals := make([]js.Value, len(l))
		for i, s := range l {
			vals[i] = h.glValue(s, false)
		}
		return w.NewArray(vals...)
	})
	both("getAttribLocation", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Int(int(g.GetAttribLocation(glObj[*webgl.Program](c, 0, "WebGLProgram", false), c.Str(1))))
	})
	both("getBufferParameter", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetBufferParameter(c.glEnum(0), c.glEnum(1)), false)
	})
	both("getParameter", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetParameter(c.glEnum(0)), false)
	})
	both("getError", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { return Num(float64(g.GetError())) })
	both("getFramebufferAttachmentParameter", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetFramebufferAttachmentParameter(c.glEnum(0), c.glEnum(1), c.glEnum(2)), false)
	})
	both("getProgramParameter", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetProgramParameter(glObj[*webgl.Program](c, 0, "WebGLProgram", false), c.glEnum(1)), false)
	})
	both("getProgramInfoLog", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return StrOrNull(g.GetProgramInfoLog(glObj[*webgl.Program](c, 0, "WebGLProgram", false)))
	})
	both("getRenderbufferParameter", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetRenderbufferParameter(c.glEnum(0), c.glEnum(1)), false)
	})
	both("getShaderParameter", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetShaderParameter(glObj[*webgl.Shader](c, 0, "WebGLShader", false), c.glEnum(1)), false)
	})
	both("getShaderPrecisionFormat", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetShaderPrecisionFormat(c.glEnum(0), c.glEnum(1)), false)
	})
	both("getShaderInfoLog", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return StrOrNull(g.GetShaderInfoLog(glObj[*webgl.Shader](c, 0, "WebGLShader", false)))
	})
	both("getShaderSource", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return StrOrNull(g.GetShaderSource(glObj[*webgl.Shader](c, 0, "WebGLShader", false)))
	})
	both("getTexParameter", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetTexParameter(c.glEnum(0), c.glEnum(1)), false)
	})
	both("getUniform", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		p := glObj[*webgl.Program](c, 0, "WebGLProgram", false)
		l := glObj[*webgl.UniformLocation](c, 1, "WebGLUniformLocation", false)
		return h.glValue(g.GetUniform(p, l), false)
	})
	both("getUniformLocation", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetUniformLocation(glObj[*webgl.Program](c, 0, "WebGLProgram", false), c.Str(1)), false)
	})
	both("getVertexAttrib", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetVertexAttrib(c.glEnum(0), c.glEnum(1)), false)
	})
	both("getVertexAttribOffset", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Num(float64(g.GetVertexAttribOffset(c.glEnum(0), c.glEnum(1))))
	})
	both("hint", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.Hint(c.glEnum(0), c.glEnum(1)); return u })
	both("isBuffer", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsBuffer(glObj[*webgl.Buffer](c, 0, "WebGLBuffer", true)))
	})
	both("isEnabled", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { return Bool(g.IsEnabled(c.glEnum(0))) })
	both("isFramebuffer", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsFramebuffer(glObj[*webgl.Framebuffer](c, 0, "WebGLFramebuffer", true)))
	})
	both("isProgram", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsProgram(glObj[*webgl.Program](c, 0, "WebGLProgram", true)))
	})
	both("isRenderbuffer", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsRenderbuffer(glObj[*webgl.Renderbuffer](c, 0, "WebGLRenderbuffer", true)))
	})
	both("isShader", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsShader(glObj[*webgl.Shader](c, 0, "WebGLShader", true)))
	})
	both("isTexture", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsTexture(glObj[*webgl.Texture](c, 0, "WebGLTexture", true)))
	})
	both("lineWidth", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.LineWidth(c.glFloat(0)); return u })
	both("linkProgram", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.LinkProgram(glObj[*webgl.Program](c, 0, "WebGLProgram", false))
		return u
	})
	both("pixelStorei", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.PixelStorei(c.glEnum(0), c.glInt(1))
		return u
	})
	both("polygonOffset", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.PolygonOffset(c.glFloat(0), c.glFloat(1))
		return u
	})
	both("renderbufferStorage", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.RenderbufferStorage(c.glEnum(0), c.glEnum(1), c.glInt(2), c.glInt(3))
		return u
	})
	both("sampleCoverage", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.SampleCoverage(c.glFloat(0), c.Bool(1))
		return u
	})
	both("scissor", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.Scissor(c.glInt(0), c.glInt(1), c.glInt(2), c.glInt(3))
		return u
	})
	both("shaderSource", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.ShaderSource(glObj[*webgl.Shader](c, 0, "WebGLShader", false), c.Str(1))
		return u
	})
	both("stencilFunc", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.StencilFunc(c.glEnum(0), c.glInt(1), c.glEnum(2))
		return u
	})
	both("stencilFuncSeparate", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.StencilFuncSeparate(c.glEnum(0), c.glEnum(1), c.glInt(2), c.glEnum(3))
		return u
	})
	both("stencilMask", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.StencilMask(c.glEnum(0)); return u })
	both("stencilMaskSeparate", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.StencilMaskSeparate(c.glEnum(0), c.glEnum(1))
		return u
	})
	both("stencilOp", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.StencilOp(c.glEnum(0), c.glEnum(1), c.glEnum(2))
		return u
	})
	both("stencilOpSeparate", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.StencilOpSeparate(c.glEnum(0), c.glEnum(1), c.glEnum(2), c.glEnum(3))
		return u
	})
	both("texParameterf", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.TexParameterf(c.glEnum(0), c.glEnum(1), c.glFloat(2))
		return u
	})
	both("texParameteri", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.TexParameteri(c.glEnum(0), c.glEnum(1), c.glInt(2))
		return u
	})
	loc := func(c *Call) *webgl.UniformLocation {
		return glObj[*webgl.UniformLocation](c, 0, "WebGLUniformLocation", true)
	}
	for n := 1; n <= 4; n++ {
		n := n
		suffix := string(rune('0' + n))
		both("uniform"+suffix+"f", n+1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
			l := loc(c)
			v := make([]float32, n)
			for k := range v {
				v[k] = c.glFloat(1 + k)
			}
			g.Uniformf(l, n, v, false)
			return u
		})
		both("uniform"+suffix+"i", n+1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
			l := loc(c)
			v := make([]int32, n)
			for k := range v {
				v[k] = c.glInt(1 + k)
			}
			g.Uniformi(l, n, v, false)
			return u
		})
		both("vertexAttrib"+suffix+"f", n+1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
			i := c.glEnum(0)
			v := make([]float32, n)
			for k := range v {
				v[k] = c.glFloat(1 + k)
			}
			g.VertexAttribf(i, v)
			return u
		})
		both("vertexAttrib"+suffix+"fv", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
			i := c.glEnum(0)
			v := c.glFloats(1)
			if len(v) < n {
				g.ReportError(webgl.INVALID_VALUE)
				return u
			}
			g.VertexAttribf(i, v[:n])
			return u
		})
	}
	both("useProgram", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.UseProgram(glObj[*webgl.Program](c, 0, "WebGLProgram", true))
		return u
	})
	both("validateProgram", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.ValidateProgram(glObj[*webgl.Program](c, 0, "WebGLProgram", false))
		return u
	})
	both("vertexAttribPointer", 6, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.VertexAttribPointer(c.glEnum(0), c.glInt(1), c.glEnum(2), c.Bool(3), c.glInt(4), c.glInt64(5))
		return u
	})
	both("viewport", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.Viewport(c.glInt(0), c.glInt(1), c.glInt(2), c.glInt(3))
		return u
	})
}

// isViewArg reports whether argument i is an ArrayBufferView.
func (c *Call) isViewArg(i int) bool {
	o := c.Obj(i)
	if o == nil {
		return false
	}
	_, ok := viewOf(o, false)
	return ok
}

// installGLOverloads defines the members whose overloads differ between
// WebGL 1 and WebGL 2 (srcOffset forms, PBO offsets, DOM sources).
func (w *Window) installGLOverloads(both func(string, int, glFn)) {
	u := js.Undefined
	both("bufferData", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		target, usage := c.glEnum(0), c.glEnum(2)
		if h.v2 && len(c.Args) >= 4 {
			v := c.glView(1, false, false)
			g.BufferData(target, v, usage, uint64(c.ULong(3)), uint64(c.ULong(4)))
			return u
		}
		a := c.Arg(1)
		if a.IsNullish() {
			g.BufferData(target, nil, usage, 0, 0)
			return u
		}
		if o := a.Object(); o != nil {
			if v, ok := viewOf(o, true); ok {
				g.BufferData(target, v, usage, 0, 0)
				return u
			}
		}
		g.BufferDataSize(target, c.glInt64(1), usage)
		return u
	})
	both("bufferSubData", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		target, off := c.glEnum(0), c.glInt64(1)
		if h.v2 && len(c.Args) >= 4 {
			v := c.glView(2, false, false)
			g.BufferSubData(target, off, v, uint64(c.ULong(3)), uint64(c.ULong(4)))
			return u
		}
		v := c.glView(2, false, true)
		g.BufferSubData(target, off, v, 0, 0)
		return u
	})
	both("compressedTexImage2D", 7, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		if !h.v2 || c.Arg(6).Object() != nil {
			c.glView(6, false, false)
		}
		g.CompressedTexImage()
		return u
	})
	both("compressedTexSubImage2D", 8, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		if !h.v2 || c.Arg(7).Object() != nil {
			c.glView(7, false, false)
		}
		g.CompressedTexImage()
		return u
	})
	both("readPixels", 7, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		x, y, wd, ht, f, t := c.glInt(0), c.glInt(1), c.glInt(2), c.glInt(3), c.glEnum(4), c.glEnum(5)
		if h.v2 {
			a := c.Arg(6)
			if !a.IsNullish() && a.Object() == nil {
				g.ReadPixelsPBO(x, y, wd, ht, f, t, c.glInt64(6))
				return u
			}
			v := c.glView(6, len(c.Args) < 8, false)
			var off uint64
			if len(c.Args) >= 8 {
				off = uint64(c.ULong(7))
			}
			g.ReadPixels(x, y, wd, ht, f, t, v, off)
			return u
		}
		g.ReadPixels(x, y, wd, ht, f, t, c.glView(6, true, false), 0)
		return u
	})
	both("texImage2D", 6, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		n := len(c.Args)
		target, level, ifmt := c.glEnum(0), c.glInt(1), c.glInt(2)
		switch {
		case n < 9:
			if n != 6 {
				c.TypeError("Valid arities are: [6, 9], but %d arguments provided.", n)
			}
			f, t := c.glEnum(3), c.glEnum(4)
			src := w.glSource(c, 5)
			src.SourceSize = true
			h.uploadFlags()
			g.TexImage2DSource(target, level, ifmt, -1, -1, 0, f, t, src)
			return u
		}
		wd, ht, border, f, t := c.glInt(3), c.glInt(4), c.glInt(5), c.glEnum(6), c.glEnum(7)
		a := c.Arg(8)
		if h.v2 {
			switch {
			case n >= 10:
				v := c.glView(8, false, false)
				g.TexImage2D(target, level, ifmt, wd, ht, border, f, t, v, uint64(c.ULong(9)))
			case a.IsNullish() || c.isViewArg(8):
				g.TexImage2D(target, level, ifmt, wd, ht, border, f, t, c.glView(8, true, false), 0)
			case a.Object() == nil:
				g.TexImage2DPBO(target, level, ifmt, wd, ht, border, f, t, c.glInt64(8))
			default:
				src := w.glSource(c, 8)
				if wd < 0 || ht < 0 {
					g.ReportError(webgl.INVALID_VALUE)
					return u
				}
				g.TexImage2DSource(target, level, ifmt, wd, ht, border, f, t, src)
			}
			return u
		}
		g.TexImage2D(target, level, ifmt, wd, ht, border, f, t, c.glView(8, true, false), 0)
		return u
	})
	both("texSubImage2D", 7, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		n := len(c.Args)
		target, level, x, y := c.glEnum(0), c.glInt(1), c.glInt(2), c.glInt(3)
		if n < 9 {
			if n != 7 {
				c.TypeError("Valid arities are: [7, 9], but %d arguments provided.", n)
			}
			f, t := c.glEnum(4), c.glEnum(5)
			src := w.glSource(c, 6)
			src.SourceSize = true
			g.TexSubImage2DSource(target, level, x, y, -1, -1, f, t, src)
			return u
		}
		wd, ht, f, t := c.glInt(4), c.glInt(5), c.glEnum(6), c.glEnum(7)
		a := c.Arg(8)
		if h.v2 {
			switch {
			case n >= 10:
				g.TexSubImage2D(target, level, x, y, wd, ht, f, t, c.glView(8, false, false), uint64(c.ULong(9)))
			case a.IsNullish() || c.isViewArg(8):
				g.TexSubImage2D(target, level, x, y, wd, ht, f, t, c.glView(8, false, false), 0)
			case a.Object() == nil:
				g.TexSubImage2DPBO(target, level, x, y, wd, ht, f, t, c.glInt64(8))
			default:
				src := w.glSource(c, 8)
				if wd < 0 || ht < 0 {
					g.ReportError(webgl.INVALID_VALUE)
					return u
				}
				g.TexSubImage2DSource(target, level, x, y, wd, ht, f, t, src)
			}
			return u
		}
		g.TexSubImage2D(target, level, x, y, wd, ht, f, t, c.glView(8, true, false), 0)
		return u
	})
	loc := func(c *Call) *webgl.UniformLocation {
		return glObj[*webgl.UniformLocation](c, 0, "WebGLUniformLocation", true)
	}
	for n := 1; n <= 4; n++ {
		n := n
		suffix := string(rune('0' + n))
		both("uniform"+suffix+"fv", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
			l := loc(c)
			v, ok := c.glFloatsSub(1, v2Sub(h, 2))
			if !ok {
				g.ReportError(webgl.INVALID_VALUE)
				return u
			}
			g.Uniformf(l, n, v, true)
			return u
		})
		both("uniform"+suffix+"iv", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
			l := loc(c)
			v, ok := c.glIntsSub(1, v2Sub(h, 2))
			if !ok {
				g.ReportError(webgl.INVALID_VALUE)
				return u
			}
			g.Uniformi(l, n, v, true)
			return u
		})
	}
	for n := 2; n <= 4; n++ {
		n := n
		suffix := string(rune('0' + n))
		both("uniformMatrix"+suffix+"fv", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
			l := loc(c)
			tr := c.Bool(1)
			v, ok := c.glFloatsSub(2, v2Sub(h, 3))
			if !ok {
				g.ReportError(webgl.INVALID_VALUE)
				return u
			}
			g.UniformMatrixf(l, n, n, tr, v)
			return u
		})
	}
}

// uploadFlags is a hook for the unpack color space (only "srgb" content
// exists: nothing to convert).
func (h *glHost) uploadFlags() {}

// installGL2 defines the WebGL2RenderingContextBase members.
func (w *Window) installGL2(only2 func(string, int, glFn)) {
	u := js.Undefined
	only2("copyBufferSubData", 5, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.CopyBufferSubData(c.glEnum(0), c.glEnum(1), c.glInt64(2), c.glInt64(3), c.glInt64(4))
		return u
	})
	only2("getBufferSubData", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		target, off := c.glEnum(0), c.glInt64(1)
		v := c.glView(2, false, false)
		g.GetBufferSubData(target, off, v, uint64(c.ULong(3)), uint64(c.ULong(4)))
		return u
	})
	only2("blitFramebuffer", 10, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BlitFramebuffer(c.glInt(0), c.glInt(1), c.glInt(2), c.glInt(3), c.glInt(4), c.glInt(5), c.glInt(6), c.glInt(7), c.glEnum(8), c.glEnum(9))
		return u
	})
	only2("framebufferTextureLayer", 5, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.FramebufferTextureLayer(c.glEnum(0), c.glEnum(1), glObj[*webgl.Texture](c, 2, "WebGLTexture", true), c.glInt(3), c.glInt(4))
		return u
	})
	only2("invalidateFramebuffer", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.InvalidateFramebuffer(c.glEnum(0), c.glEnums(1))
		return u
	})
	only2("invalidateSubFramebuffer", 6, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.InvalidateSubFramebuffer(c.glEnum(0), c.glEnums(1), c.glInt(2), c.glInt(3), c.glInt(4), c.glInt(5))
		return u
	})
	only2("readBuffer", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.ReadBuffer(c.glEnum(0)); return u })
	only2("getInternalformatParameter", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetInternalformatParameter(c.glEnum(0), c.glEnum(1), c.glEnum(2)), false)
	})
	only2("renderbufferStorageMultisample", 5, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.RenderbufferStorageMultisample(c.glEnum(0), c.glInt(1), c.glEnum(2), c.glInt(3), c.glInt(4))
		return u
	})
	only2("texStorage2D", 5, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.TexStorage2D(c.glEnum(0), c.glInt(1), c.glInt(2), c.glInt(3), c.glInt(4))
		return u
	})
	only2("texStorage3D", 6, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.TexStorage3D(c.glEnum(0), c.glInt(1), c.glInt(2), c.glInt(3), c.glInt(4), c.glInt(5))
		return u
	})
	only2("texImage3D", 10, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		target, level, ifmt := c.glEnum(0), c.glInt(1), c.glInt(2)
		wd, ht, dp, border, f, t := c.glInt(3), c.glInt(4), c.glInt(5), c.glInt(6), c.glEnum(7), c.glEnum(8)
		a := c.Arg(9)
		switch {
		case len(c.Args) >= 11:
			g.TexImage3D(target, level, ifmt, wd, ht, dp, border, f, t, c.glView(9, false, false), uint64(c.ULong(10)))
		case a.IsNullish() || c.isViewArg(9):
			g.TexImage3D(target, level, ifmt, wd, ht, dp, border, f, t, c.glView(9, true, false), 0)
		case a.Object() == nil:
			g.TexImage3DPBO(target, level, ifmt, wd, ht, dp, border, f, t, c.glInt64(9))
		default:
			g.TexImage3DSource(target, level, ifmt, wd, ht, dp, border, f, t, w.glSource(c, 9))
		}
		return u
	})
	only2("texSubImage3D", 11, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		target, level, x, y, z := c.glEnum(0), c.glInt(1), c.glInt(2), c.glInt(3), c.glInt(4)
		wd, ht, dp, f, t := c.glInt(5), c.glInt(6), c.glInt(7), c.glEnum(8), c.glEnum(9)
		a := c.Arg(10)
		switch {
		case len(c.Args) >= 12:
			g.TexSubImage3D(target, level, x, y, z, wd, ht, dp, f, t, c.glView(10, false, false), uint64(c.ULong(11)))
		case a.IsNullish() || c.isViewArg(10):
			g.TexSubImage3D(target, level, x, y, z, wd, ht, dp, f, t, c.glView(10, true, false), 0)
		case a.Object() == nil:
			g.TexSubImage3DPBO(target, level, x, y, z, wd, ht, dp, f, t, c.glInt64(10))
		default:
			g.TexSubImage3DSource(target, level, x, y, z, wd, ht, dp, f, t, w.glSource(c, 10))
		}
		return u
	})
	only2("copyTexSubImage3D", 9, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.CopyTexSubImage3D(c.glEnum(0), c.glInt(1), c.glInt(2), c.glInt(3), c.glInt(4), c.glInt(5), c.glInt(6), c.glInt(7), c.glInt(8))
		return u
	})
	only2("compressedTexImage3D", 8, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.CompressedTexImage(); return u })
	only2("compressedTexSubImage3D", 10, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.CompressedTexImage(); return u })
	only2("getFragDataLocation", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Int(int(g.GetFragDataLocation(glObj[*webgl.Program](c, 0, "WebGLProgram", false), c.Str(1))))
	})
	loc := func(c *Call) *webgl.UniformLocation {
		return glObj[*webgl.UniformLocation](c, 0, "WebGLUniformLocation", true)
	}
	for n := 1; n <= 4; n++ {
		n := n
		suffix := string(rune('0' + n))
		only2("uniform"+suffix+"ui", n+1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
			l := loc(c)
			v := make([]uint32, n)
			for k := range v {
				v[k] = c.glEnum(1 + k)
			}
			g.Uniformui(l, n, v, false)
			return u
		})
		only2("uniform"+suffix+"uiv", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
			l := loc(c)
			v, ok := c.glUintsSub(1, 2)
			if !ok {
				g.ReportError(webgl.INVALID_VALUE)
				return u
			}
			g.Uniformui(l, n, v, true)
			return u
		})
	}
	for _, m := range [][3]int{{2, 3}, {3, 2}, {2, 4}, {4, 2}, {3, 4}, {4, 3}} {
		cols, rows := m[0], m[1]
		name := "uniformMatrix" + string(rune('0'+cols)) + "x" + string(rune('0'+rows)) + "fv"
		only2(name, 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
			l := loc(c)
			tr := c.Bool(1)
			v, ok := c.glFloatsSub(2, 3)
			if !ok {
				g.ReportError(webgl.INVALID_VALUE)
				return u
			}
			g.UniformMatrixf(l, cols, rows, tr, v)
			return u
		})
	}
	only2("vertexAttribI4i", 5, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.VertexAttribI4i(c.glEnum(0), [4]int32{c.glInt(1), c.glInt(2), c.glInt(3), c.glInt(4)})
		return u
	})
	only2("vertexAttribI4iv", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		i := c.glEnum(0)
		v := c.glInts(1)
		if len(v) < 4 {
			g.ReportError(webgl.INVALID_VALUE)
			return u
		}
		g.VertexAttribI4i(i, [4]int32(v[:4]))
		return u
	})
	only2("vertexAttribI4ui", 5, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.VertexAttribI4ui(c.glEnum(0), [4]uint32{c.glEnum(1), c.glEnum(2), c.glEnum(3), c.glEnum(4)})
		return u
	})
	only2("vertexAttribI4uiv", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		i := c.glEnum(0)
		v := c.glUints(1)
		if len(v) < 4 {
			g.ReportError(webgl.INVALID_VALUE)
			return u
		}
		g.VertexAttribI4ui(i, [4]uint32(v[:4]))
		return u
	})
	only2("vertexAttribIPointer", 5, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.VertexAttribIPointer(c.glEnum(0), c.glInt(1), c.glEnum(2), c.glInt(3), c.glInt64(4))
		return u
	})
	only2("vertexAttribDivisor", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.VertexAttribDivisor(c.glEnum(0), c.glEnum(1))
		return u
	})
	only2("drawArraysInstanced", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DrawArraysInstanced(c.glEnum(0), c.glInt(1), c.glInt(2), c.glInt(3))
		return u
	})
	only2("drawElementsInstanced", 5, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DrawElementsInstanced(c.glEnum(0), c.glInt(1), c.glEnum(2), c.glInt64(3), c.glInt(4))
		return u
	})
	only2("drawRangeElements", 6, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DrawRangeElements(c.glEnum(0), c.glEnum(1), c.glEnum(2), c.glInt(3), c.glEnum(4), c.glInt64(5))
		return u
	})
	only2("drawBuffers", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.DrawBuffers(c.glEnums(0)); return u })
	only2("clearBufferfv", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		b, db := c.glEnum(0), c.glInt(1)
		v := c.glFloats(2)
		off := uint64(c.ULong(3))
		if off > uint64(len(v)) {
			g.ReportError(webgl.INVALID_VALUE)
			return u
		}
		g.ClearBufferfv(b, db, v[off:])
		return u
	})
	only2("clearBufferiv", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		b, db := c.glEnum(0), c.glInt(1)
		v := c.glInts(2)
		off := uint64(c.ULong(3))
		if off > uint64(len(v)) {
			g.ReportError(webgl.INVALID_VALUE)
			return u
		}
		g.ClearBufferiv(b, db, v[off:])
		return u
	})
	only2("clearBufferuiv", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		b, db := c.glEnum(0), c.glInt(1)
		v := c.glUints(2)
		off := uint64(c.ULong(3))
		if off > uint64(len(v)) {
			g.ReportError(webgl.INVALID_VALUE)
			return u
		}
		g.ClearBufferuiv(b, db, v[off:])
		return u
	})
	only2("clearBufferfi", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.ClearBufferfi(c.glEnum(0), c.glInt(1), c.glFloat(2), c.glInt(3))
		return u
	})
	// Queries
	only2("createQuery", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { return h.glValue(g.CreateQuery(), false) })
	only2("deleteQuery", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteQuery(glObj[*webgl.Query](c, 0, "WebGLQuery", true))
		return u
	})
	only2("isQuery", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsQuery(glObj[*webgl.Query](c, 0, "WebGLQuery", true)))
	})
	only2("beginQuery", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BeginQuery(c.glEnum(0), glObj[*webgl.Query](c, 1, "WebGLQuery", false))
		return u
	})
	only2("endQuery", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.EndQuery(c.glEnum(0)); return u })
	only2("getQuery", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetQuery(c.glEnum(0), c.glEnum(1)), false)
	})
	only2("getQueryParameter", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetQueryParameter(glObj[*webgl.Query](c, 0, "WebGLQuery", false), c.glEnum(1)), false)
	})
	// Samplers
	only2("createSampler", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { return h.glValue(g.CreateSampler(), false) })
	only2("deleteSampler", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteSampler(glObj[*webgl.Sampler](c, 0, "WebGLSampler", true))
		return u
	})
	only2("isSampler", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsSampler(glObj[*webgl.Sampler](c, 0, "WebGLSampler", true)))
	})
	only2("bindSampler", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BindSampler(c.glEnum(0), glObj[*webgl.Sampler](c, 1, "WebGLSampler", true))
		return u
	})
	only2("samplerParameteri", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.SamplerParameteri(glObj[*webgl.Sampler](c, 0, "WebGLSampler", false), c.glEnum(1), c.glInt(2))
		return u
	})
	only2("samplerParameterf", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.SamplerParameterf(glObj[*webgl.Sampler](c, 0, "WebGLSampler", false), c.glEnum(1), c.glFloat(2))
		return u
	})
	only2("getSamplerParameter", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetSamplerParameter(glObj[*webgl.Sampler](c, 0, "WebGLSampler", false), c.glEnum(1)), false)
	})
	// Syncs
	only2("fenceSync", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.FenceSync(c.glEnum(0), c.glEnum(1)), false)
	})
	only2("isSync", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsSync(glObj[*webgl.Sync](c, 0, "WebGLSync", true)))
	})
	only2("deleteSync", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteSync(glObj[*webgl.Sync](c, 0, "WebGLSync", true))
		return u
	})
	only2("clientWaitSync", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		s := glObj[*webgl.Sync](c, 0, "WebGLSync", false)
		return Num(float64(g.ClientWaitSync(s, c.glEnum(1), int64(c.glUint64(2)))))
	})
	only2("waitSync", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		s := glObj[*webgl.Sync](c, 0, "WebGLSync", false)
		g.WaitSync(s, c.glEnum(1), c.glInt64(2))
		return u
	})
	only2("getSyncParameter", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetSyncParameter(glObj[*webgl.Sync](c, 0, "WebGLSync", false), c.glEnum(1)), false)
	})
	// Transform feedback
	only2("createTransformFeedback", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.CreateTransformFeedback(), false)
	})
	only2("deleteTransformFeedback", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteTransformFeedback(glObj[*webgl.TransformFeedback](c, 0, "WebGLTransformFeedback", true))
		return u
	})
	only2("isTransformFeedback", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsTransformFeedback(glObj[*webgl.TransformFeedback](c, 0, "WebGLTransformFeedback", true)))
	})
	only2("bindTransformFeedback", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BindTransformFeedback(c.glEnum(0), glObj[*webgl.TransformFeedback](c, 1, "WebGLTransformFeedback", true))
		return u
	})
	only2("beginTransformFeedback", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BeginTransformFeedback(c.glEnum(0))
		return u
	})
	only2("endTransformFeedback", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.EndTransformFeedback(); return u })
	only2("transformFeedbackVaryings", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		p := glObj[*webgl.Program](c, 0, "WebGLProgram", false)
		g.TransformFeedbackVaryings(p, c.glStrings(1), c.glEnum(2))
		return u
	})
	only2("getTransformFeedbackVarying", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetTransformFeedbackVarying(glObj[*webgl.Program](c, 0, "WebGLProgram", false), c.glEnum(1)), false)
	})
	only2("pauseTransformFeedback", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.PauseTransformFeedback(); return u })
	only2("resumeTransformFeedback", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value { g.ResumeTransformFeedback(); return u })
	// Uniform buffers
	only2("bindBufferBase", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BindBufferBase(c.glEnum(0), c.glEnum(1), glObj[*webgl.Buffer](c, 2, "WebGLBuffer", true))
		return u
	})
	only2("bindBufferRange", 5, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BindBufferRange(c.glEnum(0), c.glEnum(1), glObj[*webgl.Buffer](c, 2, "WebGLBuffer", true), c.glInt64(3), c.glInt64(4))
		return u
	})
	only2("getIndexedParameter", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.GetIndexedParameter(c.glEnum(0), c.glEnum(1)), false)
	})
	only2("getUniformIndices", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		p := glObj[*webgl.Program](c, 0, "WebGLProgram", false)
		r := g.GetUniformIndices(p, c.glStrings(1))
		if r == nil {
			return js.Null
		}
		return h.glValue(r, true)
	})
	only2("getActiveUniforms", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		p := glObj[*webgl.Program](c, 0, "WebGLProgram", false)
		return h.glValue(g.GetActiveUniforms(p, c.glEnums(1), c.glEnum(2)), true)
	})
	only2("getUniformBlockIndex", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Num(float64(g.GetUniformBlockIndex(glObj[*webgl.Program](c, 0, "WebGLProgram", false), c.Str(1))))
	})
	only2("getActiveUniformBlockParameter", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		p := glObj[*webgl.Program](c, 0, "WebGLProgram", false)
		return h.glValue(g.GetActiveUniformBlockParameter(p, c.glEnum(1), c.glEnum(2)), false)
	})
	only2("getActiveUniformBlockName", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return StrOrNull(g.GetActiveUniformBlockName(glObj[*webgl.Program](c, 0, "WebGLProgram", false), c.glEnum(1)))
	})
	only2("uniformBlockBinding", 3, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.UniformBlockBinding(glObj[*webgl.Program](c, 0, "WebGLProgram", false), c.glEnum(1), c.glEnum(2))
		return u
	})
	// Vertex arrays
	only2("createVertexArray", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.CreateVertexArray(), false)
	})
	only2("deleteVertexArray", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteVertexArray(glObj[*webgl.VertexArray](c, 0, "WebGLVertexArrayObject", true))
		return u
	})
	only2("isVertexArray", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsVertexArray(glObj[*webgl.VertexArray](c, 0, "WebGLVertexArrayObject", true)))
	})
	only2("bindVertexArray", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BindVertexArray(glObj[*webgl.VertexArray](c, 0, "WebGLVertexArrayObject", true))
		return u
	})
}

// ---------------------------------------------------------------------------
// Extensions

// glExtConsts lists the constants of the extension interfaces.
var glExtConsts = map[string][][2]any{
	"ANGLE_instanced_arrays":         {{"VERTEX_ATTRIB_ARRAY_DIVISOR_ANGLE", 0x88FE}},
	"OES_vertex_array_object":        {{"VERTEX_ARRAY_BINDING_OES", 0x85B5}},
	"OES_standard_derivatives":       {{"FRAGMENT_SHADER_DERIVATIVE_HINT_OES", 0x8B8B}},
	"OES_texture_half_float":         {{"HALF_FLOAT_OES", 0x8D61}},
	"WEBGL_depth_texture":            {{"UNSIGNED_INT_24_8_WEBGL", 0x84FA}},
	"EXT_blend_minmax":               {{"MIN_EXT", 0x8007}, {"MAX_EXT", 0x8008}},
	"EXT_texture_filter_anisotropic": {{"TEXTURE_MAX_ANISOTROPY_EXT", 0x84FE}, {"MAX_TEXTURE_MAX_ANISOTROPY_EXT", 0x84FF}},
	"WEBGL_debug_renderer_info":      {{"UNMASKED_VENDOR_WEBGL", 0x9245}, {"UNMASKED_RENDERER_WEBGL", 0x9246}},
	"KHR_parallel_shader_compile":    {{"COMPLETION_STATUS_KHR", 0x91B1}},
	"EXT_sRGB": {{"SRGB_EXT", 0x8C40}, {"SRGB_ALPHA_EXT", 0x8C42}, {"SRGB8_ALPHA8_EXT", 0x8C43},
		{"FRAMEBUFFER_ATTACHMENT_COLOR_ENCODING_EXT", 0x8210}},
	"EXT_color_buffer_half_float": {{"RGBA16F_EXT", 0x881A}, {"RGB16F_EXT", 0x881B},
		{"FRAMEBUFFER_ATTACHMENT_COMPONENT_TYPE_EXT", 0x8211}, {"UNSIGNED_NORMALIZED_EXT", 0x8C17}},
	"WEBGL_color_buffer_float": {{"RGBA32F_EXT", 0x8814}, {"FRAMEBUFFER_ATTACHMENT_COMPONENT_TYPE_EXT", 0x8211},
		{"UNSIGNED_NORMALIZED_EXT", 0x8C17}},
}

var glExtNames = []string{"ANGLE_instanced_arrays", "EXT_blend_minmax", "EXT_color_buffer_float", "EXT_color_buffer_half_float",
	"EXT_float_blend", "EXT_frag_depth", "EXT_shader_texture_lod", "EXT_sRGB", "EXT_texture_filter_anisotropic",
	"KHR_parallel_shader_compile", "OES_element_index_uint", "OES_fbo_render_mipmap", "OES_standard_derivatives",
	"OES_texture_float", "OES_texture_float_linear", "OES_texture_half_float", "OES_texture_half_float_linear",
	"OES_vertex_array_object", "WEBGL_color_buffer_float", "WEBGL_debug_renderer_info", "WEBGL_depth_texture",
	"WEBGL_draw_buffers", "WEBGL_lose_context"}

func (w *Window) installGLExtensions() {
	u := js.Undefined
	cls := map[string]*Class{}
	for _, n := range glExtNames {
		cl := w.HiddenClass(n, "")
		cls[n] = cl
		for _, kv := range glExtConsts[n] {
			cl.Const(kv[0].(string), float64(kv[1].(int)))
		}
	}
	m := func(ext, name string, req int, fn glFn) {
		cls[ext].Method(name, req, func(c *Call) js.Value {
			e := HostAs[*glExtHost](c)
			c.Need(req)
			if e.lost {
				switch {
				case name == "createVertexArrayOES":
					return e.h.glValue(e.h.ctx.LostVertexArray(), false)
				case strings.HasPrefix(name, "is"):
					return Bool(false)
				case strings.HasPrefix(name, "create"), strings.HasPrefix(name, "get"):
					return js.Null
				}
				return js.Undefined
			}
			return fn(c, e.h, e.h.ctx)
		})
	}
	db := cls["WEBGL_draw_buffers"]
	for i := 0; i < 16; i++ {
		db.Const("COLOR_ATTACHMENT"+strconv.Itoa(i)+"_WEBGL", float64(0x8CE0+i))
		db.Const("DRAW_BUFFER"+strconv.Itoa(i)+"_WEBGL", float64(0x8825+i))
	}
	db.Const("MAX_COLOR_ATTACHMENTS_WEBGL", 0x8CDF).Const("MAX_DRAW_BUFFERS_WEBGL", 0x8824)
	m("WEBGL_draw_buffers", "drawBuffersWEBGL", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DrawBuffers(c.glEnums(0))
		return u
	})
	m("ANGLE_instanced_arrays", "drawArraysInstancedANGLE", 4, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DrawArraysInstanced(c.glEnum(0), c.glInt(1), c.glInt(2), c.glInt(3))
		return u
	})
	m("ANGLE_instanced_arrays", "drawElementsInstancedANGLE", 5, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DrawElementsInstanced(c.glEnum(0), c.glInt(1), c.glEnum(2), c.glInt64(3), c.glInt(4))
		return u
	})
	m("ANGLE_instanced_arrays", "vertexAttribDivisorANGLE", 2, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.VertexAttribDivisor(c.glEnum(0), c.glEnum(1))
		return u
	})
	m("OES_vertex_array_object", "createVertexArrayOES", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return h.glValue(g.CreateVertexArray(), false)
	})
	m("OES_vertex_array_object", "deleteVertexArrayOES", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.DeleteVertexArray(glObj[*webgl.VertexArray](c, 0, "WebGLVertexArrayObjectOES", true))
		return u
	})
	m("OES_vertex_array_object", "isVertexArrayOES", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		return Bool(g.IsVertexArray(glObj[*webgl.VertexArray](c, 0, "WebGLVertexArrayObjectOES", true)))
	})
	m("OES_vertex_array_object", "bindVertexArrayOES", 1, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.BindVertexArray(glObj[*webgl.VertexArray](c, 0, "WebGLVertexArrayObjectOES", true))
		return u
	})
	m("WEBGL_lose_context", "loseContext", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		g.LoseContext()
		return u
	})
	m("WEBGL_lose_context", "restoreContext", 0, func(c *Call, h *glHost, g *webgl.Context) js.Value {
		h.requestRestore()
		return u
	})
}

// extension implements getExtension.
func (h *glHost) extension(name string) js.Value {
	canon := h.ctx.GetExtension(name)
	if canon == "" {
		return js.Null
	}
	if o := h.ext[canon]; o != nil {
		return o.Value()
	}
	cl := h.w.classes[canon]
	if cl == nil {
		return js.Null
	}
	o := h.w.rt.NewHostObject(cl.JS, &glExtHost{h: h})
	h.ext[canon] = o
	return o.Value()
}
