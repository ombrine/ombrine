package webgl

import (
	"image"
	"math"

	"browser/webgl/tex"
)

// Texture objects: bindings, parameters, image specification (texImage,
// texSubImage, texStorage, copyTex*), mipmaps, samplers.

// texBindTarget resolves an image target (TEXTURE_2D, a cube face,
// TEXTURE_3D, TEXTURE_2D_ARRAY) to the binding target and the cube face.
func (c *Context) texImageTarget(target uint32, dims int) (bind uint32, face int, ok bool) {
	switch dims {
	case 2:
		switch {
		case target == TEXTURE_2D:
			return TEXTURE_2D, 0, true
		case target >= TEXTURE_CUBE_MAP_POSITIVE_X && target <= TEXTURE_CUBE_MAP_NEGATIVE_Z:
			return TEXTURE_CUBE_MAP, int(target - TEXTURE_CUBE_MAP_POSITIVE_X), true
		}
	case 3:
		if target == TEXTURE_3D || target == TEXTURE_2D_ARRAY {
			return target, 0, true
		}
	}
	c.setError(INVALID_ENUM)
	return 0, 0, false
}

func toTexTarget(t uint32) tex.Target {
	switch t {
	case TEXTURE_CUBE_MAP:
		return tex.TargetCube
	case TEXTURE_3D:
		return tex.Target3D
	case TEXTURE_2D_ARRAY:
		return tex.Target2DArray
	}
	return tex.Target2D
}

// texSlot returns the binding of target on the active unit.
func (c *Context) texSlot(target uint32) **Texture {
	u := &c.st.units[c.st.activeTex]
	switch target {
	case TEXTURE_2D:
		return &u.tex2D
	case TEXTURE_CUBE_MAP:
		return &u.cube
	}
	if c.version == WebGL2 {
		switch target {
		case TEXTURE_3D:
			return &u.tex3D
		case TEXTURE_2D_ARRAY:
			return &u.tex2DArray
		}
	}
	c.setError(INVALID_ENUM)
	return nil
}

// ActiveTexture selects the active texture unit.
func (c *Context) ActiveTexture(unit uint32) {
	if c.lost {
		return
	}
	if unit < TEXTURE0 || unit >= TEXTURE0+maxTextureUnits {
		c.setError(INVALID_ENUM)
		return
	}
	c.st.activeTex = int(unit - TEXTURE0)
}

// BindTexture binds t (nil unbinds) to target on the active unit. A
// texture's target is fixed by its first bind.
func (c *Context) BindTexture(target uint32, t *Texture) {
	if c.lost {
		return
	}
	if t != nil && !c.checkObj(&t.object, INVALID_OPERATION) {
		return
	}
	slot := c.texSlot(target)
	if slot == nil {
		return
	}
	if t != nil {
		if t.target != 0 && t.target != target {
			c.setError(INVALID_OPERATION)
			return
		}
		if t.target == 0 {
			t.target = target
			t.tx = tex.NewTexture(toTexTarget(target))
		}
	}
	*slot = t
}

// boundTexture returns the texture bound to a binding target on the
// active unit (INVALID_OPERATION if none).
func (c *Context) boundTexture(bind uint32) *Texture {
	slot := c.texSlot(bind)
	if slot == nil {
		return nil
	}
	if *slot == nil {
		c.setError(INVALID_OPERATION)
		return nil
	}
	return *slot
}

// ---------------------------------------------------------------------------
// Parameters

func validMinFilter(v uint32) bool {
	switch v {
	case NEAREST, LINEAR, NEAREST_MIPMAP_NEAREST, LINEAR_MIPMAP_NEAREST, NEAREST_MIPMAP_LINEAR, LINEAR_MIPMAP_LINEAR:
		return true
	}
	return false
}

func validWrap(v uint32) bool { return v == REPEAT || v == CLAMP_TO_EDGE || v == MIRRORED_REPEAT }

