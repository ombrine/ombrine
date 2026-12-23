// Package mc implements the AV1 inter prediction sample processes of the
// AV1 specification section 7.11.3 that do not depend on decoder state:
// block inter prediction with sub-pixel and scaled interpolation
// (7.11.3.4), block warp (7.11.3.5) with shear setup (7.11.3.6) and local
// warp estimation (7.11.3.8), the OBMC blend (7.11.3.10), wedge masks
// (7.11.3.11), difference weight masks (7.11.3.12), inter-intra masks
// (7.11.3.13), mask blending (7.11.3.14) and the final rounding/averaging
// of 7.11.3.1 (plain, compound average, distance weighted). The core
// (package av1) keeps the driver: motion vector scaling (7.11.3.3),
// choosing filters, rounding variables and distance weights (7.11.3.15).
//
// Bit-exact with the spec (checked against a literal transcription of the
// pseudo-code, ref_test.go) and with dav1d's C code (golden_test.go). No
// allocation per call (masks are built once, lazily, under sync.Once).
// Invalid arguments or addressing outside the slices return without
// writing; nothing panics. Reference samples are expected to be below
// 1 << 12 (any bit depth AV1 allows); larger values give unspecified (but
// safe) output.
//
// Owned by the AV1 inter-prediction (MC) agent; written against by the
// AV1 core agent.
package mc

// Plane is a reference plane. Sample (x, y) is Pix[y*Stride+x]. Fetches
// clamp coordinates to [0, LastX] x [0, LastY] exactly as the spec's
// Clip3(0, lastX, ...) does (implementations copy a clamped patch when a
// block reaches outside, and read in place otherwise). LastX and LastY must
// be below 1 << 20 and the plane must fit in Pix, or nothing is predicted.
type Plane struct {
	Pix          []uint16
	Stride       int
	LastX, LastY int
	// BitDepth is an optional hint: 8 promises that every sample is below
	// 256, which enables faster kernels in BlockInter (BlockInterPixels
	// infers it from bd = 8). 0 (or any other value) means unknown. A
	// broken promise gives wrong predictions, never a panic.
	BitDepth int
}

// Interpolation filter types (spec interp_filter values).
const (
	EightTap       = 0
	EightTapSmooth = 1
	EightTapSharp  = 2
	Bilinear       = 3
)

// BlockInter is the block inter prediction process (7.11.3.4): it writes
// the w x h array pred (dst[r*dstStride+c]) at the intermediate precision
// (after InterRound0 horizontally and InterRound1 vertically) for the
// position (x, y) in 1/1024-sample units (SCALE_SUBPEL_BITS) of plane
// `ref`, stepping xStep/yStep (1024 = unscaled) per output sample. filterH
// is interpFilter[1] (horizontal), filterV is interpFilter[0] (vertical);
// the 4-tap variants are selected for w <= 4 / h <= 4 as the spec does.
// w, h <= 128; 1 <= xStep, yStep <= 2048 (what conformant streams yield);
// 0 <= round0 <= 14, 0 <= round1 <= 20. Positions may lie anywhere (far
// outside the plane every fetch clamps to an edge sample).
func BlockInter(dst []int32, dstStride int, ref *Plane, x, y, xStep, yStep, w, h, filterH, filterV, round0, round1 int) {
	blockInter(dst, dstStride, ref, x, y, xStep, yStep, w, h, filterH, filterV, round0, round1)
}

// BlockInterPixels is BlockInter followed by the non-compound rounding of
// 7.11.3.1 (Round2(pred, postRound), clipped to [0, (1<<bd)-1]) written to
// pixels: the fast path for single-reference blocks without masks.
func BlockInterPixels(dst []uint16, dstStride int, ref *Plane, x, y, xStep, yStep, w, h, filterH, filterV, round0, round1, postRound, bd int) {
	blockInterPixels(dst, dstStride, ref, x, y, xStep, yStep, w, h, filterH, filterV, round0, round1, postRound, bd)
}

// SetupShear is 7.11.3.6: it returns alpha, beta, gamma, delta for warp
// params and whether they are valid (warpValid).
func SetupShear(params *[6]int) (alpha, beta, gamma, delta int, valid bool) {
	return setupShear(params)
}

