package webgl

import "browser/webgl/tex"

// Framebuffers and renderbuffers: bindings, attachments, completeness,
// draw/read buffer selection, invalidation and queries.

type attachment struct {
	tex     *Texture
	rb      *Renderbuffer
	level   int32
	face    int
	layer   int32
	layered bool // framebufferTextureLayer
}

func (a *attachment) empty() bool { return a.tex == nil && a.rb == nil }

func (a *attachment) obj() Object {
	if a.tex != nil {
		return a.tex
	}
	if a.rb != nil {
		return a.rb
	}
	return nil
}

// image returns the attached image (nil when it does not exist).
func (a *attachment) image() *tex.Image {
	switch {
	case a.rb != nil:
		if a.rb.rb == nil {
			return nil
		}
		return a.rb.rb.Img
	case a.tex != nil:
		if a.tex.tx == nil {
			return nil
		}
		return a.tex.tx.Image(a.face, int(a.level))
	}
	return nil
}

// attDS is the WebGL 1 DEPTH_STENCIL_ATTACHMENT point (WebGL 2 aliases
// it to depth + stencil).
const attDS = numAttach - 1

// fbSlot returns the framebuffer binding for target.
func (c *Context) fbTarget(target uint32) (draw, read bool, ok bool) {
	switch target {
	case FRAMEBUFFER:
		return true, true, true
	case DRAW_FRAMEBUFFER:
		if c.version == WebGL2 {
			return true, false, true
		}
	case READ_FRAMEBUFFER:
		if c.version == WebGL2 {
			return false, true, true
		}
	}
	c.setError(INVALID_ENUM)
	return false, false, false
}

// fbFor returns the framebuffer bound to target (nil: default).
func (c *Context) fbFor(target uint32) (*Framebuffer, bool) {
	draw, _, ok := c.fbTarget(target)
	if !ok {
		return nil, false
	}
	if draw {
		return c.st.drawFB, true
	}
	return c.st.readFB, true
}

// BindFramebuffer binds a framebuffer (nil: the default one).
func (c *Context) BindFramebuffer(target uint32, fb *Framebuffer) {
	if c.lost {
		return
	}
	if fb != nil && !c.checkObj(&fb.object, INVALID_OPERATION) {
		return
	}
	draw, read, ok := c.fbTarget(target)
	if !ok {
		return
	}
	if fb != nil {
		fb.bound = true
	}
	if draw {
		c.st.drawFB = fb
	}
	if read {
		c.st.readFB = fb
	}
}

// BindRenderbuffer binds a renderbuffer.
func (c *Context) BindRenderbuffer(target uint32, rb *Renderbuffer) {
	if c.lost {
		return
	}
	if rb != nil && !c.checkObj(&rb.object, INVALID_OPERATION) {
		return
	}
	if target != RENDERBUFFER {
		c.setError(INVALID_ENUM)
		return
	}
	if rb != nil {
		rb.bound = true
	}
	c.st.rb = rb
}

// attachIndex maps an attachment enum to attachment slots. WebGL 2's
// DEPTH_STENCIL_ATTACHMENT returns both depth and stencil.
func (c *Context) attachIndex(att uint32) ([]int, bool) {
	switch att {
	case DEPTH_ATTACHMENT:
		return []int{attDepth}, true
	case STENCIL_ATTACHMENT:
		return []int{attStencil}, true
	case DEPTH_STENCIL_ATTACHMENT:
		if c.version == WebGL2 {
			return []int{attDepth, attStencil}, true
		}
		return []int{attDS}, true
	}
	if att >= COLOR_ATTACHMENT0 && att <= COLOR_ATTACHMENT0+15 {
		i := int(att - COLOR_ATTACHMENT0)
		n := 1
		if c.version == WebGL2 || c.ext["WEBGL_draw_buffers"] {
			n = maxColorAttachments
		}
		if i < n {
			return []int{i}, true
		}
	}
	c.setError(INVALID_ENUM)
	return nil, false
}

