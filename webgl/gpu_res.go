package webgl

// GPU mirror: programs, buffers, textures, renderbuffers, readback, blits
// and presentation.

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"runtime"
	"strings"

	"browser/platform/gpu/proto"
	"browser/webgl/glsl"
	"browser/webgl/raster"
	"browser/webgl/sir"
	"browser/webgl/tex"
)

// ---------------------------------------------------------------------------
// Programs

// gpuShader is the GLSL ES 3.00 translation of a linked program (the
// shape of webgl/glslgen.Program): default-block uniforms in "uniform
// highp uvec4 _u[UniformVec4]", samplers _s0.._sN-1 (slot I reads the
// page texture unit held in uniform word Samplers[I].Word), uniform
// blocks _B0.._BN-1 (block I = Linked.Blocks[I]), and the transform
// feedback varyings in Linked.TF order.
type gpuShader struct {
	VS, FS      string
	UniformVec4 int
	Samplers    []gpuSamplerSlot
	Blocks      int
	TFVaryings  []string
}

type gpuSamplerSlot struct {
	Word int
	Type sir.Type
}

// gpuEmit translates a linked program (webgl/glslgen.Emit, installed by
// gpu_glslgen.go). nil: GPU mode is unavailable.
var gpuEmit func(l *glsl.Linked) (*gpuShader, error)

func gpuEmitSafe(l *glsl.Linked) (sh *gpuShader, err error) {
	defer func() {
		if r := recover(); r != nil {
			sh, err = nil, fmt.Errorf("internal error: %v", r)
		}
	}()
	if gpuEmit == nil {
		return nil, errors.New("no GLSL emitter")
	}
	sh, err = gpuEmit(l)
	if err == nil && sh == nil {
		err = errors.New("no program")
	}
	return sh, err
}

// checkShader applies the mirror's bounds to an emitted program.
func checkShader(sh *gpuShader, lp *linkedProgram) error {
	switch {
	case len(sh.VS) > proto.MaxShaderSource || len(sh.FS) > proto.MaxShaderSource:
		return errors.New("shader too large")
	case sh.UniformVec4 < 0 || sh.UniformVec4 > proto.MaxUniformVec4:
		return errors.New("too many uniforms")
	case len(sh.Samplers) > gpuMaxUnits:
		return errors.New("too many samplers")
	case sh.Blocks != len(lp.l.Blocks) || sh.Blocks > maxUBOBindings:
		return errors.New("uniform block mismatch")
	case len(sh.TFVaryings) != len(lp.l.TF):
		return errors.New("transform feedback mismatch")
	}
	for _, v := range sh.TFVaryings {
		if strings.ContainsAny(v, "\n\x00") {
			return errors.New("bad varying name")
		}
	}
	return nil
}

// linkProgram is the hook of a successful LinkProgram: the program is
// translated and sent at once (the driver compiles in the background).
func (m *gpuMirror) linkProgram(lp *linkedProgram, tfMode uint32) {
	if m.begin() {
		m.progFor(lp, tfMode)
	}
}

// progFor returns the GL program of lp, translating it on first use. A
// translation failure is an internal error (the context is lost).
func (m *gpuMirror) progFor(lp *linkedProgram, tfMode uint32) *gpuObj {
	if lp == nil || m.failed {
		return nil
	}
	if g := lp.gpu; g != nil && g.m == m {
		return g
	}
	sh, err := gpuEmitSafe(lp.l)
	if err == nil {
		err = checkShader(sh, lp)
	}
	if err != nil {
		m.fail("shader translation failed: " + err.Error())
		return nil
	}
	vs, ok1 := m.put([]byte(sh.VS))
	fs, ok2 := m.put([]byte(sh.FS))
	tf, ok3 := m.put([]byte(strings.Join(sh.TFVaryings, "\n")))
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	g := m.newObj(proto.KindProgram)
	if m.failed {
		return nil
	}
	lp.gpu = g
	g.cleanup = runtime.AddCleanup(lp, gpuGCPush, gpuGCItem{q: m.gc, kind: proto.KindProgram, name: g.name})
	g.hasGC = true
	g.prog = &gpuProgState{sh: sh, words: make([]uint32, 4*sh.UniformVec4)}
	m.op(proto.OpProgram, g.name, vs.Off, vs.Len, fs.Off, fs.Len, tf.Off, tf.Len, tfMode,
		uint32(len(sh.Samplers)), uint32(sh.Blocks))
	return g
}

// dropProgram deletes the GL program of a released link (the hook of
// releaseMachines).
func (m *gpuMirror) dropProgram(lp *linkedProgram) {
	g := lp.gpu
	if g == nil || g.m != m || !m.begin() {
		return
	}
	lp.gpu = nil
	if g.hasGC {
		g.cleanup.Stop()
		g.hasGC = false
	}
	m.deleteName(proto.KindProgram, g.name)
}

// ---------------------------------------------------------------------------
// Buffers