// BlockWarp is the block warp process (7.11.3.5) for one 8x8 output block
// whose top-left sample in plane coordinates is (x, y) (x = plane x of the
// block + j8*8, ...); subX/subY are the plane's subsampling. It writes
// 8x8 entries of dst at intermediate precision (round0/round1 as for
// BlockInter). params are the (global or local) warp parameters; the
// caller has checked SetupShear validity (BlockWarp runs SetupShear itself
// and writes nothing for invalid parameters). bd is unused (kept for the
// original signature). The spec writes only the part of the 8x8 block
// inside the w x h prediction; warped blocks are at least 8x8 and multiples
// of 8, so the whole block is always wanted.
func BlockWarp(dst []int32, dstStride int, ref *Plane, params *[6]int, x, y, subX, subY, round0, round1, bd int) {
	blockWarp(dst, dstStride, ref, params, x, y, subX, subY, round0, round1)
}

// BlockWarpPixels is BlockWarp followed by the non-compound rounding of
// 7.11.3.1 (Clip1(Round2(pred, postRound))), written to pixels: the fast
// path for single-reference warped blocks. (Added; not in the original
// stub.)
func BlockWarpPixels(dst []uint16, dstStride int, ref *Plane, params *[6]int, x, y, subX, subY, round0, round1, postRound, bd int) {
	blockWarpPixels(dst, dstStride, ref, params, x, y, subX, subY, round0, round1, postRound, bd)
}

// WarpEstimation is 7.11.3.8: from the numSamples = len(cand) candidate
// pairs CandList[i] = {srcY, srcX, dstY, dstX} (in 1/8 units, as built by
// the core's find_warp_samples, 7.10.4), the block size in luma samples
// (bw, bh), the block position MiRow/MiCol and its motion vector mv
// ({row, col}), it returns LocalWarpParams and LocalValid as the spec
// defines them.
//
// valid is LocalValid as 7.11.3.8 sets it (det != 0); step 3 of 7.11.3.1
// (SetupShear on the result) is the caller's. Candidates must number at
// most LEAST_SQUARES_SAMPLES_MAX and lie within 2^14 (1/8 units) of the
// block centre, as find_warp_samples guarantees; otherwise valid is false.
func WarpEstimation(cand [][4]int, bw, bh, miRow, miCol int, mv [2]int) (params [6]int, valid bool) {
	return warpEstimation(cand, bw, bh, miRow, miCol, mv)
}

// ObmcMask returns the spec's Obmc_Mask_<n> for n in {1, 2, 4, 8, 16, 32}
// (n = 1 yields {64}); nil otherwise.
func ObmcMask(n int) []uint8 { return obmcMask(n) }

// OverlapBlend is the blend of 7.11.3.10: dst = Round2(m*dst + (64-m)*obmc,
// 6) over w x h, where m = ObmcMask(h)[row] when above (prediction from
// the above neighbour) and ObmcMask(w)[col] otherwise (left neighbour).
func OverlapBlend(dst []uint16, dstStride int, obmc []uint16, obmcStride, w, h int, above bool) {
	overlapBlend(dst, dstStride, obmc, obmcStride, w, h, above)
}

// WedgeMask returns WedgeMasks[bsize][flipSign][wedgeIndex] (7.11.3.11) as
// a row-major block of the block's luma width x height (stride = width),
// or nil when the block size has no wedges. The middle index is the one the
// spec's wedge mask process uses, i.e. pass wedge_sign (0 for wedge
// inter-intra): the table built by initialise_wedge_mask_table already
// accounts for each wedge's sign flip. The returned slice is shared: do not
// modify it.
func WedgeMask(bsize, flipSign, wedgeIndex int) []uint8 {
	return wedgeMask(bsize, flipSign, wedgeIndex)
}

// WedgeSign returns the flipSign that initialise_wedge_mask_table derives
// for (bsize, wedgeIndex) (avg < 32; libaom's wedge "signflip"): the index
// under which WedgeMask stores the unflipped master mask. Decoding does not
// need it (WedgeMask(bsize, wedge_sign, wedgeIndex) is the spec's mask); it
// returns 0 for block sizes without wedges.
func WedgeSign(bsize, wedgeIndex int) int { return wedgeSign(bsize, wedgeIndex) }

