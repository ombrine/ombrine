package mp3

// Polyphase synthesis filterbank (minimp3's mp3d_DCT_II / mp3d_synth).

var gSec = [24]float32{
	10.19000816, 0.50060302, 0.50241929, 3.40760851, 0.50547093, 0.52249861, 2.05778098, 0.51544732, 0.56694406, 1.48416460, 0.53104258, 0.64682180,
	1.16943991, 0.55310392, 0.78815460, 0.97256821, 0.58293498, 1.06067765, 0.83934963, 0.62250412, 1.72244716, 0.74453628, 0.67480832, 5.10114861,
}

// dctII transforms n columns of the 32x18 subband matrix in place.
func dctII(grbuf []float32, n int) {
	grbuf = grbuf[:576]
	for k := 0; k < n; k++ {
		var t [4][8]float32
		for i := 0; i < 8; i++ {
			x0 := grbuf[k+i*18]
			x1 := grbuf[k+(15-i)*18]
			x2 := grbuf[k+(16+i)*18]
			x3 := grbuf[k+(31-i)*18]
			t0 := x0 + x3
			t1 := x1 + x2
			t2 := (x1 - x2) * gSec[3*i+0]
			t3 := (x0 - x3) * gSec[3*i+1]
			t[0][i] = t0 + t1
			t[1][i] = (t0 - t1) * gSec[3*i+2]
			t[2][i] = t3 + t2
			t[3][i] = (t3 - t2) * gSec[3*i+2]
		}
		for i := 0; i < 4; i++ {
			x := &t[i]
			x0, x1, x2, x3, x4, x5, x6, x7 := x[0], x[1], x[2], x[3], x[4], x[5], x[6], x[7]
			xt := x0 - x7
			x0 += x7
			x7 = x1 - x6
			x1 += x6
			x6 = x2 - x5
			x2 += x5
			x5 = x3 - x4
			x3 += x4
			x4 = x0 - x3
			x0 += x3
			x3 = x1 - x2
			x1 += x2
			x[0] = x0 + x1
			x[4] = (x0 - x1) * 0.70710677
			x5 = x5 + x6
			x6 = (x6 + x7) * 0.70710677
			x7 = x7 + xt
			x3 = (x3 + x4) * 0.70710677
			x5 -= x7 * 0.198912367
			x7 += x5 * 0.382683432
			x5 -= x7 * 0.198912367
			x0 = xt - x6
			xt += x6
			x[1] = (xt + x7) * 0.50979561
			x[2] = (x4 + x3) * 0.54119611
			x[3] = (x0 - x5) * 0.60134488
			x[5] = (x0 + x5) * 0.89997619
			x[6] = (x4 - x3) * 1.30656302
			x[7] = (xt - x7) * 2.56291556
		}
		y := k
		for i := 0; i < 7; i++ {
			grbuf[y+0*18] = t[0][i]
			grbuf[y+1*18] = t[2][i] + t[3][i] + t[3][i+1]
			grbuf[y+2*18] = t[1][i] + t[1][i+1]
			grbuf[y+3*18] = t[2][i+1] + t[3][i] + t[3][i+1]
			y += 4 * 18
		}
		grbuf[y+0*18] = t[0][7]
		grbuf[y+1*18] = t[2][7] + t[3][7]
		grbuf[y+2*18] = t[1][7]
		grbuf[y+3*18] = t[3][7]
	}
}

const pcmScale = 1.0 / 32768

func synthPair(pcm []float32, d, nch int, z []float32, zi int) {
	a := (z[zi+14*64] - z[zi]) * 29
	a += (z[zi+1*64] + z[zi+13*64]) * 213
	a += (z[zi+12*64] - z[zi+2*64]) * 459
	a += (z[zi+3*64] + z[zi+11*64]) * 2037
	a += (z[zi+10*64] - z[zi+4*64]) * 5153
	a += (z[zi+5*64] + z[zi+9*64]) * 6574
	a += (z[zi+8*64] - z[zi+6*64]) * 37489
	a += z[zi+7*64] * 75038
	pcm[d] = a * pcmScale

	zi += 2
	a = z[zi+14*64] * 104
	a += z[zi+12*64] * 1567
	a += z[zi+10*64] * 9727
	a += z[zi+8*64] * 64019
	a += z[zi+6*64] * -9975
	a += z[zi+4*64] * -45
	a += z[zi+2*64] * 146
	a += z[zi+0*64] * -5
	pcm[d+16*nch] = a * pcmScale
}