// setSamplerParam applies a sampler parameter shared by textures and
// sampler objects; it reports whether pname was one of them (errors are
// recorded).
func (c *Context) setSamplerParam(s *tex.Sampler, pname uint32, f float32, isFloat bool) bool {
	iv := uint32(int32(f))
	if isFloat && f != float32(math.Trunc(float64(f))) {
		iv = 0xFFFFFFFF // non-integral values are never valid enums
	}
	gl2 := c.version == WebGL2
	bad := func() bool { c.setError(INVALID_ENUM); return true }
	switch pname {
	case TEXTURE_MAG_FILTER:
		if iv != NEAREST && iv != LINEAR {
			return bad()
		}
		s.MagFilter = iv
	case TEXTURE_MIN_FILTER:
		if !validMinFilter(iv) {
			return bad()
		}
		s.MinFilter = iv
	case TEXTURE_WRAP_S, TEXTURE_WRAP_T:
		if !validWrap(iv) {
			return bad()
		}
		if pname == TEXTURE_WRAP_S {
			s.WrapS = iv
		} else {
			s.WrapT = iv
		}
	case TEXTURE_WRAP_R:
		if !gl2 {
			return false
		}
		if !validWrap(iv) {
			return bad()
		}
		s.WrapR = iv
	case TEXTURE_MIN_LOD, TEXTURE_MAX_LOD:
		if !gl2 {
			return false
		}
		if pname == TEXTURE_MIN_LOD {
			s.MinLod = f
		} else {
			s.MaxLod = f
		}
	case TEXTURE_COMPARE_MODE:
		if !gl2 {
			return false
		}
		if iv != NONE && iv != COMPARE_REF_TO_TEXTURE {
			return bad()
		}
		s.CompareMode = iv
	case TEXTURE_COMPARE_FUNC:
		if !gl2 {
			return false
		}
		if !validFunc(iv) {
			return bad()
		}
		s.CompareFunc = iv
	case TEXTURE_MAX_ANISOTROPY_EXT:
		if !c.ext["EXT_texture_filter_anisotropic"] {
			return false
		}
		if !(f >= 1) {
			c.setError(INVALID_VALUE)
			return true
		}
		s.MaxAnisotropy = min(f, 16)
	default:
		return false
	}
	return true
}

// TexParameterf sets a texture parameter from a float.
func (c *Context) TexParameterf(target, pname uint32, v float32) { c.texParam(target, pname, v, true) }

// TexParameteri sets a texture parameter from an int.
func (c *Context) TexParameteri(target, pname uint32, v int32) {
	c.texParam(target, pname, float32(v), false)
}

func (c *Context) texParam(target, pname uint32, f float32, isFloat bool) {
	if c.lost {
		return
	}
	t := c.boundTexture(target)
	if t == nil {
		return
	}
	switch pname {
	case TEXTURE_BASE_LEVEL, TEXTURE_MAX_LEVEL:
		if c.version != WebGL2 {
			break
		}
		if f < 0 {
			c.setError(INVALID_VALUE)
			return
		}
		v := int(min(f, 1<<20))
		if pname == TEXTURE_BASE_LEVEL {
			t.tx.BaseLevel = v
		} else {
			t.tx.MaxLevel = v
		}
		t.version++
		return
	}
	if c.setSamplerParam(&t.tx.Params, pname, f, isFloat) {
		t.version++
		return
	}
	c.setError(INVALID_ENUM)
}

func samplerParamValue(s *tex.Sampler, pname uint32, gl2, aniso bool) (any, bool) {
	switch pname {
	case TEXTURE_MAG_FILTER:
		return s.MagFilter, true
	case TEXTURE_MIN_FILTER:
		return s.MinFilter, true
	case TEXTURE_WRAP_S:
		return s.WrapS, true
	case TEXTURE_WRAP_T:
		return s.WrapT, true
	case TEXTURE_MAX_ANISOTROPY_EXT:
		if aniso {
			return s.MaxAnisotropy, true
		}
	}
	if !gl2 {
		return nil, false
	}
	switch pname {
	case TEXTURE_WRAP_R:
		return s.WrapR, true
	case TEXTURE_MIN_LOD:
		return s.MinLod, true
	case TEXTURE_MAX_LOD:
		return s.MaxLod, true
	case TEXTURE_COMPARE_MODE:
		return s.CompareMode, true
	case TEXTURE_COMPARE_FUNC:
		return s.CompareFunc, true
	}
	return nil, false
}

// GetTexParameter returns a texture parameter (uint32 enums, float32,
// int32 levels, bool immutability; nil on error).
func (c *Context) GetTexParameter(target, pname uint32) any {
	if c.lost {
		return nil
	}
	t := c.boundTexture(target)
	if t == nil {
		return nil
	}
	gl2 := c.version == WebGL2
	if v, ok := samplerParamValue(&t.tx.Params, pname, gl2, c.ext["EXT_texture_filter_anisotropic"]); ok {
		return v
	}
	if gl2 {
		switch pname {
		case TEXTURE_BASE_LEVEL:
			return int32(t.tx.BaseLevel)
		case TEXTURE_MAX_LEVEL:
			return int32(t.tx.MaxLevel)
		case TEXTURE_IMMUTABLE_FORMAT:
			return t.tx.Immutable() > 0
		case TEXTURE_IMMUTABLE_LEVELS:
			return int32(t.tx.Immutable())
		}
	}
	c.setError(INVALID_ENUM)
	return nil
}

// ---------------------------------------------------------------------------
// Samplers (WebGL 2)

