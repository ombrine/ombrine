package rtp

import "fmt"

// Dependency descriptor RTP header extension (AV1 RTP specification,
// appendix A). The template structure arrives on key frames and applies to
// later packets; the parser takes the current structure as an argument.

// Bounds from the specification (and libwebrtc's).
const (
	DDMaxTemplates     = 64
	DDMaxDecodeTargets = 32
	DDMaxSpatialLayers = 4 // 2 bits of spatial id
	ddMaxFDiffs        = 16
)

var errDD = fmt.Errorf("rtp: malformed dependency descriptor: %w", errPayload)

// DTI values (decode target indication).
const (
	DTINotPresent  = 0
	DTIDiscardable = 1
	DTISwitch      = 2
	DTIRequired    = 3
)

// DDTemplate is one frame dependency template.
type DDTemplate struct {
	SpatialID, TemporalID int
	DTIs                  []uint8 // per decode target
	FDiffs                []int   // frame number differences of references
	ChainDiffs            []int   // per chain
}

// DDResolution is a render resolution of a spatial layer.
type DDResolution struct{ Width, Height int }

// DDStructure is the template dependency structure.
type DDStructure struct {
	TemplateIDOffset int
	DecodeTargets    int
	Templates        []DDTemplate
	Chains           int
	ProtectedBy      []int // decode target -> chain
	Resolutions      []DDResolution
}

// DependencyDescriptor is one parsed extension value.
type DependencyDescriptor struct {
	StartOfFrame, EndOfFrame bool
	TemplateID               int
	FrameNumber              uint16
	// Structure is set when this packet carries a new structure (which
	// then applies to this packet and the following ones).
	Structure *DDStructure
	// ActiveDecodeTargets is a bitmask; HasActive says whether the packet
	// set it (a new structure activates all targets).
	ActiveDecodeTargets uint32
	HasActive           bool
	SpatialID           int
	TemporalID          int
	DTIs                []uint8
	FDiffs              []int
	ChainDiffs          []int
}

type ddReader struct {
	b   []byte
	pos int // bit position
	err bool
}

func (r *ddReader) f(n int) uint32 {
	var v uint32
	for i := 0; i < n; i++ {
		if r.pos >= 8*len(r.b) {
			r.err = true
			return 0
		}
		v = v<<1 | uint32(r.b[r.pos/8]>>(7-uint(r.pos%8)))&1
		r.pos++
	}
	return v
}

func (r *ddReader) ns(n uint32) uint32 {
	if n <= 1 {
		return 0
	}
	w := 0
	for x := n; x != 0; x >>= 1 {
		w++
	}
	m := uint32(1)<<uint(w) - n
	v := r.f(w - 1)
	if v < m {
		return v
	}
	return v<<1 - m + r.f(1)
}

// ParseDependencyDescriptor parses one extension value. cur is the
// structure in effect (nil before the first key frame); a packet that
// needs a structure while cur is nil and carries none fails.
func ParseDependencyDescriptor(b []byte, cur *DDStructure) (DependencyDescriptor, error) {
	var d DependencyDescriptor
	if len(b) < 3 {
		return d, errDD
	}
	r := &ddReader{b: b}
	d.StartOfFrame = r.f(1) == 1
	d.EndOfFrame = r.f(1) == 1
	d.TemplateID = int(r.f(6))
	d.FrameNumber = uint16(r.f(16))
	customDTIs, customFDiffs, customChains := false, false, false
	if len(b) > 3 {
		structPresent := r.f(1) == 1
		activePresent := r.f(1) == 1
		customDTIs = r.f(1) == 1
		customFDiffs = r.f(1) == 1
		customChains = r.f(1) == 1
		if structPresent {
			s, err := parseDDStructure(r)
			if err != nil {
				return d, err
			}
			d.Structure = s
			cur = s
			d.ActiveDecodeTargets = uint32(uint64(1)<<uint(s.DecodeTargets) - 1)
			d.HasActive = true
		}
		if activePresent {
			if cur == nil {
				return d, errDD
			}
			d.ActiveDecodeTargets = r.f(cur.DecodeTargets)
			d.HasActive = true
		}
	}
	if cur == nil || len(cur.Templates) == 0 {
		return d, errDD
	}
	idx := (d.TemplateID + DDMaxTemplates - cur.TemplateIDOffset) % DDMaxTemplates
	if idx >= len(cur.Templates) {
		return d, errDD
	}
	t := &cur.Templates[idx]
	d.SpatialID, d.TemporalID = t.SpatialID, t.TemporalID
	if customDTIs {
		d.DTIs = make([]uint8, cur.DecodeTargets)
		for i := range d.DTIs {
			d.DTIs[i] = uint8(r.f(2))
		}
	} else {
		d.DTIs = t.DTIs
	}
	if customFDiffs {
		for sz := r.f(2); sz != 0 && !r.err; sz = r.f(2) {
			if len(d.FDiffs) == ddMaxFDiffs {
				return d, errDD
			}
			d.FDiffs = append(d.FDiffs, int(r.f(4*int(sz)))+1)
		}
	} else {
		d.FDiffs = t.FDiffs
	}
	if customChains {
		d.ChainDiffs = make([]int, cur.Chains)
		for i := range d.ChainDiffs {
			d.ChainDiffs[i] = int(r.f(8))
		}
	} else {
		d.ChainDiffs = t.ChainDiffs
	}
	if r.err {
		return d, errDD
	}
	return d, nil
}

