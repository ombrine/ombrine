package av1

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// cdfContext holds the adaptive CDF arrays of the spec: the per-tile
// Tile*Cdf arrays, and (as separate values) the frame CDFs, the Saved*Cdf
// arrays of the exit process and the per-reference-slot saved contexts.
// IntraFrameYMode is never saved or loaded: every tile starts from
// Default_Intra_Frame_Y_Mode_Cdf (init_symbol).
type cdfContext struct {
	IntraFrameYMode     [INTRA_MODE_CONTEXTS][INTRA_MODE_CONTEXTS][INTRA_MODES + 1]uint16
	UVModeCflNotAllowed [INTRA_MODES][UV_INTRA_MODES_CFL_NOT_ALLOWED + 1]uint16
	UVModeCflAllowed    [INTRA_MODES][UV_INTRA_MODES_CFL_ALLOWED + 1]uint16
	AngleDelta          [DIRECTIONAL_MODES][(2*MAX_ANGLE_DELTA + 1) + 1]uint16
	Intrabc             [3]uint16
	PartitionW8         [PARTITION_CONTEXTS][5]uint16
	PartitionW16        [PARTITION_CONTEXTS][11]uint16
	PartitionW32        [PARTITION_CONTEXTS][11]uint16
	PartitionW64        [PARTITION_CONTEXTS][11]uint16
	PartitionW128       [PARTITION_CONTEXTS][9]uint16
	SegmentId           [SEGMENT_ID_CONTEXTS][MAX_SEGMENTS + 1]uint16
	Tx8x8               [TX_SIZE_CONTEXTS][MAX_TX_DEPTH + 1]uint16
	Tx16x16             [TX_SIZE_CONTEXTS][MAX_TX_DEPTH + 2]uint16
	Tx32x32             [TX_SIZE_CONTEXTS][MAX_TX_DEPTH + 2]uint16
	Tx64x64             [TX_SIZE_CONTEXTS][MAX_TX_DEPTH + 2]uint16
	TxfmSplit           [TXFM_PARTITION_CONTEXTS][3]uint16
	FilterIntraMode     [6]uint16
	FilterIntra         [BLOCK_SIZES][3]uint16
	Skip                [SKIP_CONTEXTS][3]uint16
	PaletteYMode        [PALETTE_BLOCK_SIZE_CONTEXTS][PALETTE_Y_MODE_CONTEXTS][3]uint16
	PaletteUVMode       [PALETTE_UV_MODE_CONTEXTS][3]uint16
	PaletteYSize        [PALETTE_BLOCK_SIZE_CONTEXTS][PALETTE_SIZES + 1]uint16
	PaletteUVSize       [PALETTE_BLOCK_SIZE_CONTEXTS][PALETTE_SIZES + 1]uint16
	PaletteSize2YColor  [PALETTE_COLOR_CONTEXTS][3]uint16
	PaletteSize3YColor  [PALETTE_COLOR_CONTEXTS][4]uint16
	PaletteSize4YColor  [PALETTE_COLOR_CONTEXTS][5]uint16
	PaletteSize5YColor  [PALETTE_COLOR_CONTEXTS][6]uint16
	PaletteSize6YColor  [PALETTE_COLOR_CONTEXTS][7]uint16
	PaletteSize7YColor  [PALETTE_COLOR_CONTEXTS][8]uint16
	PaletteSize8YColor  [PALETTE_COLOR_CONTEXTS][9]uint16
	PaletteSize2UVColor [PALETTE_COLOR_CONTEXTS][3]uint16
	PaletteSize3UVColor [PALETTE_COLOR_CONTEXTS][4]uint16
	PaletteSize4UVColor [PALETTE_COLOR_CONTEXTS][5]uint16
	PaletteSize5UVColor [PALETTE_COLOR_CONTEXTS][6]uint16
	PaletteSize6UVColor [PALETTE_COLOR_CONTEXTS][7]uint16
	PaletteSize7UVColor [PALETTE_COLOR_CONTEXTS][8]uint16
	PaletteSize8UVColor [PALETTE_COLOR_CONTEXTS][9]uint16
	DeltaQ              [DELTA_Q_SMALL + 2]uint16
	DeltaLF             [DELTA_LF_SMALL + 2]uint16
	DeltaLFMulti        [FRAME_LF_COUNT][DELTA_LF_SMALL + 2]uint16
	IntraTxTypeSet1     [2][INTRA_MODES][8]uint16
	IntraTxTypeSet2     [3][INTRA_MODES][6]uint16
	InterTxTypeSet1     [2][17]uint16
	InterTxTypeSet2     [13]uint16
	InterTxTypeSet3     [4][3]uint16
	CflSign             [CFL_JOINT_SIGNS + 1]uint16
	CflAlpha            [CFL_ALPHA_CONTEXTS][CFL_ALPHABET_SIZE + 1]uint16
	UseWiener           [3]uint16
	UseSgrproj          [3]uint16
	RestorationType     [RESTORE_SWITCHABLE + 1]uint16
	// Motion vector CDFs, [MvCtx]: 0 for inter blocks, MV_INTRABC_CONTEXT
	// for intra block copy.
	MvJoint     [MV_CONTEXTS][MV_JOINTS + 1]uint16
	MvClass     [MV_CONTEXTS][2][MV_CLASSES + 1]uint16
	MvClass0Bit [MV_CONTEXTS][2][3]uint16
	MvSign      [MV_CONTEXTS][2][3]uint16
	MvBit       [MV_CONTEXTS][2][MV_OFFSET_BITS][3]uint16
	MvClass0Fr  [MV_CONTEXTS][2][CLASS0_SIZE][MV_JOINTS + 1]uint16
	MvFr        [MV_CONTEXTS][2][MV_JOINTS + 1]uint16
	MvClass0Hp  [MV_CONTEXTS][2][3]uint16
	MvHp        [MV_CONTEXTS][2][3]uint16

	// Inter frame CDFs (init_non_coeff_cdfs).
	YMode              [BLOCK_SIZE_GROUPS][INTRA_MODES + 1]uint16
	SegmentIdPredicted [SEGMENT_ID_PREDICTED_CONTEXTS][3]uint16
	InterpFilter       [INTERP_FILTER_CONTEXTS][INTERP_FILTERS + 1]uint16
	MotionMode         [BLOCK_SIZES][MOTION_MODES + 1]uint16
	NewMv              [NEW_MV_CONTEXTS][3]uint16
	ZeroMv             [ZERO_MV_CONTEXTS][3]uint16
	RefMv              [REF_MV_CONTEXTS][3]uint16
	CompoundMode       [COMPOUND_MODE_CONTEXTS][COMPOUND_MODES + 1]uint16
	DrlMode            [DRL_MODE_CONTEXTS][3]uint16
	IsInter            [IS_INTER_CONTEXTS][3]uint16
	CompMode           [COMP_INTER_CONTEXTS][3]uint16
	SkipMode           [SKIP_MODE_CONTEXTS][3]uint16
	CompRef            [REF_CONTEXTS][FWD_REFS - 1][3]uint16
	CompBwdRef         [REF_CONTEXTS][BWD_REFS - 1][3]uint16
	SingleRef          [REF_CONTEXTS][SINGLE_REFS - 1][3]uint16
	UseObmc            [BLOCK_SIZES][3]uint16
	InterIntra         [BLOCK_SIZE_GROUPS - 1][3]uint16
	CompRefType        [COMP_REF_TYPE_CONTEXTS][3]uint16
	UniCompRef         [REF_CONTEXTS][UNIDIR_COMP_REFS - 1][3]uint16
	WedgeInterIntra    [BLOCK_SIZES][3]uint16
	CompGroupIdx       [COMP_GROUP_IDX_CONTEXTS][3]uint16
	CompoundIdx        [COMPOUND_IDX_CONTEXTS][3]uint16
	CompoundType       [BLOCK_SIZES][COMPOUND_TYPES + 1]uint16
	InterIntraMode     [BLOCK_SIZE_GROUPS - 1][INTERINTRA_MODES + 1]uint16
	WedgeIndex         [BLOCK_SIZES][16 + 1]uint16

	// Coefficient CDFs (init_coeff_cdfs, indexed by the base_q_idx class).
	TxbSkip      [TX_SIZES][TXB_SKIP_CONTEXTS][3]uint16
	EobPt16      [PLANE_TYPES][2][6]uint16
	EobPt32      [PLANE_TYPES][2][7]uint16
	EobPt64      [PLANE_TYPES][2][8]uint16
	EobPt128     [PLANE_TYPES][2][9]uint16
	EobPt256     [PLANE_TYPES][2][10]uint16
	EobPt512     [PLANE_TYPES][11]uint16
	EobPt1024    [PLANE_TYPES][12]uint16
	EobExtra     [TX_SIZES][PLANE_TYPES][EOB_COEF_CONTEXTS][3]uint16
	DcSign       [PLANE_TYPES][DC_SIGN_CONTEXTS][3]uint16
	CoeffBaseEob [TX_SIZES][PLANE_TYPES][SIG_COEF_CONTEXTS_EOB][4]uint16
	CoeffBase    [TX_SIZES][PLANE_TYPES][SIG_COEF_CONTEXTS][5]uint16
	CoeffBr      [TX_SIZES][PLANE_TYPES][LEVEL_CONTEXTS][BR_CDF_SIZE + 1]uint16
}

