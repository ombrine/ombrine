// 8-lane kernels, mechanically generated from one template per pattern
// (edit freely but keep the 8-wide block shape).

package sir

import "math"

var _ = math.Floor

// Every row length is a multiple of 8; each loop body is one 8-wide
// block (the unit a SIMD back end would replace).

func kFAddVV(d []float32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = aa[0] + bb[0]
		dd[1] = aa[1] + bb[1]
		dd[2] = aa[2] + bb[2]
		dd[3] = aa[3] + bb[3]
		dd[4] = aa[4] + bb[4]
		dd[5] = aa[5] + bb[5]
		dd[6] = aa[6] + bb[6]
		dd[7] = aa[7] + bb[7]
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFAddVS(d []float32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = aa[0] + b
		dd[1] = aa[1] + b
		dd[2] = aa[2] + b
		dd[3] = aa[3] + b
		dd[4] = aa[4] + b
		dd[5] = aa[5] + b
		dd[6] = aa[6] + b
		dd[7] = aa[7] + b
		d, a = d[8:], a[8:]
	}
}

func kFSubVV(d []float32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = aa[0] - bb[0]
		dd[1] = aa[1] - bb[1]
		dd[2] = aa[2] - bb[2]
		dd[3] = aa[3] - bb[3]
		dd[4] = aa[4] - bb[4]
		dd[5] = aa[5] - bb[5]
		dd[6] = aa[6] - bb[6]
		dd[7] = aa[7] - bb[7]
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFSubVS(d []float32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = aa[0] - b
		dd[1] = aa[1] - b
		dd[2] = aa[2] - b
		dd[3] = aa[3] - b
		dd[4] = aa[4] - b
		dd[5] = aa[5] - b
		dd[6] = aa[6] - b
		dd[7] = aa[7] - b
		d, a = d[8:], a[8:]
	}
}

func kFMulVV(d []float32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = aa[0] * bb[0]
		dd[1] = aa[1] * bb[1]
		dd[2] = aa[2] * bb[2]
		dd[3] = aa[3] * bb[3]
		dd[4] = aa[4] * bb[4]
		dd[5] = aa[5] * bb[5]
		dd[6] = aa[6] * bb[6]
		dd[7] = aa[7] * bb[7]
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFMulVS(d []float32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = aa[0] * b
		dd[1] = aa[1] * b
		dd[2] = aa[2] * b
		dd[3] = aa[3] * b
		dd[4] = aa[4] * b
		dd[5] = aa[5] * b
		dd[6] = aa[6] * b
		dd[7] = aa[7] * b
		d, a = d[8:], a[8:]
	}
}

func kFDivVV(d []float32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = aa[0] / bb[0]
		dd[1] = aa[1] / bb[1]
		dd[2] = aa[2] / bb[2]
		dd[3] = aa[3] / bb[3]
		dd[4] = aa[4] / bb[4]
		dd[5] = aa[5] / bb[5]
		dd[6] = aa[6] / bb[6]
		dd[7] = aa[7] / bb[7]
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFDivVS(d []float32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = aa[0] / b
		dd[1] = aa[1] / b
		dd[2] = aa[2] / b
		dd[3] = aa[3] / b
		dd[4] = aa[4] / b
		dd[5] = aa[5] / b
		dd[6] = aa[6] / b
		dd[7] = aa[7] / b
		d, a = d[8:], a[8:]
	}
}

func kFMinVV(d []float32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = fminG(aa[0], bb[0])
		dd[1] = fminG(aa[1], bb[1])
		dd[2] = fminG(aa[2], bb[2])
		dd[3] = fminG(aa[3], bb[3])
		dd[4] = fminG(aa[4], bb[4])
		dd[5] = fminG(aa[5], bb[5])
		dd[6] = fminG(aa[6], bb[6])
		dd[7] = fminG(aa[7], bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFMinVS(d []float32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = fminG(aa[0], b)
		dd[1] = fminG(aa[1], b)
		dd[2] = fminG(aa[2], b)
		dd[3] = fminG(aa[3], b)
		dd[4] = fminG(aa[4], b)
		dd[5] = fminG(aa[5], b)
		dd[6] = fminG(aa[6], b)
		dd[7] = fminG(aa[7], b)
		d, a = d[8:], a[8:]
	}
}

func kFMaxVV(d []float32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = fmaxG(aa[0], bb[0])
		dd[1] = fmaxG(aa[1], bb[1])
		dd[2] = fmaxG(aa[2], bb[2])
		dd[3] = fmaxG(aa[3], bb[3])
		dd[4] = fmaxG(aa[4], bb[4])
		dd[5] = fmaxG(aa[5], bb[5])
		dd[6] = fmaxG(aa[6], bb[6])
		dd[7] = fmaxG(aa[7], bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFMaxVS(d []float32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = fmaxG(aa[0], b)
		dd[1] = fmaxG(aa[1], b)
		dd[2] = fmaxG(aa[2], b)
		dd[3] = fmaxG(aa[3], b)
		dd[4] = fmaxG(aa[4], b)
		dd[5] = fmaxG(aa[5], b)
		dd[6] = fmaxG(aa[6], b)
		dd[7] = fmaxG(aa[7], b)
		d, a = d[8:], a[8:]
	}
}

func kFSubSV(d []float32, a float32, b []float32) {
	for len(d) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		bb := (*[8]float32)(b)
		dd[0] = a - bb[0]
		dd[1] = a - bb[1]
		dd[2] = a - bb[2]
		dd[3] = a - bb[3]
		dd[4] = a - bb[4]
		dd[5] = a - bb[5]
		dd[6] = a - bb[6]
		dd[7] = a - bb[7]
		d, b = d[8:], b[8:]
	}
}

func kFMinSV(d []float32, a float32, b []float32) {
	for len(d) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		bb := (*[8]float32)(b)
		dd[0] = fminG(a, bb[0])
		dd[1] = fminG(a, bb[1])
		dd[2] = fminG(a, bb[2])
		dd[3] = fminG(a, bb[3])
		dd[4] = fminG(a, bb[4])
		dd[5] = fminG(a, bb[5])
		dd[6] = fminG(a, bb[6])
		dd[7] = fminG(a, bb[7])
		d, b = d[8:], b[8:]
	}
}