// synth produces 64 samples per channel from two subband columns. xl/xr
// start at the column; dl is the output index of the left channel; lb the
// lins base.
func synth(xl, xr []float32, pcm []float32, dl, nch int, lins []float32, lb int) {
	dr := dl + nch - 1
	zb := lb + 15*64
	z := lins
	z[zb+4*15] = xl[18*16]
	z[zb+4*15+1] = xr[18*16]
	z[zb+4*15+2] = xl[0]
	z[zb+4*15+3] = xr[0]

	z[zb+4*31] = xl[1+18*16]
	z[zb+4*31+1] = xr[1+18*16]
	z[zb+4*31+2] = xl[1]
	z[zb+4*31+3] = xr[1]

	synthPair(pcm, dr, nch, z, lb+4*15+1)
	synthPair(pcm, dr+32*nch, nch, z, lb+4*15+64+1)
	synthPair(pcm, dl, nch, z, lb+4*15)
	synthPair(pcm, dl+32*nch, nch, z, lb+4*15+64)

	wi := 0
	for i := 14; i >= 0; i-- {
		z[zb+4*i] = xl[18*(31-i)]
		z[zb+4*i+1] = xr[18*(31-i)]
		z[zb+4*i+2] = xl[1+18*(31-i)]
		z[zb+4*i+3] = xr[1+18*(31-i)]
		z[zb+4*(i+16)] = xl[1+18*(1+i)]
		z[zb+4*(i+16)+1] = xr[1+18*(1+i)]
		z[zb+4*(i-16)+2] = xl[18*(1+i)]
		z[zb+4*(i-16)+3] = xr[18*(1+i)]

		var a, b [4]float32
		for k := 0; k < 8; k++ {
			w0 := gWin[wi]
			w1 := gWin[wi+1]
			wi += 2
			vz := z[zb+4*i-k*64 : zb+4*i-k*64+4]
			vy := z[zb+4*i-(15-k)*64 : zb+4*i-(15-k)*64+4]
			switch {
			case k == 0:
				for j := 0; j < 4; j++ {
					b[j] = vz[j]*w1 + vy[j]*w0
					a[j] = vz[j]*w0 - vy[j]*w1
				}
			case k&1 == 0:
				for j := 0; j < 4; j++ {
					b[j] += vz[j]*w1 + vy[j]*w0
					a[j] += vz[j]*w0 - vy[j]*w1
				}
			default:
				for j := 0; j < 4; j++ {
					b[j] += vz[j]*w1 + vy[j]*w0
					a[j] += vy[j]*w1 - vz[j]*w0
				}
			}
		}
		pcm[dr+(15-i)*nch] = a[1] * pcmScale
		pcm[dr+(17+i)*nch] = b[1] * pcmScale
		pcm[dl+(15-i)*nch] = a[0] * pcmScale
		pcm[dl+(17+i)*nch] = b[0] * pcmScale
		pcm[dr+(47-i)*nch] = a[3] * pcmScale
		pcm[dr+(49+i)*nch] = b[3] * pcmScale
		pcm[dl+(47-i)*nch] = a[2] * pcmScale
		pcm[dl+(49+i)*nch] = b[2] * pcmScale
	}
}

// synthGranule runs the filterbank over nbands subband sample rows of
// grbuf (2x576) and writes 32*nbands samples per channel at pcm[off:].
func synthGranule(qmf []float32, grbuf []float32, nbands, nch int, pcm []float32, off int, lins []float32) {
	for i := 0; i < nch; i++ {
		dctII(grbuf[576*i:], nbands)
	}
	copy(lins[:15*64], qmf[:15*64])
	clear(lins[15*64 : 15*64+64*nbands])
	for i := 0; i < nbands; i += 2 {
		synth(grbuf[i:], grbuf[576*(nch-1)+i:], pcm, off+32*nch*i, nch, lins, i*64)
	}
	if nch == 1 {
		for i := 0; i < 15*64; i += 2 {
			qmf[i] = lins[nbands*64+i]
		}
	} else {
		copy(qmf[:15*64], lins[nbands*64:nbands*64+15*64])
	}
}