func parseDDStructure(r *ddReader) (*DDStructure, error) {
	s := &DDStructure{}
	s.TemplateIDOffset = int(r.f(6))
	s.DecodeTargets = int(r.f(5)) + 1
	// template_layers
	spatial, temporal := 0, 0
	for {
		if len(s.Templates) == DDMaxTemplates || r.err {
			return nil, errDD
		}
		s.Templates = append(s.Templates, DDTemplate{SpatialID: spatial, TemporalID: temporal})
		idc := r.f(2)
		if idc == 3 {
			break
		}
		switch idc {
		case 1:
			temporal++
			if temporal > 7 {
				return nil, errDD
			}
		case 2:
			temporal = 0
			spatial++
			if spatial >= DDMaxSpatialLayers {
				return nil, errDD
			}
		}
	}
	maxSpatial := spatial
	for i := range s.Templates {
		t := &s.Templates[i]
		t.DTIs = make([]uint8, s.DecodeTargets)
		for j := range t.DTIs {
			t.DTIs[j] = uint8(r.f(2))
		}
	}
	for i := range s.Templates {
		t := &s.Templates[i]
		for r.f(1) == 1 && !r.err {
			if len(t.FDiffs) == ddMaxFDiffs {
				return nil, errDD
			}
			t.FDiffs = append(t.FDiffs, int(r.f(4))+1)
		}
	}
	s.Chains = int(r.ns(uint32(s.DecodeTargets + 1)))
	if s.Chains > 0 {
		s.ProtectedBy = make([]int, s.DecodeTargets)
		for i := range s.ProtectedBy {
			s.ProtectedBy[i] = int(r.ns(uint32(s.Chains)))
		}
		for i := range s.Templates {
			t := &s.Templates[i]
			t.ChainDiffs = make([]int, s.Chains)
			for j := range t.ChainDiffs {
				t.ChainDiffs[j] = int(r.f(4))
			}
		}
	}
	if r.f(1) == 1 { // resolutions_present_flag
		for i := 0; i <= maxSpatial; i++ {
			w := int(r.f(16)) + 1
			h := int(r.f(16)) + 1
			s.Resolutions = append(s.Resolutions, DDResolution{w, h})
		}
	}
	if r.err {
		return nil, errDD
	}
	return s, nil
}

type ddWriter struct {
	b   []byte
	pos int
}

func (w *ddWriter) f(n int, v uint32) {
	for i := n - 1; i >= 0; i-- {
		if w.pos%8 == 0 {
			w.b = append(w.b, 0)
		}
		if v>>uint(i)&1 != 0 {
			w.b[len(w.b)-1] |= 1 << (7 - uint(w.pos%8))
		}
		w.pos++
	}
}

func (w *ddWriter) ns(n, v uint32) {
	if n <= 1 {
		return
	}
	bits := 0
	for x := n; x != 0; x >>= 1 {
		bits++
	}
	m := uint32(1)<<uint(bits) - n
	if v < m {
		w.f(bits-1, v)
		return
	}
	w.f(bits, v+m)
}