func kFMaxSV(d []float32, a float32, b []float32) {
	for len(d) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		bb := (*[8]float32)(b)
		dd[0] = fmaxG(a, bb[0])
		dd[1] = fmaxG(a, bb[1])
		dd[2] = fmaxG(a, bb[2])
		dd[3] = fmaxG(a, bb[3])
		dd[4] = fmaxG(a, bb[4])
		dd[5] = fmaxG(a, bb[5])
		dd[6] = fmaxG(a, bb[6])
		dd[7] = fmaxG(a, bb[7])
		d, b = d[8:], b[8:]
	}
}

func kFStepVV(d []float32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = fstepG(aa[0], bb[0])
		dd[1] = fstepG(aa[1], bb[1])
		dd[2] = fstepG(aa[2], bb[2])
		dd[3] = fstepG(aa[3], bb[3])
		dd[4] = fstepG(aa[4], bb[4])
		dd[5] = fstepG(aa[5], bb[5])
		dd[6] = fstepG(aa[6], bb[6])
		dd[7] = fstepG(aa[7], bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFMadVVV(d []float32, a []float32, b []float32, c []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 && len(c) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		cc := (*[8]float32)(c)
		dd[0] = float32(aa[0]*bb[0]) + cc[0]
		dd[1] = float32(aa[1]*bb[1]) + cc[1]
		dd[2] = float32(aa[2]*bb[2]) + cc[2]
		dd[3] = float32(aa[3]*bb[3]) + cc[3]
		dd[4] = float32(aa[4]*bb[4]) + cc[4]
		dd[5] = float32(aa[5]*bb[5]) + cc[5]
		dd[6] = float32(aa[6]*bb[6]) + cc[6]
		dd[7] = float32(aa[7]*bb[7]) + cc[7]
		d, a, b, c = d[8:], a[8:], b[8:], c[8:]
	}
}

func kFMadVSV(d []float32, a []float32, b float32, c []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(c) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		cc := (*[8]float32)(c)
		dd[0] = float32(aa[0]*b) + cc[0]
		dd[1] = float32(aa[1]*b) + cc[1]
		dd[2] = float32(aa[2]*b) + cc[2]
		dd[3] = float32(aa[3]*b) + cc[3]
		dd[4] = float32(aa[4]*b) + cc[4]
		dd[5] = float32(aa[5]*b) + cc[5]
		dd[6] = float32(aa[6]*b) + cc[6]
		dd[7] = float32(aa[7]*b) + cc[7]
		d, a, c = d[8:], a[8:], c[8:]
	}
}

func kFMadVVS(d []float32, a []float32, b []float32, c float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = float32(aa[0]*bb[0]) + c
		dd[1] = float32(aa[1]*bb[1]) + c
		dd[2] = float32(aa[2]*bb[2]) + c
		dd[3] = float32(aa[3]*bb[3]) + c
		dd[4] = float32(aa[4]*bb[4]) + c
		dd[5] = float32(aa[5]*bb[5]) + c
		dd[6] = float32(aa[6]*bb[6]) + c
		dd[7] = float32(aa[7]*bb[7]) + c
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFMadVSS(d []float32, a []float32, b float32, c float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = float32(aa[0]*b) + c
		dd[1] = float32(aa[1]*b) + c
		dd[2] = float32(aa[2]*b) + c
		dd[3] = float32(aa[3]*b) + c
		dd[4] = float32(aa[4]*b) + c
		dd[5] = float32(aa[5]*b) + c
		dd[6] = float32(aa[6]*b) + c
		dd[7] = float32(aa[7]*b) + c
		d, a = d[8:], a[8:]
	}
}

func kFClampVVV(d []float32, a []float32, b []float32, c []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 && len(c) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		cc := (*[8]float32)(c)
		dd[0] = fminG(fmaxG(aa[0], bb[0]), cc[0])
		dd[1] = fminG(fmaxG(aa[1], bb[1]), cc[1])
		dd[2] = fminG(fmaxG(aa[2], bb[2]), cc[2])
		dd[3] = fminG(fmaxG(aa[3], bb[3]), cc[3])
		dd[4] = fminG(fmaxG(aa[4], bb[4]), cc[4])
		dd[5] = fminG(fmaxG(aa[5], bb[5]), cc[5])
		dd[6] = fminG(fmaxG(aa[6], bb[6]), cc[6])
		dd[7] = fminG(fmaxG(aa[7], bb[7]), cc[7])
		d, a, b, c = d[8:], a[8:], b[8:], c[8:]
	}
}