// bufferData mirrors bufferData (b.data is the new store; zero: it is
// all zero).
func (m *gpuMirror) bufferData(b *Buffer, zero bool) {
	if !m.begin() {
		return
	}
	c := m.c
	g := m.bufObj(b)
	size := int64(len(b.data))
	if !m.chargeObj(g, size) {
		// over budget: the store is dropped on both sides
		c.uncharge(b.charged)
		b.charged = 0
		b.data = nil
		b.maxIdx.reset()
		c.setError(OUT_OF_MEMORY)
		m.chargeObj(g, 0)
		size, zero = 0, true
	}
	g.dirty = false
	m.bindBuf(gbCopyWrite, g.name)
	var ref proto.Ref
	if !zero {
		var ok bool
		if ref, ok = m.put(b.data[:min(size, gpuChunk)]); !ok {
			return
		}
	}
	m.op(proto.OpBufferData, COPY_WRITE_BUFFER, uint32(size), b.usage, ref.Off, ref.Len)
	if !zero && size > gpuChunk {
		m.bufferUpload(b, gpuChunk, size-gpuChunk)
	}
}

// bufferSub mirrors a CPU write of n bytes at off.
func (m *gpuMirror) bufferSub(b *Buffer, off, n int64) {
	if !m.begin() || n <= 0 {
		return
	}
	g := m.bufObj(b)
	m.bindBuf(gbCopyWrite, g.name)
	m.bufferUpload(b, off, n)
}

func (m *gpuMirror) bufferUpload(b *Buffer, off, n int64) {
	end := min(off+n, int64(len(b.data)))
	for o := off; o < end && !m.failed; o += gpuChunk {
		e := min(o+gpuChunk, end)
		ref, ok := m.put(b.data[o:e])
		if !ok {
			return
		}
		m.op(proto.OpBufferSubData, COPY_WRITE_BUFFER, uint32(o), ref.Off, ref.Len)
	}
}

// copyBuffer mirrors copyBufferSubData.
func (m *gpuMirror) copyBuffer(src, dst *Buffer, ro, wo, size int64) {
	if !m.begin() || size <= 0 {
		return
	}
	sg, dg := m.bufObj(src), m.bufObj(dst)
	m.bindBuf(gbCopyRead, sg.name)
	m.bindBuf(gbCopyWrite, dg.name)
	m.op(proto.OpCopyBufferSubData, COPY_READ_BUFFER, COPY_WRITE_BUFFER, uint32(ro), uint32(wo), uint32(size))
	if sg.dirty {
		dg.dirty = true
	}
}

// fresh makes b's CPU copy current when the GPU wrote it (transform
// feedback), before the CPU reads it (index validation, PBO uploads,
// getBufferSubData).
func (m *gpuMirror) fresh(b *Buffer) {
	if b == nil {
		return
	}
	g := b.object.gpu
	if g == nil || g.m != m || !g.dirty || !m.begin() {
		return
	}
	m.bindBuf(gbCopyRead, g.name)
	n := int64(len(b.data))
	for o := int64(0); o < n; o += gpuDLChunk {
		e := min(o+gpuDLChunk, n)
		if !m.download(b.data[o:e], func(ref proto.Ref) {
			m.op(proto.OpGetBufferSubData, COPY_READ_BUFFER, uint32(o), ref.Off, ref.Len)
		}) {
			return
		}
	}
	g.dirty = false
	b.maxIdx.reset()
}

// pboWritten uploads the bytes readPixels wrote into a pixel pack buffer's
// CPU copy.
func (m *gpuMirror) pboWritten(b *Buffer, offset int64, w, h int32, format, typ uint32, ps *tex.PixelStore) {
	l, err := tex.ClientLayout(ps, int(w), int(h), 1, format, typ)
	if err != nil {
		return
	}
	m.bufferSub(b, offset, min(l.Size, int64(len(b.data))-offset))
}

// ---------------------------------------------------------------------------
// Texture formats

// gpuFmt is how a storage format is held by GL: the upload triple, the
// swizzle that emulates luminance/alpha formats, and the depth 24-bit
// conversion (tex stores DEPTH_COMPONENT24 like UNSIGNED_INT_24_8).
type gpuFmt struct {
	ifmt, format, typ uint32
	swz               [4]uint32
	d24               bool
}

func gpuFormatOf(f *tex.Format) gpuFmt {
	g := gpuFmt{ifmt: f.Internal, format: f.Layout, typ: f.LayoutType, swz: gpuIdentitySwizzle}
	switch f.Internal {
	case tex.L8, tex.A8, tex.LA8, tex.L16F, tex.A16F, tex.LA16F, tex.L32F, tex.A32F, tex.LA32F:
		r, rg := uint32(R8), uint32(RG8)
		switch f.LayoutType {
		case HALF_FLOAT, HALF_FLOAT_OES:
			r, rg = R16F, RG16F
			g.typ = HALF_FLOAT
		case FLOAT:
			r, rg = R32F, RG32F
		}
		switch f.Base {
		case LUMINANCE:
			g.ifmt, g.format, g.swz = r, RED, [4]uint32{RED, RED, RED, ONE}
		case ALPHA:
			g.ifmt, g.format, g.swz = r, RED, [4]uint32{ZERO, ZERO, ZERO, RED}
		default:
			g.ifmt, g.format, g.swz = rg, RG, [4]uint32{RED, RED, RED, glGreen}
		}
	case DEPTH_COMPONENT24:
		g.format, g.typ, g.d24 = DEPTH_COMPONENT, UNSIGNED_INT, true
	}
	return g
}

