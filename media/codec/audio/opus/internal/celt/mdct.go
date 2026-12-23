// Inverse MDCT over a mixed-radix complex FFT: a port of libopus
// celt/mdct.c (clt_mdct_backward_c) and celt/kiss_fft.c (opus_fft_impl),
// float build, with the static 48 kHz tables.
//
// Copyright (c) 2003-2004 Mark Borgerding
// Copyright (c) 2007-2008 CSIRO
// Copyright (c) 2007-2011 Xiph.Org Foundation
// Redistribution and use in source and binary forms, with or without
// modification, are permitted under the terms of the 3-clause BSD licence
// of libopus (see the package documentation of media/codec/audio/opus).

package celt

type cpx struct{ r, i float32 }

type fftState struct {
	nfft    int
	shift   int
	factors []int
	bitrev  []int16
}

var fftTw [480]cpx

var fftStates = [4]fftState{
	{480, -1, []int{5, 96, 3, 32, 4, 8, 2, 4, 4, 1}, fftBitrev480[:]},
	{240, 1, []int{5, 48, 3, 16, 4, 4, 4, 1}, fftBitrev240[:]},
	{120, 2, []int{5, 24, 3, 8, 2, 4, 4, 1}, fftBitrev120[:]},
	{60, 3, []int{5, 12, 3, 4, 4, 1}, fftBitrev60[:]},
}

func init() {
	for i := range fftTw {
		fftTw[i] = cpx{fftTwiddles48000[2*i], fftTwiddles48000[2*i+1]}
	}
}

func kfBfly2(f []cpx, m, n int) {
	const tw = float32(0.7071067812)
	_ = m // always 4 in the static mode
	for i := 0; i < n; i++ {
		fo := f[8*i : 8*i+8]
		var t cpx
		t = fo[4]
		fo[4] = cpx{fo[0].r - t.r, fo[0].i - t.i}
		fo[0].r += t.r
		fo[0].i += t.i
		t.r = (fo[5].r + fo[5].i) * tw
		t.i = (fo[5].i - fo[5].r) * tw
		fo[5] = cpx{fo[1].r - t.r, fo[1].i - t.i}
		fo[1].r += t.r
		fo[1].i += t.i
		t.r = fo[6].i
		t.i = -fo[6].r
		fo[6] = cpx{fo[2].r - t.r, fo[2].i - t.i}
		fo[2].r += t.r
		fo[2].i += t.i
		t.r = (fo[7].i - fo[7].r) * tw
		t.i = -(fo[7].i + fo[7].r) * tw
		fo[7] = cpx{fo[3].r - t.r, fo[3].i - t.i}
		fo[3].r += t.r
		fo[3].i += t.i
	}
}

func cmul(a, b cpx) cpx {
	return cpx{a.r*b.r - a.i*b.i, a.r*b.i + a.i*b.r}
}