func kFClampVSS(d []float32, a []float32, b float32, c float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = fminG(fmaxG(aa[0], b), c)
		dd[1] = fminG(fmaxG(aa[1], b), c)
		dd[2] = fminG(fmaxG(aa[2], b), c)
		dd[3] = fminG(fmaxG(aa[3], b), c)
		dd[4] = fminG(fmaxG(aa[4], b), c)
		dd[5] = fminG(fmaxG(aa[5], b), c)
		dd[6] = fminG(fmaxG(aa[6], b), c)
		dd[7] = fminG(fmaxG(aa[7], b), c)
		d, a = d[8:], a[8:]
	}
}

func kFMixVVV(d []float32, a []float32, b []float32, c []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 && len(c) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		cc := (*[8]float32)(c)
		dd[0] = fmixG(aa[0], bb[0], cc[0])
		dd[1] = fmixG(aa[1], bb[1], cc[1])
		dd[2] = fmixG(aa[2], bb[2], cc[2])
		dd[3] = fmixG(aa[3], bb[3], cc[3])
		dd[4] = fmixG(aa[4], bb[4], cc[4])
		dd[5] = fmixG(aa[5], bb[5], cc[5])
		dd[6] = fmixG(aa[6], bb[6], cc[6])
		dd[7] = fmixG(aa[7], bb[7], cc[7])
		d, a, b, c = d[8:], a[8:], b[8:], c[8:]
	}
}

func kFMixVVS(d []float32, a []float32, b []float32, c float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = fmixG(aa[0], bb[0], c)
		dd[1] = fmixG(aa[1], bb[1], c)
		dd[2] = fmixG(aa[2], bb[2], c)
		dd[3] = fmixG(aa[3], bb[3], c)
		dd[4] = fmixG(aa[4], bb[4], c)
		dd[5] = fmixG(aa[5], bb[5], c)
		dd[6] = fmixG(aa[6], bb[6], c)
		dd[7] = fmixG(aa[7], bb[7], c)
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFNeg(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = -aa[0]
		dd[1] = -aa[1]
		dd[2] = -aa[2]
		dd[3] = -aa[3]
		dd[4] = -aa[4]
		dd[5] = -aa[5]
		dd[6] = -aa[6]
		dd[7] = -aa[7]
		d, a = d[8:], a[8:]
	}
}

func kFAbs(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = abs32(aa[0])
		dd[1] = abs32(aa[1])
		dd[2] = abs32(aa[2])
		dd[3] = abs32(aa[3])
		dd[4] = abs32(aa[4])
		dd[5] = abs32(aa[5])
		dd[6] = abs32(aa[6])
		dd[7] = abs32(aa[7])
		d, a = d[8:], a[8:]
	}
}

func kFFloor(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = float32(math.Floor(float64(aa[0])))
		dd[1] = float32(math.Floor(float64(aa[1])))
		dd[2] = float32(math.Floor(float64(aa[2])))
		dd[3] = float32(math.Floor(float64(aa[3])))
		dd[4] = float32(math.Floor(float64(aa[4])))
		dd[5] = float32(math.Floor(float64(aa[5])))
		dd[6] = float32(math.Floor(float64(aa[6])))
		dd[7] = float32(math.Floor(float64(aa[7])))
		d, a = d[8:], a[8:]
	}
}

func kFFract(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = ffractG(aa[0])
		dd[1] = ffractG(aa[1])
		dd[2] = ffractG(aa[2])
		dd[3] = ffractG(aa[3])
		dd[4] = ffractG(aa[4])
		dd[5] = ffractG(aa[5])
		dd[6] = ffractG(aa[6])
		dd[7] = ffractG(aa[7])
		d, a = d[8:], a[8:]
	}
}

func kFSqrt(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = float32(math.Sqrt(float64(aa[0])))
		dd[1] = float32(math.Sqrt(float64(aa[1])))
		dd[2] = float32(math.Sqrt(float64(aa[2])))
		dd[3] = float32(math.Sqrt(float64(aa[3])))
		dd[4] = float32(math.Sqrt(float64(aa[4])))
		dd[5] = float32(math.Sqrt(float64(aa[5])))
		dd[6] = float32(math.Sqrt(float64(aa[6])))
		dd[7] = float32(math.Sqrt(float64(aa[7])))
		d, a = d[8:], a[8:]
	}
}

func kFInvSqrt(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = float32(1 / math.Sqrt(float64(aa[0])))
		dd[1] = float32(1 / math.Sqrt(float64(aa[1])))
		dd[2] = float32(1 / math.Sqrt(float64(aa[2])))
		dd[3] = float32(1 / math.Sqrt(float64(aa[3])))
		dd[4] = float32(1 / math.Sqrt(float64(aa[4])))
		dd[5] = float32(1 / math.Sqrt(float64(aa[5])))
		dd[6] = float32(1 / math.Sqrt(float64(aa[6])))
		dd[7] = float32(1 / math.Sqrt(float64(aa[7])))
		d, a = d[8:], a[8:]
	}
}

func kFPow(d []float32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = fpowG(aa[0], bb[0])
		dd[1] = fpowG(aa[1], bb[1])
		dd[2] = fpowG(aa[2], bb[2])
		dd[3] = fpowG(aa[3], bb[3])
		dd[4] = fpowG(aa[4], bb[4])
		dd[5] = fpowG(aa[5], bb[5])
		dd[6] = fpowG(aa[6], bb[6])
		dd[7] = fpowG(aa[7], bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFExp(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = fexpG(aa[0])
		dd[1] = fexpG(aa[1])
		dd[2] = fexpG(aa[2])
		dd[3] = fexpG(aa[3])
		dd[4] = fexpG(aa[4])
		dd[5] = fexpG(aa[5])
		dd[6] = fexpG(aa[6])
		dd[7] = fexpG(aa[7])
		d, a = d[8:], a[8:]
	}
}

func kFExp2(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = fexp2G(aa[0])
		dd[1] = fexp2G(aa[1])
		dd[2] = fexp2G(aa[2])
		dd[3] = fexp2G(aa[3])
		dd[4] = fexp2G(aa[4])
		dd[5] = fexp2G(aa[5])
		dd[6] = fexp2G(aa[6])
		dd[7] = fexp2G(aa[7])
		d, a = d[8:], a[8:]
	}
}