// detach clears an attachment slot, dropping its reference.
func (c *Context) detach(fb *Framebuffer, i int) {
	a := fb.att[i]
	if a.empty() {
		return
	}
	fb.att[i] = attachment{}
	c.dropRef(a.obj())
}

func (c *Context) setAttachment(fb *Framebuffer, slots []int, a attachment) {
	for _, i := range slots {
		c.detach(fb, i)
		if !a.empty() {
			addRef(a.obj())
			fb.att[i] = a
		}
	}
	if c.version == WebGL1 {
		// keep the WebGL 1 depth/stencil points exclusive in effect:
		// completeness reports conflicts (FRAMEBUFFER_UNSUPPORTED)
	}
}

// userFB returns the user framebuffer bound to target, recording
// INVALID_OPERATION for the default framebuffer.
func (c *Context) userFB(target uint32) *Framebuffer {
	fb, ok := c.fbFor(target)
	if !ok {
		return nil
	}
	if fb == nil {
		c.setError(INVALID_OPERATION)
		return nil
	}
	return fb
}

// FramebufferTexture2D attaches a texture image (nil detaches).
func (c *Context) FramebufferTexture2D(target, attach, textarget uint32, t *Texture, level int32) {
	if c.lost {
		return
	}
	if _, _, ok := c.fbTarget(target); !ok {
		return
	}
	var bind uint32
	face := 0
	switch {
	case textarget == TEXTURE_2D:
		bind = TEXTURE_2D
	case textarget >= TEXTURE_CUBE_MAP_POSITIVE_X && textarget <= TEXTURE_CUBE_MAP_NEGATIVE_Z:
		bind = TEXTURE_CUBE_MAP
		face = int(textarget - TEXTURE_CUBE_MAP_POSITIVE_X)
	default:
		c.setError(INVALID_ENUM)
		return
	}
	slots, ok := c.attachIndex(attach)
	if !ok {
		return
	}
	fb := c.userFB(target)
	if fb == nil {
		return
	}
	if t == nil {
		c.setAttachment(fb, slots, attachment{})
		return
	}
	if !c.checkObj(&t.object, INVALID_OPERATION) {
		return
	}
	if t.target != bind {
		c.setError(INVALID_OPERATION)
		return
	}
	if level < 0 || level > log2i(maxSizeFor(bind)) || (c.version == WebGL1 && level != 0 && !c.ext["OES_fbo_render_mipmap"]) {
		c.setError(INVALID_VALUE)
		return
	}
	c.setAttachment(fb, slots, attachment{tex: t, level: level, face: face})
}

// FramebufferTextureLayer attaches a layer of a 3D or 2D array texture
// (WebGL 2).
func (c *Context) FramebufferTextureLayer(target, attach uint32, t *Texture, level, layer int32) {
	if c.lost || !c.need2() {
		return
	}
	if _, _, ok := c.fbTarget(target); !ok {
		return
	}
	slots, ok := c.attachIndex(attach)
	if !ok {
		return
	}
	fb := c.userFB(target)
	if fb == nil {
		return
	}
	if t == nil {
		c.setAttachment(fb, slots, attachment{})
		return
	}
	if !c.checkObj(&t.object, INVALID_OPERATION) {
		return
	}
	if t.target != TEXTURE_3D && t.target != TEXTURE_2D_ARRAY {
		c.setError(INVALID_OPERATION)
		return
	}
	if level < 0 || layer < 0 || level > log2i(maxSizeFor(t.target)) {
		c.setError(INVALID_VALUE)
		return
	}
	lim := int32(maxArrayLayers)
	if t.target == TEXTURE_3D {
		lim = max3DSize >> uint(level)
	}
	if layer >= lim {
		c.setError(INVALID_VALUE)
		return
	}
	c.setAttachment(fb, slots, attachment{tex: t, level: level, layer: layer, layered: true})
}

