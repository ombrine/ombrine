// Code generated from the SIMD opcode list (one-shot); maintained by hand.

package wasm

// SIMD IR opcodes: opSIMDBase + the 0xfd sub-opcode for every SIMD and
// relaxed SIMD instruction, plus a few IR-only forms after them.
const (
	opV128Load                      = opSIMDBase + 0x0   // v128.load
	opV128Load8x8S                  = opSIMDBase + 0x1   // v128.load8x8_s
	opV128Load8x8U                  = opSIMDBase + 0x2   // v128.load8x8_u
	opV128Load16x4S                 = opSIMDBase + 0x3   // v128.load16x4_s
	opV128Load16x4U                 = opSIMDBase + 0x4   // v128.load16x4_u
	opV128Load32x2S                 = opSIMDBase + 0x5   // v128.load32x2_s
	opV128Load32x2U                 = opSIMDBase + 0x6   // v128.load32x2_u
	opV128Load8Splat                = opSIMDBase + 0x7   // v128.load8_splat
	opV128Load16Splat               = opSIMDBase + 0x8   // v128.load16_splat
	opV128Load32Splat               = opSIMDBase + 0x9   // v128.load32_splat
	opV128Load64Splat               = opSIMDBase + 0xa   // v128.load64_splat
	opV128Store                     = opSIMDBase + 0xb   // v128.store
	opV128Const                     = opSIMDBase + 0xc   // v128.const
	opI8x16Shuffle                  = opSIMDBase + 0xd   // i8x16.shuffle
	opI8x16Swizzle                  = opSIMDBase + 0xe   // i8x16.swizzle
	opI8x16Splat                    = opSIMDBase + 0xf   // i8x16.splat
	opI16x8Splat                    = opSIMDBase + 0x10  // i16x8.splat
	opI32x4Splat                    = opSIMDBase + 0x11  // i32x4.splat
	opI64x2Splat                    = opSIMDBase + 0x12  // i64x2.splat
	opF32x4Splat                    = opSIMDBase + 0x13  // f32x4.splat
	opF64x2Splat                    = opSIMDBase + 0x14  // f64x2.splat
	opI8x16ExtractLaneS             = opSIMDBase + 0x15  // i8x16.extract_lane_s
	opI8x16ExtractLaneU             = opSIMDBase + 0x16  // i8x16.extract_lane_u
	opI8x16ReplaceLane              = opSIMDBase + 0x17  // i8x16.replace_lane
	opI16x8ExtractLaneS             = opSIMDBase + 0x18  // i16x8.extract_lane_s
	opI16x8ExtractLaneU             = opSIMDBase + 0x19  // i16x8.extract_lane_u
	opI16x8ReplaceLane              = opSIMDBase + 0x1a  // i16x8.replace_lane
	opI32x4ExtractLane              = opSIMDBase + 0x1b  // i32x4.extract_lane
	opI32x4ReplaceLane              = opSIMDBase + 0x1c  // i32x4.replace_lane
	opI64x2ExtractLane              = opSIMDBase + 0x1d  // i64x2.extract_lane
	opI64x2ReplaceLane              = opSIMDBase + 0x1e  // i64x2.replace_lane
	opF32x4ExtractLane              = opSIMDBase + 0x1f  // f32x4.extract_lane
	opF32x4ReplaceLane              = opSIMDBase + 0x20  // f32x4.replace_lane
	opF64x2ExtractLane              = opSIMDBase + 0x21  // f64x2.extract_lane
	opF64x2ReplaceLane              = opSIMDBase + 0x22  // f64x2.replace_lane
	opI8x16Eq                       = opSIMDBase + 0x23  // i8x16.eq
	opI8x16Ne                       = opSIMDBase + 0x24  // i8x16.ne
	opI8x16LtS                      = opSIMDBase + 0x25  // i8x16.lt_s
	opI8x16LtU                      = opSIMDBase + 0x26  // i8x16.lt_u
	opI8x16GtS                      = opSIMDBase + 0x27  // i8x16.gt_s
	opI8x16GtU                      = opSIMDBase + 0x28  // i8x16.gt_u
	opI8x16LeS                      = opSIMDBase + 0x29  // i8x16.le_s
	opI8x16LeU                      = opSIMDBase + 0x2a  // i8x16.le_u
	opI8x16GeS                      = opSIMDBase + 0x2b  // i8x16.ge_s
	opI8x16GeU                      = opSIMDBase + 0x2c  // i8x16.ge_u
	opI16x8Eq                       = opSIMDBase + 0x2d  // i16x8.eq
	opI16x8Ne                       = opSIMDBase + 0x2e  // i16x8.ne
	opI16x8LtS                      = opSIMDBase + 0x2f  // i16x8.lt_s
	opI16x8LtU                      = opSIMDBase + 0x30  // i16x8.lt_u
	opI16x8GtS                      = opSIMDBase + 0x31  // i16x8.gt_s
	opI16x8GtU                      = opSIMDBase + 0x32  // i16x8.gt_u
	opI16x8LeS                      = opSIMDBase + 0x33  // i16x8.le_s
	opI16x8LeU                      = opSIMDBase + 0x34  // i16x8.le_u
	opI16x8GeS                      = opSIMDBase + 0x35  // i16x8.ge_s
	opI16x8GeU                      = opSIMDBase + 0x36  // i16x8.ge_u
	opI32x4Eq                       = opSIMDBase + 0x37  // i32x4.eq
	opI32x4Ne                       = opSIMDBase + 0x38  // i32x4.ne
	opI32x4LtS                      = opSIMDBase + 0x39  // i32x4.lt_s
	opI32x4LtU                      = opSIMDBase + 0x3a  // i32x4.lt_u
	opI32x4GtS                      = opSIMDBase + 0x3b  // i32x4.gt_s
	opI32x4GtU                      = opSIMDBase + 0x3c  // i32x4.gt_u
	opI32x4LeS                      = opSIMDBase + 0x3d  // i32x4.le_s
	opI32x4LeU                      = opSIMDBase + 0x3e  // i32x4.le_u
	opI32x4GeS                      = opSIMDBase + 0x3f  // i32x4.ge_s
	opI32x4GeU                      = opSIMDBase + 0x40  // i32x4.ge_u
	opF32x4Eq                       = opSIMDBase + 0x41  // f32x4.eq
	opF32x4Ne                       = opSIMDBase + 0x42  // f32x4.ne
	opF32x4Lt                       = opSIMDBase + 0x43  // f32x4.lt
	opF32x4Gt                       = opSIMDBase + 0x44  // f32x4.gt
	opF32x4Le                       = opSIMDBase + 0x45  // f32x4.le
	opF32x4Ge                       = opSIMDBase + 0x46  // f32x4.ge
	opF64x2Eq                       = opSIMDBase + 0x47  // f64x2.eq
	opF64x2Ne                       = opSIMDBase + 0x48  // f64x2.ne
	opF64x2Lt                       = opSIMDBase + 0x49  // f64x2.lt
	opF64x2Gt                       = opSIMDBase + 0x4a  // f64x2.gt
	opF64x2Le                       = opSIMDBase + 0x4b  // f64x2.le
	opF64x2Ge                       = opSIMDBase + 0x4c  // f64x2.ge
	opV128Not                       = opSIMDBase + 0x4d  // v128.not
	opV128And                       = opSIMDBase + 0x4e  // v128.and
	opV128Andnot                    = opSIMDBase + 0x4f  // v128.andnot
	opV128Or                        = opSIMDBase + 0x50  // v128.or
	opV128Xor                       = opSIMDBase + 0x51  // v128.xor
	opV128Bitselect                 = opSIMDBase + 0x52  // v128.bitselect
	opV128AnyTrue                   = opSIMDBase + 0x53  // v128.any_true
	opV128Load8Lane                 = opSIMDBase + 0x54  // v128.load8_lane
	opV128Load16Lane                = opSIMDBase + 0x55  // v128.load16_lane
	opV128Load32Lane                = opSIMDBase + 0x56  // v128.load32_lane
	opV128Load64Lane                = opSIMDBase + 0x57  // v128.load64_lane
	opV128Store8Lane                = opSIMDBase + 0x58  // v128.store8_lane
	opV128Store16Lane               = opSIMDBase + 0x59  // v128.store16_lane
	opV128Store32Lane               = opSIMDBase + 0x5a  // v128.store32_lane
	opV128Store64Lane               = opSIMDBase + 0x5b  // v128.store64_lane
	opV128Load32Zero                = opSIMDBase + 0x5c  // v128.load32_zero
	opV128Load64Zero                = opSIMDBase + 0x5d  // v128.load64_zero
	opF32x4DemoteF64x2Zero          = opSIMDBase + 0x5e  // f32x4.demote_f64x2_zero
	opF64x2PromoteLowF32x4          = opSIMDBase + 0x5f  // f64x2.promote_low_f32x4
	opI8x16Abs                      = opSIMDBase + 0x60  // i8x16.abs
	opI8x16Neg                      = opSIMDBase + 0x61  // i8x16.neg
	opI8x16Popcnt                   = opSIMDBase + 0x62  // i8x16.popcnt
	opI8x16AllTrue                  = opSIMDBase + 0x63  // i8x16.all_true
	opI8x16Bitmask                  = opSIMDBase + 0x64  // i8x16.bitmask
	opI8x16NarrowI16x8S             = opSIMDBase + 0x65  // i8x16.narrow_i16x8_s
	opI8x16NarrowI16x8U             = opSIMDBase + 0x66  // i8x16.narrow_i16x8_u
	opF32x4Ceil                     = opSIMDBase + 0x67  // f32x4.ceil
	opF32x4Floor                    = opSIMDBase + 0x68  // f32x4.floor
	opF32x4Trunc                    = opSIMDBase + 0x69  // f32x4.trunc
	opF32x4Nearest                  = opSIMDBase + 0x6a  // f32x4.nearest
	opI8x16Shl                      = opSIMDBase + 0x6b  // i8x16.shl
	opI8x16ShrS                     = opSIMDBase + 0x6c  // i8x16.shr_s
	opI8x16ShrU                     = opSIMDBase + 0x6d  // i8x16.shr_u
	opI8x16Add                      = opSIMDBase + 0x6e  // i8x16.add
	opI8x16AddSatS                  = opSIMDBase + 0x6f  // i8x16.add_sat_s
	opI8x16AddSatU                  = opSIMDBase + 0x70  // i8x16.add_sat_u
	opI8x16Sub                      = opSIMDBase + 0x71  // i8x16.sub
	opI8x16SubSatS                  = opSIMDBase + 0x72  // i8x16.sub_sat_s
	opI8x16SubSatU                  = opSIMDBase + 0x73  // i8x16.sub_sat_u
	opF64x2Ceil                     = opSIMDBase + 0x74  // f64x2.ceil
	opF64x2Floor                    = opSIMDBase + 0x75  // f64x2.floor
	opI8x16MinS                     = opSIMDBase + 0x76  // i8x16.min_s
	opI8x16MinU                     = opSIMDBase + 0x77  // i8x16.min_u
	opI8x16MaxS                     = opSIMDBase + 0x78  // i8x16.max_s
	opI8x16MaxU                     = opSIMDBase + 0x79  // i8x16.max_u
	opF64x2Trunc                    = opSIMDBase + 0x7a  // f64x2.trunc
	opI8x16AvgrU                    = opSIMDBase + 0x7b  // i8x16.avgr_u
	opI16x8ExtaddPairwiseI8x16S     = opSIMDBase + 0x7c  // i16x8.extadd_pairwise_i8x16_s
	opI16x8ExtaddPairwiseI8x16U     = opSIMDBase + 0x7d  // i16x8.extadd_pairwise_i8x16_u
	opI32x4ExtaddPairwiseI16x8S     = opSIMDBase + 0x7e  // i32x4.extadd_pairwise_i16x8_s
	opI32x4ExtaddPairwiseI16x8U     = opSIMDBase + 0x7f  // i32x4.extadd_pairwise_i16x8_u
	opI16x8Abs                      = opSIMDBase + 0x80  // i16x8.abs
	opI16x8Neg                      = opSIMDBase + 0x81  // i16x8.neg
	opI16x8Q15mulrSatS              = opSIMDBase + 0x82  // i16x8.q15mulr_sat_s
	opI16x8AllTrue                  = opSIMDBase + 0x83  // i16x8.all_true
	opI16x8Bitmask                  = opSIMDBase + 0x84  // i16x8.bitmask
	opI16x8NarrowI32x4S             = opSIMDBase + 0x85  // i16x8.narrow_i32x4_s
	opI16x8NarrowI32x4U             = opSIMDBase + 0x86  // i16x8.narrow_i32x4_u
	opI16x8ExtendLowI8x16S          = opSIMDBase + 0x87  // i16x8.extend_low_i8x16_s
	opI16x8ExtendHighI8x16S         = opSIMDBase + 0x88  // i16x8.extend_high_i8x16_s
	opI16x8ExtendLowI8x16U          = opSIMDBase + 0x89  // i16x8.extend_low_i8x16_u
	opI16x8ExtendHighI8x16U         = opSIMDBase + 0x8a  // i16x8.extend_high_i8x16_u
	opI16x8Shl                      = opSIMDBase + 0x8b  // i16x8.shl
	opI16x8ShrS                     = opSIMDBase + 0x8c  // i16x8.shr_s
	opI16x8ShrU                     = opSIMDBase + 0x8d  // i16x8.shr_u
	opI16x8Add                      = opSIMDBase + 0x8e  // i16x8.add
	opI16x8AddSatS                  = opSIMDBase + 0x8f  // i16x8.add_sat_s
	opI16x8AddSatU                  = opSIMDBase + 0x90  // i16x8.add_sat_u
	opI16x8Sub                      = opSIMDBase + 0x91  // i16x8.sub
	opI16x8SubSatS                  = opSIMDBase + 0x92  // i16x8.sub_sat_s
	opI16x8SubSatU                  = opSIMDBase + 0x93  // i16x8.sub_sat_u
	opF64x2Nearest                  = opSIMDBase + 0x94  // f64x2.nearest
	opI16x8Mul                      = opSIMDBase + 0x95  // i16x8.mul
	opI16x8MinS                     = opSIMDBase + 0x96  // i16x8.min_s
	opI16x8MinU                     = opSIMDBase + 0x97  // i16x8.min_u
	opI16x8MaxS                     = opSIMDBase + 0x98  // i16x8.max_s
	opI16x8MaxU                     = opSIMDBase + 0x99  // i16x8.max_u
	opI16x8AvgrU                    = opSIMDBase + 0x9b  // i16x8.avgr_u
	opI16x8ExtmulLowI8x16S          = opSIMDBase + 0x9c  // i16x8.extmul_low_i8x16_s
	opI16x8ExtmulHighI8x16S         = opSIMDBase + 0x9d  // i16x8.extmul_high_i8x16_s
	opI16x8ExtmulLowI8x16U          = opSIMDBase + 0x9e  // i16x8.extmul_low_i8x16_u
	opI16x8ExtmulHighI8x16U         = opSIMDBase + 0x9f  // i16x8.extmul_high_i8x16_u
	opI32x4Abs                      = opSIMDBase + 0xa0  // i32x4.abs
	opI32x4Neg                      = opSIMDBase + 0xa1  // i32x4.neg
	opI32x4AllTrue                  = opSIMDBase + 0xa3  // i32x4.all_true
	opI32x4Bitmask                  = opSIMDBase + 0xa4  // i32x4.bitmask
	opI32x4ExtendLowI16x8S          = opSIMDBase + 0xa7  // i32x4.extend_low_i16x8_s
	opI32x4ExtendHighI16x8S         = opSIMDBase + 0xa8  // i32x4.extend_high_i16x8_s
	opI32x4ExtendLowI16x8U          = opSIMDBase + 0xa9  // i32x4.extend_low_i16x8_u
	opI32x4ExtendHighI16x8U         = opSIMDBase + 0xaa  // i32x4.extend_high_i16x8_u
	opI32x4Shl                      = opSIMDBase + 0xab  // i32x4.shl
	opI32x4ShrS                     = opSIMDBase + 0xac  // i32x4.shr_s
	opI32x4ShrU                     = opSIMDBase + 0xad  // i32x4.shr_u
	opI32x4Add                      = opSIMDBase + 0xae  // i32x4.add
	opI32x4Sub                      = opSIMDBase + 0xb1  // i32x4.sub
	opI32x4Mul                      = opSIMDBase + 0xb5  // i32x4.mul
	opI32x4MinS                     = opSIMDBase + 0xb6  // i32x4.min_s
	opI32x4MinU                     = opSIMDBase + 0xb7  // i32x4.min_u
	opI32x4MaxS                     = opSIMDBase + 0xb8  // i32x4.max_s
	opI32x4MaxU                     = opSIMDBase + 0xb9  // i32x4.max_u
	opI32x4DotI16x8S                = opSIMDBase + 0xba  // i32x4.dot_i16x8_s
	opI32x4ExtmulLowI16x8S          = opSIMDBase + 0xbc  // i32x4.extmul_low_i16x8_s
	opI32x4ExtmulHighI16x8S         = opSIMDBase + 0xbd  // i32x4.extmul_high_i16x8_s
	opI32x4ExtmulLowI16x8U          = opSIMDBase + 0xbe  // i32x4.extmul_low_i16x8_u
	opI32x4ExtmulHighI16x8U         = opSIMDBase + 0xbf  // i32x4.extmul_high_i16x8_u
	opI64x2Abs                      = opSIMDBase + 0xc0  // i64x2.abs
	opI64x2Neg                      = opSIMDBase + 0xc1  // i64x2.neg
	opI64x2AllTrue                  = opSIMDBase + 0xc3  // i64x2.all_true
	opI64x2Bitmask                  = opSIMDBase + 0xc4  // i64x2.bitmask
	opI64x2ExtendLowI32x4S          = opSIMDBase + 0xc7  // i64x2.extend_low_i32x4_s
	opI64x2ExtendHighI32x4S         = opSIMDBase + 0xc8  // i64x2.extend_high_i32x4_s
	opI64x2ExtendLowI32x4U          = opSIMDBase + 0xc9  // i64x2.extend_low_i32x4_u
	opI64x2ExtendHighI32x4U         = opSIMDBase + 0xca  // i64x2.extend_high_i32x4_u
	opI64x2Shl                      = opSIMDBase + 0xcb  // i64x2.shl
	opI64x2ShrS                     = opSIMDBase + 0xcc  // i64x2.shr_s
	opI64x2ShrU                     = opSIMDBase + 0xcd  // i64x2.shr_u
	opI64x2Add                      = opSIMDBase + 0xce  // i64x2.add
	opI64x2Sub                      = opSIMDBase + 0xd1  // i64x2.sub
	opI64x2Mul                      = opSIMDBase + 0xd5  // i64x2.mul
	opI64x2Eq                       = opSIMDBase + 0xd6  // i64x2.eq
	opI64x2Ne                       = opSIMDBase + 0xd7  // i64x2.ne
	opI64x2LtS                      = opSIMDBase + 0xd8  // i64x2.lt_s
	opI64x2GtS                      = opSIMDBase + 0xd9  // i64x2.gt_s
	opI64x2LeS                      = opSIMDBase + 0xda  // i64x2.le_s
	opI64x2GeS                      = opSIMDBase + 0xdb  // i64x2.ge_s
	opI64x2ExtmulLowI32x4S          = opSIMDBase + 0xdc  // i64x2.extmul_low_i32x4_s
	opI64x2ExtmulHighI32x4S         = opSIMDBase + 0xdd  // i64x2.extmul_high_i32x4_s
	opI64x2ExtmulLowI32x4U          = opSIMDBase + 0xde  // i64x2.extmul_low_i32x4_u
	opI64x2ExtmulHighI32x4U         = opSIMDBase + 0xdf  // i64x2.extmul_high_i32x4_u
	opF32x4Abs                      = opSIMDBase + 0xe0  // f32x4.abs
	opF32x4Neg                      = opSIMDBase + 0xe1  // f32x4.neg
	opF32x4Sqrt                     = opSIMDBase + 0xe3  // f32x4.sqrt
	opF32x4Add                      = opSIMDBase + 0xe4  // f32x4.add
	opF32x4Sub                      = opSIMDBase + 0xe5  // f32x4.sub
	opF32x4Mul                      = opSIMDBase + 0xe6  // f32x4.mul
	opF32x4Div                      = opSIMDBase + 0xe7  // f32x4.div
	opF32x4Min                      = opSIMDBase + 0xe8  // f32x4.min
	opF32x4Max                      = opSIMDBase + 0xe9  // f32x4.max
	opF32x4Pmin                     = opSIMDBase + 0xea  // f32x4.pmin
	opF32x4Pmax                     = opSIMDBase + 0xeb  // f32x4.pmax
	opF64x2Abs                      = opSIMDBase + 0xec  // f64x2.abs
	opF64x2Neg                      = opSIMDBase + 0xed  // f64x2.neg
	opF64x2Sqrt                     = opSIMDBase + 0xef  // f64x2.sqrt
	opF64x2Add                      = opSIMDBase + 0xf0  // f64x2.add
	opF64x2Sub                      = opSIMDBase + 0xf1  // f64x2.sub
	opF64x2Mul                      = opSIMDBase + 0xf2  // f64x2.mul
	opF64x2Div                      = opSIMDBase + 0xf3  // f64x2.div
	opF64x2Min                      = opSIMDBase + 0xf4  // f64x2.min
	opF64x2Max                      = opSIMDBase + 0xf5  // f64x2.max
	opF64x2Pmin                     = opSIMDBase + 0xf6  // f64x2.pmin
	opF64x2Pmax                     = opSIMDBase + 0xf7  // f64x2.pmax
	opI32x4TruncSatF32x4S           = opSIMDBase + 0xf8  // i32x4.trunc_sat_f32x4_s
	opI32x4TruncSatF32x4U           = opSIMDBase + 0xf9  // i32x4.trunc_sat_f32x4_u
	opF32x4ConvertI32x4S            = opSIMDBase + 0xfa  // f32x4.convert_i32x4_s
	opF32x4ConvertI32x4U            = opSIMDBase + 0xfb  // f32x4.convert_i32x4_u
	opI32x4TruncSatF64x2SZero       = opSIMDBase + 0xfc  // i32x4.trunc_sat_f64x2_s_zero
	opI32x4TruncSatF64x2UZero       = opSIMDBase + 0xfd  // i32x4.trunc_sat_f64x2_u_zero
	opF64x2ConvertLowI32x4S         = opSIMDBase + 0xfe  // f64x2.convert_low_i32x4_s
	opF64x2ConvertLowI32x4U         = opSIMDBase + 0xff  // f64x2.convert_low_i32x4_u
	opI8x16RelaxedSwizzle           = opSIMDBase + 0x100 // i8x16.relaxed_swizzle
	opI32x4RelaxedTruncF32x4S       = opSIMDBase + 0x101 // i32x4.relaxed_trunc_f32x4_s
	opI32x4RelaxedTruncF32x4U       = opSIMDBase + 0x102 // i32x4.relaxed_trunc_f32x4_u
	opI32x4RelaxedTruncF64x2SZero   = opSIMDBase + 0x103 // i32x4.relaxed_trunc_f64x2_s_zero
	opI32x4RelaxedTruncF64x2UZero   = opSIMDBase + 0x104 // i32x4.relaxed_trunc_f64x2_u_zero
	opF32x4RelaxedMadd              = opSIMDBase + 0x105 // f32x4.relaxed_madd
	opF32x4RelaxedNmadd             = opSIMDBase + 0x106 // f32x4.relaxed_nmadd
	opF64x2RelaxedMadd              = opSIMDBase + 0x107 // f64x2.relaxed_madd
	opF64x2RelaxedNmadd             = opSIMDBase + 0x108 // f64x2.relaxed_nmadd
	opI8x16RelaxedLaneselect        = opSIMDBase + 0x109 // i8x16.relaxed_laneselect
	opI16x8RelaxedLaneselect        = opSIMDBase + 0x10a // i16x8.relaxed_laneselect
	opI32x4RelaxedLaneselect        = opSIMDBase + 0x10b // i32x4.relaxed_laneselect
	opI64x2RelaxedLaneselect        = opSIMDBase + 0x10c // i64x2.relaxed_laneselect
	opF32x4RelaxedMin               = opSIMDBase + 0x10d // f32x4.relaxed_min
	opF32x4RelaxedMax               = opSIMDBase + 0x10e // f32x4.relaxed_max
	opF64x2RelaxedMin               = opSIMDBase + 0x10f // f64x2.relaxed_min
	opF64x2RelaxedMax               = opSIMDBase + 0x110 // f64x2.relaxed_max
	opI16x8RelaxedQ15mulrS          = opSIMDBase + 0x111 // i16x8.relaxed_q15mulr_s
	opI16x8RelaxedDotI8x16I7x16S    = opSIMDBase + 0x112 // i16x8.relaxed_dot_i8x16_i7x16_s
	opI32x4RelaxedDotI8x16I7x16AddS = opSIMDBase + 0x113 // i32x4.relaxed_dot_i8x16_i7x16_add_s

	// IR-only forms.
	opSIMDExt      = opSIMDBase + 0x1f0 // extra immediates of the next instruction (a no-op when run)
	opSIMDShiftImm = opSIMDBase + 0x200 // + simdShiftIndex(sub): shift by the constant c
	opSIMDEnd      = opSIMDShiftImm + 12
)