func kFLog(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = flogG(aa[0])
		dd[1] = flogG(aa[1])
		dd[2] = flogG(aa[2])
		dd[3] = flogG(aa[3])
		dd[4] = flogG(aa[4])
		dd[5] = flogG(aa[5])
		dd[6] = flogG(aa[6])
		dd[7] = flogG(aa[7])
		d, a = d[8:], a[8:]
	}
}

func kFLog2(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = flog2G(aa[0])
		dd[1] = flog2G(aa[1])
		dd[2] = flog2G(aa[2])
		dd[3] = flog2G(aa[3])
		dd[4] = flog2G(aa[4])
		dd[5] = flog2G(aa[5])
		dd[6] = flog2G(aa[6])
		dd[7] = flog2G(aa[7])
		d, a = d[8:], a[8:]
	}
}

func kFSin(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = fsinG(aa[0])
		dd[1] = fsinG(aa[1])
		dd[2] = fsinG(aa[2])
		dd[3] = fsinG(aa[3])
		dd[4] = fsinG(aa[4])
		dd[5] = fsinG(aa[5])
		dd[6] = fsinG(aa[6])
		dd[7] = fsinG(aa[7])
		d, a = d[8:], a[8:]
	}
}

func kFCos(d []float32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = fcosG(aa[0])
		dd[1] = fcosG(aa[1])
		dd[2] = fcosG(aa[2])
		dd[3] = fcosG(aa[3])
		dd[4] = fcosG(aa[4])
		dd[5] = fcosG(aa[5])
		dd[6] = fcosG(aa[6])
		dd[7] = fcosG(aa[7])
		d, a = d[8:], a[8:]
	}
}

func kFBcast(d []float32, a float32) {
	for len(d) >= 8 {
		dd := (*[8]float32)(d)
		dd[0] = a
		dd[1] = a
		dd[2] = a
		dd[3] = a
		dd[4] = a
		dd[5] = a
		dd[6] = a
		dd[7] = a
		d = d[8:]
	}
}

func kIBcast(d []int32, a int32) {
	for len(d) >= 8 {
		dd := (*[8]int32)(d)
		dd[0] = a
		dd[1] = a
		dd[2] = a
		dd[3] = a
		dd[4] = a
		dd[5] = a
		dd[6] = a
		dd[7] = a
		d = d[8:]
	}
}