func kfBfly4(f []cpx, fstride int, m, n, mm int) {
	if m == 1 {
		for i := 0; i < n; i++ {
			fo := f[4*i : 4*i+4]
			s0 := cpx{fo[0].r - fo[2].r, fo[0].i - fo[2].i}
			fo[0].r += fo[2].r
			fo[0].i += fo[2].i
			s1 := cpx{fo[1].r + fo[3].r, fo[1].i + fo[3].i}
			fo[2] = cpx{fo[0].r - s1.r, fo[0].i - s1.i}
			fo[0].r += s1.r
			fo[0].i += s1.i
			s1 = cpx{fo[1].r - fo[3].r, fo[1].i - fo[3].i}
			fo[1].r = s0.r + s1.i
			fo[1].i = s0.i - s1.r
			fo[3].r = s0.r - s1.i
			fo[3].i = s0.i + s1.r
		}
		return
	}
	m2 := 2 * m
	m3 := 3 * m
	for i := 0; i < n; i++ {
		base := i * mm
		fo := f[base : base+4*m]
		tw1, tw2, tw3 := 0, 0, 0
		for j := 0; j < m; j++ {
			s0 := cmul(fo[j+m], fftTw[tw1])
			s1 := cmul(fo[j+m2], fftTw[tw2])
			s2 := cmul(fo[j+m3], fftTw[tw3])
			s5 := cpx{fo[j].r - s1.r, fo[j].i - s1.i}
			fo[j].r += s1.r
			fo[j].i += s1.i
			s3 := cpx{s0.r + s2.r, s0.i + s2.i}
			s4 := cpx{s0.r - s2.r, s0.i - s2.i}
			fo[j+m2] = cpx{fo[j].r - s3.r, fo[j].i - s3.i}
			tw1 += fstride
			tw2 += fstride * 2
			tw3 += fstride * 3
			fo[j].r += s3.r
			fo[j].i += s3.i
			fo[j+m].r = s5.r + s4.i
			fo[j+m].i = s5.i - s4.r
			fo[j+m3].r = s5.r - s4.i
			fo[j+m3].i = s5.i + s4.r
		}
	}
}

func kfBfly3(f []cpx, fstride int, m, n, mm int) {
	m2 := 2 * m
	epi3 := fftTw[fstride*m]
	for i := 0; i < n; i++ {
		base := i * mm
		fo := f[base : base+3*m]
		tw1, tw2 := 0, 0
		for k := 0; k < m; k++ {
			s1 := cmul(fo[k+m], fftTw[tw1])
			s2 := cmul(fo[k+m2], fftTw[tw2])
			s3 := cpx{s1.r + s2.r, s1.i + s2.i}
			s0 := cpx{s1.r - s2.r, s1.i - s2.i}
			tw1 += fstride
			tw2 += fstride * 2
			fo[k+m].r = fo[k].r - s3.r*.5
			fo[k+m].i = fo[k].i - s3.i*.5
			s0.r *= epi3.i
			s0.i *= epi3.i
			fo[k].r += s3.r
			fo[k].i += s3.i
			fo[k+m2].r = fo[k+m].r + s0.i
			fo[k+m2].i = fo[k+m].i - s0.r
			fo[k+m].r -= s0.i
			fo[k+m].i += s0.r
		}
	}
}

func kfBfly5(f []cpx, fstride int, m, n, mm int) {
	ya := fftTw[fstride*m]
	yb := fftTw[fstride*2*m]
	for i := 0; i < n; i++ {
		base := i * mm
		fo := f[base : base+5*m]
		for u := 0; u < m; u++ {
			s0 := fo[u]
			s1 := cmul(fo[u+m], fftTw[u*fstride])
			s2 := cmul(fo[u+2*m], fftTw[2*u*fstride])
			s3 := cmul(fo[u+3*m], fftTw[3*u*fstride])
			s4 := cmul(fo[u+4*m], fftTw[4*u*fstride])
			s7 := cpx{s1.r + s4.r, s1.i + s4.i}
			s10 := cpx{s1.r - s4.r, s1.i - s4.i}
			s8 := cpx{s2.r + s3.r, s2.i + s3.i}
			s9 := cpx{s2.r - s3.r, s2.i - s3.i}
			fo[u].r = fo[u].r + (s7.r + s8.r)
			fo[u].i = fo[u].i + (s7.i + s8.i)
			var s5, s6, s11, s12 cpx
			s5.r = s0.r + (s7.r*ya.r + s8.r*yb.r)
			s5.i = s0.i + (s7.i*ya.r + s8.i*yb.r)
			s6.r = s10.i*ya.i + s9.i*yb.i
			s6.i = -(s10.r*ya.i + s9.r*yb.i)
			fo[u+m] = cpx{s5.r - s6.r, s5.i - s6.i}
			fo[u+4*m] = cpx{s5.r + s6.r, s5.i + s6.i}
			s11.r = s0.r + (s7.r*yb.r + s8.r*ya.r)
			s11.i = s0.i + (s7.i*yb.r + s8.i*ya.r)
			s12.r = s9.i*ya.i - s10.i*yb.i
			s12.i = s10.r*yb.i - s9.r*ya.i
			fo[u+2*m] = cpx{s11.r + s12.r, s11.i + s12.i}
			fo[u+3*m] = cpx{s11.r - s12.r, s11.i - s12.i}
		}
	}
}