// gpuCanMip reports formats GLES 3.0 can generate mipmaps for (color
// renderable and filterable without extensions); others upload the
// levels tex generated.
func gpuCanMip(f *tex.Format) bool {
	switch f.Internal {
	case R8, RG8, RGB8, RGBA8, SRGB8_ALPHA8, RGB565, RGBA4, RGB5_A1, RGB10_A2, tex.L8, tex.A8, tex.LA8:
		return true
	}
	return false
}

func is3DTarget(t uint32) bool { return t == TEXTURE_3D || t == TEXTURE_2D_ARRAY }

func faceTarget(t uint32, face int) uint32 {
	if t == TEXTURE_CUBE_MAP {
		return TEXTURE_CUBE_MAP_POSITIVE_X + uint32(face)
	}
	return t
}

// ---------------------------------------------------------------------------
// Textures

// chargeTex charges t's GPU storage (as large as its CPU storage). Over
// budget, the texture loses its storage on both sides (OUT_OF_MEMORY).
func (m *gpuMirror) chargeTex(t *Texture, g *gpuObj) bool {
	if m.chargeObj(g, t.tx.Bytes()) {
		return true
	}
	c := m.c
	c.uncharge(t.charged)
	t.charged = 0
	t.tx = tex.NewTexture(t.tx.Target)
	t.version++
	m.drop(&t.object)
	c.setError(OUT_OF_MEMORY)
	return false
}

// editTex binds t on the active unit for an image operation.
func (m *gpuMirror) editTex(t *Texture) *gpuObj {
	g := m.texObj(t)
	m.bindTex(m.s.active, t.target, g.name)
	return g
}

// texDefine mirrors the definition of a level (texImage, copyTexImage):
// the GL level is allocated zero-filled; texImage data follows through
// texSubImage.
func (m *gpuMirror) texDefine(t *Texture, face int, level int32, img *tex.Image) {
	if !m.begin() {
		return
	}
	g := m.texObj(t)
	if !m.chargeTex(t, g) {
		return
	}
	m.editTex(t)
	gf := gpuFormatOf(img.Fmt)
	if is3DTarget(t.target) {
		m.op(proto.OpTexImage3D, t.target, uint32(level), gf.ifmt, uint32(img.W), uint32(img.H), uint32(img.D), gf.format, gf.typ, 0, 0)
	} else {
		m.op(proto.OpTexImage2D, faceTarget(t.target, face), uint32(level), gf.ifmt, uint32(img.W), uint32(img.H), gf.format, gf.typ, 0, 0)
	}
}

// texSubImage uploads a region of a level from its CPU copy (the bytes
// tex already converted from the page's data).
func (m *gpuMirror) texSubImage(t *Texture, face int, level int32, img *tex.Image, x, y, z, w, h, d int32) {
	if !m.begin() || imageAt(t, face, level) != img {
		return
	}
	m.editTex(t)
	m.uploadRegion(t.target, face, level, img, int(x), int(y), int(z), int(w), int(h), int(d))
}

// uploadRegion sends a box of img in chunks (the texture is bound).
func (m *gpuMirror) uploadRegion(target uint32, face int, level int32, img *tex.Image, x, y, z, w, h, d int) {
	if w <= 0 || h <= 0 || d <= 0 || x < 0 || y < 0 || z < 0 || x+w > img.W || y+h > img.H || z+d > img.D {
		return
	}
	gf := gpuFormatOf(img.Fmt)
	bpp := img.Fmt.Bytes
	rowBytes := w * bpp
	rows := max(1, gpuChunk/rowBytes)
	is3D := is3DTarget(target)
	fill := func(zz, y0, n int) func([]byte) {
		return func(b []byte) {
			for r := 0; r < n; r++ {
				o := img.Offset(x, y0+r, zz)
				dst := b[r*rowBytes : (r+1)*rowBytes]
				copy(dst, img.Data[o:o+rowBytes])
				if gf.d24 {
					for i := 0; i+4 <= len(dst); i += 4 {
						v := binary.LittleEndian.Uint32(dst[i:]) >> 8
						binary.LittleEndian.PutUint32(dst[i:], v<<8|v>>16)
					}
				}
			}
		}
	}
	for zz := z; zz < z+d && !m.failed; zz++ {
		for y0 := y; y0 < y+h && !m.failed; y0 += rows {
			n := min(rows, y+h-y0)
			ref, ok := m.putFn(n*rowBytes, fill(zz, y0, n))
			if !ok {
				return
			}
			if is3D {
				m.op(proto.OpTexSubImage3D, target, uint32(level), uint32(x), uint32(y0), uint32(zz), uint32(w), uint32(n), 1,
					gf.format, gf.typ, ref.Off, ref.Len)
			} else {
				m.op(proto.OpTexSubImage2D, faceTarget(target, face), uint32(level), uint32(x), uint32(y0), uint32(w), uint32(n),
					gf.format, gf.typ, ref.Off, ref.Len)
			}
		}
	}
}