// BindSampler binds a sampler object (nil unbinds) to a texture unit.
func (c *Context) BindSampler(unit uint32, s *Sampler) {
	if c.lost || !c.need2() {
		return
	}
	if s != nil && !c.checkObj(&s.object, INVALID_OPERATION) {
		return
	}
	if unit >= maxTextureUnits {
		c.setError(INVALID_VALUE)
		return
	}
	c.st.samplers[unit] = s
}

// SamplerParameterf sets a sampler parameter from a float.
func (c *Context) SamplerParameterf(s *Sampler, pname uint32, v float32) {
	c.samplerParam(s, pname, v, true)
}

// SamplerParameteri sets a sampler parameter from an int.
func (c *Context) SamplerParameteri(s *Sampler, pname uint32, v int32) {
	c.samplerParam(s, pname, float32(v), false)
}

func (c *Context) samplerParam(s *Sampler, pname uint32, f float32, isFloat bool) {
	if c.lost || !c.need2() || s == nil {
		return
	}
	if !c.checkObj(&s.object, INVALID_OPERATION) {
		return
	}
	if !c.setSamplerParam(&s.params, pname, f, isFloat) {
		c.setError(INVALID_ENUM)
	}
}

// GetSamplerParameter returns a sampler parameter (nil on error).
func (c *Context) GetSamplerParameter(s *Sampler, pname uint32) any {
	if c.lost || !c.need2() || s == nil {
		return nil
	}
	if !c.checkObj(&s.object, INVALID_OPERATION) {
		return nil
	}
	v, ok := samplerParamValue(&s.params, pname, true, c.ext["EXT_texture_filter_anisotropic"])
	if !ok {
		c.setError(INVALID_ENUM)
		return nil
	}
	return v
}

// ---------------------------------------------------------------------------
// Image specification

// Source is a DOM image source (ImageData, img, canvas, video,
// ImageBitmap) already resolved and checked for CORS taint by the
// bindings: an *image.RGBA (premultiplied) or *image.NRGBA (straight
// alpha; ImageData) whose top row comes first.
type Source struct {
	Img image.Image
	// SourceSize takes width and height from the image (the WebGL 1
	// overloads without explicit dimensions).
	SourceSize bool
	// Raw uploads the pixels as given, ignoring UNPACK_FLIP_Y_WEBGL and
	// UNPACK_PREMULTIPLY_ALPHA_WEBGL (ImageBitmap sources).
	Raw bool
}

func (s *Source) size() (int32, int32) {
	if s.Img == nil {
		return 0, 0
	}
	b := s.Img.Bounds()
	return int32(b.Dx()), int32(b.Dy())
}

// domUploadOK reports whether (format, type) may take a DOM source
// (WebGL 2 "texture types and formats from DOM elements" table): integer
// formats only with UNSIGNED_BYTE, and no plain 16/32-bit integer types.
func domUploadOK(format, typ uint32) bool {
	switch format {
	case RED_INTEGER, RG_INTEGER, RGB_INTEGER, RGBA_INTEGER:
		return typ == UNSIGNED_BYTE
	case DEPTH_COMPONENT, DEPTH_STENCIL:
		return false
	}
	switch typ {
	case BYTE, SHORT, UNSIGNED_SHORT, INT, UNSIGNED_INT, UNSIGNED_INT_24_8, FLOAT_32_UNSIGNED_INT_24_8_REV:
		return false
	}
	return true
}

func log2i(v int32) int32 {
	n := int32(0)
	for v > 1 {
		v >>= 1
		n++
	}
	return n
}

func isPOT(v int32) bool { return v > 0 && v&(v-1) == 0 }

// maxSizeFor returns the size limit of a binding target.
func maxSizeFor(bind uint32) int32 {
	switch bind {
	case TEXTURE_CUBE_MAP:
		return maxCubeSize
	case TEXTURE_3D:
		return max3DSize
	}
	return maxTextureSize
}

// checkLevelSize validates level and size arguments of image
// specification calls.
func (c *Context) checkLevelSize(bind uint32, level, w, h, d int32) bool {
	mx := maxSizeFor(bind)
	if level < 0 || level > log2i(mx) {
		c.setError(INVALID_VALUE)
		return false
	}
	if w < 0 || h < 0 || d < 0 {
		c.setError(INVALID_VALUE)
		return false
	}
	lim := mx >> uint(level)
	if w > lim || h > lim {
		c.setError(INVALID_VALUE)
		return false
	}
	switch bind {
	case TEXTURE_3D:
		if d > lim {
			c.setError(INVALID_VALUE)
			return false
		}
	case TEXTURE_2D_ARRAY:
		if d > maxArrayLayers {
			c.setError(INVALID_VALUE)
			return false
		}
	case TEXTURE_CUBE_MAP:
		if w != h {
			c.setError(INVALID_VALUE)
			return false
		}
	}
	if c.version == WebGL1 && level > 0 && (!isPOT(w) || !isPOT(h)) {
		c.setError(INVALID_VALUE)
		return false
	}
	return true
}