// FramebufferRenderbuffer attaches a renderbuffer (nil detaches).
func (c *Context) FramebufferRenderbuffer(target, attach, rbtarget uint32, rb *Renderbuffer) {
	if c.lost {
		return
	}
	if _, _, ok := c.fbTarget(target); !ok {
		return
	}
	if rbtarget != RENDERBUFFER {
		c.setError(INVALID_ENUM)
		return
	}
	slots, ok := c.attachIndex(attach)
	if !ok {
		return
	}
	fb := c.userFB(target)
	if fb == nil {
		return
	}
	if rb == nil {
		c.setAttachment(fb, slots, attachment{})
		return
	}
	if !c.checkObj(&rb.object, INVALID_OPERATION) {
		return
	}
	if !rb.bound {
		c.setError(INVALID_OPERATION)
		return
	}
	c.setAttachment(fb, slots, attachment{rb: rb})
}

// ---------------------------------------------------------------------------
// Renderbuffer storage

// rbFormat resolves a renderbufferStorage internal format.
func (c *Context) rbFormat(ifmt uint32) *formatInfo {
	if ifmt == DEPTH_STENCIL {
		return formats[DEPTH24_STENCIL8]
	}
	if c.version == WebGL1 {
		switch ifmt {
		case RGBA4, RGB565, RGB5_A1, DEPTH_COMPONENT16, STENCIL_INDEX8:
			return formats[ifmt]
		case SRGB8_ALPHA8:
			if c.ext["EXT_sRGB"] {
				return formats[ifmt]
			}
		case RGBA32F:
			if c.ext["WEBGL_color_buffer_float"] {
				return formats[ifmt]
			}
		case RGBA16F, RGB16F:
			if c.ext["EXT_color_buffer_half_float"] {
				return formats[ifmt]
			}
		}
		return nil
	}
	f := c.sizedFormat(ifmt)
	if f == nil {
		return nil
	}
	if f.isDepth() || f.isStencil() || c.colorRenderable(f) {
		return f
	}
	return nil
}

// RenderbufferStorage allocates the bound renderbuffer's storage.
func (c *Context) RenderbufferStorage(target, internalformat uint32, width, height int32) {
	c.rbStorage(target, 0, internalformat, width, height, false)
}

// RenderbufferStorageMultisample allocates multisample storage (stored
// single-sampled in M1; RENDERBUFFER_SAMPLES reports the request).
func (c *Context) RenderbufferStorageMultisample(target uint32, samples int32, internalformat uint32, width, height int32) {
	if c.lost || !c.need2() {
		return
	}
	c.rbStorage(target, samples, internalformat, width, height, true)
}

func (c *Context) rbStorage(target uint32, samples int32, ifmt uint32, w, h int32, ms bool) {
	if c.lost {
		return
	}
	if target != RENDERBUFFER {
		c.setError(INVALID_ENUM)
		return
	}
	rb := c.st.rb
	if rb == nil {
		c.setError(INVALID_OPERATION)
		return
	}
	fi := c.rbFormat(ifmt)
	if fi == nil {
		c.setError(INVALID_ENUM)
		return
	}
	if w < 0 || h < 0 || w > maxRenderbufferSize || h > maxRenderbufferSize || samples < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	if ms && (samples > maxSamples || (samples > 0 && (fi.isInteger() || ifmt == DEPTH_STENCIL))) {
		c.setError(INVALID_OPERATION)
		return
	}
	tf := tex.Lookup(fi.sized)
	if tf == nil {
		c.setError(INVALID_ENUM)
		return
	}
	n := int64(w) * int64(h) * int64(tf.Bytes)
	delta := n - rb.charged
	if !c.charge(delta) {
		c.setError(OUT_OF_MEMORY)
		return
	}
	r, err := tex.NewRenderbuffer(tf, int(w), int(h), int(samples))
	if err != nil {
		c.uncharge(delta)
		c.setError(texErr(err))
		return
	}
	rb.charged = n
	rb.rb = r
	rb.ifmt = ifmt
	if ifmt == DEPTH_STENCIL && c.version == WebGL2 {
		rb.ifmt = DEPTH24_STENCIL8
	}
	if c.gpu != nil {
		c.gpu.rbStorage(rb, int(samples))
	}
}