// texStorage mirrors texStorage2D/3D; the levels are zero-filled (GL
// leaves them undefined, WebGL requires zeros).
func (m *gpuMirror) texStorage(t *Texture, levels int32, f *tex.Format, w, h, d int32) {
	if !m.begin() {
		return
	}
	g := m.texObj(t)
	if !m.chargeTex(t, g) {
		return
	}
	m.editTex(t)
	gf := gpuFormatOf(f)
	if is3DTarget(t.target) {
		m.op(proto.OpTexStorage3D, t.target, uint32(levels), gf.ifmt, uint32(w), uint32(h), uint32(d))
	} else {
		m.op(proto.OpTexStorage2D, t.target, uint32(levels), gf.ifmt, uint32(w), uint32(h))
	}
	for l := 0; l < int(levels); l++ {
		for face := 0; face < t.tx.Faces(); face++ {
			img := t.tx.Image(face, l)
			if img == nil || img.W == 0 || img.H == 0 || img.D == 0 {
				continue
			}
			if is3DTarget(t.target) {
				m.op(proto.OpTexSubImage3D, t.target, uint32(l), 0, 0, 0, uint32(img.W), uint32(img.H), uint32(img.D), gf.format, gf.typ, 0, 0)
			} else {
				m.op(proto.OpTexSubImage2D, faceTarget(t.target, face), uint32(l), 0, 0, uint32(img.W), uint32(img.H), gf.format, gf.typ, 0, 0)
			}
		}
	}
}

// genMipmap mirrors generateMipmap: on the GPU when GLES can, else the
// levels tex generated are uploaded.
func (m *gpuMirror) genMipmap(t *Texture) {
	if !m.begin() {
		return
	}
	g := m.texObj(t)
	if !m.chargeTex(t, g) {
		return
	}
	m.editTex(t)
	base := t.tx.BaseImage()
	if base == nil {
		return
	}
	if gpuCanMip(base.Fmt) {
		m.syncLevels(g, t) // GL generates from its own base level
		m.op(proto.OpGenerateMipmap, t.target)
		return
	}
	bl := t.tx.BaseLevel
	top := min(t.tx.MaxLevel, bl+tex.MaxLevels)
	for l := bl + 1; l <= top && l < tex.MaxLevels; l++ {
		for face := 0; face < t.tx.Faces(); face++ {
			img := t.tx.Image(face, l)
			if img == nil {
				continue
			}
			if t.tx.Immutable() == 0 {
				gf := gpuFormatOf(img.Fmt)
				if is3DTarget(t.target) {
					m.op(proto.OpTexImage3D, t.target, uint32(l), gf.ifmt, uint32(img.W), uint32(img.H), uint32(img.D), gf.format, gf.typ, 0, 0)
				} else {
					m.op(proto.OpTexImage2D, faceTarget(t.target, face), uint32(l), gf.ifmt, uint32(img.W), uint32(img.H), gf.format, gf.typ, 0, 0)
				}
			}
			m.uploadRegion(t.target, face, int32(l), img, 0, 0, 0, img.W, img.H, img.D)
		}
	}
}

// directCopy reports whether GL can copy from src into dst as is.
func directCopy(src, dst *tex.Format) bool {
	gf := gpuFormatOf(dst)
	return src.Kind == tex.KindUnorm && dst.Kind == tex.KindUnorm && src.SRGB == dst.SRGB &&
		gf.swz == gpuIdentitySwizzle && !gf.d24
}

// copyTex mirrors copyTexImage2D and copyTexSubImage2D/3D: the source
// rectangle clipped to the read buffer is copied (WebGL: outside pixels
// are zero for copyTexImage, which texDefine zero-filled, and untouched
// for copyTexSubImage).
func (m *gpuMirror) copyTex(t *Texture, face int, level int32, dst *tex.Image, xoff, yoff, zoff int32, src *tex.Image, x, y, w, h int32) {
	t.version++
	pre := m.pre
	m.pre = nil
	if !m.begin() || imageAt(t, face, level) != dst || src == nil {
		return
	}
	cx0, cy0, cw, ch, ok := clipRect(src, x, y, w, h)
	if !ok {
		return
	}
	dx, dy := xoff+(cx0-x), yoff+(cy0-y)
	m.syncReadFB()
	if pre != nil && pre.t == t {
		m.copyConverted(t, face, level, dst, dx, dy, zoff, pre.img, cw, ch)
		return
	}
	if directCopy(src.Fmt, dst.Fmt) {
		m.editTex(t)
		if is3DTarget(t.target) {
			m.op(proto.OpCopyTexSubImage3D, t.target, uint32(level), uint32(dx), uint32(dy), uint32(zoff), uint32(cx0), uint32(cy0), uint32(cw), uint32(ch))
		} else {
			m.op(proto.OpCopyTexSubImage2D, faceTarget(t.target, face), uint32(level), uint32(dx), uint32(dy), uint32(cx0), uint32(cy0), uint32(cw), uint32(ch))
		}
		return
	}
	m.copyConverted(t, face, level, dst, dx, dy, zoff, m.readRect(src.Fmt, cx0, cy0, cw, ch), cw, ch)
}

// copyConverted stores a rectangle read back from the GPU (tmp, cw x ch)
// into dst at (dx, dy, zoff) through tex's conversions and uploads it.
func (m *gpuMirror) copyConverted(t *Texture, face int, level int32, dst *tex.Image, dx, dy, zoff int32, tmp *tex.Image, cw, ch int32) {
	if tmp == nil {
		return
	}
	if err := tex.CopyImage(dst, int(dx), int(dy), int(zoff), tmp, 0, 0, 0, int(cw), int(ch), false); err != nil {
		m.c.setError(texErr(err))
		return
	}
	m.editTex(t)
	m.uploadRegion(t.target, face, level, dst, int(dx), int(dy), int(zoff), int(cw), int(ch), 1)
}