// simdOpNames are the names of the SIMD IR opcodes (for disassembly),
// indexed by op - opSIMDBase.
var simdOpNames = [...]string{
	0x0:   "v128.load",
	0x1:   "v128.load8x8_s",
	0x2:   "v128.load8x8_u",
	0x3:   "v128.load16x4_s",
	0x4:   "v128.load16x4_u",
	0x5:   "v128.load32x2_s",
	0x6:   "v128.load32x2_u",
	0x7:   "v128.load8_splat",
	0x8:   "v128.load16_splat",
	0x9:   "v128.load32_splat",
	0xa:   "v128.load64_splat",
	0xb:   "v128.store",
	0xc:   "v128.const",
	0xd:   "i8x16.shuffle",
	0xe:   "i8x16.swizzle",
	0xf:   "i8x16.splat",
	0x10:  "i16x8.splat",
	0x11:  "i32x4.splat",
	0x12:  "i64x2.splat",
	0x13:  "f32x4.splat",
	0x14:  "f64x2.splat",
	0x15:  "i8x16.extract_lane_s",
	0x16:  "i8x16.extract_lane_u",
	0x17:  "i8x16.replace_lane",
	0x18:  "i16x8.extract_lane_s",
	0x19:  "i16x8.extract_lane_u",
	0x1a:  "i16x8.replace_lane",
	0x1b:  "i32x4.extract_lane",
	0x1c:  "i32x4.replace_lane",
	0x1d:  "i64x2.extract_lane",
	0x1e:  "i64x2.replace_lane",
	0x1f:  "f32x4.extract_lane",
	0x20:  "f32x4.replace_lane",
	0x21:  "f64x2.extract_lane",
	0x22:  "f64x2.replace_lane",
	0x23:  "i8x16.eq",
	0x24:  "i8x16.ne",
	0x25:  "i8x16.lt_s",
	0x26:  "i8x16.lt_u",
	0x27:  "i8x16.gt_s",
	0x28:  "i8x16.gt_u",
	0x29:  "i8x16.le_s",
	0x2a:  "i8x16.le_u",
	0x2b:  "i8x16.ge_s",
	0x2c:  "i8x16.ge_u",
	0x2d:  "i16x8.eq",
	0x2e:  "i16x8.ne",
	0x2f:  "i16x8.lt_s",
	0x30:  "i16x8.lt_u",
	0x31:  "i16x8.gt_s",
	0x32:  "i16x8.gt_u",
	0x33:  "i16x8.le_s",
	0x34:  "i16x8.le_u",
	0x35:  "i16x8.ge_s",
	0x36:  "i16x8.ge_u",
	0x37:  "i32x4.eq",
	0x38:  "i32x4.ne",
	0x39:  "i32x4.lt_s",
	0x3a:  "i32x4.lt_u",
	0x3b:  "i32x4.gt_s",
	0x3c:  "i32x4.gt_u",
	0x3d:  "i32x4.le_s",
	0x3e:  "i32x4.le_u",
	0x3f:  "i32x4.ge_s",
	0x40:  "i32x4.ge_u",
	0x41:  "f32x4.eq",
	0x42:  "f32x4.ne",
	0x43:  "f32x4.lt",
	0x44:  "f32x4.gt",
	0x45:  "f32x4.le",
	0x46:  "f32x4.ge",
	0x47:  "f64x2.eq",
	0x48:  "f64x2.ne",
	0x49:  "f64x2.lt",
	0x4a:  "f64x2.gt",
	0x4b:  "f64x2.le",
	0x4c:  "f64x2.ge",
	0x4d:  "v128.not",
	0x4e:  "v128.and",
	0x4f:  "v128.andnot",
	0x50:  "v128.or",
	0x51:  "v128.xor",
	0x52:  "v128.bitselect",
	0x53:  "v128.any_true",
	0x54:  "v128.load8_lane",
	0x55:  "v128.load16_lane",
	0x56:  "v128.load32_lane",
	0x57:  "v128.load64_lane",
	0x58:  "v128.store8_lane",
	0x59:  "v128.store16_lane",
	0x5a:  "v128.store32_lane",
	0x5b:  "v128.store64_lane",
	0x5c:  "v128.load32_zero",
	0x5d:  "v128.load64_zero",
	0x5e:  "f32x4.demote_f64x2_zero",
	0x5f:  "f64x2.promote_low_f32x4",
	0x60:  "i8x16.abs",
	0x61:  "i8x16.neg",
	0x62:  "i8x16.popcnt",
	0x63:  "i8x16.all_true",
	0x64:  "i8x16.bitmask",
	0x65:  "i8x16.narrow_i16x8_s",
	0x66:  "i8x16.narrow_i16x8_u",
	0x67:  "f32x4.ceil",
	0x68:  "f32x4.floor",
	0x69:  "f32x4.trunc",
	0x6a:  "f32x4.nearest",
	0x6b:  "i8x16.shl",
	0x6c:  "i8x16.shr_s",
	0x6d:  "i8x16.shr_u",
	0x6e:  "i8x16.add",
	0x6f:  "i8x16.add_sat_s",
	0x70:  "i8x16.add_sat_u",
	0x71:  "i8x16.sub",
	0x72:  "i8x16.sub_sat_s",
	0x73:  "i8x16.sub_sat_u",
	0x74:  "f64x2.ceil",
	0x75:  "f64x2.floor",
	0x76:  "i8x16.min_s",
	0x77:  "i8x16.min_u",
	0x78:  "i8x16.max_s",
	0x79:  "i8x16.max_u",
	0x7a:  "f64x2.trunc",
	0x7b:  "i8x16.avgr_u",
	0x7c:  "i16x8.extadd_pairwise_i8x16_s",
	0x7d:  "i16x8.extadd_pairwise_i8x16_u",
	0x7e:  "i32x4.extadd_pairwise_i16x8_s",
	0x7f:  "i32x4.extadd_pairwise_i16x8_u",
	0x80:  "i16x8.abs",
	0x81:  "i16x8.neg",
	0x82:  "i16x8.q15mulr_sat_s",
	0x83:  "i16x8.all_true",
	0x84:  "i16x8.bitmask",
	0x85:  "i16x8.narrow_i32x4_s",
	0x86:  "i16x8.narrow_i32x4_u",
	0x87:  "i16x8.extend_low_i8x16_s",
	0x88:  "i16x8.extend_high_i8x16_s",
	0x89:  "i16x8.extend_low_i8x16_u",
	0x8a:  "i16x8.extend_high_i8x16_u",
	0x8b:  "i16x8.shl",
	0x8c:  "i16x8.shr_s",
	0x8d:  "i16x8.shr_u",
	0x8e:  "i16x8.add",
	0x8f:  "i16x8.add_sat_s",
	0x90:  "i16x8.add_sat_u",
	0x91:  "i16x8.sub",
	0x92:  "i16x8.sub_sat_s",
	0x93:  "i16x8.sub_sat_u",
	0x94:  "f64x2.nearest",
	0x95:  "i16x8.mul",
	0x96:  "i16x8.min_s",
	0x97:  "i16x8.min_u",
	0x98:  "i16x8.max_s",
	0x99:  "i16x8.max_u",
	0x9b:  "i16x8.avgr_u",
	0x9c:  "i16x8.extmul_low_i8x16_s",
	0x9d:  "i16x8.extmul_high_i8x16_s",
	0x9e:  "i16x8.extmul_low_i8x16_u",
	0x9f:  "i16x8.extmul_high_i8x16_u",
	0xa0:  "i32x4.abs",
	0xa1:  "i32x4.neg",
	0xa3:  "i32x4.all_true",
	0xa4:  "i32x4.bitmask",
	0xa7:  "i32x4.extend_low_i16x8_s",
	0xa8:  "i32x4.extend_high_i16x8_s",
	0xa9:  "i32x4.extend_low_i16x8_u",
	0xaa:  "i32x4.extend_high_i16x8_u",
	0xab:  "i32x4.shl",
	0xac:  "i32x4.shr_s",
	0xad:  "i32x4.shr_u",
	0xae:  "i32x4.add",
	0xb1:  "i32x4.sub",
	0xb5:  "i32x4.mul",
	0xb6:  "i32x4.min_s",
	0xb7:  "i32x4.min_u",
	0xb8:  "i32x4.max_s",
	0xb9:  "i32x4.max_u",
	0xba:  "i32x4.dot_i16x8_s",
	0xbc:  "i32x4.extmul_low_i16x8_s",
	0xbd:  "i32x4.extmul_high_i16x8_s",
	0xbe:  "i32x4.extmul_low_i16x8_u",
	0xbf:  "i32x4.extmul_high_i16x8_u",
	0xc0:  "i64x2.abs",
	0xc1:  "i64x2.neg",
	0xc3:  "i64x2.all_true",
	0xc4:  "i64x2.bitmask",
	0xc7:  "i64x2.extend_low_i32x4_s",
	0xc8:  "i64x2.extend_high_i32x4_s",
	0xc9:  "i64x2.extend_low_i32x4_u",
	0xca:  "i64x2.extend_high_i32x4_u",
	0xcb:  "i64x2.shl",
	0xcc:  "i64x2.shr_s",
	0xcd:  "i64x2.shr_u",
	0xce:  "i64x2.add",
	0xd1:  "i64x2.sub",
	0xd5:  "i64x2.mul",
	0xd6:  "i64x2.eq",
	0xd7:  "i64x2.ne",
	0xd8:  "i64x2.lt_s",
	0xd9:  "i64x2.gt_s",
	0xda:  "i64x2.le_s",
	0xdb:  "i64x2.ge_s",
	0xdc:  "i64x2.extmul_low_i32x4_s",
	0xdd:  "i64x2.extmul_high_i32x4_s",
	0xde:  "i64x2.extmul_low_i32x4_u",
	0xdf:  "i64x2.extmul_high_i32x4_u",
	0xe0:  "f32x4.abs",
	0xe1:  "f32x4.neg",
	0xe3:  "f32x4.sqrt",
	0xe4:  "f32x4.add",
	0xe5:  "f32x4.sub",
	0xe6:  "f32x4.mul",
	0xe7:  "f32x4.div",
	0xe8:  "f32x4.min",
	0xe9:  "f32x4.max",
	0xea:  "f32x4.pmin",
	0xeb:  "f32x4.pmax",
	0xec:  "f64x2.abs",
	0xed:  "f64x2.neg",
	0xef:  "f64x2.sqrt",
	0xf0:  "f64x2.add",
	0xf1:  "f64x2.sub",
	0xf2:  "f64x2.mul",
	0xf3:  "f64x2.div",
	0xf4:  "f64x2.min",
	0xf5:  "f64x2.max",
	0xf6:  "f64x2.pmin",
	0xf7:  "f64x2.pmax",
	0xf8:  "i32x4.trunc_sat_f32x4_s",
	0xf9:  "i32x4.trunc_sat_f32x4_u",
	0xfa:  "f32x4.convert_i32x4_s",
	0xfb:  "f32x4.convert_i32x4_u",
	0xfc:  "i32x4.trunc_sat_f64x2_s_zero",
	0xfd:  "i32x4.trunc_sat_f64x2_u_zero",
	0xfe:  "f64x2.convert_low_i32x4_s",
	0xff:  "f64x2.convert_low_i32x4_u",
	0x100: "i8x16.relaxed_swizzle",
	0x101: "i32x4.relaxed_trunc_f32x4_s",
	0x102: "i32x4.relaxed_trunc_f32x4_u",
	0x103: "i32x4.relaxed_trunc_f64x2_s_zero",
	0x104: "i32x4.relaxed_trunc_f64x2_u_zero",
	0x105: "f32x4.relaxed_madd",
	0x106: "f32x4.relaxed_nmadd",
	0x107: "f64x2.relaxed_madd",
	0x108: "f64x2.relaxed_nmadd",
	0x109: "i8x16.relaxed_laneselect",
	0x10a: "i16x8.relaxed_laneselect",
	0x10b: "i32x4.relaxed_laneselect",
	0x10c: "i64x2.relaxed_laneselect",
	0x10d: "f32x4.relaxed_min",
	0x10e: "f32x4.relaxed_max",
	0x10f: "f64x2.relaxed_min",
	0x110: "f64x2.relaxed_max",
	0x111: "i16x8.relaxed_q15mulr_s",
	0x112: "i16x8.relaxed_dot_i8x16_i7x16_s",
	0x113: "i32x4.relaxed_dot_i8x16_i7x16_add_s",
	0x1f0: "simd.ext",
	0x200: "i8x16.shl_imm",
	0x201: "i8x16.shr_s_imm",
	0x202: "i8x16.shr_u_imm",
	0x203: "i16x8.shl_imm",
	0x204: "i16x8.shr_s_imm",
	0x205: "i16x8.shr_u_imm",
	0x206: "i32x4.shl_imm",
	0x207: "i32x4.shr_s_imm",
	0x208: "i32x4.shr_u_imm",
	0x209: "i64x2.shl_imm",
	0x20a: "i64x2.shr_s_imm",
	0x20b: "i64x2.shr_u_imm",
}

