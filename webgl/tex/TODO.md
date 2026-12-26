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
- DOM image sources reach UploadImage as the engine's premultiplied 8-bit *image.RGBA. That loses colour at alpha 0 (gl-teximage zero-alpha.png) and the 10/16-bit precision tex-image-10bpc needs. The engine would have to hand WebGL the decoded straight-alpha image (NRGBA/NRGBA64); UploadImage's generic path already handles those.
- png-image-types (2 asserts, 16-bit PNG with alpha 0x4040 reads G=123 instead of 127). imagecodec, engine ImageForWebGL and tex.UploadImage all give 127, checked with imagecodec.DecodeBytes on the CTS PNG. The loss comes from the ImageBitmap built from the <img>: createImageBitmap goes through the premultiplied 8-bit bitmap (G 0x7F7F with A 0x4040 becomes 31/64) and unpremultiplies to 123. Fix belongs in webapi createImageBitmap: build from ImageForWebGL when premultiplyAlpha is none/default.