// clipRect clips a source rectangle to img.
func clipRect(img *tex.Image, x, y, w, h int32) (cx0, cy0, cw, ch int32, ok bool) {
	cx0, cy0 = max(x, 0), max(y, 0)
	cx1, cy1 := min(int64(x)+int64(w), int64(img.W)), min(int64(y)+int64(h), int64(img.H))
	if int64(cx0) >= cx1 || int64(cy0) >= cy1 {
		return 0, 0, 0, 0, false
	}
	return cx0, cy0, int32(cx1) - cx0, int32(cy1) - cy0, true
}

// gpuPreRead is a copyTexImage source read before its destination level
// was redefined (the source is a level of the same texture: redefining
// the destination can make the read framebuffer incomplete in GL).
type gpuPreRead struct {
	t   *Texture
	img *tex.Image
}

// preCopy is the hook of copyTexImage2D before the destination level is
// defined: when the read framebuffer reads from t, the source rectangle
// is read now.
func (m *gpuMirror) preCopy(t *Texture, src *tex.Image, x, y, w, h int32) {
	m.pre = nil
	fb := m.c.st.readFB
	if fb == nil || src == nil || !m.begin() {
		return
	}
	same := false
	for i := range fb.att {
		if fb.att[i].tex == t {
			same = true
		}
	}
	if !same {
		return
	}
	cx0, cy0, cw, ch, ok := clipRect(src, x, y, w, h)
	if !ok {
		return
	}
	m.syncReadFB()
	if img := m.readRect(src.Fmt, cx0, cy0, cw, ch); img != nil {
		m.pre = &gpuPreRead{t: t, img: img}
	}
}

// ---------------------------------------------------------------------------
// Renderbuffers

// rbStorage mirrors renderbufferStorage(Multisample): the storage is
// allocated (samples > 0: multisampled on the GPU) and cleared as WebGL
// requires (color and stencil 0, depth 1).
func (m *gpuMirror) rbStorage(rb *Renderbuffer, samples int) {
	if !m.begin() || rb.rb == nil {
		return
	}
	c := m.c
	g := m.rbObj(rb)
	img := rb.rb.Img
	n := img.Bytes() * int64(max(samples, 1))
	w, h := img.W, img.H
	if !m.chargeObj(g, n) {
		c.uncharge(rb.charged)
		rb.charged = 0
		rb.rb = nil
		c.setError(OUT_OF_MEMORY)
		m.chargeObj(g, 0)
		w, h, samples = 0, 0, 0
	}
	m.bindRB(g.name)
	f := img.Fmt
	m.op(proto.OpRenderbufferStorage, gpuFormatOf(f).ifmt, uint32(w), uint32(h), uint32(samples))
	if w == 0 || h == 0 {
		return
	}
	// clear through a scratch framebuffer
	if m.scratchFB == nil {
		m.scratchFB = m.newObj(proto.KindFramebuffer)
	}
	m.bindFB(DRAW_FRAMEBUFFER, m.scratchFB.name)
	att := uint32(COLOR_ATTACHMENT0)
	switch {
	case f.HasDepth() && f.HasStencil():
		att = DEPTH_STENCIL_ATTACHMENT
	case f.HasDepth():
		att = DEPTH_ATTACHMENT
	case f.HasStencil():
		att = STENCIL_ATTACHMENT
	}
	m.op(proto.OpFramebufferRenderbuffer, DRAW_FRAMEBUFFER, att, g.name)
	m.prepareClear()
	switch {
	case f.Kind == tex.KindInt:
		m.op(proto.OpClearBufferiv, COLOR, 0, 0, 0, 0, 0)
	case f.Kind == tex.KindUint:
		m.op(proto.OpClearBufferuiv, COLOR, 0, 0, 0, 0, 0)
	case f.IsColor():
		m.op(proto.OpClear, COLOR_BUFFER_BIT)
	default:
		m.op(proto.OpClear, DEPTH_BUFFER_BIT|STENCIL_BUFFER_BIT)
	}
	m.op(proto.OpFramebufferRenderbuffer, DRAW_FRAMEBUFFER, att, 0)
}

// prepareClear sets the state for an internal full clear to the initial
// values (the next synchronisation restores the page's state).
func (m *gpuMirror) prepareClear() {
	m.setCap(gcScissor, false)
	m.setCap(gcDiscard, false)
	m.setColorMask([4]bool{true, true, true, true})
	m.setDepthMask(true)
	m.setStencilWriteMask(0, 0xFFFFFFFF)
	m.setStencilWriteMask(1, 0xFFFFFFFF)
	m.setClearColor([4]float32{})
	m.setClearDepth(1)
	m.setClearStencil(0)
}

// clearDefault clears the drawing buffer (transferToImageBitmap).
func (m *gpuMirror) clearDefault() {
	m.bindFB(DRAW_FRAMEBUFFER, 0)
	if !m.valid || m.s.defDraw != BACK {
		m.s.defDraw = BACK
		m.op(proto.OpDrawBuffers, 1, BACK)
	}
	m.prepareClear()
	m.op(proto.OpClear, COLOR_BUFFER_BIT|DEPTH_BUFFER_BIT|STENCIL_BUFFER_BIT)
}

// ---------------------------------------------------------------------------
// Readback and blits