func kFEqVV(d []int32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = b2i(aa[0] == bb[0])
		dd[1] = b2i(aa[1] == bb[1])
		dd[2] = b2i(aa[2] == bb[2])
		dd[3] = b2i(aa[3] == bb[3])
		dd[4] = b2i(aa[4] == bb[4])
		dd[5] = b2i(aa[5] == bb[5])
		dd[6] = b2i(aa[6] == bb[6])
		dd[7] = b2i(aa[7] == bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFEqVS(d []int32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		dd[0] = b2i(aa[0] == b)
		dd[1] = b2i(aa[1] == b)
		dd[2] = b2i(aa[2] == b)
		dd[3] = b2i(aa[3] == b)
		dd[4] = b2i(aa[4] == b)
		dd[5] = b2i(aa[5] == b)
		dd[6] = b2i(aa[6] == b)
		dd[7] = b2i(aa[7] == b)
		d, a = d[8:], a[8:]
	}
}

func kFNeVV(d []int32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = b2i(aa[0] != bb[0])
		dd[1] = b2i(aa[1] != bb[1])
		dd[2] = b2i(aa[2] != bb[2])
		dd[3] = b2i(aa[3] != bb[3])
		dd[4] = b2i(aa[4] != bb[4])
		dd[5] = b2i(aa[5] != bb[5])
		dd[6] = b2i(aa[6] != bb[6])
		dd[7] = b2i(aa[7] != bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFNeVS(d []int32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		dd[0] = b2i(aa[0] != b)
		dd[1] = b2i(aa[1] != b)
		dd[2] = b2i(aa[2] != b)
		dd[3] = b2i(aa[3] != b)
		dd[4] = b2i(aa[4] != b)
		dd[5] = b2i(aa[5] != b)
		dd[6] = b2i(aa[6] != b)
		dd[7] = b2i(aa[7] != b)
		d, a = d[8:], a[8:]
	}
}

func kFLtVV(d []int32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = b2i(aa[0] < bb[0])
		dd[1] = b2i(aa[1] < bb[1])
		dd[2] = b2i(aa[2] < bb[2])
		dd[3] = b2i(aa[3] < bb[3])
		dd[4] = b2i(aa[4] < bb[4])
		dd[5] = b2i(aa[5] < bb[5])
		dd[6] = b2i(aa[6] < bb[6])
		dd[7] = b2i(aa[7] < bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFLtVS(d []int32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		dd[0] = b2i(aa[0] < b)
		dd[1] = b2i(aa[1] < b)
		dd[2] = b2i(aa[2] < b)
		dd[3] = b2i(aa[3] < b)
		dd[4] = b2i(aa[4] < b)
		dd[5] = b2i(aa[5] < b)
		dd[6] = b2i(aa[6] < b)
		dd[7] = b2i(aa[7] < b)
		d, a = d[8:], a[8:]
	}
}

func kFLeVV(d []int32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = b2i(aa[0] <= bb[0])
		dd[1] = b2i(aa[1] <= bb[1])
		dd[2] = b2i(aa[2] <= bb[2])
		dd[3] = b2i(aa[3] <= bb[3])
		dd[4] = b2i(aa[4] <= bb[4])
		dd[5] = b2i(aa[5] <= bb[5])
		dd[6] = b2i(aa[6] <= bb[6])
		dd[7] = b2i(aa[7] <= bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFLeVS(d []int32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		dd[0] = b2i(aa[0] <= b)
		dd[1] = b2i(aa[1] <= b)
		dd[2] = b2i(aa[2] <= b)
		dd[3] = b2i(aa[3] <= b)
		dd[4] = b2i(aa[4] <= b)
		dd[5] = b2i(aa[5] <= b)
		dd[6] = b2i(aa[6] <= b)
		dd[7] = b2i(aa[7] <= b)
		d, a = d[8:], a[8:]
	}
}

func kFGtVV(d []int32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = b2i(aa[0] > bb[0])
		dd[1] = b2i(aa[1] > bb[1])
		dd[2] = b2i(aa[2] > bb[2])
		dd[3] = b2i(aa[3] > bb[3])
		dd[4] = b2i(aa[4] > bb[4])
		dd[5] = b2i(aa[5] > bb[5])
		dd[6] = b2i(aa[6] > bb[6])
		dd[7] = b2i(aa[7] > bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFGtVS(d []int32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		dd[0] = b2i(aa[0] > b)
		dd[1] = b2i(aa[1] > b)
		dd[2] = b2i(aa[2] > b)
		dd[3] = b2i(aa[3] > b)
		dd[4] = b2i(aa[4] > b)
		dd[5] = b2i(aa[5] > b)
		dd[6] = b2i(aa[6] > b)
		dd[7] = b2i(aa[7] > b)
		d, a = d[8:], a[8:]
	}
}

func kFGeVV(d []int32, a []float32, b []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		bb := (*[8]float32)(b)
		dd[0] = b2i(aa[0] >= bb[0])
		dd[1] = b2i(aa[1] >= bb[1])
		dd[2] = b2i(aa[2] >= bb[2])
		dd[3] = b2i(aa[3] >= bb[3])
		dd[4] = b2i(aa[4] >= bb[4])
		dd[5] = b2i(aa[5] >= bb[5])
		dd[6] = b2i(aa[6] >= bb[6])
		dd[7] = b2i(aa[7] >= bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kFGeVS(d []int32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		dd[0] = b2i(aa[0] >= b)
		dd[1] = b2i(aa[1] >= b)
		dd[2] = b2i(aa[2] >= b)
		dd[3] = b2i(aa[3] >= b)
		dd[4] = b2i(aa[4] >= b)
		dd[5] = b2i(aa[5] >= b)
		dd[6] = b2i(aa[6] >= b)
		dd[7] = b2i(aa[7] >= b)
		d, a = d[8:], a[8:]
	}
}

func kIAddVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = aa[0] + bb[0]
		dd[1] = aa[1] + bb[1]
		dd[2] = aa[2] + bb[2]
		dd[3] = aa[3] + bb[3]
		dd[4] = aa[4] + bb[4]
		dd[5] = aa[5] + bb[5]
		dd[6] = aa[6] + bb[6]
		dd[7] = aa[7] + bb[7]
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kISubVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = aa[0] - bb[0]
		dd[1] = aa[1] - bb[1]
		dd[2] = aa[2] - bb[2]
		dd[3] = aa[3] - bb[3]
		dd[4] = aa[4] - bb[4]
		dd[5] = aa[5] - bb[5]
		dd[6] = aa[6] - bb[6]
		dd[7] = aa[7] - bb[7]
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kIMulVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = aa[0] * bb[0]
		dd[1] = aa[1] * bb[1]
		dd[2] = aa[2] * bb[2]
		dd[3] = aa[3] * bb[3]
		dd[4] = aa[4] * bb[4]
		dd[5] = aa[5] * bb[5]
		dd[6] = aa[6] * bb[6]
		dd[7] = aa[7] * bb[7]
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kIAndVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = aa[0] & bb[0]
		dd[1] = aa[1] & bb[1]
		dd[2] = aa[2] & bb[2]
		dd[3] = aa[3] & bb[3]
		dd[4] = aa[4] & bb[4]
		dd[5] = aa[5] & bb[5]
		dd[6] = aa[6] & bb[6]
		dd[7] = aa[7] & bb[7]
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kIOrVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = aa[0] | bb[0]
		dd[1] = aa[1] | bb[1]
		dd[2] = aa[2] | bb[2]
		dd[3] = aa[3] | bb[3]
		dd[4] = aa[4] | bb[4]
		dd[5] = aa[5] | bb[5]
		dd[6] = aa[6] | bb[6]
		dd[7] = aa[7] | bb[7]
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kIXorVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = aa[0] ^ bb[0]
		dd[1] = aa[1] ^ bb[1]
		dd[2] = aa[2] ^ bb[2]
		dd[3] = aa[3] ^ bb[3]
		dd[4] = aa[4] ^ bb[4]
		dd[5] = aa[5] ^ bb[5]
		dd[6] = aa[6] ^ bb[6]
		dd[7] = aa[7] ^ bb[7]
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kIShlVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = aa[0] << (uint32(bb[0]) & 31)
		dd[1] = aa[1] << (uint32(bb[1]) & 31)
		dd[2] = aa[2] << (uint32(bb[2]) & 31)
		dd[3] = aa[3] << (uint32(bb[3]) & 31)
		dd[4] = aa[4] << (uint32(bb[4]) & 31)
		dd[5] = aa[5] << (uint32(bb[5]) & 31)
		dd[6] = aa[6] << (uint32(bb[6]) & 31)
		dd[7] = aa[7] << (uint32(bb[7]) & 31)
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kIShrVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = aa[0] >> (uint32(bb[0]) & 31)
		dd[1] = aa[1] >> (uint32(bb[1]) & 31)
		dd[2] = aa[2] >> (uint32(bb[2]) & 31)
		dd[3] = aa[3] >> (uint32(bb[3]) & 31)
		dd[4] = aa[4] >> (uint32(bb[4]) & 31)
		dd[5] = aa[5] >> (uint32(bb[5]) & 31)
		dd[6] = aa[6] >> (uint32(bb[6]) & 31)
		dd[7] = aa[7] >> (uint32(bb[7]) & 31)
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kIUShrVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = int32(uint32(aa[0]) >> (uint32(bb[0]) & 31))
		dd[1] = int32(uint32(aa[1]) >> (uint32(bb[1]) & 31))
		dd[2] = int32(uint32(aa[2]) >> (uint32(bb[2]) & 31))
		dd[3] = int32(uint32(aa[3]) >> (uint32(bb[3]) & 31))
		dd[4] = int32(uint32(aa[4]) >> (uint32(bb[4]) & 31))
		dd[5] = int32(uint32(aa[5]) >> (uint32(bb[5]) & 31))
		dd[6] = int32(uint32(aa[6]) >> (uint32(bb[6]) & 31))
		dd[7] = int32(uint32(aa[7]) >> (uint32(bb[7]) & 31))
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kIEqVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = b2i(aa[0] == bb[0])
		dd[1] = b2i(aa[1] == bb[1])
		dd[2] = b2i(aa[2] == bb[2])
		dd[3] = b2i(aa[3] == bb[3])
		dd[4] = b2i(aa[4] == bb[4])
		dd[5] = b2i(aa[5] == bb[5])
		dd[6] = b2i(aa[6] == bb[6])
		dd[7] = b2i(aa[7] == bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kINeVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = b2i(aa[0] != bb[0])
		dd[1] = b2i(aa[1] != bb[1])
		dd[2] = b2i(aa[2] != bb[2])
		dd[3] = b2i(aa[3] != bb[3])
		dd[4] = b2i(aa[4] != bb[4])
		dd[5] = b2i(aa[5] != bb[5])
		dd[6] = b2i(aa[6] != bb[6])
		dd[7] = b2i(aa[7] != bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kILtVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = b2i(aa[0] < bb[0])
		dd[1] = b2i(aa[1] < bb[1])
		dd[2] = b2i(aa[2] < bb[2])
		dd[3] = b2i(aa[3] < bb[3])
		dd[4] = b2i(aa[4] < bb[4])
		dd[5] = b2i(aa[5] < bb[5])
		dd[6] = b2i(aa[6] < bb[6])
		dd[7] = b2i(aa[7] < bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kILeVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = b2i(aa[0] <= bb[0])
		dd[1] = b2i(aa[1] <= bb[1])
		dd[2] = b2i(aa[2] <= bb[2])
		dd[3] = b2i(aa[3] <= bb[3])
		dd[4] = b2i(aa[4] <= bb[4])
		dd[5] = b2i(aa[5] <= bb[5])
		dd[6] = b2i(aa[6] <= bb[6])
		dd[7] = b2i(aa[7] <= bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kIGtVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = b2i(aa[0] > bb[0])
		dd[1] = b2i(aa[1] > bb[1])
		dd[2] = b2i(aa[2] > bb[2])
		dd[3] = b2i(aa[3] > bb[3])
		dd[4] = b2i(aa[4] > bb[4])
		dd[5] = b2i(aa[5] > bb[5])
		dd[6] = b2i(aa[6] > bb[6])
		dd[7] = b2i(aa[7] > bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kIGeVV(d []int32, a []int32, b []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		dd[0] = b2i(aa[0] >= bb[0])
		dd[1] = b2i(aa[1] >= bb[1])
		dd[2] = b2i(aa[2] >= bb[2])
		dd[3] = b2i(aa[3] >= bb[3])
		dd[4] = b2i(aa[4] >= bb[4])
		dd[5] = b2i(aa[5] >= bb[5])
		dd[6] = b2i(aa[6] >= bb[6])
		dd[7] = b2i(aa[7] >= bb[7])
		d, a, b = d[8:], a[8:], b[8:]
	}
}

func kIAddVS(d []int32, a []int32, b int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = aa[0] + b
		dd[1] = aa[1] + b
		dd[2] = aa[2] + b
		dd[3] = aa[3] + b
		dd[4] = aa[4] + b
		dd[5] = aa[5] + b
		dd[6] = aa[6] + b
		dd[7] = aa[7] + b
		d, a = d[8:], a[8:]
	}
}

func kISubVS(d []int32, a []int32, b int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = aa[0] - b
		dd[1] = aa[1] - b
		dd[2] = aa[2] - b
		dd[3] = aa[3] - b
		dd[4] = aa[4] - b
		dd[5] = aa[5] - b
		dd[6] = aa[6] - b
		dd[7] = aa[7] - b
		d, a = d[8:], a[8:]
	}
}

func kIMulVS(d []int32, a []int32, b int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = aa[0] * b
		dd[1] = aa[1] * b
		dd[2] = aa[2] * b
		dd[3] = aa[3] * b
		dd[4] = aa[4] * b
		dd[5] = aa[5] * b
		dd[6] = aa[6] * b
		dd[7] = aa[7] * b
		d, a = d[8:], a[8:]
	}
}

func kIAndVS(d []int32, a []int32, b int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = aa[0] & b
		dd[1] = aa[1] & b
		dd[2] = aa[2] & b
		dd[3] = aa[3] & b
		dd[4] = aa[4] & b
		dd[5] = aa[5] & b
		dd[6] = aa[6] & b
		dd[7] = aa[7] & b
		d, a = d[8:], a[8:]
	}
}

func kIEqVS(d []int32, a []int32, b int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = b2i(aa[0] == b)
		dd[1] = b2i(aa[1] == b)
		dd[2] = b2i(aa[2] == b)
		dd[3] = b2i(aa[3] == b)
		dd[4] = b2i(aa[4] == b)
		dd[5] = b2i(aa[5] == b)
		dd[6] = b2i(aa[6] == b)
		dd[7] = b2i(aa[7] == b)
		d, a = d[8:], a[8:]
	}
}

func kINeVS(d []int32, a []int32, b int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = b2i(aa[0] != b)
		dd[1] = b2i(aa[1] != b)
		dd[2] = b2i(aa[2] != b)
		dd[3] = b2i(aa[3] != b)
		dd[4] = b2i(aa[4] != b)
		dd[5] = b2i(aa[5] != b)
		dd[6] = b2i(aa[6] != b)
		dd[7] = b2i(aa[7] != b)
		d, a = d[8:], a[8:]
	}
}

func kILtVS(d []int32, a []int32, b int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = b2i(aa[0] < b)
		dd[1] = b2i(aa[1] < b)
		dd[2] = b2i(aa[2] < b)
		dd[3] = b2i(aa[3] < b)
		dd[4] = b2i(aa[4] < b)
		dd[5] = b2i(aa[5] < b)
		dd[6] = b2i(aa[6] < b)
		dd[7] = b2i(aa[7] < b)
		d, a = d[8:], a[8:]
	}
}

func kILeVS(d []int32, a []int32, b int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = b2i(aa[0] <= b)
		dd[1] = b2i(aa[1] <= b)
		dd[2] = b2i(aa[2] <= b)
		dd[3] = b2i(aa[3] <= b)
		dd[4] = b2i(aa[4] <= b)
		dd[5] = b2i(aa[5] <= b)
		dd[6] = b2i(aa[6] <= b)
		dd[7] = b2i(aa[7] <= b)
		d, a = d[8:], a[8:]
	}
}

func kIGtVS(d []int32, a []int32, b int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = b2i(aa[0] > b)
		dd[1] = b2i(aa[1] > b)
		dd[2] = b2i(aa[2] > b)
		dd[3] = b2i(aa[3] > b)
		dd[4] = b2i(aa[4] > b)
		dd[5] = b2i(aa[5] > b)
		dd[6] = b2i(aa[6] > b)
		dd[7] = b2i(aa[7] > b)
		d, a = d[8:], a[8:]
	}
}

func kIGeVS(d []int32, a []int32, b int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = b2i(aa[0] >= b)
		dd[1] = b2i(aa[1] >= b)
		dd[2] = b2i(aa[2] >= b)
		dd[3] = b2i(aa[3] >= b)
		dd[4] = b2i(aa[4] >= b)
		dd[5] = b2i(aa[5] >= b)
		dd[6] = b2i(aa[6] >= b)
		dd[7] = b2i(aa[7] >= b)
		d, a = d[8:], a[8:]
	}
}