func (c *Context) unpackParams(dims int) *tex.PixelStore {
	u := c.st.unpack
	p := &tex.PixelStore{Alignment: int(u.alignment), FlipY: c.st.flipY, Premultiply: c.st.premul}
	if c.version == WebGL2 {
		p.RowLength, p.SkipPixels, p.SkipRows = int(u.rowLength), int(u.skipPixels), int(u.skipRows)
		if dims == 3 {
			p.ImageHeight, p.SkipImages = int(u.imageHeight), int(u.skipImages)
		}
	}
	return p
}

// pixelSource is the data argument of a texImage/texSubImage call.
type pixelSource struct {
	view      *View  // ArrayBufferView (nil: null)
	srcOffset uint64 // WebGL 2 srcOffset (elements)
	pbo       bool   // PIXEL_UNPACK_BUFFER offset form
	pboOffset int64
	dom       *Source
}

// resolvePixels validates the data argument and returns the client bytes
// to upload (nil: zero-initialised / nothing) and unpack parameters.
// ok false means an error was recorded.
func (c *Context) resolvePixels(ps pixelSource, dims int, w, h, d int32, format, typ uint32) ([]byte, *tex.PixelStore, bool) {
	u := c.unpackParams(dims)
	pboBound := c.st.pixelUnpack != nil
	if ps.pbo || ps.view != nil {
		// WebGL 2 5.35: the skipped and uploaded pixels must fit in a row
		// (ROW_LENGTH, or width) and, for 3D, the rows in an image
		// (IMAGE_HEIGHT, or height)
		rl, ih := u.RowLength, u.ImageHeight
		if rl == 0 {
			rl = int(w)
		}
		if ih == 0 {
			ih = int(h)
		}
		if u.SkipPixels+int(w) > rl || (dims == 3 && u.SkipRows+int(h) > ih) {
			c.setError(INVALID_OPERATION)
			return nil, u, false
		}
	}
	switch {
	case ps.pbo:
		if !pboBound {
			c.setError(INVALID_OPERATION)
			return nil, u, false
		}
		if ps.pboOffset < 0 {
			c.setError(INVALID_VALUE)
			return nil, u, false
		}
		if c.tfConflict(c.st.pixelUnpack) {
			c.setError(INVALID_OPERATION)
			return nil, u, false
		}
		if u.FlipY || u.Premultiply {
			c.setError(INVALID_OPERATION)
			return nil, u, false
		}
		ct := clientTypes[typ]
		if ct.size > 0 && ps.pboOffset%int64(ct.size) != 0 {
			c.setError(INVALID_OPERATION)
			return nil, u, false
		}
		need, ok := c.unpackNeed(int(w), int(h), int(d), format, typ, u)
		if !ok {
			return nil, u, false
		}
		if c.gpu != nil {
			c.gpu.fresh(c.st.pixelUnpack)
		}
		data := c.st.pixelUnpack.data
		if ps.pboOffset > int64(len(data)) || need > int64(len(data))-ps.pboOffset {
			c.setError(INVALID_OPERATION)
			return nil, u, false
		}
		return data[ps.pboOffset:], u, true
	case ps.dom != nil:
		if pboBound {
			c.setError(INVALID_OPERATION)
			return nil, u, false
		}
		if ps.dom.Raw {
			u.FlipY, u.Premultiply = false, false
		}
		return nil, u, true // converted by the caller
	case ps.view == nil:
		if pboBound {
			c.setError(INVALID_OPERATION)
			return nil, u, false
		}
		return nil, u, true
	}
	if pboBound {
		c.setError(INVALID_OPERATION)
		return nil, u, false
	}
	if !viewMatches(ps.view.Type, typ) {
		c.setError(INVALID_OPERATION)
		return nil, u, false
	}
	if dims == 3 && (u.FlipY || u.Premultiply) {
		c.setError(INVALID_OPERATION)
		return nil, u, false
	}
	es := uint64(ps.view.Type.ElementSize())
	if ps.srcOffset > uint64(len(ps.view.Bytes))/es {
		c.setError(INVALID_OPERATION) // the CTS (views-with-offsets) wants this, not INVALID_VALUE
		return nil, u, false
	}
	data := ps.view.Bytes[ps.srcOffset*es:]
	need, ok := c.unpackNeed(int(w), int(h), int(d), format, typ, u)
	if !ok {
		return nil, u, false
	}
	if need > int64(len(data)) {
		c.setError(INVALID_OPERATION)
		return nil, u, false
	}
	return data, u, true
}

// unpackNeed returns the client bytes an upload reads (GLES 3.0 3.7.4).
func (c *Context) unpackNeed(w, h, d int, format, typ uint32, u *tex.PixelStore) (int64, bool) {
	l, err := tex.ClientLayout(u, w, h, d, format, typ)
	if err != nil {
		c.setError(texErr(err))
		return 0, false
	}
	return int64(l.Size), true
}

