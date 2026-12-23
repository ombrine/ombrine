package h264syntax

import "math"

// pocState is the decoding-order state the picture order count process
// (8.2.1) carries from picture to picture.
type pocState struct {
	// Type 0: from the previous reference picture.
	prevMsb, prevLsb int64
	// Types 1 and 2: from the previous picture.
	prevFrameNumOffset int64
	prevFrameNum       int
}

// pocInput describes the picture whose POC is derived.
type pocInput struct {
	idr         bool
	refIdc      int
	frameNum    int
	field       bool
	bottom      bool
	lsb         int
	deltaBottom int32
	delta       [2]int32
}

// pocResult is the outcome for one picture.
type pocResult struct {
	top, bottom    int32
	msb            int64 // PicOrderCntMsb (type 0)
	frameNumOffset int64 // FrameNumOffset (types 1, 2)
}

func fitsInt32(v int64) bool { return v >= math.MinInt32 && v <= math.MaxInt32 }

// mulCheck returns a*b, or ok=false on int64 overflow.
func mulCheck(a, b int64) (int64, bool) {
	if a == 0 || b == 0 {
		return 0, true
	}
	c := a * b
	if c/b != a || (a == -1 && b == math.MinInt64) || (b == -1 && a == math.MinInt64) {
		return 0, false
	}
	return c, true
}

// compute derives TopFieldOrderCnt and BottomFieldOrderCnt (8.2.1.1 to
// 8.2.1.3). It does not change st; see update.
func (st *pocState) compute(sps *SPS, in pocInput) (pocResult, error) {
	var res pocResult
	var top, bot int64
	switch sps.PicOrderCntType {
	case 0:
		prevMsb, prevLsb := st.prevMsb, st.prevLsb
		if in.idr {
			prevMsb, prevLsb = 0, 0
		}
		maxLsb := int64(1) << uint(sps.Log2MaxPOCLsb)
		lsb := int64(in.lsb)
		msb := prevMsb
		if lsb < prevLsb && prevLsb-lsb >= maxLsb/2 {
			msb = prevMsb + maxLsb
		} else if lsb > prevLsb && lsb-prevLsb > maxLsb/2 {
			msb = prevMsb - maxLsb
		}
		res.msb = msb
		if !in.field {
			top = msb + lsb
			bot = top + int64(in.deltaBottom)
		} else if !in.bottom {
			top = msb + lsb
		} else {
			bot = msb + lsb
		}
	case 1, 2:
		maxFrameNum := int64(sps.MaxFrameNum())
		var off int64
		if !in.idr {
			off = st.prevFrameNumOffset
			if st.prevFrameNum > in.frameNum {
				off += maxFrameNum
			}
		}
		res.frameNumOffset = off
		if sps.PicOrderCntType == 2 {
			var t int64
			if !in.idr {
				t = 2 * (off + int64(in.frameNum))
				if in.refIdc == 0 {
					t--
				}
			}
			top, bot = t, t
			break
		}
		var abs int64
		if sps.NumRefFramesInPOCCycle != 0 {
			abs = off + int64(in.frameNum)
		}
		if in.refIdc == 0 && abs > 0 {
			abs--
		}
		var expected int64
		if abs > 0 {
			n := int64(sps.NumRefFramesInPOCCycle)
			cycleCnt := (abs - 1) / n
			inCycle := int((abs - 1) % n)
			var ok bool
			expected, ok = mulCheck(cycleCnt, sps.ExpectedDeltaPerPOCCycle)
			if !ok {
				return res, corruptf("picture order count overflow")
			}
			for i := 0; i <= inCycle; i++ {
				expected += int64(sps.OffsetForRefFrame[i])
			}
		}
		if in.refIdc == 0 {
			expected += int64(sps.OffsetForNonRefPic)
		}
		if !in.field {
			top = expected + int64(in.delta[0])
			bot = top + int64(sps.OffsetForTopToBottomField) + int64(in.delta[1])
		} else if !in.bottom {
			top = expected + int64(in.delta[0])
		} else {
			bot = expected + int64(sps.OffsetForTopToBottomField) + int64(in.delta[0])
		}
	}
	if !fitsInt32(top) || !fitsInt32(bot) {
		return res, corruptf("picture order count out of range")
	}
	res.top, res.bottom = int32(top), int32(bot)
	return res, nil
}

// update advances the state past a decoded picture. mmco5 reports a
// memory_management_control_operation 5 in the picture; topAfter is its
// TopFieldOrderCnt after the mmco5 reset (8.2.1).
func (st *pocState) update(sps *SPS, in pocInput, res pocResult, mmco5 bool, topAfter int32) {
	if in.refIdc != 0 {
		if mmco5 {
			st.prevMsb = 0
			if in.field && in.bottom {
				st.prevLsb = 0
			} else {
				st.prevLsb = int64(topAfter)
			}
		} else {
			st.prevMsb = res.msb
			st.prevLsb = int64(in.lsb)
		}
	}
	if mmco5 {
		st.prevFrameNumOffset = 0
		st.prevFrameNum = 0
	} else {
		st.prevFrameNumOffset = res.frameNumOffset
		st.prevFrameNum = in.frameNum
	}
}

// reset clears the state (start of stream, new sequence).
func (st *pocState) reset() { *st = pocState{} }
