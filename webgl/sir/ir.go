// Package sir is the shader IR of the software WebGL implementation and its
// interpreter.
//
// The IR is the contract between the GLSL front end (webgl/glsl, the
// producer: it lowers a linked, validated program into one Program per
// stage) and the shader back end (this package: optimiser, register
// allocation, interpreter; later possibly a SIMD back end).
//
// # Model
//
// The IR is scalar: every value is one 32-bit scalar held in a virtual
// register. There are two register files, F (float32) and I (32-bit
// integers: int, uint and bool; a bool is 0 or 1). Which file an operand
// lives in is fixed by the opcode (see the operand signature of each Op).
// Virtual registers are unlimited and may be assigned many times (the IR
// is not SSA); the back end allocates physical registers.
//
// The back end executes a Program over a batch of lanes at once
// (structure of arrays): up to 64 vertices, or up to 16 fragment quads of
// 2x2 pixels. Every instruction therefore means "for each active lane". Lane
// counts are a back-end detail: producers never see them.
//
// Vector and matrix operations, swizzles, constructors and function calls
// are expanded by the producer: functions are inlined (GLSL ES forbids
// recursion), so a Program is one straight-line body with structured
// control flow (If/Else/EndIf, Loop/EndLoop with Break/Continue, Discard,
// Ret). There are no jumps.
//
// # Robustness rules (security)
//
// The back end must never read or write outside its storage, whatever the
// program says: dynamic array, uniform and buffer indices are clamped (and
// out-of-range uniform-block reads return 0), integer division by zero has
// a defined result, float-to-int conversion saturates (NaN gives 0), and
// every loop back edge and batch is charged to the draw's budget. The
// producer additionally clamps indices to the declared element range
// (GLSL semantics, like ANGLE's clampIndirectArrayBounds), so the back end
// clamp is only a backstop.
//
// # Determinism
//
// Float results are float32 and must not depend on the host: arithmetic is
// rounded to float32 after every operation (no FMA fusion: write
// float32(float32(a*b)+c) style code), transcendental functions are
// computed in float64 and rounded. readPixels results are then identical
// for every user of a given build and architecture.
package sir

// Stage is the shader stage of a Program.
type Stage uint8

const (
	Vertex Stage = iota
	Fragment
)

// Reg is a virtual register number in the file named by the operand
// position of the instruction.
type Reg uint32

// NoReg marks an unused optional operand.
const NoReg Reg = 0xFFFFFFFF

// File names a register file.
type File uint8

const (
	FileF File = iota // float32
	FileI             // int32 / uint32 / bool (0 or 1)
)

// Op is an IR opcode. The comment of each opcode gives its operand
// signature as "Dst <- A, B, C" with the register file of each operand (F or
// I), or "Imm" for the immediate field.
type Op uint16

