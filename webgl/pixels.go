package webgl

import (
	"math"

	"browser/platform/gpu/proto"
	"browser/webgl/raster"
	"browser/webgl/tex"
)

// Clears, readPixels, copyTex*Image and blitFramebuffer.

func (c *Context) rast() *raster.Rasterizer {
	if c.pipe.rast == nil {
		c.pipe.rast = raster.NewWithWorkers(c.opts.Workers)
	}
	return c.pipe.rast
}

// guard turns a panic in an operation on the rasterizer into context loss.
func (c *Context) guard() {
	if r := recover(); r != nil {
		c.losePanic("pixel operation", r)
	}
}

// guardOp is guard for API entry points handling untrusted sizes: a bug
// loses the context instead of crashing the process.
func (c *Context) guardOp(what string) {
	if r := recover(); r != nil {
		c.losePanic(what, r)
	}
}

// beginDrawFB prepares the draw framebuffer for writing.
func (c *Context) beginDrawFB() {
	if c.st.drawFB == nil {
		c.useDefaultFB()
	}
}

func (c *Context) endDrawFB() {
	if c.st.drawFB == nil {
		c.markDrawn()
	}
}

// Clear clears the buffers selected by mask.
func (c *Context) Clear(mask uint32) {
	if c.lost {
		return
	}
	if mask&^(COLOR_BUFFER_BIT|DEPTH_BUFFER_BIT|STENCIL_BUFFER_BIT) != 0 {
		c.setError(INVALID_VALUE)
		return
	}
	if !c.drawComplete() {
		return
	}
	if mask&COLOR_BUFFER_BIT != 0 && c.version == WebGL2 {
		if fb := c.st.drawFB; fb != nil {
			for i := 0; i < maxDrawBuffers; i++ {
				if img := c.drawBufferImage(fb, i); img != nil && img.Fmt.IsInteger() {
					c.setError(INVALID_OPERATION)
					return
				}
			}
		}
	}
	if c.st.rasterDiscard || mask == 0 {
		return
	}
	defer c.guard()
	if c.gpu != nil {
		c.gpu.clear(mask)
		return
	}
	c.beginDrawFB()
	s := &c.st
	c.rast().Clear(c.rasterFB(s.drawFB), c.rasterState(), mask, s.clearColor, s.clearDepth, s.clearStencil)
	c.endDrawFB()
}

// drawBufferImage returns the image of draw buffer i of a user framebuffer.
func (c *Context) drawBufferImage(fb *Framebuffer, i int) *tex.Image {
	db := fb.drawBuffers[i]
	if db < COLOR_ATTACHMENT0 || db >= COLOR_ATTACHMENT0+maxColorAttachments {
		return nil
	}
	return fb.att[db-COLOR_ATTACHMENT0].image()
}

// clearBufferCheck validates a clearBuffer* call and returns the color
// image of a COLOR draw buffer (nil for the default framebuffer or NONE).
func (c *Context) clearBufferCheck(buffer uint32, drawbuffer int32, n int, need int, kind int) (*tex.Image, bool) {
	if c.lost || !c.need2() {
		return nil, false
	}
	switch buffer {
	case COLOR:
		if drawbuffer < 0 || drawbuffer >= maxDrawBuffers {
			c.setError(INVALID_VALUE)
			return nil, false
		}
	case DEPTH, STENCIL, DEPTH_STENCIL:
		if drawbuffer != 0 {
			c.setError(INVALID_VALUE)
			return nil, false
		}
	default:
		c.setError(INVALID_ENUM)
		return nil, false
	}
	if n < need {
		c.setError(INVALID_VALUE)
		return nil, false
	}
	if !c.drawComplete() {
		return nil, false
	}
	var img *tex.Image
	if buffer == COLOR {
		if fb := c.st.drawFB; fb != nil {
			img = c.drawBufferImage(fb, int(drawbuffer))
		} else if drawbuffer == 0 && c.st.defDrawBuf == BACK {
			img = c.db.color
		}
		if img != nil {
			k := 0
			switch img.Fmt.Kind {
			case tex.KindInt:
				k = 1
			case tex.KindUint:
				k = 2
			}
			if k != kind {
				c.setError(INVALID_OPERATION)
				return nil, false
			}
		}
	}
	return img, !c.st.rasterDiscard
}