// readRect reads a rectangle of the read buffer (bound by the caller)
// whose format is f into a temporary image of a format GL can read into
// losslessly for it (RGBA8, RGB10_A2, RGBA32F, RGBA32I or RGBA32UI). The
// temporary image is charged to the budgets while it lives.
func (m *gpuMirror) readRect(f *tex.Format, x, y, w, h int32) *tex.Image {
	tf, format, typ := uint32(RGBA8), uint32(RGBA), uint32(UNSIGNED_BYTE)
	switch {
	case f.Kind == tex.KindInt:
		tf, format, typ = RGBA32I, RGBA_INTEGER, INT
	case f.Kind == tex.KindUint:
		tf, format, typ = RGBA32UI, RGBA_INTEGER, UNSIGNED_INT
	case f.Kind == tex.KindFloat:
		tf, format, typ = RGBA32F, RGBA, FLOAT
	case f.Internal == RGB10_A2:
		tf, format, typ = RGB10_A2, RGBA, UNSIGNED_INT_2_10_10_10_REV
	}
	c := m.c
	tmpFmt := tex.Lookup(tf)
	n, err := tex.ImageBytes(tmpFmt, int(w), int(h), 1)
	if err != nil || !c.charge(n) {
		c.setError(OUT_OF_MEMORY)
		return nil
	}
	defer c.uncharge(n)
	tmp, err := tex.NewImage(tmpFmt, 0, int(w), int(h), 1)
	if err != nil {
		c.setError(OUT_OF_MEMORY)
		return nil
	}
	rowBytes := int(w) * tmpFmt.Bytes
	rows := max(1, gpuDLChunk/rowBytes)
	for y0 := 0; y0 < int(h); y0 += rows {
		cnt := min(rows, int(h)-y0)
		if !m.download(tmp.Data[y0*rowBytes:(y0+cnt)*rowBytes], func(ref proto.Ref) {
			m.op(proto.OpReadPixels, uint32(x), uint32(int(y)+y0), uint32(w), uint32(cnt), format, typ, ref.Off, ref.Len)
		}) {
			return nil
		}
	}
	return tmp
}

// readInto implements readPixels from the GPU: the read buffer rectangle
// inside the framebuffer is read and converted into the page's pack
// layout by tex (pixels outside the framebuffer are left untouched).
func (m *gpuMirror) readInto(img *tex.Image, x, y, w, h int32, format, typ uint32, out []byte, ps *tex.PixelStore) {
	if !m.begin() {
		return
	}
	cx0, cy0 := max(x, 0), max(y, 0)
	cx1, cy1 := min(int64(x)+int64(w), int64(img.W)), min(int64(y)+int64(h), int64(img.H))
	if int64(cx0) >= cx1 || int64(cy0) >= cy1 {
		return
	}
	cw, ch := int32(cx1)-cx0, int32(cy1)-cy0
	m.syncReadFB()
	tmp := m.readRect(img.Fmt, cx0, cy0, cw, ch)
	if tmp == nil {
		return
	}
	p := *ps
	if p.RowLength == 0 {
		p.RowLength = int(w)
	}
	p.SkipPixels += int(cx0 - x)
	p.SkipRows += int(cy0 - y)
	if err := tmp.Read(0, 0, 0, int(cw), int(ch), format, typ, out, &p); err != nil {
		m.c.setError(texErr(err))
	}
}

// blit mirrors blitFramebuffer (validated).
func (m *gpuMirror) blit(sx0, sy0, sx1, sy1, dx0, dy0, dx1, dy1 int32, mask, filter uint32) {
	if !m.begin() {
		return
	}
	// buffers the draw framebuffer lacks are not written: drop them
	// (some drivers refuse a multisample resolve into no buffer)
	mask = m.blitDestMask(mask)
	if mask == 0 {
		return
	}
	// WebGL leaves destination pixels whose source lies outside the
	// read framebuffer untouched; GL leaves them undefined: clip.
	w, h := m.blitSourceSize(mask)
	var ok bool
	if sx0, sx1, dx0, dx1, ok = clipBlitAxis(sx0, sx1, dx0, dx1, w); !ok {
		return
	}
	if sy0, sy1, dy0, dy1, ok = clipBlitAxis(sy0, sy1, dy0, dy1, h); !ok {
		return
	}
	m.syncFixed()
	m.syncReadFB()
	m.syncDrawFB()
	m.op(proto.OpBlitFramebuffer, uint32(sx0), uint32(sy0), uint32(sx1), uint32(sy1),
		uint32(dx0), uint32(dy0), uint32(dx1), uint32(dy1), mask, filter)
}

// blitDestMask drops from mask the buffers that the draw framebuffer
// does not have.
func (m *gpuMirror) blitDestMask(mask uint32) uint32 {
	if m.c.st.drawFB == nil {
		return mask // the drawing buffer (its images may be GPU-only)
	}
	dst := m.c.rasterFB(m.c.st.drawFB)
	if dst == nil {
		return mask
	}
	if mask&COLOR_BUFFER_BIT != 0 {
		has := false
		for i := 0; i < raster.MaxDrawBuffers; i++ {
			if di := dst.DrawBuffers[i]; di >= 0 && di < raster.MaxDrawBuffers && dst.Color[di].Img != nil {
				has = true
			}
		}
		if !has {
			mask &^= COLOR_BUFFER_BIT
		}
	}
	if dst.Depth.Img == nil {
		mask &^= DEPTH_BUFFER_BIT
	}
	if dst.Stencil.Img == nil {
		mask &^= STENCIL_BUFFER_BIT
	}
	return mask
}