// GetRenderbufferParameter returns a parameter of the bound renderbuffer.
func (c *Context) GetRenderbufferParameter(target, pname uint32) any {
	if c.lost {
		return nil
	}
	if target != RENDERBUFFER {
		c.setError(INVALID_ENUM)
		return nil
	}
	rb := c.st.rb
	if rb == nil {
		c.setError(INVALID_OPERATION)
		return nil
	}
	var img *tex.Image
	if rb.rb != nil {
		img = rb.rb.Img
	}
	bits := func(i int) int32 {
		if img == nil {
			return 0
		}
		return int32(img.Fmt.Bits[i])
	}
	switch pname {
	case RENDERBUFFER_WIDTH:
		if img == nil {
			return int32(0)
		}
		return int32(img.W)
	case RENDERBUFFER_HEIGHT:
		if img == nil {
			return int32(0)
		}
		return int32(img.H)
	case RENDERBUFFER_INTERNAL_FORMAT:
		if rb.rb == nil {
			return uint32(RGBA4)
		}
		return rb.ifmt
	case RENDERBUFFER_RED_SIZE:
		return bits(0)
	case RENDERBUFFER_GREEN_SIZE:
		return bits(1)
	case RENDERBUFFER_BLUE_SIZE:
		return bits(2)
	case RENDERBUFFER_ALPHA_SIZE:
		return bits(3)
	case RENDERBUFFER_DEPTH_SIZE:
		if img == nil {
			return int32(0)
		}
		return int32(img.Fmt.DepthBits)
	case RENDERBUFFER_STENCIL_SIZE:
		if img == nil {
			return int32(0)
		}
		return int32(img.Fmt.StencilBits)
	case RENDERBUFFER_SAMPLES:
		if c.version == WebGL2 {
			if rb.rb == nil {
				return int32(0)
			}
			return int32(rb.rb.Samples)
		}
	}
	c.setError(INVALID_ENUM)
	return nil
}

// ---------------------------------------------------------------------------
// Completeness

// attachTexComplete applies the texture rules of attachment completeness:
// a cube map face needs a cube complete texture (WebGL), and a level other
// than the base level a mipmap complete one (ES 3.0 4.4.4.1).
func attachTexComplete(cp tex.Caps, t *Texture, level int32) bool {
	s := tex.Sampler{MinFilter: NEAREST, MagFilter: NEAREST, WrapS: CLAMP_TO_EDGE, WrapT: CLAMP_TO_EDGE, WrapR: CLAMP_TO_EDGE, CompareMode: NONE}
	if t.target == TEXTURE_CUBE_MAP && !t.tx.Complete(cp, &s) {
		return false
	}
	if t.tx.Immutable() == 0 {
		base, q := texBaseQ(t)
		if level < base || level > q {
			return false
		}
		if level != base {
			s.MinFilter = NEAREST_MIPMAP_NEAREST
			if !t.tx.Complete(cp, &s) {
				return false
			}
		}
	}
	return true
}

// texBaseQ returns the effective base level and q, the last level of the
// mipmap chain (ES 3.0 3.8.10, with the immutable-format clamping).
func texBaseQ(t *Texture) (base, q int32) {
	base, mx := int32(t.tx.BaseLevel), int32(t.tx.MaxLevel)
	if n := int32(t.tx.Immutable()); n > 0 {
		base = min(base, n-1)
		mx = min(max(base, mx), n-1)
	}
	img := t.tx.Image(0, int(base))
	if img == nil {
		return base, base
	}
	m := max(img.W, img.H)
	if t.target == TEXTURE_3D {
		m = max(m, img.D)
	}
	return base, min(base+log2i(int32(m)), mx)
}