// ClearBufferfv clears a float color buffer (COLOR) or depth (DEPTH).
func (c *Context) ClearBufferfv(buffer uint32, drawbuffer int32, v []float32) {
	need := 4
	if buffer == DEPTH {
		need = 1
	}
	if buffer == STENCIL || buffer == DEPTH_STENCIL {
		if !c.lost && c.need2() {
			c.setError(INVALID_ENUM)
		}
		return
	}
	img, ok := c.clearBufferCheck(buffer, drawbuffer, len(v), need, 0)
	if !ok {
		return
	}
	defer c.guard()
	if c.gpu != nil {
		if buffer == DEPTH {
			c.gpu.clearBuffer(proto.OpClearBufferfv, buffer, drawbuffer, [4]uint32{math.Float32bits(clamp01f(v[0]))})
		} else if img != nil || c.st.drawFB == nil {
			c.gpu.clearBuffer(proto.OpClearBufferfv, buffer, drawbuffer, [4]uint32{math.Float32bits(v[0]), math.Float32bits(v[1]), math.Float32bits(v[2]), math.Float32bits(v[3])})
		}
		return
	}
	c.beginDrawFB()
	fb, st := c.rasterFB(c.st.drawFB), c.rasterState()
	if buffer == DEPTH {
		c.rast().ClearDepthStencil(fb, st, true, false, clamp01f(v[0]), 0)
	} else if img != nil {
		c.rast().ClearBufferF(fb, st, int(drawbuffer), [4]float32{v[0], v[1], v[2], v[3]})
	}
	c.endDrawFB()
}

// ClearBufferiv clears an int color buffer (COLOR) or stencil (STENCIL).
func (c *Context) ClearBufferiv(buffer uint32, drawbuffer int32, v []int32) {
	need := 4
	if buffer == STENCIL {
		need = 1
	}
	if buffer == DEPTH || buffer == DEPTH_STENCIL {
		if !c.lost && c.need2() {
			c.setError(INVALID_ENUM)
		}
		return
	}
	img, ok := c.clearBufferCheck(buffer, drawbuffer, len(v), need, 1)
	if !ok {
		return
	}
	defer c.guard()
	if c.gpu != nil {
		if buffer == STENCIL {
			c.gpu.clearBuffer(proto.OpClearBufferiv, buffer, drawbuffer, [4]uint32{uint32(v[0])})
		} else if img != nil {
			c.gpu.clearBuffer(proto.OpClearBufferiv, buffer, drawbuffer, [4]uint32{uint32(v[0]), uint32(v[1]), uint32(v[2]), uint32(v[3])})
		}
		return
	}
	c.beginDrawFB()
	fb, st := c.rasterFB(c.st.drawFB), c.rasterState()
	if buffer == STENCIL {
		c.rast().ClearDepthStencil(fb, st, false, true, 0, v[0])
	} else if img != nil {
		c.rast().ClearBufferI(fb, st, int(drawbuffer), [4]int32{v[0], v[1], v[2], v[3]})
	}
	c.endDrawFB()
}

// ClearBufferuiv clears an unsigned int color buffer.
func (c *Context) ClearBufferuiv(buffer uint32, drawbuffer int32, v []uint32) {
	if buffer != COLOR {
		if !c.lost && c.need2() {
			c.setError(INVALID_ENUM)
		}
		return
	}
	img, ok := c.clearBufferCheck(buffer, drawbuffer, len(v), 4, 2)
	if !ok || img == nil {
		return
	}
	defer c.guard()
	if c.gpu != nil {
		c.gpu.clearBuffer(proto.OpClearBufferuiv, buffer, drawbuffer, [4]uint32{v[0], v[1], v[2], v[3]})
		return
	}
	c.beginDrawFB()
	c.rast().ClearBufferUI(c.rasterFB(c.st.drawFB), c.rasterState(), int(drawbuffer), [4]uint32{v[0], v[1], v[2], v[3]})
	c.endDrawFB()
}