// simdShape classifies the 0xfd sub-opcodes by their immediates and
// operand/result types (0: not an instruction).
var simdShape = [0x114]uint8{
	0x0:   shLoad,
	0x1:   shLoad,
	0x2:   shLoad,
	0x3:   shLoad,
	0x4:   shLoad,
	0x5:   shLoad,
	0x6:   shLoad,
	0x7:   shLoad,
	0x8:   shLoad,
	0x9:   shLoad,
	0xa:   shLoad,
	0xb:   shStore,
	0xc:   shConst,
	0xd:   shShuffle,
	0xe:   shBinary,
	0xf:   shSplat,
	0x10:  shSplat,
	0x11:  shSplat,
	0x12:  shSplat,
	0x13:  shSplat,
	0x14:  shSplat,
	0x15:  shExtract,
	0x16:  shExtract,
	0x17:  shReplace,
	0x18:  shExtract,
	0x19:  shExtract,
	0x1a:  shReplace,
	0x1b:  shExtract,
	0x1c:  shReplace,
	0x1d:  shExtract,
	0x1e:  shReplace,
	0x1f:  shExtract,
	0x20:  shReplace,
	0x21:  shExtract,
	0x22:  shReplace,
	0x23:  shBinary,
	0x24:  shBinary,
	0x25:  shBinary,
	0x26:  shBinary,
	0x27:  shBinary,
	0x28:  shBinary,
	0x29:  shBinary,
	0x2a:  shBinary,
	0x2b:  shBinary,
	0x2c:  shBinary,
	0x2d:  shBinary,
	0x2e:  shBinary,
	0x2f:  shBinary,
	0x30:  shBinary,
	0x31:  shBinary,
	0x32:  shBinary,
	0x33:  shBinary,
	0x34:  shBinary,
	0x35:  shBinary,
	0x36:  shBinary,
	0x37:  shBinary,
	0x38:  shBinary,
	0x39:  shBinary,
	0x3a:  shBinary,
	0x3b:  shBinary,
	0x3c:  shBinary,
	0x3d:  shBinary,
	0x3e:  shBinary,
	0x3f:  shBinary,
	0x40:  shBinary,
	0x41:  shBinary,
	0x42:  shBinary,
	0x43:  shBinary,
	0x44:  shBinary,
	0x45:  shBinary,
	0x46:  shBinary,
	0x47:  shBinary,
	0x48:  shBinary,
	0x49:  shBinary,
	0x4a:  shBinary,
	0x4b:  shBinary,
	0x4c:  shBinary,
	0x4d:  shUnary,
	0x4e:  shBinary,
	0x4f:  shBinary,
	0x50:  shBinary,
	0x51:  shBinary,
	0x52:  shTernary,
	0x53:  shTest,
	0x54:  shLoadLane,
	0x55:  shLoadLane,
	0x56:  shLoadLane,
	0x57:  shLoadLane,
	0x58:  shStoreLane,
	0x59:  shStoreLane,
	0x5a:  shStoreLane,
	0x5b:  shStoreLane,
	0x5c:  shLoad,
	0x5d:  shLoad,
	0x5e:  shUnary,
	0x5f:  shUnary,
	0x60:  shUnary,
	0x61:  shUnary,
	0x62:  shUnary,
	0x63:  shTest,
	0x64:  shTest,
	0x65:  shBinary,
	0x66:  shBinary,
	0x67:  shUnary,
	0x68:  shUnary,
	0x69:  shUnary,
	0x6a:  shUnary,
	0x6b:  shShift,
	0x6c:  shShift,
	0x6d:  shShift,
	0x6e:  shBinary,
	0x6f:  shBinary,
	0x70:  shBinary,
	0x71:  shBinary,
	0x72:  shBinary,
	0x73:  shBinary,
	0x74:  shUnary,
	0x75:  shUnary,
	0x76:  shBinary,
	0x77:  shBinary,
	0x78:  shBinary,
	0x79:  shBinary,
	0x7a:  shUnary,
	0x7b:  shBinary,
	0x7c:  shUnary,
	0x7d:  shUnary,
	0x7e:  shUnary,
	0x7f:  shUnary,
	0x80:  shUnary,
	0x81:  shUnary,
	0x82:  shBinary,
	0x83:  shTest,
	0x84:  shTest,
	0x85:  shBinary,
	0x86:  shBinary,
	0x87:  shUnary,
	0x88:  shUnary,
	0x89:  shUnary,
	0x8a:  shUnary,
	0x8b:  shShift,
	0x8c:  shShift,
	0x8d:  shShift,
	0x8e:  shBinary,
	0x8f:  shBinary,
	0x90:  shBinary,
	0x91:  shBinary,
	0x92:  shBinary,
	0x93:  shBinary,
	0x94:  shUnary,
	0x95:  shBinary,
	0x96:  shBinary,
	0x97:  shBinary,
	0x98:  shBinary,
	0x99:  shBinary,
	0x9b:  shBinary,
	0x9c:  shBinary,
	0x9d:  shBinary,
	0x9e:  shBinary,
	0x9f:  shBinary,
	0xa0:  shUnary,
	0xa1:  shUnary,
	0xa3:  shTest,
	0xa4:  shTest,
	0xa7:  shUnary,
	0xa8:  shUnary,
	0xa9:  shUnary,
	0xaa:  shUnary,
	0xab:  shShift,
	0xac:  shShift,
	0xad:  shShift,
	0xae:  shBinary,
	0xb1:  shBinary,
	0xb5:  shBinary,
	0xb6:  shBinary,
	0xb7:  shBinary,
	0xb8:  shBinary,
	0xb9:  shBinary,
	0xba:  shBinary,
	0xbc:  shBinary,
	0xbd:  shBinary,
	0xbe:  shBinary,
	0xbf:  shBinary,
	0xc0:  shUnary,
	0xc1:  shUnary,
	0xc3:  shTest,
	0xc4:  shTest,
	0xc7:  shUnary,
	0xc8:  shUnary,
	0xc9:  shUnary,
	0xca:  shUnary,
	0xcb:  shShift,
	0xcc:  shShift,
	0xcd:  shShift,
	0xce:  shBinary,
	0xd1:  shBinary,
	0xd5:  shBinary,
	0xd6:  shBinary,
	0xd7:  shBinary,
	0xd8:  shBinary,
	0xd9:  shBinary,
	0xda:  shBinary,
	0xdb:  shBinary,
	0xdc:  shBinary,
	0xdd:  shBinary,
	0xde:  shBinary,
	0xdf:  shBinary,
	0xe0:  shUnary,
	0xe1:  shUnary,
	0xe3:  shUnary,
	0xe4:  shBinary,
	0xe5:  shBinary,
	0xe6:  shBinary,
	0xe7:  shBinary,
	0xe8:  shBinary,
	0xe9:  shBinary,
	0xea:  shBinary,
	0xeb:  shBinary,
	0xec:  shUnary,
	0xed:  shUnary,
	0xef:  shUnary,
	0xf0:  shBinary,
	0xf1:  shBinary,
	0xf2:  shBinary,
	0xf3:  shBinary,
	0xf4:  shBinary,
	0xf5:  shBinary,
	0xf6:  shBinary,
	0xf7:  shBinary,
	0xf8:  shUnary,
	0xf9:  shUnary,
	0xfa:  shUnary,
	0xfb:  shUnary,
	0xfc:  shUnary,
	0xfd:  shUnary,
	0xfe:  shUnary,
	0xff:  shUnary,
	0x100: shBinary,
	0x101: shUnary,
	0x102: shUnary,
	0x103: shUnary,
	0x104: shUnary,
	0x105: shTernary,
	0x106: shTernary,
	0x107: shTernary,
	0x108: shTernary,
	0x109: shTernary,
	0x10a: shTernary,
	0x10b: shTernary,
	0x10c: shTernary,
	0x10d: shBinary,
	0x10e: shBinary,
	0x10f: shBinary,
	0x110: shBinary,
	0x111: shBinary,
	0x112: shBinary,
	0x113: shTernary,
}
