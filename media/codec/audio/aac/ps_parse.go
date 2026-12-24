// Written by Claude Opus 5.5 (Anthropic) for Ombrine from ISO/IEC 14496-3
// and 3GPP TS 26.404.

package aac

// Parsing of ps_data() (ISO/IEC 14496-3 Table 8.9 to 8.14, semantics in
// 8.5.2, carried in sbr_extension() per Annex 8.A) and decoding of the
// IID, ICC, IPD and OPD parameter indices.

const (
	psMaxEnv  = 4  // num_env limit (Table 8.29)
	psMaxPar  = 34 // most parameter bands
	psMaxPhas = 17 // most IPD/OPD parameter bands
)

// Tables 8.24 and 8.27: number of parameters per iid_mode / icc_mode.
var (
	psNrIIDPar    = [6]int{10, 20, 34, 10, 20, 34}
	psNrIPDOPDPar = [6]int{5, 11, 17, 5, 11, 17}
	psNrICCPar    = [6]int{10, 20, 34, 10, 20, 34}
	psNumEnvTab   = [2][4]int{{0, 1, 2, 4}, {1, 2, 3, 4}} // Table 8.29
)

// PS Huffman decoders (Annex 8.B.1).
var (
	psVLCIIDDF, psVLCIIDDT [2]*vlc // indexed by iid_quant
	psVLCICCDF, psVLCICCDT *vlc
	psVLCIPDDF, psVLCIPDDT *vlc
	psVLCOPDDF, psVLCOPDDT *vlc
)

func initPSHuffman() {
	psVLCIIDDF[0] = lavVLC(psHuffIIDDF0[:])
	psVLCIIDDT[0] = lavVLC(psHuffIIDDT0[:])
	psVLCIIDDF[1] = lavVLC(psHuffIIDDF1[:])
	psVLCIIDDT[1] = lavVLC(psHuffIIDDT1[:])
	psVLCICCDF = lavVLC(psHuffICCDF[:])
	psVLCICCDT = lavVLC(psHuffICCDT[:])
	psVLCIPDDF = huffVLC(psHuffIPDDF[:], 0)
	psVLCIPDDT = huffVLC(psHuffIPDDT[:], 0)
	psVLCOPDDF = huffVLC(psHuffOPDDF[:], 0)
	psVLCOPDDT = huffVLC(psHuffOPDDT[:], 0)
}

// psParams is the decoded content of one ps_data() element.
type psParams struct {
	// Header fields; they persist until the next header.
	enableIID, enableICC, enableExt bool
	iidMode, iccMode                int
	// Frame fields.
	frameClass   int
	numEnv       int
	border       [psMaxEnv]int // n_e
	enableIPDOPD bool
	iid, icc     [psMaxEnv][psMaxPar]int // indices per envelope
	ipd, opd     [psMaxEnv][psMaxPhas]int
}

func (p *psParams) nrIID() int    { return psNrIIDPar[p.iidMode] }
func (p *psParams) nrICC() int    { return psNrICCPar[p.iccMode] }
func (p *psParams) nrIPDOPD() int { return psNrIPDOPDPar[p.iidMode] }

// parse reads one ps_data() into the pending parameters and decodes the
// parameter indices. It returns true when the element is usable: a
// header has been seen and every Huffman code was valid. The bit reader
// is limited to the sbr_extension() by the caller.
func (s *psState) parse(r *bitReader) bool {
	p := &s.cur
	prev := *p
	ok := s.parseData(r, p)
	if !ok || r.overrun() {
		*p = prev
		s.invalidate()
		return false
	}
	s.decodePending()
	return true
}

