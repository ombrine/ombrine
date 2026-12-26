# webgl/tex leftovers

- MSAA: renderbufferStorageMultisample stores single-sample (Renderbuffer.Samples is only reported back). MAX_SAMPLES 4 is fine for M1. Real multisampling would need per-sample storage plus a resolve in raster.Blit.
- Done (2026-12-25): Seamless cube filtering at face corners averages the three texels that meet at the corner per ES 3.0 3.8.9.1.
- Anisotropic filtering is accepted (Sampler.MaxAnisotropy) but sampling is isotropic.
- Fast paths: RGBA8 and SRGB8_ALPHA8 2D textures (no offsets, not shadow) get specialised bilinear and LINEAR_MIPMAP_* kernels, with sRGB decoded through the 256-entry srgbToLin table. Output is bit-identical to the generic path (TestFastMipLinear). texel decodes RGBA8, SRGB8_ALPHA8, R8, A8, L8, LA8, RG8, RGB8 and SRGB8 inline. Possible next steps: RGBA16F, 2D arrays and cube maps.
- Uploads with format conversion go pixel by pixel through generic codecs. Identical layouts, RGBA8 image sources, RGB/SRGB_EXT UNSIGNED_BYTE to RGBA8/SRGB8_ALPHA8, and byte-level premultiply on RGBA/SRGB_ALPHA_EXT UNSIGNED_BYTE to RGBA8/SRGB8_ALPHA8 (done 2026-12-25) use fast paths.
- CopyImage converts texel by texel through float (or through linear space when sRGB is involved).
- Compressed texture formats: not in M1.
- 16-bit normalised formats (EXT_texture_norm16) are not in the extension allowlist.
- Done (2026-12-25): texelFetch on an incomplete texture returns (0,0,0,0), matching ANGLE and GPU mode (glslgen).
- Done: DOM <img> sources reach WebGL straight-alpha and full-precision through WebGLImageHost.ImageForWebGL (webapi/webgl_conv.go).
- png-image-types (2 asserts, 16-bit PNG with alpha 0x4040 reads G=123 instead of 127): createImageBitmap premultiplyAlpha "none" already uses ImageForWebGL (webapi/canvas_image.go straightImage); "default" still goes through the premultiplied 8-bit bitmap (fix belongs in webapi/canvas_image.go).