// ClearBufferfi clears depth and stencil together.
func (c *Context) ClearBufferfi(buffer uint32, drawbuffer int32, depth float32, stencil int32) {
	if buffer != DEPTH_STENCIL {
		if !c.lost && c.need2() {
			c.setError(INVALID_ENUM)
		}
		return
	}
	if _, ok := c.clearBufferCheck(buffer, drawbuffer, 1, 1, 0); !ok {
		return
	}
	defer c.guard()
	if c.gpu != nil {
		c.gpu.clearBuffer(proto.OpClearBufferfi, buffer, drawbuffer, [4]uint32{math.Float32bits(clamp01f(depth)), uint32(stencil)})
		return
	}
	c.beginDrawFB()
	c.rast().ClearDepthStencil(c.rasterFB(c.st.drawFB), c.rasterState(), true, true, clamp01f(depth), stencil)
	c.endDrawFB()
}

func clamp01f(v float32) float32 {
	if !(v > 0) {
		return 0
	}
	if v > 1 {
		return 1
	}
	return v
}

// ---------------------------------------------------------------------------
// readPixels

// readAttachment returns the read color image and its layer, recording
// INVALID_FRAMEBUFFER_OPERATION / INVALID_OPERATION as needed.
func (c *Context) readAttachment() (*tex.Image, int, bool) {
	if !c.readComplete() {
		return nil, 0, false
	}
	fb := c.st.readFB
	if fb == nil {
		c.useDefaultFB()
		if c.st.defReadBuf == NONE || c.db.color == nil {
			c.setError(INVALID_OPERATION)
			return nil, 0, false
		}
		return c.db.color, 0, true
	}
	if fb.readBuffer == NONE {
		c.setError(INVALID_OPERATION)
		return nil, 0, false
	}
	i := int(fb.readBuffer - COLOR_ATTACHMENT0)
	if i < 0 || i >= maxColorAttachments {
		c.setError(INVALID_OPERATION)
		return nil, 0, false
	}
	img := fb.att[i].image()
	if img == nil {
		c.setError(INVALID_OPERATION)
		return nil, 0, false
	}
	if fb.att[i].rb != nil && fb.att[i].rb.rb != nil && fb.att[i].rb.rb.Samples > 0 {
		c.setError(INVALID_OPERATION)
		return nil, 0, false
	}
	return img, int(fb.att[i].layer), true
}

func (c *Context) packParams() *tex.PixelStore {
	p := c.st.pack
	ps := &tex.PixelStore{Alignment: int(p.alignment)}
	if c.version == WebGL2 {
		ps.RowLength, ps.SkipPixels, ps.SkipRows = int(p.rowLength), int(p.skipPixels), int(p.skipRows)
	}
	return ps
}

// ReadPixels reads a rectangle into an ArrayBufferView (dstOffset in
// elements, WebGL 2). Pixels outside the framebuffer are left untouched.
func (c *Context) ReadPixels(x, y, w, h int32, format, typ uint32, dst *View, dstOffset uint64) {
	defer c.guardOp("ReadPixels")
	if c.lost {
		return
	}
	if c.version == WebGL2 && c.st.pixelPack != nil {
		c.setError(INVALID_OPERATION)
		return
	}
	if dst == nil {
		c.setError(INVALID_VALUE)
		return
	}
	img, layer, ps, ok := c.readCheck(w, h, format, typ)
	if !ok {
		return
	}
	if !viewMatches(dst.Type, typ) {
		c.setError(INVALID_OPERATION)
		return
	}
	es := uint64(dst.Type.ElementSize())
	if es == 0 {
		es = 1
	}
	if dstOffset > uint64(len(dst.Bytes))/es {
		c.setError(INVALID_VALUE)
		return
	}
	out := dst.Bytes[dstOffset*es:]
	c.readInto(img, layer, x, y, w, h, format, typ, out, ps)
}