// defaultCDFs[idx] is the initial context for coefficient class idx; built
// once, then copied per tile.
var defaultCDFs [COEFF_CDF_Q_CTXS]*cdfContext

func init() {
	for idx := range defaultCDFs {
		c := &cdfContext{}
		c.IntraFrameYMode = Default_Intra_Frame_Y_Mode_Cdf
		c.UVModeCflNotAllowed = Default_Uv_Mode_Cfl_Not_Allowed_Cdf
		c.UVModeCflAllowed = Default_Uv_Mode_Cfl_Allowed_Cdf
		c.AngleDelta = Default_Angle_Delta_Cdf
		c.Intrabc = Default_Intrabc_Cdf
		c.PartitionW8 = Default_Partition_W8_Cdf
		c.PartitionW16 = Default_Partition_W16_Cdf
		c.PartitionW32 = Default_Partition_W32_Cdf
		c.PartitionW64 = Default_Partition_W64_Cdf
		c.PartitionW128 = Default_Partition_W128_Cdf
		c.SegmentId = Default_Segment_Id_Cdf
		c.Tx8x8 = Default_Tx_8x8_Cdf
		c.Tx16x16 = Default_Tx_16x16_Cdf
		c.Tx32x32 = Default_Tx_32x32_Cdf
		c.Tx64x64 = Default_Tx_64x64_Cdf
		c.TxfmSplit = Default_Txfm_Split_Cdf
		c.FilterIntraMode = Default_Filter_Intra_Mode_Cdf
		c.FilterIntra = Default_Filter_Intra_Cdf
		c.Skip = Default_Skip_Cdf
		c.PaletteYMode = Default_Palette_Y_Mode_Cdf
		c.PaletteUVMode = Default_Palette_Uv_Mode_Cdf
		c.PaletteYSize = Default_Palette_Y_Size_Cdf
		c.PaletteUVSize = Default_Palette_Uv_Size_Cdf
		c.PaletteSize2YColor = Default_Palette_Size_2_Y_Color_Cdf
		c.PaletteSize3YColor = Default_Palette_Size_3_Y_Color_Cdf
		c.PaletteSize4YColor = Default_Palette_Size_4_Y_Color_Cdf
		c.PaletteSize5YColor = Default_Palette_Size_5_Y_Color_Cdf
		c.PaletteSize6YColor = Default_Palette_Size_6_Y_Color_Cdf
		c.PaletteSize7YColor = Default_Palette_Size_7_Y_Color_Cdf
		c.PaletteSize8YColor = Default_Palette_Size_8_Y_Color_Cdf
		c.PaletteSize2UVColor = Default_Palette_Size_2_Uv_Color_Cdf
		c.PaletteSize3UVColor = Default_Palette_Size_3_Uv_Color_Cdf
		c.PaletteSize4UVColor = Default_Palette_Size_4_Uv_Color_Cdf
		c.PaletteSize5UVColor = Default_Palette_Size_5_Uv_Color_Cdf
		c.PaletteSize6UVColor = Default_Palette_Size_6_Uv_Color_Cdf
		c.PaletteSize7UVColor = Default_Palette_Size_7_Uv_Color_Cdf
		c.PaletteSize8UVColor = Default_Palette_Size_8_Uv_Color_Cdf
		c.DeltaQ = Default_Delta_Q_Cdf
		c.DeltaLF = Default_Delta_Lf_Cdf
		for i := range c.DeltaLFMulti {
			c.DeltaLFMulti[i] = Default_Delta_Lf_Cdf
		}
		c.IntraTxTypeSet1 = Default_Intra_Tx_Type_Set1_Cdf
		c.IntraTxTypeSet2 = Default_Intra_Tx_Type_Set2_Cdf
		c.InterTxTypeSet1 = Default_Inter_Tx_Type_Set1_Cdf
		c.InterTxTypeSet2 = Default_Inter_Tx_Type_Set2_Cdf
		c.InterTxTypeSet3 = Default_Inter_Tx_Type_Set3_Cdf
		c.CflSign = Default_Cfl_Sign_Cdf
		c.CflAlpha = Default_Cfl_Alpha_Cdf
		c.UseWiener = Default_Use_Wiener_Cdf
		c.UseSgrproj = Default_Use_Sgrproj_Cdf
		c.RestorationType = Default_Restoration_Type_Cdf
		for ctx := 0; ctx < MV_CONTEXTS; ctx++ {
			c.MvJoint[ctx] = Default_Mv_Joint_Cdf
			c.MvClass[ctx] = Default_Mv_Class_Cdf
			c.MvClass0Fr[ctx] = Default_Mv_Class0_Fr_Cdf
			c.MvFr[ctx] = Default_Mv_Fr_Cdf
			for comp := 0; comp < 2; comp++ {
				c.MvClass0Bit[ctx][comp] = Default_Mv_Class0_Bit_Cdf
				c.MvSign[ctx][comp] = Default_Mv_Sign_Cdf
				c.MvBit[ctx][comp] = Default_Mv_Bit_Cdf
				c.MvClass0Hp[ctx][comp] = Default_Mv_Class0_Hp_Cdf
				c.MvHp[ctx][comp] = Default_Mv_Hp_Cdf
			}
		}
		c.YMode = Default_Y_Mode_Cdf
		c.SegmentIdPredicted = Default_Segment_Id_Predicted_Cdf
		c.InterpFilter = Default_Interp_Filter_Cdf
		c.MotionMode = Default_Motion_Mode_Cdf
		c.NewMv = Default_New_Mv_Cdf
		c.ZeroMv = Default_Zero_Mv_Cdf
		c.RefMv = Default_Ref_Mv_Cdf
		c.CompoundMode = Default_Compound_Mode_Cdf
		c.DrlMode = Default_Drl_Mode_Cdf
		c.IsInter = Default_Is_Inter_Cdf
		c.CompMode = Default_Comp_Mode_Cdf
		c.SkipMode = Default_Skip_Mode_Cdf
		c.CompRef = Default_Comp_Ref_Cdf
		c.CompBwdRef = Default_Comp_Bwd_Ref_Cdf
		c.SingleRef = Default_Single_Ref_Cdf
		c.UseObmc = Default_Use_Obmc_Cdf
		c.InterIntra = Default_Inter_Intra_Cdf
		c.CompRefType = Default_Comp_Ref_Type_Cdf
		c.UniCompRef = Default_Uni_Comp_Ref_Cdf
		c.WedgeInterIntra = Default_Wedge_Inter_Intra_Cdf
		c.CompGroupIdx = Default_Comp_Group_Idx_Cdf
		c.CompoundIdx = Default_Compound_Idx_Cdf
		c.CompoundType = Default_Compound_Type_Cdf
		c.InterIntraMode = Default_Inter_Intra_Mode_Cdf
		c.WedgeIndex = Default_Wedge_Index_Cdf

		c.TxbSkip = Default_Txb_Skip_Cdf[idx]
		c.EobPt16 = Default_Eob_Pt_16_Cdf[idx]
		c.EobPt32 = Default_Eob_Pt_32_Cdf[idx]
		c.EobPt64 = Default_Eob_Pt_64_Cdf[idx]
		c.EobPt128 = Default_Eob_Pt_128_Cdf[idx]
		c.EobPt256 = Default_Eob_Pt_256_Cdf[idx]
		c.EobPt512 = Default_Eob_Pt_512_Cdf[idx]
		c.EobPt1024 = Default_Eob_Pt_1024_Cdf[idx]
		c.EobExtra = Default_Eob_Extra_Cdf[idx]
		c.DcSign = Default_Dc_Sign_Cdf[idx]
		c.CoeffBaseEob = Default_Coeff_Base_Eob_Cdf[idx]
		c.CoeffBase = Default_Coeff_Base_Cdf[idx]
		c.CoeffBr = Default_Coeff_Br_Cdf[idx]
		defaultCDFs[idx] = c
	}
}

