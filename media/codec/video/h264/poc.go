package h264

// pocState computes picture order counts (8.2.1) across pictures. Values
// are int64 so hostile frame_num/offset sequences cannot overflow.
type pocState struct {
	prevMsb, prevLsb   int64
	prevFrameNumOffset int64
	prevFrameNum       int
	prevMMCO5          bool
	prevBottomField    bool
	prevTopPOC         int64 // tempPicOrderCnt after an MMCO 5
	valid              bool
}

func hasMMCO5(h *SliceHeader) bool {
	for _, m := range h.MMCO {
		if m.Op == 5 {
			return true
		}
	}
	return false
}

// compute returns the POC of the picture (for a frame min(top, bottom))
// and updates the state.
func (st *pocState) compute(s *SPS, h *SliceHeader) int64 {
	maxFrameNum := int64(1) << s.Log2MaxFrameNum
	mmco5 := hasMMCO5(h)
	var top, bottom int64
	switch s.PicOrderCntType {
	case 0:
		var prevMsb, prevLsb int64
		switch {
		case h.IDR:
		case st.prevMMCO5:
			if !st.prevBottomField {
				prevLsb = st.prevTopPOC
			}
		default:
			prevMsb, prevLsb = st.prevMsb, st.prevLsb
		}
		maxLsb := int64(1) << s.Log2MaxPicOrderCntLsb
		lsb := int64(h.PicOrderCntLsb)
		msb := prevMsb
		if lsb < prevLsb && prevLsb-lsb >= maxLsb/2 {
			msb = prevMsb + maxLsb
		} else if lsb > prevLsb && lsb-prevLsb > maxLsb/2 {
			msb = prevMsb - maxLsb
		}
		if !h.FieldPic {
			top = msb + lsb
			bottom = top + int64(h.DeltaPicOrderCntBottom)
		} else if !h.BottomField {
			top = msb + lsb
			bottom = top
		} else {
			bottom = msb + lsb
			top = bottom
		}
		if h.NALRefIDC != 0 {
			st.prevMsb, st.prevLsb = msb, lsb
		}
	case 1, 2:
		var off int64
		if !h.IDR {
			prevOff := st.prevFrameNumOffset
			if st.prevMMCO5 {
				prevOff = 0
			}
			if st.prevFrameNum > h.FrameNum {
				off = prevOff + maxFrameNum
			} else {
				off = prevOff
			}
		}
		if s.PicOrderCntType == 2 {
			var t int64
			if !h.IDR {
				t = 2 * (off + int64(h.FrameNum))
				if h.NALRefIDC == 0 {
					t--
				}
			}
			top, bottom = t, t
		} else {
			n := int64(len(s.OffsetForRefFrame))
			var abs int64
			if n != 0 {
				abs = off + int64(h.FrameNum)
			}
			if h.NALRefIDC == 0 && abs > 0 {
				abs--
			}
			var expected int64
			if abs > 0 {
				var delta int64
				for _, o := range s.OffsetForRefFrame {
					delta += int64(o)
				}
				cycle := (abs - 1) / n
				inCycle := (abs - 1) % n
				expected = cycle * delta
				for i := int64(0); i <= inCycle; i++ {
					expected += int64(s.OffsetForRefFrame[i])
				}
			}
			if h.NALRefIDC == 0 {
				expected += int64(s.OffsetForNonRefPic)
			}
			if !h.FieldPic {
				top = expected + int64(h.DeltaPicOrderCnt[0])
				bottom = top + int64(s.OffsetForTopToBottomField) + int64(h.DeltaPicOrderCnt[1])
			} else if !h.BottomField {
				top = expected + int64(h.DeltaPicOrderCnt[0])
				bottom = top
			} else {
				bottom = expected + int64(s.OffsetForTopToBottomField) + int64(h.DeltaPicOrderCnt[0])
				top = bottom
			}
		}
		st.prevFrameNumOffset = off
	}
	poc := top
	if bottom < poc {
		poc = bottom
	}
	st.prevFrameNum = h.FrameNum
	st.prevMMCO5 = mmco5
	st.prevBottomField = h.FieldPic && h.BottomField
	if mmco5 {
		// After an MMCO 5 the picture's POCs are re-based (8.2.1):
		// tempPicOrderCnt = PicOrderCnt(CurrPic); TopFieldOrderCnt -= temp.
		st.prevTopPOC = top - poc
		st.prevFrameNum = 0
		if h.NALRefIDC != 0 {
			st.prevMsb = 0
		}
		poc = 0
	}
	st.valid = true
	return poc
}