// ReadPixelsPBO reads into the PIXEL_PACK_BUFFER at byte offset.
func (c *Context) ReadPixelsPBO(x, y, w, h int32, format, typ uint32, offset int64) {
	defer c.guardOp("ReadPixelsPBO")
	if c.lost || !c.need2() {
		return
	}
	b := c.st.pixelPack
	if b == nil {
		c.setError(INVALID_OPERATION)
		return
	}
	if offset < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	if c.tfConflict(b) {
		c.setError(INVALID_OPERATION)
		return
	}
	img, layer, ps, ok := c.readCheck(w, h, format, typ)
	if !ok {
		return
	}
	if sz := pixelSize(format, typ); sz > 0 && offset%int64(typeSize(typ)) != 0 {
		c.setError(INVALID_OPERATION)
		return
	}
	if offset > int64(len(b.data)) {
		c.setError(INVALID_OPERATION)
		return
	}
	c.readInto(img, layer, x, y, w, h, format, typ, b.data[offset:], ps)
	b.maxIdx.reset()
	if c.gpu != nil {
		c.gpu.pboWritten(b, offset, w, h, format, typ, ps)
	}
}

// typeSize is the byte size of one component of a pixel type.
func typeSize(typ uint32) int {
	switch typ {
	case UNSIGNED_BYTE, BYTE:
		return 1
	case UNSIGNED_SHORT, SHORT, HALF_FLOAT, HALF_FLOAT_OES, UNSIGNED_SHORT_5_6_5, UNSIGNED_SHORT_4_4_4_4, UNSIGNED_SHORT_5_5_5_1:
		return 2
	}
	return 4
}

func (c *Context) readCheck(w, h int32, format, typ uint32) (*tex.Image, int, *tex.PixelStore, bool) {
	switch format {
	case DEPTH_COMPONENT, DEPTH_STENCIL, STENCIL_INDEX8:
		c.setError(INVALID_ENUM)
		return nil, 0, nil, false
	case LUMINANCE, LUMINANCE_ALPHA:
		if c.version == WebGL2 {
			c.setError(INVALID_ENUM)
			return nil, 0, nil, false
		}
	}
	switch typ {
	case FLOAT_32_UNSIGNED_INT_24_8_REV, UNSIGNED_INT_24_8:
		c.setError(INVALID_ENUM)
		return nil, 0, nil, false
	}
	if w < 0 || h < 0 {
		c.setError(INVALID_VALUE)
		return nil, 0, nil, false
	}
	img, layer, ok := c.readAttachment()
	if !ok {
		return nil, 0, nil, false
	}
	if err := tex.CheckRead(c.caps(), img.Fmt, format, typ); err != nil {
		c.setError(texErr(err))
		return nil, 0, nil, false
	}
	ps := c.packParams()
	// WebGL 2: the skipped and read pixels must fit in a row
	rl := ps.RowLength
	if rl == 0 {
		rl = int(w)
	}
	if ps.SkipPixels+int(w) > rl {
		c.setError(INVALID_OPERATION)
		return nil, 0, nil, false
	}
	return img, layer, ps, true
}

func (c *Context) readInto(img *tex.Image, layer int, x, y, w, h int32, format, typ uint32, out []byte, ps *tex.PixelStore) {
	if w == 0 || h == 0 {
		return
	}
	l, err := tex.ClientLayout(ps, int(w), int(h), 1, format, typ)
	if err != nil {
		c.setError(texErr(err))
		return
	}
	if l.Size > int64(len(out)) {
		c.setError(INVALID_OPERATION)
		return
	}
	if c.gpu != nil {
		c.gpu.readInto(img, x, y, w, h, format, typ, out, ps)
		return
	}
	defer c.guard()
	if err := img.Read(int(x), int(y), layer, int(w), int(h), format, typ, out, ps); err != nil {
		c.setError(texErr(err))
	}
}

// ---------------------------------------------------------------------------
// copyTexImage2D / copyTexSubImage