// imageFormatAt returns the format of an existing image (nil if none).
func imageAt(t *Texture, face int, level int32) *tex.Image {
	if t.tx == nil {
		return nil
	}
	return t.tx.Image(face, int(level))
}

// defineImage allocates a level (charging the budgets) and uploads data.
func (c *Context) defineImage(t *Texture, face int, level int32, fi *formatInfo, internal uint32, w, h, d int32) *tex.Image {
	tf := tex.Lookup(fi.sized)
	if tf == nil {
		c.setError(INVALID_ENUM)
		return nil
	}
	old := imageAt(t, face, level)
	n := imageBytes(fi, w, h, d)
	if old != nil {
		n = int64(w)*int64(h)*int64(d)*int64(tf.Bytes) - old.Bytes()
	} else {
		n = int64(w) * int64(h) * int64(d) * int64(tf.Bytes)
	}
	if !c.charge(n) {
		c.setError(OUT_OF_MEMORY)
		return nil
	}
	img, err := t.tx.Allocate(face, int(level), tf, internal, int(w), int(h), int(d))
	if err != nil {
		c.uncharge(n)
		c.setError(texErr(err))
		return nil
	}
	t.charged += n
	t.version++
	if c.gpu != nil {
		c.gpu.texDefine(t, face, level, img)
	}
	return img
}

func texErr(err error) uint32 {
	if e, ok := err.(tex.Error); ok {
		return uint32(e)
	}
	return INVALID_OPERATION
}

// TexImage2D implements texImage2D with an ArrayBufferView (or null)
// argument; srcOffset is WebGL 2's element offset.
func (c *Context) TexImage2D(target uint32, level, internalformat, width, height, border int32, format, typ uint32, pixels *View, srcOffset uint64) {
	c.texImage(2, target, level, internalformat, width, height, 1, border, format, typ, pixelSource{view: pixels, srcOffset: srcOffset})
}

// TexImage2DPBO implements texImage2D from PIXEL_UNPACK_BUFFER at offset.
func (c *Context) TexImage2DPBO(target uint32, level, internalformat, width, height, border int32, format, typ uint32, offset int64) {
	c.texImage(2, target, level, internalformat, width, height, 1, border, format, typ, pixelSource{pbo: true, pboOffset: offset})
}

// TexImage2DSource implements texImage2D from a DOM source. width and
// height < 0 mean "the source size" (the WebGL 1 overload).
func (c *Context) TexImage2DSource(target uint32, level, internalformat int32, width, height, border int32, format, typ uint32, src *Source) {
	if src == nil {
		c.setError(INVALID_VALUE)
		return
	}
	if src.SourceSize {
		width, height = src.size()
	}
	c.texImage(2, target, level, internalformat, width, height, 1, border, format, typ, pixelSource{dom: src})
}

// TexImage3D implements texImage3D with an ArrayBufferView (or null).
func (c *Context) TexImage3D(target uint32, level, internalformat, width, height, depth, border int32, format, typ uint32, pixels *View, srcOffset uint64) {
	if c.lost || !c.need2() {
		return
	}
	c.texImage(3, target, level, internalformat, width, height, depth, border, format, typ, pixelSource{view: pixels, srcOffset: srcOffset})
}

// TexImage3DPBO implements texImage3D from PIXEL_UNPACK_BUFFER.
func (c *Context) TexImage3DPBO(target uint32, level, internalformat, width, height, depth, border int32, format, typ uint32, offset int64) {
	if c.lost || !c.need2() {
		return
	}
	c.texImage(3, target, level, internalformat, width, height, depth, border, format, typ, pixelSource{pbo: true, pboOffset: offset})
}

// TexImage3DSource implements texImage3D from a DOM source: the source
// is a column of depth images of height rows (UNPACK_IMAGE_HEIGHT).
func (c *Context) TexImage3DSource(target uint32, level, internalformat, width, height, depth, border int32, format, typ uint32, src *Source) {
	if c.lost || !c.need2() {
		return
	}
	if src == nil {
		c.setError(INVALID_VALUE)
		return
	}
	c.texImage(3, target, level, internalformat, width, height, depth, border, format, typ, pixelSource{dom: src})
}