// blitSourceSize is the size of the read framebuffer's images that mask
// blits from (the smallest).
func (m *gpuMirror) blitSourceSize(mask uint32) (w, h int32) {
	w, h = math.MaxInt32, math.MaxInt32
	src, rb := m.c.readRasterFB()
	use := func(img *tex.Image) {
		if img != nil {
			w, h = min(w, int32(img.W)), min(h, int32(img.H))
		}
	}
	if mask&COLOR_BUFFER_BIT != 0 && rb >= 0 {
		use(src.Color[rb].Img)
	}
	if mask&DEPTH_BUFFER_BIT != 0 {
		use(src.Depth.Img)
	}
	if mask&STENCIL_BUFFER_BIT != 0 {
		use(src.Stencil.Img)
	}
	return w, h
}

// clipBlitAxis clips one axis of a blit to the destination pixels whose
// source pixel centre lies in [0, n) (the software rule), keeping the
// orientation. The clipped source edges are rounded when the scale does
// not map them to whole pixels. ok is false when nothing is written.
func clipBlitAxis(s0, s1, d0, d1, n int32) (ns0, ns1, nd0, nd1 int32, ok bool) {
	if s0 >= 0 && s1 >= 0 && s0 <= n && s1 <= n {
		return s0, s1, d0, d1, true
	}
	sc := (float64(s1) - float64(s0)) / (float64(d1) - float64(d0))
	u := func(x float64) float64 { return float64(s0) + (x-float64(d0))*sc } // source coordinate of dest coordinate x
	lo, hi := min(d0, d1), max(d0, d1)
	// pixel x is written iff 0 <= u(x+0.5) < n; u is monotonic
	inside := func(x int32) bool { c := u(float64(x) + 0.5); return c >= 0 && c < float64(n) }
	// the inside pixels form one interval around the solutions of
	// u(x+0.5) = 0 and u(x+0.5) = n: start there, then adjust by a few
	// pixels for rounding (bounded: no walk over huge rectangles)
	var first, last int32
	found := false
	if sc != 0 {
		xa := float64(d0) + (0-float64(s0))/sc - 0.5
		xb := float64(d0) + (float64(n)-float64(s0))/sc - 0.5
		clamp := func(v float64) int32 { return int32(math.Max(float64(lo), math.Min(float64(hi-1), v))) }
		f := clamp(math.Ceil(math.Min(xa, xb)))
		for k := 0; k < 3 && f > lo && inside(f-1); k++ {
			f--
		}
		for k := 0; k < 3 && f < hi-1 && !inside(f); k++ {
			f++
		}
		l := clamp(math.Floor(math.Max(xa, xb)))
		for k := 0; k < 3 && l < hi-1 && inside(l+1); k++ {
			l++
		}
		for k := 0; k < 3 && l > lo && !inside(l); k++ {
			l--
		}
		if inside(f) && inside(l) && f <= l {
			first, last, found = f, l, true
		}
	}
	if !found {
		return 0, 0, 0, 0, false
	}
	a, b := first, last+1 // clipped destination [a, b)
	if d0 <= d1 {
		nd0, nd1 = a, b
	} else {
		nd0, nd1 = b, a
	}
	ns0 = int32(math.Round(u(float64(nd0))))
	ns1 = int32(math.Round(u(float64(nd1))))
	if ns0 == ns1 {
		return 0, 0, 0, 0, false
	}
	return ns0, ns1, nd0, nd1, true
}

// ---------------------------------------------------------------------------
// Presentation

// readDefault reads the drawing buffer (RGBA8 as rendered, bottom-up)
// into dst, top row first; flags PresentPreserve keeps the buffer, else
// the helper clears it. When norm is true, each row is normalized in
// place for presentation while hot in L1 cache and opaque reports
// whether every pixel had alpha 255.
func (m *gpuMirror) readDefault(dst []byte, stride int, flags proto.PresentFlag, norm bool) (ok, opaque bool) {
	c := m.c
	w, h := c.db.w, c.db.h
	n := w * h * 4
	if n == 0 {
		return true, !c.attrs.Alpha
	}
	if n <= gpuPresentMax {
		if ref, reserved := m.tryReserve(n); reserved {
			m.op(proto.OpPresent, ref.Off, ref.Len, uint32(flags))
			// opPresent saves and restores every GL binding and clear mask in
			// the helper, so the mirror's cached state stays valid.
			if _, synced := m.sync(); !synced {
				return false, false
			}
			b := m.conn.Downloaded(ref)
			if len(b) != n {
				m.fail("download: short read")
				return false, false
			}
			row := w * 4
			opaque = true
			for yy := 0; yy < h; yy++ {
				dstRow := dst[yy*stride : yy*stride+row]
				copy(dstRow, b[(h-1-yy)*row:(h-yy)*row])
				if norm && !normalizePresentRow(dstRow, c.attrs.Alpha, c.attrs.PremultipliedAlpha) {
					opaque = false
				}
			}
			return true, opaque
		}
		if m.failed {
			return false, false
		}
	}
	return m.readDefaultStrips(dst, stride, flags, norm)
}