const (
	Nop Op = iota

	// Moves and constants.
	FMov   // F <- F
	IMov   // I <- I
	FConst // F <- Imm (float32 bits)
	IConst // I <- Imm (int32/uint32 bits)
	FSel   // F <- I, F, F: A != 0 ? B : C
	ISel   // I <- I, I, I: A != 0 ? B : C

	// Float binary: F <- F, F.
	FAdd
	FSub
	FMul
	FDiv   // IEEE (x/0 = ±Inf, 0/0 = NaN)
	FMin   // GLSL min: B < A ? B : A
	FMax   // GLSL max: A < B ? B : A
	FMod   // GLSL mod: A - B*floor(A/B)
	FPow   // GLSL pow
	FAtan2 // GLSL atan(y=A, x=B)
	FStep  // GLSL step(edge=A, x=B): B < A ? 0 : 1

	// Float unary: F <- F.
	FNeg
	FAbs
	FSign
	FFloor
	FCeil
	FFract
	FTrunc
	FRound     // GLSL round (implementation choice: half away from zero)
	FRoundEven // GLSL roundEven
	FSqrt
	FInvSqrt
	FExp
	FExp2
	FLog
	FLog2
	FSin
	FCos
	FTan
	FAsin
	FAcos
	FAtan
	FSinh
	FCosh
	FTanh
	FAsinh
	FAcosh
	FAtanh

	// Float ternary: F <- F, F, F.
	FMad        // A*B + C, rounded after the multiply (never fused)
	FClamp      // min(max(A, B), C)
	FMix        // A*(1-C) + B*C
	FSmoothstep // GLSL smoothstep(edge0=A, edge1=B, x=C)

	// Derivatives (fragment stage only): F <- F. Computed across the 2x2
	// quad (coarse or fine is a back-end choice). Undefined values inside
	// non-uniform control flow are fine, but never out-of-bounds.
	FDdx
	FDdy
	FFwidth // |ddx| + |ddy|

	// Float comparisons and classification: I <- F, F (or I <- F).
	FEq
	FNe
	FLt
	FLe
	FGt
	FGe
	FIsNan
	FIsInf

	// Integer binary: I <- I, I. Signed unless prefixed U.
	IAdd
	ISub
	IMul
	IDiv // signed; x/0 = 0 for x == 0, else INT_MAX or INT_MIN by sign of x; INT_MIN/-1 = INT_MIN
	UDiv // x/0 = 0xFFFFFFFF
	IMod // signed remainder with GLSL sign rules; x%0 = 0
	UMod // x%0 = 0
	IMin
	IMax
	UMin
	UMax
	IAnd // bitwise; also logical and of bools
	IOr  // bitwise; also logical or of bools
	IXor // bitwise; also logical xor of bools
	IShl // shift counts are masked to 0..31
	IShr // arithmetic
	UShr // logical

	// Integer unary: I <- I.
	INeg
	IAbs
	ISign
	INot // bitwise complement
	BNot // logical not of a bool: A == 0 ? 1 : 0

	// Integer ternary: I <- I, I, I.
	IClamp
	UClamp

	// Integer comparisons: I <- I, I.
	IEq
	INe
	ILt
	ILe
	IGt
	IGe
	ULt
	ULe
	UGt
	UGe

	// Conversions.
	IToF  // F <- I (signed)
	UToF  // F <- I (unsigned)
	FToI  // I <- F, truncating, saturating; NaN -> 0
	FToU  // I <- F, truncating, saturating to [0, 2^32-1]; NaN -> 0
	FBits // I <- F: floatBitsToInt/Uint
	BitsF // F <- I: intBitsToFloat/uintBitsToFloat (NaN payloads preserved)

	// Packing (GLSL ES 3.00).
	PackSnorm2x16   // I <- F, F
	PackUnorm2x16   // I <- F, F
	PackHalf2x16    // I <- F, F
	UnpackSnorm2x16 // F <- I, Imm (component 0 or 1)
	UnpackUnorm2x16 // F <- I, Imm
	UnpackHalf2x16  // F <- I, Imm

	// Dynamically indexed local arrays (statically indexed ones are plain
	// registers). Imm = array id (index into Program.Arrays). The flat
	// scalar index (element*componentsPerElement + component) is clamped
	// by the back end to [0, Arrays[Imm].Len-1].
	FLoadA  // F <- I(index), Imm
	ILoadA  // I <- I(index), Imm
	FStoreA // A(I index), B(F value), Imm: stores in active lanes only
	IStoreA // A(I index), B(I value), Imm

	// Default-block uniforms. Uniform storage is an array of 32-bit words
	// (see Program.UniformWords); float uniforms are float32 bits.
	FLoadU  // F <- Imm (word offset)
	ILoadU  // I <- Imm
	FLoadUX // F <- I(index): word Imm + clamp(A, 0, Imm2-1)
	ILoadUX // I <- I(index)

	// Uniform blocks (UBOs, GLSL ES 3.00). Imm = block index (into
	// Program.Blocks), Imm2 = static byte offset in the block, A = optional
	// dynamic byte offset (I register or NoReg). webgl/glsl always emits
	// 4-byte-aligned std140 offsets; unaligned in-range offsets read four
	// little-endian bytes in the interpreter only (glslgen aligns to 4).
	// Reads outside the bound buffer range return 0.
	FLoadB // F <- [I], Imm, Imm2
	ILoadB // I <- [I], Imm, Imm2

	// Texture operations. Imm = index into Program.TexOps, which holds the
	// operands (coordinate registers, destinations, flags).
	Tex

	// Structured control flow. The producer emits properly nested
	// constructs; targets are resolved by Program.Verify.
	If       // A(I): lanes with A != 0 run the then-part
	Else     //
	EndIf    //
	Loop     // start of a loop body
	EndLoop  // back edge (charged to the budget)
	Break    // leave the innermost loop (active lanes)
	Continue // go to the innermost loop's next iteration (active lanes)
	Discard  // fragment stage: kill the active lanes
	Ret      // end the program for the active lanes (main only)

	NumOps
)

// Inst is one IR instruction. Unused operands are NoReg (registers) or 0.
type Inst struct {
	Op      Op
	Dst     Reg
	A, B, C Reg
	Imm     uint32
	Imm2    uint32
}

// Type is a GLSL type in the program interface (reflection; the IR itself
// is untyped scalar code).
type Type uint8

const (
	TVoid Type = iota
	TFloat
	TVec2
	TVec3
	TVec4
	TInt
	TIVec2
	TIVec3
	TIVec4
	TUint
	TUVec2
	TUVec3
	TUVec4
	TBool
	TBVec2
	TBVec3
	TBVec4
	TMat2
	TMat3
	TMat4
	TMat2x3
	TMat2x4
	TMat3x2
	TMat3x4
	TMat4x2
	TMat4x3
	TSampler2D
	TSampler3D
	TSamplerCube
	TSampler2DShadow
	TSamplerCubeShadow
	TSampler2DArray
	TSampler2DArrayShadow
	TISampler2D
	TISampler3D
	TISamplerCube
	TISampler2DArray
	TUSampler2D
	TUSampler3D
	TUSamplerCube
	TUSampler2DArray
)

// Builtin identifies a built-in variable of the interface.
type Builtin uint8