func (c *Context) texImage(dims int, target uint32, level, internalformat, w, h, d, border int32, format, typ uint32, ps pixelSource) {
	defer c.guardOp("texImage")
	if c.lost {
		return
	}
	bind, face, ok := c.texImageTarget(target, dims)
	if !ok {
		return
	}
	if c.texSlot(bind) == nil {
		return
	}
	fi, e := c.texFormat(internalformat, format, typ)
	if e != 0 {
		c.setError(e)
		return
	}
	if !c.checkLevelSize(bind, level, w, h, d) {
		return
	}
	if border != 0 {
		c.setError(INVALID_VALUE)
		return
	}
	t := c.boundTexture(bind)
	if t == nil {
		return
	}
	if t.tx.Immutable() > 0 {
		c.setError(INVALID_OPERATION)
		return
	}
	if ps.dom != nil && !domUploadOK(format, typ) {
		c.setError(INVALID_VALUE)
		return
	}
	if fi.isDepth() || fi.isStencil() {
		if c.version == WebGL1 && (bind != TEXTURE_2D || level != 0 || ps.view != nil || ps.dom != nil) {
			c.setError(INVALID_OPERATION)
			return
		}
		if bind == TEXTURE_3D || ps.dom != nil {
			c.setError(INVALID_OPERATION)
			return
		}
	}
	data, u, ok := c.resolvePixels(ps, dims, w, h, d, format, typ)
	if !ok {
		return
	}
	img := c.defineImage(t, face, level, fi, uint32(internalformat), w, h, d)
	if img == nil || w == 0 || h == 0 || d == 0 {
		return
	}
	var err error
	switch {
	case ps.dom != nil:
		err = img.UploadImage(0, 0, 0, int(w), int(h), int(d), format, typ, ps.dom.Img, u)
	case data != nil:
		err = img.Upload(0, 0, 0, int(w), int(h), int(d), format, typ, data, u)
	}
	if err != nil {
		c.setError(texErr(err))
	}
	if c.gpu != nil && (ps.dom != nil || data != nil) {
		c.gpu.texSubImage(t, face, level, img, 0, 0, 0, w, h, d)
	}
}

// TexSubImage2D implements texSubImage2D with an ArrayBufferView.
func (c *Context) TexSubImage2D(target uint32, level, x, y, width, height int32, format, typ uint32, pixels *View, srcOffset uint64) {
	if pixels == nil {
		if !c.lost {
			c.setError(INVALID_VALUE)
		}
		return
	}
	c.texSubImage(2, target, level, x, y, 0, width, height, 1, format, typ, pixelSource{view: pixels, srcOffset: srcOffset})
}

// TexSubImage2DPBO implements texSubImage2D from PIXEL_UNPACK_BUFFER.
func (c *Context) TexSubImage2DPBO(target uint32, level, x, y, width, height int32, format, typ uint32, offset int64) {
	c.texSubImage(2, target, level, x, y, 0, width, height, 1, format, typ, pixelSource{pbo: true, pboOffset: offset})
}

// TexSubImage2DSource implements texSubImage2D from a DOM source (width,
// height < 0: the source size).
func (c *Context) TexSubImage2DSource(target uint32, level, x, y, width, height int32, format, typ uint32, src *Source) {
	if src == nil {
		c.setError(INVALID_VALUE)
		return
	}
	if src.SourceSize {
		width, height = src.size()
	}
	c.texSubImage(2, target, level, x, y, 0, width, height, 1, format, typ, pixelSource{dom: src})
}

// TexSubImage3D implements texSubImage3D with an ArrayBufferView.
func (c *Context) TexSubImage3D(target uint32, level, x, y, z, width, height, depth int32, format, typ uint32, pixels *View, srcOffset uint64) {
	if c.lost || !c.need2() {
		return
	}
	if pixels == nil {
		c.setError(INVALID_VALUE)
		return
	}
	c.texSubImage(3, target, level, x, y, z, width, height, depth, format, typ, pixelSource{view: pixels, srcOffset: srcOffset})
}

// TexSubImage3DPBO implements texSubImage3D from PIXEL_UNPACK_BUFFER.
func (c *Context) TexSubImage3DPBO(target uint32, level, x, y, z, width, height, depth int32, format, typ uint32, offset int64) {
	if c.lost || !c.need2() {
		return
	}
	c.texSubImage(3, target, level, x, y, z, width, height, depth, format, typ, pixelSource{pbo: true, pboOffset: offset})
}

// TexSubImage3DSource implements texSubImage3D from a DOM source.
func (c *Context) TexSubImage3DSource(target uint32, level, x, y, z, width, height, depth int32, format, typ uint32, src *Source) {
	if c.lost || !c.need2() {
		return
	}
	if src == nil {
		c.setError(INVALID_VALUE)
		return
	}
	c.texSubImage(3, target, level, x, y, z, width, height, depth, format, typ, pixelSource{dom: src})
}

