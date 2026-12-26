package webapi

// WebGPU without an adapter: navigator.gpu (GPU), as Chromium 156 has it
// on a machine where no WebGPU adapter is available (the case of
// Chromium on Linux without a supported Vulkan driver, and of every
// configuration of this browser, which has no WebGPU implementation):
// requestAdapter() resolves to null, after validating its options as
// Chromium does; getPreferredCanvasFormat() and wgslLanguageFeatures
// answer as Chromium does, since they do not depend on an adapter. The
// other WebGPU interfaces exist, as in Chromium, but no object of theirs
// can be obtained (chromeshells.go). [SecureContext], exposed in windows
// and workers.

import (
	"browser/js"
	"browser/netload"
)

// wgslLanguageFeatures is Chromium 156's WGSLLanguageFeatures set, in its
// iteration order (measured on Linux; it does not depend on an adapter).
var wgslLanguageFeatures = []string{
	"packed_4x8_integer_dot_product",
	"subgroup_uniformity",
	"immediate_address_space",
	"linear_indexing",
	"subgroup_id",
	"readonly_and_readwrite_storage_textures",
	"swizzle_assignment",
	"unrestricted_pointer_parameters",
	"buffer_view",
	"pointer_composite_access",
	"texture_and_sampler_let",
	"texture_formats_tier1",
	"uniform_buffer_standard_layout",
}

type gpuHost struct{ features js.Value }

type wgslFeaturesHost struct{}

// Stub: reports unavailable as Chromium does without a WebGPU adapter:
// requestAdapter() resolves null. A real implementation needs a WebGPU
// stack (WGSL compiler, validation, a Vulkan/Metal/D3D12 backend in the
// sandboxed GPU helper); see webapi/TODO.md.
func (w *Window) installGPU() {
	nav := w.classes["Navigator"]
	if w.wk != nil {
		nav = w.classes["WorkerNavigator"]
	}
	if nav == nil || !w.secureContext() || w.classes["GPU"] != nil {
		return
	}
	// WGSLLanguageFeatures: a read-only setlike<DOMString>
	wf := w.DefineClass("WGSLLanguageFeatures", "", nil, 0)
	wfEntries := func(c *Call) [][2]js.Value {
		HostAs[*wgslFeaturesHost](c)
		es := make([][2]js.Value, len(wgslLanguageFeatures))
		for i, f := range wgslLanguageFeatures {
			es[i] = [2]js.Value{Str(f), Str(f)}
		}
		return es
	}
	wf.Getter("size", func(c *Call) js.Value {
		HostAs[*wgslFeaturesHost](c)
		return Int(len(wgslLanguageFeatures))
	})
	ll := w.newListLike(wf, wfEntries)
	ll.define("entries", "forEach")
	wf.Method("has", 1, func(c *Call) js.Value {
		HostAs[*wgslFeaturesHost](c)
		k := c.Str(0)
		for _, f := range wgslLanguageFeatures {
			if f == k {
				return Bool(true)
			}
		}
		return Bool(false)
	})
	ll.define("keys", "values")
	ll.iterable("values")

	g := w.DefineClass("GPU", "", nil, 0)
	g.Getter("wgslLanguageFeatures", func(c *Call) js.Value { return HostAs[*gpuHost](c).features })
	// the swap chain format Chromium prefers: BGRA on Windows and macOS,
	// RGBA elsewhere (Linux, ChromeOS on ARM, Android)
	format := "rgba8unorm"
	switch netload.UAProfileOf(w.navigatorUA()).OS {
	case netload.UAOSWindows, netload.UAOSMacOS:
		format = "bgra8unorm"
	}
	g.Method("getPreferredCanvasFormat", 0, func(c *Call) js.Value {
		HostAs[*gpuHost](c)
		return Str(format)
	})
	g.PromiseMethod("requestAdapter", 0, func(c *Call) js.Value {
		HostAs[*gpuHost](c)
		const pfx = "Failed to execute 'requestAdapter' on 'GPU': "
		if a := c.Arg(0); !a.IsNullish() {
			o := a.Object()
			if o == nil {
				c.TypeError("%s", pfx+"The provided value is not of type 'GPURequestAdapterOptions'.")
			}
			// dictionary members in WebIDL order: featureLevel (a
			// DOMString: unknown levels give no adapter, no error),
			// forceFallbackAdapter, powerPreference (an enum), xrCompatible
			if v := c.Get(o, "featureLevel"); !v.IsUndefined() {
				w.toStr(v)
			}
			c.RT.ToBoolean(c.Get(o, "forceFallbackAdapter"))
			if v := c.Get(o, "powerPreference"); !v.IsUndefined() {
				if s := w.toStr(v); s != "low-power" && s != "high-performance" {
					c.TypeError("%s", pfx+"Failed to read the 'powerPreference' property from 'GPURequestAdapterOptions': The provided value '"+s+"' is not a valid enum value of type GPUPowerPreference.")
				}
			}
			c.RT.ToBoolean(c.Get(o, "xrCompatible"))
		}
		return w.ResolvedPromise(js.Null) // no adapter is available
	})
	w.defineShells(gpuShells)

	features := w.rt.NewHostObject(wf.JS, &wgslFeaturesHost{}).Value()
	obj := w.rt.NewHostObject(g.JS, &gpuHost{features: features}).Value()
	nav.Getter("gpu", func(c *Call) js.Value { return obj })
}