// readDefaultStrips is readDefault for drawing buffers larger than the
// single-shot download limit (or when the shared download area is tight):
// read in strips of rows directly from shared memory into dst, then
// cleared unless preserved.
func (m *gpuMirror) readDefaultStrips(dst []byte, stride int, flags proto.PresentFlag, norm bool) (ok, opaque bool) {
	c := m.c
	w, h := c.db.w, c.db.h
	row := w * 4
	rows := max(1, gpuDLChunk/row)
	m.bindFB(READ_FRAMEBUFFER, 0)
	if !m.valid || m.s.defRead != BACK {
		m.s.defRead = BACK
		m.op(proto.OpReadBuffer, BACK)
	}
	opaque = true
	for y0 := 0; y0 < h; y0 += rows {
		cnt := min(rows, h-y0)
		need := cnt * row
		ref, reserved := m.reserve(need)
		if !reserved {
			return false, false
		}
		m.op(proto.OpReadPixels, 0, uint32(y0), uint32(w), uint32(cnt), RGBA, UNSIGNED_BYTE, ref.Off, ref.Len)
		if _, synced := m.sync(); !synced {
			return false, false
		}
		b := m.conn.Downloaded(ref)
		if len(b) != need {
			m.fail("download: short read")
			return false, false
		}
		for r := 0; r < cnt; r++ { // bottom-up rows into a top-down image
			yy := h - 1 - (y0 + r)
			dstRow := dst[yy*stride : yy*stride+row]
			copy(dstRow, b[r*row:(r+1)*row])
			if norm && !normalizePresentRow(dstRow, c.attrs.Alpha, c.attrs.PremultipliedAlpha) {
				opaque = false
			}
		}
	}
	if flags&proto.PresentPreserve == 0 {
		m.clearDefault()
	}
	m.valid, m.fvalid = false, false
	return true, opaque
}

// clearedImage returns the cleared drawing buffer as presented.
func (m *gpuMirror) clearedImage(dst *image.RGBA) *image.RGBA {
	c := m.c
	w, h := c.db.w, c.db.h
	if dst == nil || dst.Rect.Dx() != w || dst.Rect.Dy() != h {
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	clear(dst.Pix)
	if !c.attrs.Alpha {
		normalizePresentRow(dst.Pix, false, false)
	}
	return dst
}

// readImage reads the drawing buffer as a premultiplied top-down image
// (convertDrawingBuffer's conversions) and reports whether every pixel
// has alpha 255.
func (m *gpuMirror) readImage(dst *image.RGBA, flags proto.PresentFlag) (*image.RGBA, bool) {
	c := m.c
	w, h := c.db.w, c.db.h
	if dst == nil || dst.Rect.Dx() != w || dst.Rect.Dy() != h {
		dst = image.NewRGBA(image.Rect(0, 0, w, h))
	}
	ok, opaque := m.readDefault(dst.Pix, dst.Stride, flags, true)
	if !ok {
		return m.clearedImage(dst), !c.attrs.Alpha
	}
	return dst, opaque
}

// present implements Present in GPU mode (same semantics: without
// preserveDrawingBuffer the drawing buffer reads as cleared afterwards;
// the helper clears it while presenting).
func (m *gpuMirror) present() *image.RGBA {
	c := m.c
	m.cleared = false
	alive := m.begin()
	if c.db.dirty || c.db.presented == nil {
		switch {
		case !c.db.dirty || !alive:
			c.db.presented = m.clearedImage(c.db.presented)
			c.db.opaque = !c.attrs.Alpha
		case c.attrs.PreserveDrawingBuffer:
			c.db.presented, c.db.opaque = m.readImage(c.db.presented, proto.PresentPreserve)
		default:
			c.db.presented, c.db.opaque = m.readImage(c.db.presented, 0)
			c.db.clearPending = true
			m.cleared = true
		}
		c.db.dirty = false
	}
	if alive {
		m.flush()
	}
	return c.db.presented
}

// transfer implements Transfer: the drawing buffer is cleared even with
// preserveDrawingBuffer.
func (m *gpuMirror) transfer() {
	c := m.c
	c.Present()
	if c.gpu == m && !m.cleared && m.begin() {
		m.clearDefault()
	}
	c.db.clearPending = true
}

// snapshot implements Snapshot in GPU mode.
func (m *gpuMirror) snapshot() *image.RGBA {
	c := m.c
	if !c.db.dirty {
		if c.db.presented == nil || c.db.clearPending {
			return m.clearedImage(nil)
		}
		return c.db.presented
	}
	if !m.begin() {
		return m.clearedImage(nil)
	}
	img, _ := m.readImage(nil, proto.PresentPreserve)
	return img
}

// snapshotStraight implements SnapshotStraight in GPU mode.
func (m *gpuMirror) snapshotStraight() *image.NRGBA {
	c := m.c
	w, h := c.db.w, c.db.h
	dst := image.NewNRGBA(image.Rect(0, 0, w, h))
	if c.db.clearPending || (!c.db.dirty && c.db.presented == nil) || !m.begin() {
		return dst
	}
	if ok, _ := m.readDefault(dst.Pix, dst.Stride, proto.PresentPreserve, false); !ok {
		clear(dst.Pix)
	}
	return dst
}