func kFSel(d []float32, a []int32, b []float32, c []float32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 && len(c) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]float32)(b)
		cc := (*[8]float32)(c)
		dd[0] = selF(aa[0], bb[0], cc[0])
		dd[1] = selF(aa[1], bb[1], cc[1])
		dd[2] = selF(aa[2], bb[2], cc[2])
		dd[3] = selF(aa[3], bb[3], cc[3])
		dd[4] = selF(aa[4], bb[4], cc[4])
		dd[5] = selF(aa[5], bb[5], cc[5])
		dd[6] = selF(aa[6], bb[6], cc[6])
		dd[7] = selF(aa[7], bb[7], cc[7])
		d, a, b, c = d[8:], a[8:], b[8:], c[8:]
	}
}

func kISel(d []int32, a []int32, b []int32, c []int32) {
	for len(d) >= 8 && len(a) >= 8 && len(b) >= 8 && len(c) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		bb := (*[8]int32)(b)
		cc := (*[8]int32)(c)
		dd[0] = selI(aa[0], bb[0], cc[0])
		dd[1] = selI(aa[1], bb[1], cc[1])
		dd[2] = selI(aa[2], bb[2], cc[2])
		dd[3] = selI(aa[3], bb[3], cc[3])
		dd[4] = selI(aa[4], bb[4], cc[4])
		dd[5] = selI(aa[5], bb[5], cc[5])
		dd[6] = selI(aa[6], bb[6], cc[6])
		dd[7] = selI(aa[7], bb[7], cc[7])
		d, a, b, c = d[8:], a[8:], b[8:], c[8:]
	}
}

