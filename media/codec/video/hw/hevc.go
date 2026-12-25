package hw

import (
	"errors"
	"fmt"

	"browser/media/codec/video"
	"browser/media/codec/video/h264"
	"browser/media/codec/video/hevc"
)

// hevcState validates HEVC access units (parameter set identities and
// sizes, slice-to-PPS-to-SPS references, NAL sizes and types) and re-emits
// them as Annex B with parameter sets in band before IRAP pictures.
type hevcState struct {
	maxW, maxH, maxPix int
	format             h264.Format
	vps                [16][]byte
	sps                [16]*hevc.SPS
	pps                [64][]byte
	ppsSPS             [64]int
	active             *hevc.SPS
	nals               []h264.NAL
	out                []byte
}

type hevcInfo struct {
	picture, irap, newSeq bool
	w, h                  int
	profile, level        int
	bitDepth              int
	reorder               int
	params                [][]byte
	annexB                []byte
}

func newHEVCState(maxW, maxH, maxPix int) *hevcState {
	return &hevcState{maxW: maxW, maxH: maxH, maxPix: maxPix}
}

func (st *hevcState) reset() { st.active = nil }

func herr(err error) error {
	switch {
	case errors.Is(err, hevc.ErrLimit), errors.Is(err, h264.ErrNALTooLarge), errors.Is(err, h264.ErrTooManyNALs):
		return fmt.Errorf("%w: %v", video.ErrTooLarge, err)
	case errors.Is(err, hevc.ErrUnsupported):
		return fmt.Errorf("%w: %v", video.ErrUnsupported, err)
	}
	return fmt.Errorf("%w: %v", video.ErrCorrupt, err)
}

func (st *hevcState) configure(cfg []byte) error {
	st.format = h264.AnnexB
	if len(cfg) == 0 {
		return nil
	}
	c, err := hevc.ParseConfig(cfg)
	if err != nil {
		return herr(err)
	}
	if st.format, err = h264.FormatForLengthSize(c.LengthSize); err != nil {
		return herr(err)
	}
	for _, n := range c.NALs {
		if err := st.paramSet(n); err != nil {
			return err
		}
	}
	return nil
}

// paramSet stores a VPS/SPS/PPS; other types are ignored.
func (st *hevcState) paramSet(n []byte) error {
	if len(n) < 3 {
		return nil
	}
	switch hevc.NALType(n) {
	case hevc.NALVPS:
		id, err := hevc.ParseVPSID(n)
		if err != nil {
			return herr(err)
		}
		st.vps[id] = append([]byte(nil), n...)
	case hevc.NALSPS:
		s, err := hevc.ParseSPS(n, st.maxW, st.maxH, st.maxPix)
		if err != nil {
			return herr(err)
		}
		st.sps[s.ID] = s
	case hevc.NALPPS:
		p, s, err := hevc.ParsePPSIDs(n)
		if err != nil {
			return herr(err)
		}
		st.pps[p] = append([]byte(nil), n...)
		st.ppsSPS[p] = s
	}
	return nil
}

func (st *hevcState) parse(data []byte) (*hevcInfo, error) {
	var err error
	st.nals, err = h264.SplitNALs(st.nals, data, st.format, 4096, 16<<20)
	if err != nil {
		return nil, herr(err)
	}
	info := &hevcInfo{}
	var sps *hevc.SPS
	ppsID := -1
	inband := false
	st.out = st.out[:0]
	var slices [][]byte
	for _, n := range st.nals {
		d := n.Data
		if len(d) < 3 {
			continue
		}
		if hevc.LayerID(d) != 0 {
			continue // multi-layer extensions: base layer only
		}
		t := hevc.NALType(d)
		switch {
		case t == hevc.NALVPS || t == hevc.NALSPS || t == hevc.NALPPS:
			if err := st.paramSet(d); err != nil {
				return nil, err
			}
			inband = true
			slices = append(slices, d)
		case hevc.IsVCL(t):
			ss, err := hevc.ParseSliceStart(d)
			if err != nil {
				return nil, herr(err)
			}
			if st.pps[ss.PPSID] == nil {
				return nil, fmt.Errorf("%w: slice refers to missing PPS %d", video.ErrCorrupt, ss.PPSID)
			}
			s := st.sps[st.ppsSPS[ss.PPSID]]
			if s == nil || st.vps[s.VPSID] == nil {
				return nil, fmt.Errorf("%w: slice refers to missing SPS/VPS", video.ErrCorrupt)
			}
			if !info.picture {
				info.picture = true
				info.irap = hevc.IsIRAP(t)
				sps, ppsID = s, ss.PPSID
			} else if ss.PPSID != ppsID {
				return nil, fmt.Errorf("%w: slices of one picture use different PPS", video.ErrCorrupt)
			}
			if len(slices) >= 1024+16 {
				return nil, fmt.Errorf("%w: too many slices", video.ErrTooLarge)
			}
			slices = append(slices, d)
		case t == hevc.NALEOS || t == hevc.NALEOB:
			slices = append(slices, d)
		}
		// AUD, SEI, filler and reserved types are dropped.
	}
	if !info.picture {
		return info, nil
	}
	if sps.ChromaFormatIDC != 1 || sps.BitDepthLuma > 10 || sps.BitDepthChroma > 10 || sps.SeparateColourPlane {
		return nil, fmt.Errorf("%w: HEVC chroma format %d, %d/%d-bit", video.ErrUnsupported, sps.ChromaFormatIDC, sps.BitDepthLuma, sps.BitDepthChroma)
	}
	if !info.irap && (st.active == nil || st.active.Raw == nil || string(st.active.Raw) != string(sps.Raw)) {
		return nil, video.ErrNeedKeyFrame
	}
	info.newSeq = st.active == nil || string(st.active.Raw) != string(sps.Raw)
	st.active = sps
	info.w, info.h = sps.Size()
	info.profile, info.level, info.bitDepth = sps.ProfileIDC, sps.LevelIDC, sps.BitDepthLuma
	info.reorder = sps.MaxNumReorder
	info.params = [][]byte{st.vps[sps.VPSID], sps.Raw, st.pps[ppsID]}
	if info.irap && !inband {
		for _, p := range info.params {
			st.out = h264.AppendAnnexB(st.out, p)
		}
	}
	for _, d := range slices {
		st.out = h264.AppendAnnexB(st.out, d)
	}
	info.annexB = st.out
	return info, nil
}