// AppendDependencyDescriptor writes d. When d.Structure is set it is
// written (with all decode targets active unless d.HasActive). Template
// fields are always written in full (custom DTIs, fdiffs and chains) when
// they differ from the template of cur (or of d.Structure).
func AppendDependencyDescriptor(dst []byte, d *DependencyDescriptor, cur *DDStructure) ([]byte, error) {
	s := cur
	if d.Structure != nil {
		s = d.Structure
	}
	if s == nil {
		return dst, errDD
	}
	idx := (d.TemplateID + DDMaxTemplates - s.TemplateIDOffset) % DDMaxTemplates
	if idx >= len(s.Templates) {
		return dst, errDD
	}
	t := &s.Templates[idx]
	customDTIs := d.DTIs != nil && !equalU8(d.DTIs, t.DTIs)
	customFDiffs := d.FDiffs != nil && !equalInt(d.FDiffs, t.FDiffs)
	customChains := d.ChainDiffs != nil && !equalInt(d.ChainDiffs, t.ChainDiffs)
	w := &ddWriter{b: dst[len(dst):]}
	w.f(1, b2u(d.StartOfFrame))
	w.f(1, b2u(d.EndOfFrame))
	w.f(6, uint32(d.TemplateID))
	w.f(16, uint32(d.FrameNumber))
	activePresent := d.HasActive && (d.Structure == nil || d.ActiveDecodeTargets != uint32(uint64(1)<<uint(s.DecodeTargets)-1))
	if d.Structure != nil || activePresent || customDTIs || customFDiffs || customChains {
		w.f(1, b2u(d.Structure != nil))
		w.f(1, b2u(activePresent))
		w.f(1, b2u(customDTIs))
		w.f(1, b2u(customFDiffs))
		w.f(1, b2u(customChains))
		if d.Structure != nil {
			if err := writeDDStructure(w, d.Structure); err != nil {
				return dst, err
			}
		}
		if activePresent {
			w.f(s.DecodeTargets, d.ActiveDecodeTargets)
		}
	}
	if customDTIs {
		if len(d.DTIs) != s.DecodeTargets {
			return dst, errDD
		}
		for _, v := range d.DTIs {
			w.f(2, uint32(v))
		}
	}
	if customFDiffs {
		for _, fd := range d.FDiffs {
			v := uint32(fd - 1)
			switch {
			case fd < 1 || fd > 1<<12:
				return dst, errDD
			case v < 1<<4:
				w.f(2, 1)
				w.f(4, v)
			case v < 1<<8:
				w.f(2, 2)
				w.f(8, v)
			default:
				w.f(2, 3)
				w.f(12, v)
			}
		}
		w.f(2, 0)
	}
	if customChains {
		if len(d.ChainDiffs) != s.Chains {
			return dst, errDD
		}
		for _, v := range d.ChainDiffs {
			w.f(8, uint32(v))
		}
	}
	return append(dst, w.b...), nil
}

func writeDDStructure(w *ddWriter, s *DDStructure) error {
	if s.DecodeTargets < 1 || s.DecodeTargets > DDMaxDecodeTargets || len(s.Templates) == 0 || len(s.Templates) > DDMaxTemplates {
		return errDD
	}
	w.f(6, uint32(s.TemplateIDOffset))
	w.f(5, uint32(s.DecodeTargets-1))
	for i := range s.Templates {
		t := &s.Templates[i]
		if i+1 == len(s.Templates) {
			w.f(2, 3)
			break
		}
		n := &s.Templates[i+1]
		switch {
		case n.SpatialID == t.SpatialID && n.TemporalID == t.TemporalID:
			w.f(2, 0)
		case n.SpatialID == t.SpatialID && n.TemporalID == t.TemporalID+1:
			w.f(2, 1)
		case n.SpatialID == t.SpatialID+1 && n.TemporalID == 0:
			w.f(2, 2)
		default:
			return errDD
		}
	}
	for i := range s.Templates {
		if len(s.Templates[i].DTIs) != s.DecodeTargets {
			return errDD
		}
		for _, v := range s.Templates[i].DTIs {
			w.f(2, uint32(v))
		}
	}
	for i := range s.Templates {
		for _, fd := range s.Templates[i].FDiffs {
			if fd < 1 || fd > 16 {
				return errDD
			}
			w.f(1, 1)
			w.f(4, uint32(fd-1))
		}
		w.f(1, 0)
	}
	w.ns(uint32(s.DecodeTargets+1), uint32(s.Chains))
	if s.Chains > 0 {
		if len(s.ProtectedBy) != s.DecodeTargets {
			return errDD
		}
		for _, c := range s.ProtectedBy {
			w.ns(uint32(s.Chains), uint32(c))
		}
		for i := range s.Templates {
			if len(s.Templates[i].ChainDiffs) != s.Chains {
				return errDD
			}
			for _, c := range s.Templates[i].ChainDiffs {
				w.f(4, uint32(c))
			}
		}
	}
	w.f(1, b2u(len(s.Resolutions) > 0))
	for _, r := range s.Resolutions {
		w.f(16, uint32(r.Width-1))
		w.f(16, uint32(r.Height-1))
	}
	return nil
}

func b2u(b bool) uint32 {
	if b {
		return 1
	}
	return 0
}

func equalU8(a, b []uint8) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalInt(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
