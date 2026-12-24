package tex

// Limits of this implementation (getParameter values are the webgl
// package's business; these are hard caps for robustness).
const (
	MaxSize      = 4096 // MAX_TEXTURE_SIZE, MAX_CUBE_MAP_TEXTURE_SIZE, MAX_RENDERBUFFER_SIZE
	Max3DSize    = 256  // MAX_3D_TEXTURE_SIZE
	MaxLayers    = 256  // MAX_ARRAY_TEXTURE_LAYERS
	MaxLevels    = 13   // log2(MaxSize) + 1
	maxImageSize = 1 << 31
)

// Image is one mipmap level of one face (2D, cube face, renderbuffer) or
// one level of a 3D/2D-array texture (D slices). Texels are stored row
// after row from the bottom (t = 0, window y = 0) in the format's layout;
// slices follow each other. Data is zero-filled on allocation.
type Image struct {
	Fmt      *Format
	Internal uint32 // internalformat as given by the script (sized, or a WebGL 1 unsized enum)
	W, H, D  int
	Data     []byte
}

// ImageBytes returns the storage size of a w x h x d image of format f,
// or an error (InvalidValue for negative sizes, OutOfMemory beyond 2 GiB).
// Use it to charge budgets before allocating.
func ImageBytes(f *Format, w, h, d int) (int64, error) {
	if f == nil {
		return 0, InvalidEnum
	}
	if w < 0 || h < 0 || d < 0 {
		return 0, InvalidValue
	}
	if w > 1<<16 || h > 1<<16 || d > 1<<16 {
		return 0, OutOfMemory
	}
	n := int64(w) * int64(h) * int64(d) * int64(f.Bytes)
	if n > maxImageSize {
		return 0, OutOfMemory
	}
	return n, nil
}

// NewImage allocates a zeroed image. internal is the internalformat the
// script passed (kept for queries and texSubImage checks); f is the
// storage format (Lookup(EffectiveFormat(internal, type))).
func NewImage(f *Format, internal uint32, w, h, d int) (*Image, error) {
	n, err := ImageBytes(f, w, h, d)
	if err != nil {
		return nil, err
	}
	if internal == 0 {
		internal = f.Internal
	}
	return &Image{Fmt: f, Internal: internal, W: w, H: h, D: d, Data: make([]byte, n)}, nil
}

// Bytes returns the storage size.
func (m *Image) Bytes() int64 {
	if m == nil {
		return 0
	}
	return int64(len(m.Data))
}

// Offset returns the byte offset of texel (x, y, z); the caller keeps the
// coordinates in range.
func (m *Image) Offset(x, y, z int) int { return ((z*m.H+y)*m.W + x) * m.Fmt.Bytes }

// Texel returns the bytes of texel (x, y, z), nil if out of range.
func (m *Image) Texel(x, y, z int) []byte {
	if m == nil || x < 0 || y < 0 || z < 0 || x >= m.W || y >= m.H || z >= m.D {
		return nil
	}
	o := m.Offset(x, y, z)
	return m.Data[o : o+m.Fmt.Bytes : o+m.Fmt.Bytes]
}

// Target is a texture target.
type Target uint8

const (
	Target2D Target = iota
	TargetCube
	Target3D
	Target2DArray
)

// Sampler is sampler state: a sampler object's parameters or the sampling
// parameters of a texture. Values are GL enums; the webgl package validates
// them before storing.
type Sampler struct {
	MinFilter, MagFilter uint32
	WrapS, WrapT, WrapR  uint32
	MinLod, MaxLod       float32
	CompareMode          uint32 // NONE or COMPARE_REF_TO_TEXTURE
	CompareFunc          uint32
	MaxAnisotropy        float32 // accepted, sampling is isotropic
}

// DefaultSampler returns the initial sampler state of GL.
func DefaultSampler() Sampler {
	return Sampler{MinFilter: NEAREST_MIPMAP_LINEAR, MagFilter: LINEAR, WrapS: REPEAT, WrapT: REPEAT, WrapR: REPEAT,
		MinLod: -1000, MaxLod: 1000, CompareMode: NONE, CompareFunc: LEQUAL, MaxAnisotropy: 1}
}

// Texture is a texture object: images per face and level plus its
// parameters. It is not safe for concurrent mutation; during a draw it is
// only read.
type Texture struct {
	Target Target
	// Params are the texture's own sampler parameters (used when no
	// sampler object is bound to the unit).
	Params    Sampler
	BaseLevel int // TEXTURE_BASE_LEVEL
	MaxLevel  int // TEXTURE_MAX_LEVEL

	faces     [6][MaxLevels]*Image
	immutable int // texStorage levels, 0 if mutable
}