func (c *Context) texSubImage(dims int, target uint32, level, x, y, z, w, h, d int32, format, typ uint32, ps pixelSource) {
	defer c.guardOp("texSubImage")
	if c.lost {
		return
	}
	bind, face, ok := c.texImageTarget(target, dims)
	if !ok {
		return
	}
	if c.texSlot(bind) == nil {
		return
	}
	if _, ok := clientTypes[typ]; !ok || formatComponents(format) == 0 {
		c.setError(INVALID_ENUM)
		return
	}
	if (c.version == WebGL2 && (typ == HALF_FLOAT_OES || format == SRGB_EXT || format == SRGB_ALPHA_EXT)) ||
		(c.version == WebGL1 && clientTypes[typ].gl2) {
		c.setError(INVALID_ENUM)
		return
	}
	t := c.boundTexture(bind)
	if t == nil {
		return
	}
	if level < 0 || level > log2i(maxSizeFor(bind)) {
		c.setError(INVALID_VALUE)
		return
	}
	if x < 0 || y < 0 || z < 0 || w < 0 || h < 0 || d < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	img := imageAt(t, face, level)
	if img == nil {
		c.setError(INVALID_OPERATION)
		return
	}
	if int64(x)+int64(w) > int64(img.W) || int64(y)+int64(h) > int64(img.H) || int64(z)+int64(d) > int64(img.D) {
		c.setError(INVALID_VALUE)
		return
	}
	if err := tex.CheckImageSubImage(c.caps(), img, format, typ); err != nil {
		c.setError(texErr(err))
		return
	}
	if ps.dom != nil && !domUploadOK(format, typ) {
		c.setError(INVALID_VALUE)
		return
	}
	if img.Fmt.HasDepth() || img.Fmt.HasStencil() {
		if c.version == WebGL1 || bind == TEXTURE_3D || ps.dom != nil {
			c.setError(INVALID_OPERATION)
			return
		}
	}
	data, u, ok := c.resolvePixels(ps, dims, w, h, d, format, typ)
	if !ok {
		return
	}
	if w == 0 || h == 0 || d == 0 {
		return
	}
	var err error
	switch {
	case ps.dom != nil:
		err = img.UploadImage(int(x), int(y), int(z), int(w), int(h), int(d), format, typ, ps.dom.Img, u)
	case data != nil:
		err = img.Upload(int(x), int(y), int(z), int(w), int(h), int(d), format, typ, data, u)
	}
	if err != nil {
		c.setError(texErr(err))
	}
	t.version++
	if c.gpu != nil {
		c.gpu.texSubImage(t, face, level, img, x, y, z, w, h, d)
	}
}

// caps returns the format capabilities of this context for webgl/tex.
func (c *Context) caps() tex.Caps {
	cp := tex.Caps{WebGL2: c.version == WebGL2}
	set := func(name string, e tex.Ext) {
		if c.ext[name] {
			cp.Ext |= e
		}
	}
	set("OES_texture_float", tex.ExtTextureFloat)
	set("OES_texture_half_float", tex.ExtTextureHalfFloat)
	set("OES_texture_float_linear", tex.ExtTextureFloatLinear)
	set("OES_texture_half_float_linear", tex.ExtTextureHalfFloatLinear)
	set("WEBGL_depth_texture", tex.ExtDepthTexture)
	set("EXT_sRGB", tex.ExtSRGB)
	set("EXT_color_buffer_float", tex.ExtColorBufferFloat)
	set("WEBGL_color_buffer_float", tex.ExtColorBufferFloat)
	set("EXT_color_buffer_half_float", tex.ExtColorBufferHalfFloat)
	set("EXT_float_blend", tex.ExtFloatBlend)
	if c.version == WebGL1 {
		// Chrome enables float/half-float rendering implicitly with the
		// texture extensions.
		set("OES_texture_float", tex.ExtColorBufferFloat)
		set("OES_texture_half_float", tex.ExtColorBufferHalfFloat)
	}
	// EXT_float_blend is implicitly enabled with float rendering (as in
	// Chrome; the CTS expects blending whenever the extension is listed).
	if cp.Ext&tex.ExtColorBufferFloat != 0 {
		cp.Ext |= tex.ExtFloatBlend
	}
	return cp
}

// ---------------------------------------------------------------------------
// texStorage

// TexStorage2D implements texStorage2D (WebGL 2).
func (c *Context) TexStorage2D(target uint32, levels, internalformat, width, height int32) {
	if c.lost || !c.need2() {
		return
	}
	if target != TEXTURE_2D && target != TEXTURE_CUBE_MAP {
		c.setError(INVALID_ENUM)
		return
	}
	c.texStorage(target, levels, internalformat, width, height, 1)
}

// TexStorage3D implements texStorage3D (WebGL 2).
func (c *Context) TexStorage3D(target uint32, levels, internalformat, width, height, depth int32) {
	if c.lost || !c.need2() {
		return
	}
	if target != TEXTURE_3D && target != TEXTURE_2D_ARRAY {
		c.setError(INVALID_ENUM)
		return
	}
	c.texStorage(target, levels, internalformat, width, height, depth)
}