// fftImpl is opus_fft_impl: an unscaled forward FFT of fout (already in
// bit-reversed order).
func fftImpl(st *fftState, fout []cpx) {
	var fstride [8]int
	shift := max(st.shift, 0)
	fstride[0] = 1
	l := 0
	for {
		p := st.factors[2*l]
		m := st.factors[2*l+1]
		fstride[l+1] = fstride[l] * p
		l++
		if m == 1 {
			break
		}
	}
	m := st.factors[2*l-1]
	for i := l - 1; i >= 0; i-- {
		m2 := 1
		if i != 0 {
			m2 = st.factors[2*i-1]
		}
		switch st.factors[2*i] {
		case 2:
			kfBfly2(fout, m, fstride[i])
		case 4:
			kfBfly4(fout, fstride[i]<<shift, m, fstride[i], m2)
		case 3:
			kfBfly3(fout, fstride[i]<<shift, m, fstride[i], m2)
		case 5:
			kfBfly5(fout, fstride[i]<<shift, m, fstride[i], m2)
		}
		m = m2
	}
}

// imdct is clt_mdct_backward for the static 1920-point MDCT: in holds the
// coefficients at in[0], in[stride], ...; the output (with TDAC windowing
// against what out[0:overlap/2] already holds) goes to out. buf is FFT
// scratch of at least 480 entries.
func imdct(in []float32, out []float32, shift, stride int, buf []cpx) {
	n := 1920
	trig := mdctTwiddles960[:]
	for i := 0; i < shift; i++ {
		n >>= 1
		trig = trig[n:]
	}
	n2 := n >> 1
	n4 := n >> 2
	st := &fftStates[shift]
	f := buf[:n4]
	// Pre-rotate, storing in bit-reversed order (real and imaginary
	// swapped: an FFT stands in for the IFFT).
	bitrev := st.bitrev[:n4]
	xp1 := 0
	xp2 := stride * (n2 - 1)
	for i := 0; i < n4; i++ {
		rev := bitrev[i]
		x1 := in[xp1]
		x2 := in[xp2]
		yr := x2*trig[i] + x1*trig[n4+i]
		yi := x1*trig[i] - x2*trig[n4+i]
		f[rev] = cpx{yi, yr}
		xp1 += 2 * stride
		xp2 -= 2 * stride
	}
	fftImpl(st, f)
	// Post-rotate and de-shuffle from both ends.
	yp := out[overlap>>1 : overlap>>1+n2]
	for i := 0; i < (n4+1)>>1; i++ {
		j := n4 - 1 - i
		re := f[i].i
		im := f[i].r
		t0 := trig[i]
		t1 := trig[n4+i]
		yr := re*t0 + im*t1
		yi := re*t1 - im*t0
		re2 := f[j].i
		im2 := f[j].r
		yp[2*i] = yr
		yp[2*j+1] = yi
		t0 = trig[n4-i-1]
		t1 = trig[n2-i-1]
		yr = re2*t0 + im2*t1
		yi = re2*t1 - im2*t0
		yp[2*j] = yr
		yp[2*i+1] = yi
	}
	// Mirror on both sides for TDAC.
	w := window120[:]
	for i := 0; i < overlap/2; i++ {
		x1 := out[overlap-1-i]
		x2 := out[i]
		out[i] = w[overlap-1-i]*x2 - w[i]*x1
		out[overlap-1-i] = w[i]*x2 + w[overlap-1-i]*x1
	}
}
