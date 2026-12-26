package webgl

import "strings"

// Extensions: the allowlist of the M1 brief. Everything else is denied
// (no timer queries, no compressed formats).

var extensions1 = []string{
	"ANGLE_instanced_arrays",
	"EXT_blend_minmax",
	"EXT_color_buffer_half_float",
	"EXT_float_blend",
	"EXT_frag_depth",
	"EXT_shader_texture_lod",
	"EXT_sRGB",
	"EXT_texture_filter_anisotropic",
	"KHR_parallel_shader_compile",
	"OES_element_index_uint",
	"OES_fbo_render_mipmap",
	"OES_standard_derivatives",
	"OES_texture_float",
	"OES_texture_float_linear",
	"OES_texture_half_float",
	"OES_texture_half_float_linear",
	"OES_vertex_array_object",
	"WEBGL_color_buffer_float",
	"WEBGL_debug_renderer_info",
	"WEBGL_depth_texture",
	"WEBGL_draw_buffers",
	"WEBGL_lose_context",
}

var extensions2 = []string{
	"EXT_color_buffer_float",
	"EXT_color_buffer_half_float",
	"EXT_float_blend",
	"EXT_texture_filter_anisotropic",
	"KHR_parallel_shader_compile",
	"OES_texture_float_linear",
	"WEBGL_debug_renderer_info",
	"WEBGL_lose_context",
}

// GetSupportedExtensions lists the extensions of this context version
// (nil when lost, as getSupportedExtensions returns null then).
func (c *Context) GetSupportedExtensions() []string {
	if c.lost {
		return nil
	}
	if c.version == WebGL2 {
		return append([]string(nil), extensions2...)
	}
	return append([]string(nil), extensions1...)
}

// GetExtension enables an extension by its (case-insensitive) name and
// returns its canonical name ("" when unsupported). WEBGL_lose_context
// may be obtained even while the context is lost.
func (c *Context) GetExtension(name string) string {
	list := extensions1
	if c.version == WebGL2 {
		list = extensions2
	}
	for _, e := range list {
		if strings.EqualFold(e, name) {
			if c.lost {
				return "" // null while lost (objects obtained before keep working)
			}
			c.ext[e] = true
			// Enabling an extension implicitly enables the ones it builds
			// on, as browsers do.
			switch e {
			case "WEBGL_color_buffer_float":
				c.ext["OES_texture_float"] = true
			case "EXT_color_buffer_half_float":
				if c.version == WebGL1 {
					c.ext["OES_texture_half_float"] = true
				}
			}
			return e
		}
	}
	return ""
}

// ExtensionEnabled reports whether GetExtension enabled name.
func (c *Context) ExtensionEnabled(name string) bool { return c.ext[name] }