// coeffCdfIdx returns the init_coeff_cdfs class for base_q_idx.
func coeffCdfIdx(baseQIdx int) int {
	switch {
	case baseQIdx <= 20:
		return 0
	case baseQIdx <= 60:
		return 1
	case baseQIdx <= 120:
		return 2
	}
	return 3
}

// clearCounts sets the symbol counter (last entry) of every CDF array to 0,
// as load_cdfs requires (7.20).
func (c *cdfContext) clearCounts() {
	for i := range c.IntraFrameYMode {
		for j := range c.IntraFrameYMode[i] {
			c.IntraFrameYMode[i][j][len(c.IntraFrameYMode[i][j])-1] = 0
		}
	}
	for i := range c.UVModeCflNotAllowed {
		c.UVModeCflNotAllowed[i][len(c.UVModeCflNotAllowed[i])-1] = 0
	}
	for i := range c.UVModeCflAllowed {
		c.UVModeCflAllowed[i][len(c.UVModeCflAllowed[i])-1] = 0
	}
	for i := range c.AngleDelta {
		c.AngleDelta[i][len(c.AngleDelta[i])-1] = 0
	}
	c.Intrabc[len(c.Intrabc)-1] = 0
	for i := range c.PartitionW8 {
		c.PartitionW8[i][len(c.PartitionW8[i])-1] = 0
	}
	for i := range c.PartitionW16 {
		c.PartitionW16[i][len(c.PartitionW16[i])-1] = 0
	}
	for i := range c.PartitionW32 {
		c.PartitionW32[i][len(c.PartitionW32[i])-1] = 0
	}
	for i := range c.PartitionW64 {
		c.PartitionW64[i][len(c.PartitionW64[i])-1] = 0
	}
	for i := range c.PartitionW128 {
		c.PartitionW128[i][len(c.PartitionW128[i])-1] = 0
	}
	for i := range c.SegmentId {
		c.SegmentId[i][len(c.SegmentId[i])-1] = 0
	}
	for i := range c.Tx8x8 {
		c.Tx8x8[i][len(c.Tx8x8[i])-1] = 0
	}
	for i := range c.Tx16x16 {
		c.Tx16x16[i][len(c.Tx16x16[i])-1] = 0
	}
	for i := range c.Tx32x32 {
		c.Tx32x32[i][len(c.Tx32x32[i])-1] = 0
	}
	for i := range c.Tx64x64 {
		c.Tx64x64[i][len(c.Tx64x64[i])-1] = 0
	}
	for i := range c.TxfmSplit {
		c.TxfmSplit[i][len(c.TxfmSplit[i])-1] = 0
	}
	c.FilterIntraMode[len(c.FilterIntraMode)-1] = 0
	for i := range c.FilterIntra {
		c.FilterIntra[i][len(c.FilterIntra[i])-1] = 0
	}
	for i := range c.Skip {
		c.Skip[i][len(c.Skip[i])-1] = 0
	}
	for i := range c.PaletteYMode {
		for j := range c.PaletteYMode[i] {
			c.PaletteYMode[i][j][len(c.PaletteYMode[i][j])-1] = 0
		}
	}
	for i := range c.PaletteUVMode {
		c.PaletteUVMode[i][len(c.PaletteUVMode[i])-1] = 0
	}
	for i := range c.PaletteYSize {
		c.PaletteYSize[i][len(c.PaletteYSize[i])-1] = 0
	}
	for i := range c.PaletteUVSize {
		c.PaletteUVSize[i][len(c.PaletteUVSize[i])-1] = 0
	}
	for i := range c.PaletteSize2YColor {
		c.PaletteSize2YColor[i][len(c.PaletteSize2YColor[i])-1] = 0
	}
	for i := range c.PaletteSize3YColor {
		c.PaletteSize3YColor[i][len(c.PaletteSize3YColor[i])-1] = 0
	}
	for i := range c.PaletteSize4YColor {
		c.PaletteSize4YColor[i][len(c.PaletteSize4YColor[i])-1] = 0
	}
	for i := range c.PaletteSize5YColor {
		c.PaletteSize5YColor[i][len(c.PaletteSize5YColor[i])-1] = 0
	}
	for i := range c.PaletteSize6YColor {
		c.PaletteSize6YColor[i][len(c.PaletteSize6YColor[i])-1] = 0
	}
	for i := range c.PaletteSize7YColor {
		c.PaletteSize7YColor[i][len(c.PaletteSize7YColor[i])-1] = 0
	}
	for i := range c.PaletteSize8YColor {
		c.PaletteSize8YColor[i][len(c.PaletteSize8YColor[i])-1] = 0
	}
	for i := range c.PaletteSize2UVColor {
		c.PaletteSize2UVColor[i][len(c.PaletteSize2UVColor[i])-1] = 0
	}
	for i := range c.PaletteSize3UVColor {
		c.PaletteSize3UVColor[i][len(c.PaletteSize3UVColor[i])-1] = 0
	}
	for i := range c.PaletteSize4UVColor {
		c.PaletteSize4UVColor[i][len(c.PaletteSize4UVColor[i])-1] = 0
	}
	for i := range c.PaletteSize5UVColor {
		c.PaletteSize5UVColor[i][len(c.PaletteSize5UVColor[i])-1] = 0
	}
	for i := range c.PaletteSize6UVColor {
		c.PaletteSize6UVColor[i][len(c.PaletteSize6UVColor[i])-1] = 0
	}
	for i := range c.PaletteSize7UVColor {
		c.PaletteSize7UVColor[i][len(c.PaletteSize7UVColor[i])-1] = 0
	}
	for i := range c.PaletteSize8UVColor {
		c.PaletteSize8UVColor[i][len(c.PaletteSize8UVColor[i])-1] = 0
	}
	c.DeltaQ[len(c.DeltaQ)-1] = 0
	c.DeltaLF[len(c.DeltaLF)-1] = 0
	for i := range c.DeltaLFMulti {
		c.DeltaLFMulti[i][len(c.DeltaLFMulti[i])-1] = 0
	}
	for i := range c.IntraTxTypeSet1 {
		for j := range c.IntraTxTypeSet1[i] {
			c.IntraTxTypeSet1[i][j][len(c.IntraTxTypeSet1[i][j])-1] = 0
		}
	}
	for i := range c.IntraTxTypeSet2 {
		for j := range c.IntraTxTypeSet2[i] {
			c.IntraTxTypeSet2[i][j][len(c.IntraTxTypeSet2[i][j])-1] = 0
		}
	}
	for i := range c.InterTxTypeSet1 {
		c.InterTxTypeSet1[i][len(c.InterTxTypeSet1[i])-1] = 0
	}
	c.InterTxTypeSet2[len(c.InterTxTypeSet2)-1] = 0
	for i := range c.InterTxTypeSet3 {
		c.InterTxTypeSet3[i][len(c.InterTxTypeSet3[i])-1] = 0
	}
	c.CflSign[len(c.CflSign)-1] = 0
	for i := range c.CflAlpha {
		c.CflAlpha[i][len(c.CflAlpha[i])-1] = 0
	}
	c.UseWiener[len(c.UseWiener)-1] = 0
	c.UseSgrproj[len(c.UseSgrproj)-1] = 0
	c.RestorationType[len(c.RestorationType)-1] = 0
	for i := range c.MvJoint {
		c.MvJoint[i][len(c.MvJoint[i])-1] = 0
	}
	for i := range c.MvClass {
		for j := range c.MvClass[i] {
			c.MvClass[i][j][len(c.MvClass[i][j])-1] = 0
		}
	}
	for i := range c.MvClass0Bit {
		for j := range c.MvClass0Bit[i] {
			c.MvClass0Bit[i][j][len(c.MvClass0Bit[i][j])-1] = 0
		}
	}
	for i := range c.MvSign {
		for j := range c.MvSign[i] {
			c.MvSign[i][j][len(c.MvSign[i][j])-1] = 0
		}
	}
	for i := range c.MvBit {
		for j := range c.MvBit[i] {
			for k := range c.MvBit[i][j] {
				c.MvBit[i][j][k][len(c.MvBit[i][j][k])-1] = 0
			}
		}
	}
	for i := range c.MvClass0Fr {
		for j := range c.MvClass0Fr[i] {
			for k := range c.MvClass0Fr[i][j] {
				c.MvClass0Fr[i][j][k][len(c.MvClass0Fr[i][j][k])-1] = 0
			}
		}
	}
	for i := range c.MvFr {
		for j := range c.MvFr[i] {
			c.MvFr[i][j][len(c.MvFr[i][j])-1] = 0
		}
	}
	for i := range c.MvClass0Hp {
		for j := range c.MvClass0Hp[i] {
			c.MvClass0Hp[i][j][len(c.MvClass0Hp[i][j])-1] = 0
		}
	}
	for i := range c.MvHp {
		for j := range c.MvHp[i] {
			c.MvHp[i][j][len(c.MvHp[i][j])-1] = 0
		}
	}
	for i := range c.YMode {
		c.YMode[i][len(c.YMode[i])-1] = 0
	}
	for i := range c.SegmentIdPredicted {
		c.SegmentIdPredicted[i][len(c.SegmentIdPredicted[i])-1] = 0
	}
	for i := range c.InterpFilter {
		c.InterpFilter[i][len(c.InterpFilter[i])-1] = 0
	}
	for i := range c.MotionMode {
		c.MotionMode[i][len(c.MotionMode[i])-1] = 0
	}
	for i := range c.NewMv {
		c.NewMv[i][len(c.NewMv[i])-1] = 0
	}
	for i := range c.ZeroMv {
		c.ZeroMv[i][len(c.ZeroMv[i])-1] = 0
	}
	for i := range c.RefMv {
		c.RefMv[i][len(c.RefMv[i])-1] = 0
	}
	for i := range c.CompoundMode {
		c.CompoundMode[i][len(c.CompoundMode[i])-1] = 0
	}
	for i := range c.DrlMode {
		c.DrlMode[i][len(c.DrlMode[i])-1] = 0
	}
	for i := range c.IsInter {
		c.IsInter[i][len(c.IsInter[i])-1] = 0
	}
	for i := range c.CompMode {
		c.CompMode[i][len(c.CompMode[i])-1] = 0
	}
	for i := range c.SkipMode {
		c.SkipMode[i][len(c.SkipMode[i])-1] = 0
	}
	for i := range c.CompRef {
		for j := range c.CompRef[i] {
			c.CompRef[i][j][len(c.CompRef[i][j])-1] = 0
		}
	}
	for i := range c.CompBwdRef {
		for j := range c.CompBwdRef[i] {
			c.CompBwdRef[i][j][len(c.CompBwdRef[i][j])-1] = 0
		}
	}
	for i := range c.SingleRef {
		for j := range c.SingleRef[i] {
			c.SingleRef[i][j][len(c.SingleRef[i][j])-1] = 0
		}
	}
	for i := range c.UseObmc {
		c.UseObmc[i][len(c.UseObmc[i])-1] = 0
	}
	for i := range c.InterIntra {
		c.InterIntra[i][len(c.InterIntra[i])-1] = 0
	}
	for i := range c.CompRefType {
		c.CompRefType[i][len(c.CompRefType[i])-1] = 0
	}
	for i := range c.UniCompRef {
		for j := range c.UniCompRef[i] {
			c.UniCompRef[i][j][len(c.UniCompRef[i][j])-1] = 0
		}
	}
	for i := range c.WedgeInterIntra {
		c.WedgeInterIntra[i][len(c.WedgeInterIntra[i])-1] = 0
	}
	for i := range c.CompGroupIdx {
		c.CompGroupIdx[i][len(c.CompGroupIdx[i])-1] = 0
	}
	for i := range c.CompoundIdx {
		c.CompoundIdx[i][len(c.CompoundIdx[i])-1] = 0
	}
	for i := range c.CompoundType {
		c.CompoundType[i][len(c.CompoundType[i])-1] = 0
	}
	for i := range c.InterIntraMode {
		c.InterIntraMode[i][len(c.InterIntraMode[i])-1] = 0
	}
	for i := range c.WedgeIndex {
		c.WedgeIndex[i][len(c.WedgeIndex[i])-1] = 0
	}
	for i := range c.TxbSkip {
		for j := range c.TxbSkip[i] {
			c.TxbSkip[i][j][len(c.TxbSkip[i][j])-1] = 0
		}
	}
	for i := range c.EobPt16 {
		for j := range c.EobPt16[i] {
			c.EobPt16[i][j][len(c.EobPt16[i][j])-1] = 0
		}
	}
	for i := range c.EobPt32 {
		for j := range c.EobPt32[i] {
			c.EobPt32[i][j][len(c.EobPt32[i][j])-1] = 0
		}
	}
	for i := range c.EobPt64 {
		for j := range c.EobPt64[i] {
			c.EobPt64[i][j][len(c.EobPt64[i][j])-1] = 0
		}
	}
	for i := range c.EobPt128 {
		for j := range c.EobPt128[i] {
			c.EobPt128[i][j][len(c.EobPt128[i][j])-1] = 0
		}
	}
	for i := range c.EobPt256 {
		for j := range c.EobPt256[i] {
			c.EobPt256[i][j][len(c.EobPt256[i][j])-1] = 0
		}
	}
	for i := range c.EobPt512 {
		c.EobPt512[i][len(c.EobPt512[i])-1] = 0
	}
	for i := range c.EobPt1024 {
		c.EobPt1024[i][len(c.EobPt1024[i])-1] = 0
	}
	for i := range c.EobExtra {
		for j := range c.EobExtra[i] {
			for k := range c.EobExtra[i][j] {
				c.EobExtra[i][j][k][len(c.EobExtra[i][j][k])-1] = 0
			}
		}
	}
	for i := range c.DcSign {
		for j := range c.DcSign[i] {
			c.DcSign[i][j][len(c.DcSign[i][j])-1] = 0
		}
	}
	for i := range c.CoeffBaseEob {
		for j := range c.CoeffBaseEob[i] {
			for k := range c.CoeffBaseEob[i][j] {
				c.CoeffBaseEob[i][j][k][len(c.CoeffBaseEob[i][j][k])-1] = 0
			}
		}
	}
	for i := range c.CoeffBase {
		for j := range c.CoeffBase[i] {
			for k := range c.CoeffBase[i][j] {
				c.CoeffBase[i][j][k][len(c.CoeffBase[i][j][k])-1] = 0
			}
		}
	}
	for i := range c.CoeffBr {
		for j := range c.CoeffBr[i] {
			for k := range c.CoeffBr[i][j] {
				c.CoeffBr[i][j][k][len(c.CoeffBr[i][j][k])-1] = 0
			}
		}
	}
}