func kIToF(d []float32, a []int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]int32)(a)
		dd[0] = float32(aa[0])
		dd[1] = float32(aa[1])
		dd[2] = float32(aa[2])
		dd[3] = float32(aa[3])
		dd[4] = float32(aa[4])
		dd[5] = float32(aa[5])
		dd[6] = float32(aa[6])
		dd[7] = float32(aa[7])
		d, a = d[8:], a[8:]
	}
}

func kUToF(d []float32, a []int32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]int32)(a)
		dd[0] = float32(uint32(aa[0]))
		dd[1] = float32(uint32(aa[1]))
		dd[2] = float32(uint32(aa[2]))
		dd[3] = float32(uint32(aa[3]))
		dd[4] = float32(uint32(aa[4]))
		dd[5] = float32(uint32(aa[5]))
		dd[6] = float32(uint32(aa[6]))
		dd[7] = float32(uint32(aa[7]))
		d, a = d[8:], a[8:]
	}
}

func kFToI(d []int32, a []float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]float32)(a)
		dd[0] = ftoiG(aa[0])
		dd[1] = ftoiG(aa[1])
		dd[2] = ftoiG(aa[2])
		dd[3] = ftoiG(aa[3])
		dd[4] = ftoiG(aa[4])
		dd[5] = ftoiG(aa[5])
		dd[6] = ftoiG(aa[6])
		dd[7] = ftoiG(aa[7])
		d, a = d[8:], a[8:]
	}
}