// DifferenceWeightMask is 7.11.3.12: it fills the w x h mask from the two
// intermediate predictions p0/p1 (stride pStride); maskType is
// mask_type (1 inverts).
func DifferenceWeightMask(mask []uint8, maskStride int, p0, p1 []int32, pStride, w, h, maskType, bd, postRound int) {
	differenceWeightMask(mask, maskStride, p0, p1, pStride, w, h, maskType, bd, postRound)
}

// IntraModeVariantMask is 7.11.3.13: it fills the w x h inter-intra
// smooth mask for interintra_mode (II_DC_PRED .. II_SMOOTH_PRED).
func IntraModeVariantMask(mask []uint8, maskStride, w, h, interIntraMode int) {
	intraModeVariantMask(mask, maskStride, w, h, interIntraMode)
}

// MaskBlendCompound is 7.11.3.14 for compound predictions: dst =
// Clip(Round2(m*p0 + (64-m)*p1, 6+postRound)), with m read from the
// luma-resolution mask and subsampled (averaged) for chroma per subX/subY
// as the spec does.
func MaskBlendCompound(dst []uint16, dstStride int, p0, p1 []int32, pStride int, mask []uint8, maskStride, w, h, subX, subY, postRound, bd int) {
	maskBlendCompound(dst, dstStride, p0, p1, pStride, mask, maskStride, w, h, subX, subY, postRound, bd)
}

// MaskBlendInterIntra is 7.11.3.14 for inter-intra: dst holds the intra
// prediction on entry; inter is the inter prediction at intermediate
// precision (rounded with postRound by this function); mask is at the
// block's own (plane) resolution for inter-intra (no subsampling), as the
// spec's interintra branch uses for the smooth masks (wedge_interintra =
// 0). For wedge inter-intra the spec subsamples the luma wedge mask for
// chroma: use MaskBlendInterIntraSub.
func MaskBlendInterIntra(dst []uint16, dstStride int, inter []int32, interStride int, mask []uint8, maskStride, w, h, postRound, bd int) {
	maskBlendInterIntra(dst, dstStride, inter, interStride, mask, maskStride, w, h, 0, 0, postRound, bd)
}

// MaskBlendInterIntraSub is MaskBlendInterIntra for wedge inter-intra
// (wedge_interintra = 1): the spec then reads the luma-resolution wedge
// mask and subsamples it for chroma like MaskBlendCompound (the
// "interintra && !wedge_interintra" condition of 7.11.3.14 selects the
// unsubsampled read only for the smooth inter-intra masks). With subX =
// subY = 0 it equals MaskBlendInterIntra. (Added; the original stub had no
// subsampling parameters.)
func MaskBlendInterIntraSub(dst []uint16, dstStride int, inter []int32, interStride int, mask []uint8, maskStride, w, h, subX, subY, postRound, bd int) {
	maskBlendInterIntra(dst, dstStride, inter, interStride, mask, maskStride, w, h, subX, subY, postRound, bd)
}

// Round writes Clip(Round2(p, postRound)) (single prediction, 7.11.3.1).
func Round(dst []uint16, dstStride int, p []int32, pStride, w, h, postRound, bd int) {
	round(dst, dstStride, p, pStride, w, h, postRound, bd)
}

// Average writes Clip(Round2(p0 + p1, 1+postRound)) (compound average).
func Average(dst []uint16, dstStride int, p0, p1 []int32, pStride, w, h, postRound, bd int) {
	average(dst, dstStride, p0, p1, pStride, w, h, postRound, bd)
}

// DistWeighted writes Clip(Round2(p0*fwd + p1*bck, 4+postRound))
// (7.11.3.1 with use_dist_wtd_comp; weights from 7.11.3.15).
func DistWeighted(dst []uint16, dstStride int, p0, p1 []int32, pStride, w, h, fwd, bck, postRound, bd int) {
	distWeighted(dst, dstStride, p0, p1, pStride, w, h, fwd, bck, postRound, bd)
}