// NewTexture returns an empty texture with the default parameters.
func NewTexture(t Target) *Texture {
	return &Texture{Target: t, Params: DefaultSampler(), MaxLevel: 1000}
}

// Faces returns 6 for cube maps, else 1.
func (t *Texture) Faces() int {
	if t.Target == TargetCube {
		return 6
	}
	return 1
}

// Image returns the image of a face (0..5 = +X,-X,+Y,-Y,+Z,-Z; 0 for
// non-cube targets) and level, nil if not defined.
func (t *Texture) Image(face, level int) *Image {
	if t == nil || face < 0 || face >= t.Faces() || level < 0 || level >= MaxLevels {
		return nil
	}
	return t.faces[face][level]
}

// SetImage defines (texImage) the image of a face and level, replacing the
// old one; img may be nil to undefine it. It fails with InvalidOperation
// on immutable textures and InvalidValue for bad face/level.
func (t *Texture) SetImage(face, level int, img *Image) error {
	if t.immutable > 0 {
		return InvalidOperation
	}
	if face < 0 || face >= t.Faces() || level < 0 || level >= MaxLevels {
		return InvalidValue
	}
	t.faces[face][level] = img
	return nil
}

// Allocate is SetImage with a new zeroed image of the given format.
func (t *Texture) Allocate(face, level int, f *Format, internal uint32, w, h, d int) (*Image, error) {
	if t.immutable > 0 {
		return nil, InvalidOperation
	}
	if face < 0 || face >= t.Faces() || level < 0 || level >= MaxLevels {
		return nil, InvalidValue
	}
	img, err := NewImage(f, internal, w, h, d)
	if err != nil {
		return nil, err
	}
	t.faces[face][level] = img
	return img, nil
}

// StorageBytes returns the bytes texStorage would allocate (for budgets).
func StorageBytes(t Target, levels int, f *Format, w, h, d int) (int64, error) {
	if levels < 1 || levels > MaxLevels {
		return 0, InvalidValue
	}
	faces := int64(1)
	if t == TargetCube {
		faces = 6
	}
	var total int64
	for l := 0; l < levels; l++ {
		n, err := ImageBytes(f, w, h, d)
		if err != nil {
			return 0, err
		}
		total += n * faces
		if total > maxImageSize {
			return 0, OutOfMemory
		}
		w, h = max(1, w/2), max(1, h/2)
		if t == Target3D {
			d = max(1, d/2)
		}
	}
	return total, nil
}

// Storage implements texStorage2D/3D: allocates every level (and face) and
// makes the texture immutable. Size limits are the caller's; this checks
// only that the level count fits (InvalidOperation otherwise, as GL) and
// overflow (OutOfMemory).
func (t *Texture) Storage(levels int, f *Format, w, h, d int) error {
	if t.immutable > 0 {
		return InvalidOperation
	}
	if w < 1 || h < 1 || d < 1 || levels < 1 {
		return InvalidValue
	}
	mx := max(w, h)
	if t.Target == Target3D {
		mx = max(mx, d)
	}
	if levels > log2(mx)+1 {
		return InvalidOperation
	}
	if _, err := StorageBytes(t.Target, levels, f, w, h, d); err != nil {
		return err
	}
	var faces [6][MaxLevels]*Image
	for l := 0; l < levels; l++ {
		for fc := 0; fc < t.Faces(); fc++ {
			img, err := NewImage(f, f.Internal, w, h, d)
			if err != nil {
				return err
			}
			faces[fc][l] = img
		}
		w, h = max(1, w/2), max(1, h/2)
		if t.Target == Target3D {
			d = max(1, d/2)
		}
	}
	t.faces = faces
	t.immutable = levels
	return nil
}

// Immutable returns the texStorage level count (TEXTURE_IMMUTABLE_LEVELS),
// 0 for mutable textures.
func (t *Texture) Immutable() int { return t.immutable }

// Bytes returns the storage of all images (for budgets).
func (t *Texture) Bytes() int64 {
	var n int64
	for f := range t.faces {
		for _, img := range t.faces[f] {
			n += img.Bytes()
		}
	}
	return n
}

func log2(v int) int {
	n := 0
	for v > 1 {
		v >>= 1
		n++
	}
	return n
}