func (c *Context) texStorage(bind uint32, levels, internalformat, w, h, d int32) {
	defer c.guardOp("texStorage")
	t := c.boundTexture(bind)
	if t == nil {
		return
	}
	fi := c.sizedFormat(uint32(internalformat))
	if fi == nil {
		c.setError(INVALID_ENUM)
		return
	}
	if w < 1 || h < 1 || d < 1 || levels < 1 {
		c.setError(INVALID_VALUE)
		return
	}
	mx := maxSizeFor(bind)
	if w > mx || h > mx || (bind == TEXTURE_3D && d > mx) || (bind == TEXTURE_2D_ARRAY && d > maxArrayLayers) {
		c.setError(INVALID_VALUE)
		return
	}
	if bind == TEXTURE_CUBE_MAP && w != h {
		c.setError(INVALID_VALUE)
		return
	}
	if bind == TEXTURE_3D && (fi.isDepth() || fi.isStencil()) {
		c.setError(INVALID_OPERATION)
		return
	}
	if fi.base == STENCIL_INDEX8 {
		c.setError(INVALID_ENUM)
		return
	}
	big := max(w, h)
	if bind == TEXTURE_3D {
		big = max(big, d)
	}
	if levels > log2i(big)+1 {
		c.setError(INVALID_OPERATION)
		return
	}
	if t.tx.Immutable() > 0 {
		c.setError(INVALID_OPERATION)
		return
	}
	tf := tex.Lookup(fi.sized)
	n, err := tex.StorageBytes(t.tx.Target, int(levels), tf, int(w), int(h), int(d))
	if err != nil {
		c.setError(texErr(err))
		return
	}
	delta := n - t.tx.Bytes()
	if !c.charge(delta) {
		c.setError(OUT_OF_MEMORY)
		return
	}
	if err := t.tx.Storage(int(levels), tf, int(w), int(h), int(d)); err != nil {
		c.uncharge(delta)
		c.setError(texErr(err))
		return
	}
	t.charged += delta
	t.version++
	if c.gpu != nil {
		c.gpu.texStorage(t, levels, tf, w, h, d)
	}
}

// ---------------------------------------------------------------------------
// Compressed textures: no compressed formats are supported in M1.

// CompressedTexImage records INVALID_ENUM (no compressed formats exist;
// COMPRESSED_TEXTURE_FORMATS is empty). It covers compressedTexImage2D/3D
// and compressedTexSubImage2D/3D.
func (c *Context) CompressedTexImage() {
	if !c.lost {
		c.setError(INVALID_ENUM)
	}
}

// ---------------------------------------------------------------------------
// Mipmaps

// GenerateMipmap builds the mipmap chain of the bound texture.
func (c *Context) GenerateMipmap(target uint32) {
	defer c.guardOp("GenerateMipmap")
	if c.lost {
		return
	}
	switch target {
	case TEXTURE_2D, TEXTURE_CUBE_MAP:
	case TEXTURE_3D, TEXTURE_2D_ARRAY:
		if c.version != WebGL2 {
			c.setError(INVALID_ENUM)
			return
		}
	default:
		c.setError(INVALID_ENUM)
		return
	}
	t := c.boundTexture(target)
	if t == nil {
		return
	}
	base := t.tx.BaseImage()
	if base == nil || base.W == 0 || base.H == 0 {
		c.setError(INVALID_OPERATION)
		return
	}
	f := base.Fmt
	cp := c.caps()
	if f.HasDepth() || f.HasStencil() || f.IsInteger() {
		c.setError(INVALID_OPERATION)
		return
	}
	if c.version == WebGL2 && !tex.CanGenerateMipmap(cp, f) {
		c.setError(INVALID_OPERATION)
		return
	}
	if c.version == WebGL1 && (!isPOT(int32(base.W)) || !isPOT(int32(base.H)) || f.SRGB) {
		c.setError(INVALID_OPERATION) // EXT_sRGB: no mipmap generation
		return
	}
	if target == TEXTURE_CUBE_MAP {
		bl := t.tx.BaseLevel
		for fc := 0; fc < 6; fc++ {
			im := t.tx.Image(fc, bl)
			if im == nil || im.W != base.W || im.H != base.H || im.Fmt != f || im.W != im.H {
				c.setError(INVALID_OPERATION)
				return
			}
		}
	}
	before := t.tx.Bytes()
	// charge the worst case (a full chain is < 1/3 of the base level
	// per face, 1/7 for 3D) before allocating
	est := before
	if !c.charge(est) {
		c.setError(OUT_OF_MEMORY)
		return
	}
	err := t.tx.GenerateMipmap(cp)
	after := t.tx.Bytes()
	c.uncharge(est)
	if !c.charge(after - before) {
		// cannot happen (we held more), but stay consistent
		c.setError(OUT_OF_MEMORY)
	}
	t.charged += after - before
	t.version++
	if err != nil {
		c.setError(texErr(err))
	} else if c.gpu != nil {
		c.gpu.genMipmap(t)
	}
}
