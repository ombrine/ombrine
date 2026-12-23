package aac

// filterbank holds the IMDCTs and windows for one frame length.
type filterbank struct {
	frameLen int // 1024 or 960
	short    int // frameLen/8
	long     *imdct
	shortT   *imdct
	win      [2][]float32 // long rising halves: [0] sine, [1] KBD
	winS     [2][]float32
	buf      []float32 // 2*frameLen
	tmp      []float32 // 2*frameLen
	sbuf     []float32 // 2*short
}

func newFilterbank(frameLen int) *filterbank {
	f := &filterbank{frameLen: frameLen, short: frameLen / 8}
	// Spectral values are on the 16-bit PCM scale; the spec IMDCT has a
	// 2/N factor.
	f.long = newIMDCT(2*frameLen, 2.0/float64(2*frameLen))
	f.shortT = newIMDCT(2*f.short, 2.0/float64(2*f.short))
	if frameLen == 1024 {
		f.win = [2][]float32{sineLong, kbdLong}
		f.winS = [2][]float32{sineShort, kbdShort}
	} else {
		f.win = [2][]float32{sineLong960, kbdLong960}
		f.winS = [2][]float32{sineShort120, kbdShort120}
	}
	f.buf = make([]float32, 2*frameLen)
	f.tmp = make([]float32, 2*frameLen)
	f.sbuf = make([]float32, 2*f.short)
	return f
}

// synth runs the inverse transform, windowing and overlap-add of one
// channel: out receives frameLen samples, overlap is the channel's saved
// second half (updated). prevShape is the window shape of the previous
// frame.
func (f *filterbank) synth(out, overlap, coef []float32, info *icsInfo, prevShape int) {
	n := f.frameLen
	sl := f.short
	z := (n - sl) / 2
	out = out[:n]
	overlap = overlap[:n]
	wPrevL := f.win[prevShape]
	wCurL := f.win[info.windowShape]
	wPrevS := f.winS[prevShape]
	wCurS := f.winS[info.windowShape]
	buf := f.buf
	switch info.windowSequence {
	case onlyLong, longStart, longStop:
		f.long.transform(buf, coef[:n])
		if info.windowSequence == longStop {
			for i := 0; i < z; i++ {
				out[i] = overlap[i]
			}
			for i := 0; i < sl; i++ {
				out[z+i] = overlap[z+i] + buf[z+i]*wPrevS[i]
			}
			for i := z + sl; i < n; i++ {
				out[i] = overlap[i] + buf[i]
			}
		} else {
			for i := 0; i < n; i++ {
				out[i] = overlap[i] + buf[i]*wPrevL[i]
			}
		}
		if info.windowSequence == longStart {
			for i := 0; i < z; i++ {
				overlap[i] = buf[n+i]
			}
			for i := 0; i < sl; i++ {
				overlap[z+i] = buf[n+z+i] * wCurS[sl-1-i]
			}
			for i := z + sl; i < n; i++ {
				overlap[i] = 0
			}
		} else {
			for i := 0; i < n; i++ {
				overlap[i] = buf[n+i] * wCurL[n-1-i]
			}
		}
	case eightShort:
		tmp := f.tmp
		for i := range tmp {
			tmp[i] = 0
		}
		sb := f.sbuf
		for w := 0; w < 8; w++ {
			f.shortT.transform(sb, coef[w*sl:(w+1)*sl])
			wl := wCurS
			if w == 0 {
				wl = wPrevS
			}
			o := tmp[z+w*sl:]
			for i := 0; i < sl; i++ {
				o[i] += sb[i] * wl[i]
				o[sl+i] += sb[sl+i] * wCurS[sl-1-i]
			}
		}
		for i := 0; i < n; i++ {
			out[i] = overlap[i] + tmp[i]
			overlap[i] = tmp[n+i]
		}
	}
}
