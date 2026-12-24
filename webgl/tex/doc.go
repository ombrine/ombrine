// Package tex is the texture and renderbuffer storage of the software
// WebGL implementation (package webgl).
//
// It owns the table of every WebGL 2 sized internal format plus the
// WebGL 1 luminance/alpha formats (Format, Lookup, EffectiveFormat), the
// valid (internalformat, format, type) combinations (CheckCombo,
// CheckSubImage), pixel-store layouts for uploads and readback
// (PixelStore, ClientLayout, CheckRead), Image and Texture storage with
// hard size caps (ImageBytes lets callers charge budgets before
// allocating), mipmap generation, and sampling: Bind returns a Bound
// texture implementing the sir.Texture interface the shader interpreter
// reads. It depends on webgl/sir only.
package tex