// parseData reads the syntax of ps_data() into p.
func (s *psState) parseData(r *bitReader, p *psParams) bool {
	header := r.bit()
	if header {
		p.enableIID = r.bit()
		if p.enableIID {
			p.iidMode = r.readInt(3)
			if p.iidMode > 5 {
				return false
			}
		}
		p.enableICC = r.bit()
		if p.enableICC {
			p.iccMode = r.readInt(3)
			if p.iccMode > 5 {
				return false
			}
		}
		p.enableExt = r.bit()
		s.hdrSeen = true
	}
	if !s.hdrSeen {
		return false
	}
	p.frameClass = r.readInt(1)
	p.numEnv = psNumEnvTab[p.frameClass][r.readInt(2)]
	if p.frameClass == 1 {
		for e := 0; e < p.numEnv; e++ {
			p.border[e] = r.readInt(5)
		}
	}
	// 8.6.5.1: stereo decoding starts at a frame whose parameters can be
	// decoded correctly: the first envelope may only be coded in time
	// when the previous ps_data() was decoded (time deltas between the
	// frame's own envelopes are always decodable).
	allDF := true
	quant := 0
	if p.iidMode >= 3 {
		quant = 1
	}
	for e := 0; e < p.numEnv; e++ {
		if !p.enableIID {
			break
		}
		dt := r.bit()
		allDF = allDF && !(dt && e == 0 && !s.valid)
		v := psVLCIIDDF[quant]
		if dt {
			v = psVLCIIDDT[quant]
		}
		lim := 7 + 8*quant
		for b := 0; b < p.nrIID(); b++ {
			x, ok := v.decode(r)
			if !ok {
				return false
			}
			switch {
			case dt && e == 0:
				x += s.lastIID[b]
			case dt:
				x += p.iid[e-1][b]
			case b > 0:
				x += p.iid[e][b-1]
			}
			p.iid[e][b] = min(max(x, -lim), lim)
		}
	}
	for e := 0; e < p.numEnv; e++ {
		if !p.enableICC {
			break
		}
		dt := r.bit()
		allDF = allDF && !(dt && e == 0 && !s.valid)
		v := psVLCICCDF
		if dt {
			v = psVLCICCDT
		}
		for b := 0; b < p.nrICC(); b++ {
			x, ok := v.decode(r)
			if !ok {
				return false
			}
			switch {
			case dt && e == 0:
				x += s.lastICC[b]
			case dt:
				x += p.icc[e-1][b]
			case b > 0:
				x += p.icc[e][b-1]
			}
			p.icc[e][b] = min(max(x, 0), 7)
		}
	}
	p.enableIPDOPD = false
	if p.enableExt {
		cnt := r.readInt(4)
		if cnt == 15 {
			cnt += r.readInt(8)
		}
		left := 8 * cnt
		if left > r.left() {
			return false
		}
		end := r.pos + left
		for left > 7 {
			id := r.readInt(2)
			left -= 2
			if id != 0 {
				continue // reserved versions carry no syntax (Table 8.10)
			}
			start := r.pos
			p.enableIPDOPD = r.bit()
			if p.enableIPDOPD {
				for e := 0; e < p.numEnv; e++ {
					if !s.parsePhase(r, p.ipd[:], e, psVLCIPDDT, psVLCIPDDF, &s.lastIPD, p.nrIPDOPD(), &allDF) ||
						!s.parsePhase(r, p.opd[:], e, psVLCOPDDT, psVLCOPDDF, &s.lastOPD, p.nrIPDOPD(), &allDF) {
						return false
					}
				}
			}
			r.skip(1) // reserved_ps
			left -= r.pos - start
			if left < 0 {
				return false
			}
		}
		r.pos = end
	}
	// 8.6.5.1 asks for a header frame with num_env > 0; the conformance
	// references start stereo output at the first decodable frame after
	// a header (num_env == 0 then means default parameters), which is
	// what is done here.
	if allDF {
		s.started = true
	}
	return true
}

// parsePhase reads ipd_data() or opd_data() (Tables 8.13, 8.14) for
// envelope e: indices are coded modulo 8.
func (s *psState) parsePhase(r *bitReader, par [][psMaxPhas]int, e int, vdt, vdf *vlc, last *[psMaxPhas]int, n int, allDF *bool) bool {
	dt := r.bit()
	*allDF = *allDF && !(dt && e == 0 && !s.valid)
	v := vdf
	if dt {
		v = vdt
	}
	for b := 0; b < n; b++ {
		x, ok := v.decode(r)
		if !ok {
			return false
		}
		switch {
		case dt && e == 0:
			x += last[b]
		case dt:
			x += par[e-1][b]
		case b > 0:
			x += par[e][b-1]
		}
		par[e][b] = x & 7
	}
	return true
}

// decodePending finishes a parsed element: it fixes up the border
// positions (8.6.4.6.2), applies Tables 8.50 to 8.52 to disabled
// parameters and records the last envelope for time-differential
// decoding of the next element.
func (s *psState) decodePending() {
	p := &s.cur
	ne := p.numEnv
	if p.frameClass == 0 {
		for e := 0; e < ne; e++ {
			p.border[e] = sbrCols*(e+1)/ne - 1
		}
	} else {
		// Borders must increase within the frame; clamp bad ones.
		for e := 0; e < ne; e++ {
			lo := 0
			if e > 0 {
				lo = p.border[e-1] + 1
			}
			p.border[e] = min(max(p.border[e], lo), sbrCols-1-(ne-1-e))
		}
	}
	if !p.enableIID {
		p.iid = [psMaxEnv][psMaxPar]int{}
		s.lastIID = [psMaxPar]int{}
	}
	if !p.enableICC {
		p.icc = [psMaxEnv][psMaxPar]int{}
		s.lastICC = [psMaxPar]int{}
	}
	if !p.enableIPDOPD {
		p.ipd = [psMaxEnv][psMaxPhas]int{}
		p.opd = [psMaxEnv][psMaxPhas]int{}
		s.lastIPD = [psMaxPhas]int{}
		s.lastOPD = [psMaxPhas]int{}
	}
	if ne > 0 {
		if p.enableIID {
			s.lastIID = p.iid[ne-1]
		}
		if p.enableICC {
			s.lastICC = p.icc[ne-1]
		}
		if p.enableIPDOPD {
			s.lastIPD = p.ipd[ne-1]
			s.lastOPD = p.opd[ne-1]
		}
	}
	s.valid = true
}

// invalidate drops the current element (bad syntax): the frame is then
// processed as if no ps_data() had been sent.
func (s *psState) invalidate() { s.valid = false }

// ready reports whether stereo output may start (8.6.5.1).
func (s *psState) ready() bool { return s.started && s.valid }
