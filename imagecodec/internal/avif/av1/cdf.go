package av1

import (
	. "browser/imagecodec/internal/avif/av1/spec"
)

// cdfContext holds the per-tile adaptive CDF arrays (the spec's Tile*Cdf
// arrays) used by intra frames. Only key/intra frames are decoded and every
// tile starts from the defaults (primary_ref_frame is PRIMARY_REF_NONE), so
// there is no saving/loading between frames.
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
	// Motion vector CDFs, used only by intra block copy (MvCtx ==
	// MV_INTRABC_CONTEXT); one set suffices.
	MvJoint     [MV_JOINTS + 1]uint16
	MvClass     [2][MV_CLASSES + 1]uint16
	MvClass0Bit [2][3]uint16
	MvSign      [2][3]uint16
	MvBit       [2][MV_OFFSET_BITS][3]uint16
	MvClass0Fr  [2][CLASS0_SIZE][MV_JOINTS + 1]uint16
	MvFr        [2][MV_JOINTS + 1]uint16
	MvClass0Hp  [2][3]uint16
	MvHp        [2][3]uint16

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
		c.MvJoint = Default_Mv_Joint_Cdf
		c.MvClass = Default_Mv_Class_Cdf
		c.MvClass0Fr = Default_Mv_Class0_Fr_Cdf
		c.MvFr = Default_Mv_Fr_Cdf
		for comp := 0; comp < 2; comp++ {
			c.MvClass0Bit[comp] = Default_Mv_Class0_Bit_Cdf
			c.MvSign[comp] = Default_Mv_Sign_Cdf
			c.MvBit[comp] = Default_Mv_Bit_Cdf
			c.MvClass0Hp[comp] = Default_Mv_Class0_Hp_Cdf
			c.MvHp[comp] = Default_Mv_Hp_Cdf
		}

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