// copyCompatible applies the ES 3.0 table 3.15 rules (and WebGL 1's
// component subset rule) between the read buffer and the destination.
func copyCompatible(src *tex.Format, dst *formatInfo, sized, gl2 bool) bool {
	if dst.isDepth() || dst.isStencil() || !src.IsColor() || dst.ctype == ctSnorm {
		return false
	}
	if sized {
		// ES 3.0 3.8.5: a sized internalformat must match the source's
		// component sizes and encoding exactly
		if dst.srgb != src.SRGB {
			return false
		}
		for k, b := range [4]int{dst.r, dst.g, dst.b, dst.a} {
			if b > 0 && int(src.Bits[k]) != b {
				return false
			}
		}
	}
	switch {
	case src.Kind == tex.KindInt:
		if dst.ctype != ctInt {
			return false
		}
	case src.Kind == tex.KindUint:
		if dst.ctype != ctUint {
			return false
		}
	default:
		if dst.ctype == ctInt || dst.ctype == ctUint {
			return false
		}
		if (src.Kind == tex.KindFloat) != (dst.ctype == ctFloat) && (sized || gl2) {
			// float source needs a float destination and vice versa
			// (ES 3.0); WebGL 1 unsized formats adapt
			return false
		}
	}
	// components: every destination component must exist in the source
	has := func(b uint8) bool { return b > 0 }
	sr, sg, sb, sa := has(src.Bits[0]), has(src.Bits[1]), has(src.Bits[2]), has(src.Bits[3])
	switch dst.base {
	case ALPHA:
		return sa
	case LUMINANCE, RED:
		return sr
	case LUMINANCE_ALPHA:
		return sr && sa
	case RG:
		return sr && sg
	case RGB:
		return sr && sg && sb
	case RGBA:
		return sr && sg && sb && sa
	}
	return false
}

// readFeedback reports whether level of t (face) is the read buffer.
func (c *Context) readFeedback(t *Texture, face int, level int32, layer int32) bool {
	fb := c.st.readFB
	if fb == nil {
		return false
	}
	i := int(fb.readBuffer - COLOR_ATTACHMENT0)
	if i < 0 || i >= maxColorAttachments {
		return false
	}
	a := &fb.att[i]
	return a.tex == t && a.level == level && a.face == face && (layer < 0 || a.layer == layer)
}

// CopyTexImage2D defines a texture level from the read framebuffer.
func (c *Context) CopyTexImage2D(target uint32, level int32, internalformat uint32, x, y, w, h, border int32) {
	if c.lost {
		return
	}
	bind, face, ok := c.texImageTarget(target, 2)
	if !ok {
		return
	}
	var fi *formatInfo
	if isUnsizedFormat(internalformat) {
		switch internalformat {
		case RGB, RGBA, ALPHA, LUMINANCE, LUMINANCE_ALPHA:
			var e uint32
			fi, e = c.texFormat(int32(internalformat), internalformat, UNSIGNED_BYTE)
			if e != 0 {
				c.setError(e)
				return
			}
		default:
			c.setError(INVALID_ENUM)
			return
		}
	} else {
		if c.version != WebGL2 {
			c.setError(INVALID_ENUM)
			return
		}
		fi = c.sizedFormat(internalformat)
		if fi == nil {
			c.setError(INVALID_ENUM)
			return
		}
	}
	if !c.checkLevelSize(bind, level, w, h, 1) {
		return
	}
	if border != 0 {
		c.setError(INVALID_VALUE)
		return
	}
	t := c.boundTexture(bind)
	if t == nil {
		c.setError(INVALID_OPERATION)
		return
	}
	if t.tx.Immutable() > 0 {
		c.setError(INVALID_OPERATION)
		return
	}
	src, layer, ok := c.readAttachment()
	if !ok {
		return
	}
	if !copyCompatible(src.Fmt, fi, !isUnsizedFormat(internalformat), c.version == WebGL2) {
		c.setError(INVALID_OPERATION)
		return
	}
	if c.readFeedback(t, face, level, -1) {
		c.setError(INVALID_OPERATION)
		return
	}
	if c.gpu != nil {
		c.gpu.preCopy(t, src, x, y, w, h)
	}
	img := c.defineImage(t, face, level, fi, internalformat, w, h, 1)
	if img == nil || w == 0 || h == 0 {
		return
	}
	defer c.guard()
	if c.gpu != nil {
		c.gpu.copyTex(t, face, level, img, 0, 0, 0, src, x, y, w, h)
		return
	}
	if err := tex.CopyImage(img, 0, 0, 0, src, int(x), int(y), layer, int(w), int(h), true); err != nil {
		c.setError(texErr(err))
	}
}

// CopyTexSubImage2D copies from the read framebuffer into a 2D/cube level.
func (c *Context) CopyTexSubImage2D(target uint32, level, xoff, yoff, x, y, w, h int32) {
	if c.lost {
		return
	}
	bind, face, ok := c.texImageTarget(target, 2)
	if !ok {
		return
	}
	c.copyTexSub(bind, face, level, xoff, yoff, 0, x, y, w, h)
}