// fbStatus computes the completeness of a user framebuffer.
func (c *Context) fbStatus(fb *Framebuffer) uint32 {
	if fb == nil {
		return FRAMEBUFFER_COMPLETE
	}
	cp := c.caps()
	w, h := -1, -1
	samples := -1
	any := false
	for i := range fb.att {
		a := &fb.att[i]
		if a.empty() {
			continue
		}
		any = true
		img := a.image()
		if img == nil || img.W == 0 || img.H == 0 {
			return FRAMEBUFFER_INCOMPLETE_ATTACHMENT
		}
		if a.layered && int(a.layer) >= img.D {
			return FRAMEBUFFER_INCOMPLETE_ATTACHMENT
		}
		if a.tex != nil && !attachTexComplete(cp, a.tex, a.level) {
			return FRAMEBUFFER_INCOMPLETE_ATTACHMENT
		}
		f := img.Fmt
		switch {
		case i < maxColorAttachments:
			if !f.IsColor() || !f.ColorRenderable(cp) {
				return FRAMEBUFFER_INCOMPLETE_ATTACHMENT
			}
		case i == attDepth:
			if !f.HasDepth() {
				return FRAMEBUFFER_INCOMPLETE_ATTACHMENT
			}
			if c.version == WebGL1 && f.HasStencil() {
				return FRAMEBUFFER_INCOMPLETE_ATTACHMENT
			}
		case i == attStencil:
			if !f.HasStencil() {
				return FRAMEBUFFER_INCOMPLETE_ATTACHMENT
			}
			if c.version == WebGL1 && f.HasDepth() {
				return FRAMEBUFFER_INCOMPLETE_ATTACHMENT
			}
		case i == attDS:
			if !f.HasDepth() || !f.HasStencil() {
				return FRAMEBUFFER_INCOMPLETE_ATTACHMENT
			}
		}
		if w < 0 {
			w, h = img.W, img.H
		} else if img.W != w || img.H != h {
			return FRAMEBUFFER_INCOMPLETE_DIMENSIONS
		}
		s := 0
		if a.rb != nil && a.rb.rb != nil {
			s = a.rb.rb.Samples
		}
		if samples < 0 {
			samples = s
		} else if samples != s {
			return FRAMEBUFFER_INCOMPLETE_MULTISAMPLE
		}
	}
	if !any {
		return FRAMEBUFFER_INCOMPLETE_MISSING_ATTACHMENT
	}
	// WebGL: one image on two color attachments
	for i := 0; i < maxColorAttachments; i++ {
		a := &fb.att[i]
		for j := i + 1; j < maxColorAttachments && !a.empty(); j++ {
			b := &fb.att[j]
			if a.tex == b.tex && a.rb == b.rb && a.level == b.level && a.face == b.face && a.layer == b.layer {
				return FRAMEBUFFER_UNSUPPORTED
			}
		}
	}
	if c.version == WebGL1 {
		n := 0
		for _, i := range []int{attDepth, attStencil, attDS} {
			if !fb.att[i].empty() {
				n++
			}
		}
		if n > 1 {
			return FRAMEBUFFER_UNSUPPORTED
		}
	} else {
		d, s := &fb.att[attDepth], &fb.att[attStencil]
		if !d.empty() && !s.empty() && (d.tex != s.tex || d.rb != s.rb || d.level != s.level || d.face != s.face || d.layer != s.layer) {
			return FRAMEBUFFER_UNSUPPORTED
		}
	}
	return FRAMEBUFFER_COMPLETE
}

// CheckFramebufferStatus returns the completeness of the framebuffer
// bound to target.
func (c *Context) CheckFramebufferStatus(target uint32) uint32 {
	if c.lost {
		return FRAMEBUFFER_UNSUPPORTED
	}
	fb, ok := c.fbFor(target)
	if !ok {
		return 0
	}
	return c.fbStatus(fb)
}

// drawComplete checks the draw framebuffer (INVALID_FRAMEBUFFER_OPERATION
// when incomplete).
func (c *Context) drawComplete() bool {
	if c.fbStatus(c.st.drawFB) != FRAMEBUFFER_COMPLETE {
		c.setError(INVALID_FRAMEBUFFER_OPERATION)
		return false
	}
	return true
}