const (
	NotBuiltin  Builtin = iota
	Position            // gl_Position (vertex out, 4 F)
	PointSize           // gl_PointSize (vertex out, 1 F)
	VertexID            // gl_VertexID (vertex in, 1 I)
	InstanceID          // gl_InstanceID (vertex in, 1 I)
	FragCoord           // gl_FragCoord (fragment in, 4 F)
	FrontFacing         // gl_FrontFacing (fragment in, 1 I)
	PointCoord          // gl_PointCoord (fragment in, 2 F)
	FragColor           // gl_FragColor (fragment out, 4 F); broadcast to all draw buffers unless gl_FragData is used
	FragData            // gl_FragData[Location] (fragment out, 4 F)
	FragDepth           // gl_FragDepth / gl_FragDepthEXT (fragment out, 1 F)
)

// Interp is the interpolation qualifier of a varying.
type Interp uint8

const (
	Smooth Interp = iota
	Flat
	Centroid // treated like Smooth without MSAA
)

// Var is one interface variable: a vertex attribute or a varying/output.
// Regs lists one register per scalar component in GLSL order (array
// elements, then matrix columns, then components), in File.
type Var struct {
	Name     string
	Type     Type
	Array    int // element count; 0 for non-arrays
	Location int // attribute/output location, varying slot; -1 if unassigned
	Builtin  Builtin
	Interp   Interp
	File     File
	Regs     []Reg
}

// Uniform is one default-block uniform as reflected by the linker. Arrays
// and struct members are flattened by the producer into one Uniform per
// basic-typed leaf (named as GL reports them, e.g. "lights[0].color", with
// arrays of basic types kept as one entry with Array > 0).
type Uniform struct {
	Name   string
	Type   Type
	Array  int // element count; 0 for non-arrays
	Offset int // first word in uniform storage
	Stride int // words per array element
}

// Sampler is one sampler slot. Sampler uniforms are also Uniforms (holding
// the texture unit number in their word); every array element has its own
// slot.
type Sampler struct {
	Name string
	Type Type
	Word int // uniform storage word holding the texture unit
}

// Array is a dynamically indexed local array (per-lane storage).
type Array struct {
	File File
	Len  int // scalars
}

// Block is a uniform block (GLSL ES 3.00 std140 or shared layout; both
// are laid out as std140). At draw time the pipeline supplies the bytes of
// the buffer range bound for each block index of the linked program (the
// block binding is program state, not part of the IR).
type Block struct {
	Name string
	Size int // bytes (std140 data size)
}

// TexKind is the operation of a Tex instruction.
type TexKind uint8

const (
	TexSample     TexKind = iota // texture/texture2D/textureCube/texture3D/texture2DArray (implicit LOD; LOD 0 in the vertex stage)
	TexSampleBias                // with bias (fragment stage)
	TexSampleLod                 // textureLod / texture2DLod
	TexSampleGrad                // textureGrad
	TexFetch                     // texelFetch (integer coordinates, explicit LOD)
	TexSize                      // textureSize (LOD in Lod; I results)
)

// TexOp holds the operands of one Tex instruction.
type TexOp struct {
	Kind    TexKind
	Sampler int  // slot in Program.Samplers (first slot when SampIdx is used)
	SampIdx Reg  // optional dynamic slot index (I), clamped to [0, SampCount-1]
	SampCnt int  //
	Proj    bool // textureProj: divide coordinates by the last one
	Offset  [3]int8
	HasOff  bool
	// Coordinate registers: F for sampling, I for TexFetch. Count by
	// target: 2D 2, 3D/cube/2D array 3; shadow targets add the reference
	// (Ref); Proj adds the divisor as the last coordinate.
	Coord []Reg
	Ref   Reg // shadow comparison reference (F) or NoReg
	Lod   Reg // F lod/bias; I lod for TexFetch/TexSize; NoReg if none
	DPdx  []Reg
	DPdy  []Reg
	// Dst: four registers (r, g, b, a) in FileF for float samplers, FileI
	// for integer samplers and TexSize; unused components may be NoReg.
	Dst  [4]Reg
	DstF File
}

// Program is the IR of one shader stage of a linked program.
type Program struct {
	Stage   Stage
	Version int // 100 or 300 (GLSL ES)
	Code    []Inst
	NumF    int // virtual F registers used (all Reg values < NumF)
	NumI    int // virtual I registers used

	Inputs  []Var // vertex: attributes and VertexID/InstanceID; fragment: varyings and FragCoord/FrontFacing/PointCoord
	Outputs []Var // vertex: varyings, Position, PointSize; fragment: outputs, FragColor/FragData, FragDepth

	// Uniform storage belongs to the linked program and is shared by both
	// stages: the linker assigns offsets once, and both Programs carry the
	// same Uniforms list and UniformWords.
	Uniforms     []Uniform
	UniformWords int
	Samplers     []Sampler
	Blocks       []Block
	Arrays       []Array
	TexOps       []TexOp

	UsesDiscard     bool
	UsesDerivatives bool
	WritesFragDepth bool
}
