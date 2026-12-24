package sir

// Texture is a texture unit as the shader back end sees it: a texture
// object plus the sampler state in effect (sampler object or the texture's
// own parameters). webgl/tex implements it; the pipeline resolves sampler
// slots to Textures once per draw. Implementations must be safe for
// concurrent use by several workers (they only read during a draw) and
// must never read outside their storage: an incomplete texture samples as
// (0, 0, 0, 1), out-of-range texelFetch returns 0.
type Texture interface {
	Sample(q *TexQuery)
}

// TexQuery is a batch of texture lookups for N lanes (structure of arrays;
// every slice has at least N elements). The back end fills the inputs the
// Kind needs; the implementation writes Out (float samplers) or OutI
// (integer samplers, TexSize) for at least the Active lanes.
type TexQuery struct {
	Kind   TexKind
	Type   Type   // sampler type: target, shadow, int/uint/float
	N      int    // lanes, at most 64
	Active uint64 // bit i set: lane i's result is used
	Vertex bool   // vertex stage: implicit LOD is 0, derivatives are absent

	// Coordinates after projection (the back end divides for textureProj).
	// Coord[0..2] = s, t, r (r is the layer for 2D arrays, the third
	// direction component for cube maps).
	Coord  [3][]float32
	ICoord [3][]int32 // TexFetch
	Ref    []float32  // shadow reference (Type is a shadow sampler)
	Lod    []float32  // TexSampleLod: LOD; TexSampleBias: bias
	ILod   []int32    // TexFetch, TexSize
	// Derivatives of Coord: for implicit-LOD fragment sampling the back
	// end computes them across each 2x2 quad (lanes 4k..4k+3 are a quad in
	// the order (x,y), (x+1,y), (x,y+1), (x+1,y+1)); for TexSampleGrad they
	// are the shader's values.
	DPdx, DPdy [3][]float32
	Offset     [3]int32 // constant texel offset (HasOff)
	HasOff     bool

	Out  [4][]float32
	OutI [4][]int32
}