func kFStepSV(d []float32, a float32, b []float32) {
	for len(d) >= 8 && len(b) >= 8 {
		dd := (*[8]float32)(d)
		bb := (*[8]float32)(b)
		dd[0] = fstepG(a, bb[0])
		dd[1] = fstepG(a, bb[1])
		dd[2] = fstepG(a, bb[2])
		dd[3] = fstepG(a, bb[3])
		dd[4] = fstepG(a, bb[4])
		dd[5] = fstepG(a, bb[5])
		dd[6] = fstepG(a, bb[6])
		dd[7] = fstepG(a, bb[7])
		d, b = d[8:], b[8:]
	}
}

func kFStepVS(d []float32, a []float32, b float32) {
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]float32)(d)
		aa := (*[8]float32)(a)
		dd[0] = fstepG(aa[0], b)
		dd[1] = fstepG(aa[1], b)
		dd[2] = fstepG(aa[2], b)
		dd[3] = fstepG(aa[3], b)
		dd[4] = fstepG(aa[4], b)
		dd[5] = fstepG(aa[5], b)
		dd[6] = fstepG(aa[6], b)
		dd[7] = fstepG(aa[7], b)
		d, a = d[8:], a[8:]
	}
}

func kULtVS(d []int32, a []int32, b int32) {
	ub := uint32(b)
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = b2i(uint32(aa[0]) < ub)
		dd[1] = b2i(uint32(aa[1]) < ub)
		dd[2] = b2i(uint32(aa[2]) < ub)
		dd[3] = b2i(uint32(aa[3]) < ub)
		dd[4] = b2i(uint32(aa[4]) < ub)
		dd[5] = b2i(uint32(aa[5]) < ub)
		dd[6] = b2i(uint32(aa[6]) < ub)
		dd[7] = b2i(uint32(aa[7]) < ub)
		d, a = d[8:], a[8:]
	}
}

func kULeVS(d []int32, a []int32, b int32) {
	ub := uint32(b)
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = b2i(uint32(aa[0]) <= ub)
		dd[1] = b2i(uint32(aa[1]) <= ub)
		dd[2] = b2i(uint32(aa[2]) <= ub)
		dd[3] = b2i(uint32(aa[3]) <= ub)
		dd[4] = b2i(uint32(aa[4]) <= ub)
		dd[5] = b2i(uint32(aa[5]) <= ub)
		dd[6] = b2i(uint32(aa[6]) <= ub)
		dd[7] = b2i(uint32(aa[7]) <= ub)
		d, a = d[8:], a[8:]
	}
}

func kUGtVS(d []int32, a []int32, b int32) {
	ub := uint32(b)
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = b2i(uint32(aa[0]) > ub)
		dd[1] = b2i(uint32(aa[1]) > ub)
		dd[2] = b2i(uint32(aa[2]) > ub)
		dd[3] = b2i(uint32(aa[3]) > ub)
		dd[4] = b2i(uint32(aa[4]) > ub)
		dd[5] = b2i(uint32(aa[5]) > ub)
		dd[6] = b2i(uint32(aa[6]) > ub)
		dd[7] = b2i(uint32(aa[7]) > ub)
		d, a = d[8:], a[8:]
	}
}

func kUGeVS(d []int32, a []int32, b int32) {
	ub := uint32(b)
	for len(d) >= 8 && len(a) >= 8 {
		dd := (*[8]int32)(d)
		aa := (*[8]int32)(a)
		dd[0] = b2i(uint32(aa[0]) >= ub)
		dd[1] = b2i(uint32(aa[1]) >= ub)
		dd[2] = b2i(uint32(aa[2]) >= ub)
		dd[3] = b2i(uint32(aa[3]) >= ub)
		dd[4] = b2i(uint32(aa[4]) >= ub)
		dd[5] = b2i(uint32(aa[5]) >= ub)
		dd[6] = b2i(uint32(aa[6]) >= ub)
		dd[7] = b2i(uint32(aa[7]) >= ub)
		d, a = d[8:], a[8:]
	}
}