// CopyTexSubImage3D copies into one layer of a 3D/2D array level.
func (c *Context) CopyTexSubImage3D(target uint32, level, xoff, yoff, zoff, x, y, w, h int32) {
	if c.lost || !c.need2() {
		return
	}
	bind, face, ok := c.texImageTarget(target, 3)
	if !ok {
		return
	}
	c.copyTexSub(bind, face, level, xoff, yoff, zoff, x, y, w, h)
}

func (c *Context) copyTexSub(bind uint32, face int, level, xoff, yoff, zoff, x, y, w, h int32) {
	if level < 0 || level > log2i(maxSizeFor(bind)) || w < 0 || h < 0 || xoff < 0 || yoff < 0 || zoff < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	t := c.boundTexture(bind)
	if t == nil {
		c.setError(INVALID_OPERATION)
		return
	}
	dst := imageAt(t, face, level)
	if dst == nil {
		c.setError(INVALID_OPERATION)
		return
	}
	if int64(xoff)+int64(w) > int64(dst.W) || int64(yoff)+int64(h) > int64(dst.H) || int(zoff) >= dst.D {
		c.setError(INVALID_VALUE)
		return
	}
	src, layer, ok := c.readAttachment()
	if !ok {
		return
	}
	fi := formats[dst.Fmt.Internal]
	if fi == nil || !copyCompatible(src.Fmt, fi, false, c.version == WebGL2) {
		c.setError(INVALID_OPERATION)
		return
	}
	lz := int32(-1)
	if bind == TEXTURE_3D || bind == TEXTURE_2D_ARRAY {
		lz = zoff
	}
	if c.readFeedback(t, face, level, lz) {
		c.setError(INVALID_OPERATION)
		return
	}
	if w == 0 || h == 0 {
		return
	}
	defer c.guard()
	if c.gpu != nil {
		c.gpu.copyTex(t, face, level, dst, xoff, yoff, zoff, src, x, y, w, h)
		return
	}
	if err := tex.CopyImage(dst, int(xoff), int(yoff), int(zoff), src, int(x), int(y), layer, int(w), int(h), false); err != nil {
		c.setError(texErr(err))
	}
	t.version++
}

// ---------------------------------------------------------------------------
// blitFramebuffer

// readRasterFB returns the read framebuffer as a raster framebuffer and
// the read buffer's color attachment index (-1: none).
func (c *Context) readRasterFB() (*raster.Framebuffer, int) {
	fb := c.st.readFB
	if fb == nil {
		c.useDefaultFB()
		rfb := c.defaultFB()
		if c.st.defReadBuf == NONE {
			return rfb, -1
		}
		return rfb, 0
	}
	rfb := c.rasterFB(fb)
	i := int(fb.readBuffer) - COLOR_ATTACHMENT0
	if fb.readBuffer == NONE || i < 0 || i >= maxColorAttachments {
		return rfb, -1
	}
	return rfb, i
}

func fbSamples(fb *Framebuffer) int {
	if fb == nil {
		return 0
	}
	for i := range fb.att {
		if rb := fb.att[i].rb; rb != nil && rb.rb != nil && rb.rb.Samples > 0 {
			return rb.rb.Samples
		}
	}
	return 0
}

