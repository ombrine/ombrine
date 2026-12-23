package lf

// A literal transcription of the VP9 specification's sample filtering
// process (section 8.8.5 with 8.8.5.1-8.8.5.3, 2016-03-31 draft) for one
// position of an edge; filterSize is TX_4X4 / TX_8X8 / TX_16X16 for
// Filter4 / Filter8 / Filter16. at(k) addresses the sample k steps across
// the edge (k = 0 is q0, k = -1 is p0).
func refSample(get func(k int) int, set func(k, v int), limit, blimit, thresh, bitDepth, filterSize int) {
	q0, q1, q2, q3 := get(0), get(1), get(2), get(3)
	p0, p1, p2, p3 := get(-1), get(-2), get(-3), get(-4)
	var q4, q5, q6, q7, p4, p5, p6, p7 int
	if filterSize == 16 {
		q4, q5, q6, q7 = get(4), get(5), get(6), get(7)
		p4, p5, p6, p7 = get(-5), get(-6), get(-7), get(-8)
	}
	Abs := func(x int) int {
		if x < 0 {
			return -x
		}
		return x
	}
	b := func(c bool) int {
		if c {
			return 1
		}
		return 0
	}
	// 8.8.5.1
	hevMask := 0
	threshBd := thresh << (bitDepth - 8)
	hevMask |= b(Abs(p1-p0) > threshBd)
	hevMask |= b(Abs(q1-q0) > threshBd)
	limitBd := limit << (bitDepth - 8)
	blimitBd := blimit << (bitDepth - 8)
	mask := 0
	mask |= b(Abs(p3-p2) > limitBd)
	mask |= b(Abs(p2-p1) > limitBd)
	mask |= b(Abs(p1-p0) > limitBd)
	mask |= b(Abs(q1-q0) > limitBd)
	mask |= b(Abs(q2-q1) > limitBd)
	mask |= b(Abs(q3-q2) > limitBd)
	mask |= b(Abs(p0-q0)*2+Abs(p1-q1)/2 > blimitBd)
	filterMask := b(mask == 0)
	thresholdBd := 1 << (bitDepth - 8)
	flatMask := 0
	if filterSize >= 8 {
		mask := 0
		mask |= b(Abs(p1-p0) > thresholdBd)
		mask |= b(Abs(q1-q0) > thresholdBd)
		mask |= b(Abs(p2-p0) > thresholdBd)
		mask |= b(Abs(q2-q0) > thresholdBd)
		mask |= b(Abs(p3-p0) > thresholdBd)
		mask |= b(Abs(q3-q0) > thresholdBd)
		flatMask = b(mask == 0)
	}
	flatMask2 := 0
	if filterSize >= 16 {
		mask := 0
		mask |= b(Abs(p7-p0) > thresholdBd)
		mask |= b(Abs(q7-q0) > thresholdBd)
		mask |= b(Abs(p6-p0) > thresholdBd)
		mask |= b(Abs(q6-q0) > thresholdBd)
		mask |= b(Abs(p5-p0) > thresholdBd)
		mask |= b(Abs(q5-q0) > thresholdBd)
		mask |= b(Abs(p4-p0) > thresholdBd)
		mask |= b(Abs(q4-q0) > thresholdBd)
		flatMask2 = b(mask == 0)
	}
	// 8.8.5
	switch {
	case filterMask == 0:
	case filterSize == 4 || flatMask == 0:
		refNarrow(get, set, hevMask, bitDepth)
	case filterSize == 8 || flatMask2 == 0:
		refWide(get, set, 3)
	default:
		refWide(get, set, 4)
	}
}

// 8.8.5.2
func refNarrow(get func(k int) int, set func(k, v int), hevMask, BitDepth int) {
	Clip3 := func(lo, hi, x int) int { return min(max(x, lo), hi) }
	filter4_clamp := func(value int) int {
		return Clip3(-(1 << (BitDepth - 1)), (1<<(BitDepth-1))-1, value)
	}
	Round2 := func(x, n int) int { return (x + 1<<(n-1)) >> n }
	q0, q1, p0, p1 := get(0), get(1), get(-1), get(-2)
	ps1 := p1 - (0x80 << (BitDepth - 8))
	ps0 := p0 - (0x80 << (BitDepth - 8))
	qs0 := q0 - (0x80 << (BitDepth - 8))
	qs1 := q1 - (0x80 << (BitDepth - 8))
	filter := 0
	if hevMask != 0 {
		filter = filter4_clamp(ps1 - qs1)
	}
	filter = filter4_clamp(filter + 3*(qs0-ps0))
	filter1 := filter4_clamp(filter+4) >> 3
	filter2 := filter4_clamp(filter+3) >> 3
	oq0 := filter4_clamp(qs0-filter1) + (0x80 << (BitDepth - 8))
	op0 := filter4_clamp(ps0+filter2) + (0x80 << (BitDepth - 8))
	set(0, oq0)
	set(-1, op0)
	if hevMask == 0 {
		filter = Round2(filter1, 1)
		oq1 := filter4_clamp(qs1-filter) + (0x80 << (BitDepth - 8))
		op1 := filter4_clamp(ps1+filter) + (0x80 << (BitDepth - 8))
		set(1, oq1)
		set(-2, op1)
	}
}

// 8.8.5.3
func refWide(get func(k int) int, set func(k, v int), log2Size int) {
	n := (1 << (log2Size - 1)) - 1
	var F [16]int
	for i := -n; i < n; i++ {
		t := get(i)
		for j := -n; j <= n; j++ {
			p := min(max(i+j, -(n+1)), n)
			t += get(p)
		}
		F[i+8] = (t + 1<<(log2Size-1)) >> log2Size
	}
	for i := -n; i < n; i++ {
		set(i, F[i+8])
	}
}

// refFilter applies refSample along an edge with the package's addressing.
func refFilter(s []int, off, across, along, n int, blimit, limit, thresh uint8, bd, filterSize int) {
	for i := 0; i < n; i++ {
		o := off + i*along
		get := func(k int) int { return s[o+k*across] }
		set := func(k, v int) { s[o+k*across] = v }
		refSample(get, set, int(limit), int(blimit), int(thresh), bd, filterSize)
	}
}