// levelRange returns the effective base and max levels (ES 3.0 3.8.10).
func (t *Texture) levelRange() (base, maxl int) {
	base, maxl = t.BaseLevel, t.MaxLevel
	if t.immutable > 0 {
		base = min(max(base, 0), t.immutable-1)
		maxl = min(max(maxl, base), t.immutable-1)
		return
	}
	base = min(max(base, 0), MaxLevels-1)
	maxl = min(max(maxl, 0), MaxLevels-1)
	return
}

// BaseImage returns the image at the effective base level (face 0).
func (t *Texture) BaseImage() *Image {
	b, _ := t.levelRange()
	return t.Image(0, b)
}

func mipmapped(min uint32) bool { return min != NEAREST && min != LINEAR }

// lastLevel returns q, the last level of the mipmap chain (ES 3.0 3.8.10).
func (t *Texture) lastLevel() int {
	base, maxl := t.levelRange()
	img := t.Image(0, base)
	if img == nil {
		return base
	}
	mx := max(img.W, img.H)
	if t.Target == Target3D {
		mx = max(mx, img.D)
	}
	q := min(base+log2(mx), maxl)
	if q >= MaxLevels {
		q = MaxLevels - 1
	}
	return max(q, base)
}

// Complete reports texture completeness for sampling with sampler state s
// (ES 3.0 3.8.13 plus the WebGL 1 NPOT and extension filterability rules).
// An incomplete texture samples as (0, 0, 0, 1).
func (t *Texture) Complete(c Caps, s *Sampler) bool {
	if t == nil {
		return false
	}
	base, maxl := t.levelRange()
	b0 := t.Image(0, base)
	if b0 == nil || b0.W == 0 || b0.H == 0 || b0.D == 0 {
		return false
	}
	f := b0.Fmt
	mip := mipmapped(s.MinFilter)
	if t.Target == TargetCube {
		if b0.W != b0.H {
			return false
		}
		for fc := 1; fc < 6; fc++ {
			im := t.Image(fc, base)
			if im == nil || im.W != b0.W || im.H != b0.H || im.Fmt != f || im.Internal != b0.Internal {
				return false
			}
		}
	}
	if mip {
		if base > maxl {
			return false
		}
		if t.immutable == 0 {
			q := t.lastLevel()
			w, h, d := b0.W, b0.H, b0.D
			for l := base + 1; l <= q; l++ {
				w, h = max(1, w/2), max(1, h/2)
				if t.Target == Target3D {
					d = max(1, d/2)
				}
				for fc := 0; fc < t.Faces(); fc++ {
					im := t.Image(fc, l)
					if im == nil || im.W != w || im.H != h || im.D != d || im.Fmt != f || im.Internal != b0.Internal {
						return false
					}
				}
			}
		}
	}
	linearMag := s.MagFilter != NEAREST
	linearMin := s.MinFilter != NEAREST && s.MinFilter != NEAREST_MIPMAP_NEAREST
	if f.IsInteger() || f.Kind == KindStencil {
		if linearMag || linearMin {
			return false
		}
	} else if f.HasDepth() {
		if c.WebGL2 && s.CompareMode == NONE && (linearMag || linearMin) {
			return false
		}
	} else if !f.Filterable(c) && (linearMag || linearMin) {
		return false
	}
	if !c.WebGL2 {
		npot := b0.W&(b0.W-1) != 0 || b0.H&(b0.H-1) != 0
		if npot && (mip || s.WrapS != CLAMP_TO_EDGE || s.WrapT != CLAMP_TO_EDGE) {
			return false
		}
	}
	return true
}

// Renderbuffer is renderbuffer storage. Multisampled renderbuffers are
// stored single-sample (Samples is reported back only).
type Renderbuffer struct {
	Img     *Image
	Samples int
}

// NewRenderbuffer allocates renderbuffer storage.
func NewRenderbuffer(f *Format, w, h, samples int) (*Renderbuffer, error) {
	img, err := NewImage(f, f.Internal, w, h, 1)
	if err != nil {
		return nil, err
	}
	// WebGL requires new renderbuffers to read as cleared: color and
	// stencil 0 (already zero), depth 1.0.
	if f.HasDepth() && len(img.Data) >= f.Bytes {
		f.StoreDepth(img.Data[:f.Bytes], 1)
		for n := f.Bytes; n < len(img.Data); n *= 2 {
			copy(img.Data[n:], img.Data[:n])
		}
	}
	return &Renderbuffer{Img: img, Samples: samples}, nil
}

// Bytes returns the storage size (charged as if single-sample).
func (r *Renderbuffer) Bytes() int64 {
	if r == nil {
		return 0
	}
	return r.Img.Bytes()
}