func (c *Context) readComplete() bool {
	if c.fbStatus(c.st.readFB) != FRAMEBUFFER_COMPLETE {
		c.setError(INVALID_FRAMEBUFFER_OPERATION)
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// Draw/read buffers, invalidation

// DrawBuffers selects the color outputs (WebGL 2 or WEBGL_draw_buffers).
func (c *Context) DrawBuffers(bufs []uint32) {
	if c.lost {
		return
	}
	if c.version != WebGL2 && !c.ext["WEBGL_draw_buffers"] {
		c.setError(INVALID_OPERATION)
		return
	}
	if len(bufs) > maxDrawBuffers {
		c.setError(INVALID_VALUE)
		return
	}
	fb := c.st.drawFB
	if fb == nil {
		if len(bufs) != 1 || (bufs[0] != BACK && bufs[0] != NONE) {
			c.setError(INVALID_OPERATION)
			return
		}
		c.st.defDrawBuf = bufs[0]
		return
	}
	for i, b := range bufs {
		if b != NONE && b != COLOR_ATTACHMENT0+uint32(i) {
			if b == BACK || (b > COLOR_ATTACHMENT0 && b <= COLOR_ATTACHMENT0+15) {
				c.setError(INVALID_OPERATION)
			} else {
				c.setError(INVALID_ENUM)
			}
			return
		}
	}
	for i := range fb.drawBuffers {
		fb.drawBuffers[i] = NONE
		if i < len(bufs) {
			fb.drawBuffers[i] = bufs[i]
		}
	}
}

// ReadBuffer selects the color buffer read by readPixels, copyTex* and
// blitFramebuffer (WebGL 2).
func (c *Context) ReadBuffer(src uint32) {
	if c.lost || !c.need2() {
		return
	}
	fb := c.st.readFB
	switch {
	case src == NONE, src == BACK:
	case src >= COLOR_ATTACHMENT0 && src <= COLOR_ATTACHMENT0+15:
		if src >= COLOR_ATTACHMENT0+maxColorAttachments {
			c.setError(INVALID_OPERATION)
			return
		}
	default:
		c.setError(INVALID_ENUM)
		return
	}
	if fb == nil {
		if src != BACK && src != NONE {
			c.setError(INVALID_OPERATION)
			return
		}
		c.st.defReadBuf = src
		return
	}
	if src == BACK {
		c.setError(INVALID_OPERATION)
		return
	}
	fb.readBuffer = src
}

// InvalidateFramebuffer validates its arguments; the contents are kept
// (invalidation is a hint).
func (c *Context) InvalidateFramebuffer(target uint32, attachments []uint32) {
	c.InvalidateSubFramebuffer(target, attachments, 0, 0, 0, 0)
}

// InvalidateSubFramebuffer validates its arguments (a hint).
func (c *Context) InvalidateSubFramebuffer(target uint32, attachments []uint32, x, y, w, h int32) {
	if c.lost || !c.need2() {
		return
	}
	fb, ok := c.fbFor(target)
	if !ok {
		return
	}
	if w < 0 || h < 0 {
		c.setError(INVALID_VALUE)
		return
	}
	for _, a := range attachments {
		if fb == nil {
			if a != COLOR && a != DEPTH && a != STENCIL {
				c.setError(INVALID_ENUM)
				return
			}
			continue
		}
		switch {
		case a == DEPTH_ATTACHMENT, a == STENCIL_ATTACHMENT, a == DEPTH_STENCIL_ATTACHMENT:
		case a >= COLOR_ATTACHMENT0 && a < COLOR_ATTACHMENT0+maxColorAttachments:
		case a >= COLOR_ATTACHMENT0 && a <= COLOR_ATTACHMENT0+15:
			c.setError(INVALID_OPERATION)
			return
		default:
			c.setError(INVALID_ENUM)
			return
		}
	}
}

// GetFramebufferAttachmentParameter answers an attachment query.
func (c *Context) GetFramebufferAttachmentParameter(target, attach, pname uint32) any {
	if c.lost {
		return nil
	}
	fb, ok := c.fbFor(target)
	if !ok {
		return nil
	}
	if fb == nil {
		return c.defaultAttachmentParam(attach, pname)
	}
	var slots []int
	if attach == DEPTH_STENCIL_ATTACHMENT && c.version == WebGL2 {
		// ES 3.0 6.1.13: an error only when different objects are attached
		d, s := fb.att[attDepth], fb.att[attStencil]
		if d.tex != s.tex || d.rb != s.rb {
			c.setError(INVALID_OPERATION)
			return nil
		}
		slots = []int{attDepth}
	} else {
		slots, ok = c.attachIndex(attach)
		if !ok {
			return nil
		}
	}
	a := &fb.att[slots[0]]
	gl2 := c.version == WebGL2
	if a.empty() {
		switch pname {
		case FRAMEBUFFER_ATTACHMENT_OBJECT_TYPE:
			return uint32(NONE)
		case FRAMEBUFFER_ATTACHMENT_OBJECT_NAME:
			if gl2 {
				return nil
			}
		}
		if gl2 {
			c.setError(INVALID_OPERATION)
		} else {
			c.setError(INVALID_ENUM)
		}
		return nil
	}
	img := a.image()
	switch pname {
	case FRAMEBUFFER_ATTACHMENT_OBJECT_TYPE:
		if a.tex != nil {
			return uint32(TEXTURE)
		}
		return uint32(RENDERBUFFER)
	case FRAMEBUFFER_ATTACHMENT_OBJECT_NAME:
		if a.tex != nil {
			return a.tex
		}
		return a.rb
	case FRAMEBUFFER_ATTACHMENT_TEXTURE_LEVEL:
		if a.tex != nil {
			return a.level
		}
	case FRAMEBUFFER_ATTACHMENT_TEXTURE_CUBE_MAP_FACE:
		if a.tex != nil {
			if a.tex.target == TEXTURE_CUBE_MAP {
				return uint32(TEXTURE_CUBE_MAP_POSITIVE_X + a.face)
			}
			return uint32(0)
		}
	case FRAMEBUFFER_ATTACHMENT_TEXTURE_LAYER:
		if gl2 && a.tex != nil {
			return a.layer
		}
	case FRAMEBUFFER_ATTACHMENT_COLOR_ENCODING:
		if gl2 || c.ext["EXT_sRGB"] {
			if img != nil && img.Fmt.SRGB {
				return uint32(SRGB)
			}
			return uint32(LINEAR)
		}
	case FRAMEBUFFER_ATTACHMENT_COMPONENT_TYPE:
		if gl2 || c.ext["WEBGL_color_buffer_float"] || c.ext["EXT_color_buffer_half_float"] {
			if attach == DEPTH_STENCIL_ATTACHMENT {
				c.setError(INVALID_OPERATION)
				return nil
			}
			if img == nil {
				return uint32(NONE)
			}
			return componentType(img.Fmt)
		}
	case FRAMEBUFFER_ATTACHMENT_RED_SIZE, FRAMEBUFFER_ATTACHMENT_GREEN_SIZE, FRAMEBUFFER_ATTACHMENT_BLUE_SIZE,
		FRAMEBUFFER_ATTACHMENT_ALPHA_SIZE, FRAMEBUFFER_ATTACHMENT_DEPTH_SIZE, FRAMEBUFFER_ATTACHMENT_STENCIL_SIZE:
		if gl2 {
			if img == nil {
				return int32(0)
			}
			return attachBits(img.Fmt, pname)
		}
	}
	c.setError(INVALID_ENUM)
	return nil
}

func componentType(f *tex.Format) uint32 {
	switch f.Kind {
	case tex.KindSnorm:
		return SIGNED_NORMALIZED
	case tex.KindFloat:
		return FLOAT
	case tex.KindInt:
		return INT
	case tex.KindUint:
		return UNSIGNED_INT
	case tex.KindDepth, tex.KindDepthStencil:
		if f.Internal == DEPTH_COMPONENT32F || f.Internal == DEPTH32F_STENCIL8 {
			return FLOAT
		}
		return UNSIGNED_NORMALIZED
	case tex.KindStencil:
		return UNSIGNED_INT
	}
	return UNSIGNED_NORMALIZED
}

func attachBits(f *tex.Format, pname uint32) int32 {
	switch pname {
	case FRAMEBUFFER_ATTACHMENT_RED_SIZE:
		return int32(f.Bits[0])
	case FRAMEBUFFER_ATTACHMENT_GREEN_SIZE:
		return int32(f.Bits[1])
	case FRAMEBUFFER_ATTACHMENT_BLUE_SIZE:
		return int32(f.Bits[2])
	case FRAMEBUFFER_ATTACHMENT_ALPHA_SIZE:
		return int32(f.Bits[3])
	case FRAMEBUFFER_ATTACHMENT_DEPTH_SIZE:
		return int32(f.DepthBits)
	case FRAMEBUFFER_ATTACHMENT_STENCIL_SIZE:
		return int32(f.StencilBits)
	}
	return 0
}

// defaultAttachmentParam answers attachment queries on the default
// framebuffer (WebGL 2 only: BACK, DEPTH, STENCIL).
func (c *Context) defaultAttachmentParam(attach, pname uint32) any {
	if c.version != WebGL2 {
		c.setError(INVALID_OPERATION)
		return nil
	}
	var img *tex.Image
	switch attach {
	case BACK:
		img = c.db.color
	case DEPTH:
		if c.db.depth != nil && c.db.depth.Fmt.HasDepth() {
			img = c.db.depth
		}
	case STENCIL:
		if c.db.depth != nil && c.db.depth.Fmt.HasStencil() {
			img = c.db.depth
		}
	default:
		c.setError(INVALID_ENUM)
		return nil
	}
	switch pname {
	case FRAMEBUFFER_ATTACHMENT_OBJECT_TYPE:
		if img == nil {
			return uint32(NONE)
		}
		return uint32(FRAMEBUFFER_DEFAULT)
	}
	if img == nil {
		c.setError(INVALID_OPERATION)
		return nil
	}
	switch pname {
	case FRAMEBUFFER_ATTACHMENT_COLOR_ENCODING:
		return uint32(LINEAR)
	case FRAMEBUFFER_ATTACHMENT_COMPONENT_TYPE:
		return componentType(img.Fmt)
	case FRAMEBUFFER_ATTACHMENT_RED_SIZE, FRAMEBUFFER_ATTACHMENT_GREEN_SIZE, FRAMEBUFFER_ATTACHMENT_BLUE_SIZE,
		FRAMEBUFFER_ATTACHMENT_ALPHA_SIZE, FRAMEBUFFER_ATTACHMENT_DEPTH_SIZE, FRAMEBUFFER_ATTACHMENT_STENCIL_SIZE:
		if attach == BACK && pname == FRAMEBUFFER_ATTACHMENT_ALPHA_SIZE && !c.attrs.Alpha {
			return int32(0)
		}
		if attach == DEPTH && pname != FRAMEBUFFER_ATTACHMENT_DEPTH_SIZE {
			return int32(0)
		}
		if attach == STENCIL && pname != FRAMEBUFFER_ATTACHMENT_STENCIL_SIZE {
			return int32(0)
		}
		return attachBits(img.Fmt, pname)
	}
	c.setError(INVALID_ENUM)
	return nil
}

// GetInternalformatParameter implements getInternalformatParameter
// (WebGL 2): the supported sample counts of a renderbuffer format, as an
// Int32Array value ([]int32), or nil.
func (c *Context) GetInternalformatParameter(target, internalformat, pname uint32) any {
	if c.lost || !c.need2() {
		return nil
	}
	if target != RENDERBUFFER {
		c.setError(INVALID_ENUM)
		return nil
	}
	if pname != SAMPLES {
		c.setError(INVALID_ENUM)
		return nil
	}
	f := c.rbFormat(internalformat)
	if f == nil {
		c.setError(INVALID_ENUM)
		return nil
	}
	if f.isInteger() {
		return []int32{}
	}
	return []int32{maxSamples}
}