// BlitFramebuffer copies a rectangle from the read to the draw framebuffer.
func (c *Context) BlitFramebuffer(sx0, sy0, sx1, sy1, dx0, dy0, dx1, dy1 int32, mask, filter uint32) {
	if c.lost || !c.need2() {
		return
	}
	if mask&^(COLOR_BUFFER_BIT|DEPTH_BUFFER_BIT|STENCIL_BUFFER_BIT) != 0 {
		c.setError(INVALID_VALUE)
		return
	}
	if filter != NEAREST && filter != LINEAR {
		c.setError(INVALID_ENUM)
		return
	}
	if filter == LINEAR && mask&(DEPTH_BUFFER_BIT|STENCIL_BUFFER_BIT) != 0 {
		c.setError(INVALID_OPERATION)
		return
	}
	if c.fbStatus(c.st.readFB) != FRAMEBUFFER_COMPLETE || c.fbStatus(c.st.drawFB) != FRAMEBUFFER_COMPLETE {
		c.setError(INVALID_FRAMEBUFFER_OPERATION)
		return
	}
	for _, v := range [4]int64{int64(sx1) - int64(sx0), int64(sy1) - int64(sy0), int64(dx1) - int64(dx0), int64(dy1) - int64(dy0)} {
		if v > math.MaxInt32 || v < -math.MaxInt32 {
			c.setError(INVALID_VALUE)
			return
		}
	}
	// an antialias-requested back buffer counts as multisampled
	if fbSamples(c.st.drawFB) > 0 || (c.st.drawFB == nil && c.attrs.Antialias) {
		c.setError(INVALID_OPERATION)
		return
	}
	src, rb := c.readRasterFB()
	dst := c.rasterFB(c.st.drawFB)
	if c.st.drawFB == nil {
		c.useDefaultFB()
	}
	if fbSamples(c.st.readFB) > 0 && (sx0 != dx0 || sy0 != dy0 || sx1 != dx1 || sy1 != dy1) {
		c.setError(INVALID_OPERATION)
		return
	}
	// WebGL 2 5.37: a buffer in mask that the read framebuffer lacks while
	// the draw framebuffer has it is an error
	if mask&COLOR_BUFFER_BIT != 0 && (rb < 0 || src.Color[rb].Img == nil) {
		for i := 0; i < raster.MaxDrawBuffers; i++ {
			if di := dst.DrawBuffers[i]; di >= 0 && dst.Color[di].Img != nil {
				c.setError(INVALID_OPERATION)
				return
			}
		}
	}
	if (mask&DEPTH_BUFFER_BIT != 0 && src.Depth.Img == nil && dst.Depth.Img != nil) ||
		(mask&STENCIL_BUFFER_BIT != 0 && src.Stencil.Img == nil && dst.Stencil.Img != nil) {
		c.setError(INVALID_OPERATION)
		return
	}
	if mask&COLOR_BUFFER_BIT != 0 && rb >= 0 {
		s := src.Color[rb].Img
		if s != nil {
			for i := 0; i < raster.MaxDrawBuffers; i++ {
				di := dst.DrawBuffers[i]
				if di < 0 || dst.Color[di].Img == nil {
					continue
				}
				d := dst.Color[di]
				if s.Fmt.IsInteger() != d.Img.Fmt.IsInteger() || s.Fmt.IsInteger() && s.Fmt.Kind != d.Img.Fmt.Kind {
					c.setError(INVALID_OPERATION)
					return
				}
				if s.Fmt.IsInteger() && filter == LINEAR {
					c.setError(INVALID_OPERATION)
					return
				}
				if fbSamples(c.st.readFB) > 0 && s.Fmt.Internal != d.Img.Fmt.Internal {
					c.setError(INVALID_OPERATION)
					return
				}
				if d.Img == s && d.Layer == src.Color[rb].Layer {
					c.setError(INVALID_OPERATION) // WebGL: same image
					return
				}
			}
		}
	}
	if mask&DEPTH_BUFFER_BIT != 0 && src.Depth.Img != nil && dst.Depth.Img != nil {
		if src.Depth.Img.Fmt.Internal != dst.Depth.Img.Fmt.Internal || src.Depth.Img == dst.Depth.Img {
			c.setError(INVALID_OPERATION)
			return
		}
	}
	if mask&STENCIL_BUFFER_BIT != 0 && src.Stencil.Img != nil && dst.Stencil.Img != nil {
		if src.Stencil.Img.Fmt.Internal != dst.Stencil.Img.Fmt.Internal || src.Stencil.Img == dst.Stencil.Img {
			c.setError(INVALID_OPERATION)
			return
		}
	}
	defer c.guard()
	if c.gpu != nil {
		c.gpu.blit(sx0, sy0, sx1, sy1, dx0, dy0, dx1, dy1, mask, filter)
		c.endDrawFB()
		return
	}
	c.rast().Blit(src, rb, dst, c.rasterState(), int(sx0), int(sy0), int(sx1), int(sy1), int(dx0), int(dy0), int(dx1), int(dy1), mask, filter)
	c.endDrawFB()
}
