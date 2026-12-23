package vorbis

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sort"

	"browser/media"
	"browser/media/codec/audio"
)

// Setup-header structure limits (Vorbis I spec field widths).
const (
	maxFloor1Values = 65
	maxChannelsVorb = media.MaxChannels
)

func errSetup(msg string) error { return audio.Corruptf("vorbis: %s", msg) }

func errUnsupportedSetup(format string, args ...any) error {
	return audio.Unsupportedf("vorbis: "+format, args...)
}

// Info is the content of the identification header.
type Info struct {
	Channels   int
	SampleRate int
	Blocksize  [2]int // short, long
	BitrateMax int32
	BitrateNom int32
	BitrateMin int32
}

type floor0 struct {
	order, rate, barkMapSize, ampBits, ampOffset int
	books                                        []int
	maps                                         [2][]int32 // per blocksize: bark bin of each spectral line, -1 terminated
}

type floor1 struct {
	partClass  []uint8
	classDim   [16]int
	classSub   [16]uint
	classBook  [16]int
	subBook    [16][8]int
	mult       int
	x          []int // post X coordinates in bitstream order
	sorted     []int // indices of x in increasing x order
	low, high  []int // low/high neighbours of each post (spec 9.2.4)
	rangeValue int
	ybits      uint
}

type floor struct {
	typ int
	f0  *floor0
	f1  *floor1
}

type residue struct {
	typ             int
	begin, end      int
	partSize        int
	classifications int
	classbook       int
	cascade         [64]uint8
	books           [64][8]int16 // -1 = no book for that pass
	passes          int
	partVals        int // classifications^classbook.dim
}

type mapping struct {
	submaps     int
	couplingMag []int
	couplingAng []int
	mux         []int // channel -> submap
	subFloor    []int
	subResidue  []int
}

type mode struct {
	blockflag bool
	mapping   int
}

type setup struct {
	books    []*codebook
	floors   []floor
	residues []residue
	mappings []mapping
	modes    []mode
	modeBits uint
}

func checkHeaderPrefix(p []byte, typ byte) bool {
	return len(p) >= 7 && p[0] == typ && string(p[1:7]) == "vorbis"
}

// ParseIdentification parses the identification header packet.
func ParseIdentification(p []byte) (Info, error) {
	var in Info
	if !checkHeaderPrefix(p, 1) {
		return in, errSetup("not an identification header")
	}
	if len(p) < 30 {
		return in, errSetup("short identification header")
	}
	if v := binary.LittleEndian.Uint32(p[7:]); v != 0 {
		return in, errUnsupportedSetup("version %d", v)
	}
	in.Channels = int(p[11])
	in.SampleRate = int(binary.LittleEndian.Uint32(p[12:]))
	in.BitrateMax = int32(binary.LittleEndian.Uint32(p[16:]))
	in.BitrateNom = int32(binary.LittleEndian.Uint32(p[20:]))
	in.BitrateMin = int32(binary.LittleEndian.Uint32(p[24:]))
	b0, b1 := uint(p[28]&15), uint(p[28]>>4)
	if p[29]&1 == 0 {
		return in, errSetup("identification framing bit")
	}
	if in.Channels == 0 || in.SampleRate == 0 || in.SampleRate > 0x7fffffff {
		return in, errSetup("bad channels or sample rate")
	}
	if b0 < 6 || b1 > 13 || b0 > b1 {
		return in, errSetup("bad blocksizes")
	}
	in.Blocksize = [2]int{1 << b0, 1 << b1}
	if in.Channels > maxChannelsVorb {
		return in, errUnsupportedSetup("%d channels", in.Channels)
	}
	if in.SampleRate > media.MaxSampleRate {
		return in, errUnsupportedSetup("sample rate %d", in.SampleRate)
	}
	return in, nil
}

// commentLength returns the length of a comment header packet that starts
// p (followed by other data), or -1.
func commentLength(p []byte) int {
	if !checkHeaderPrefix(p, 3) {
		return -1
	}
	off := 7
	rd := func() (int, bool) {
		if len(p)-off < 4 {
			return 0, false
		}
		v := binary.LittleEndian.Uint32(p[off:])
		off += 4
		if uint64(v) > uint64(len(p)-off) {
			return 0, false
		}
		return int(v), true
	}
	n, ok := rd()
	if !ok {
		return -1
	}
	off += n
	cnt, ok := rd()
	if !ok {
		return -1
	}
	for i := 0; i < cnt; i++ {
		l, ok := rd()
		if !ok {
			return -1
		}
		off += l
	}
	if off >= len(p) || p[off]&1 == 0 {
		return -1
	}
	return off + 1
}

// SplitHeaders splits a codec configuration blob into the three Vorbis
// header packets. Accepted forms: Xiph lacing (Matroska CodecPrivate,
// the MP4 esds payload FFmpeg writes: 0x02, laced sizes, packets),
// 16-bit big-endian length-prefixed packets (FFmpeg's internal form), and
// the plain concatenation of the three packets.
func SplitHeaders(cfg []byte) (id, comment, setupPkt []byte, err error) {
	bad := errSetup("bad header configuration")
	if len(cfg) < 3 {
		return nil, nil, nil, bad
	}
	switch {
	case cfg[0] == 2:
		off := 1
		var sz [2]int
		for i := range sz {
			for {
				if off >= len(cfg) {
					return nil, nil, nil, bad
				}
				b := cfg[off]
				off++
				sz[i] += int(b)
				if b != 255 {
					break
				}
			}
		}
		if sz[0] > len(cfg)-off || sz[1] > len(cfg)-off-sz[0] {
			return nil, nil, nil, bad
		}
		id = cfg[off : off+sz[0]]
		comment = cfg[off+sz[0] : off+sz[0]+sz[1]]
		setupPkt = cfg[off+sz[0]+sz[1]:]
	case cfg[0] == 0 && cfg[1] == 30:
		off := 0
		var pk [3][]byte
		for i := range pk {
			if len(cfg)-off < 2 {
				return nil, nil, nil, bad
			}
			n := int(binary.BigEndian.Uint16(cfg[off:]))
			off += 2
			if n > len(cfg)-off {
				return nil, nil, nil, bad
			}
			pk[i] = cfg[off : off+n]
			off += n
		}
		id, comment, setupPkt = pk[0], pk[1], pk[2]
	case checkHeaderPrefix(cfg, 1) && len(cfg) > 30:
		id = cfg[:30]
		rest := cfg[30:]
		n := commentLength(rest)
		if n < 0 {
			// Missing comment header: accept identification + setup.
			if !checkHeaderPrefix(rest, 5) {
				return nil, nil, nil, bad
			}
			return id, nil, rest, nil
		}
		comment, setupPkt = rest[:n], rest[n:]
	default:
		return nil, nil, nil, bad
	}
	if !checkHeaderPrefix(id, 1) || !checkHeaderPrefix(setupPkt, 5) {
		return nil, nil, nil, bad
	}
	return id, comment, setupPkt, nil
}

// parseSetup parses the setup header (spec 4.2.4). With build false the
// codebooks are only skipped (enough for the mode table).
func parseSetup(p []byte, in *Info, build bool) (*setup, error) {
	if !checkHeaderPrefix(p, 5) {
		return nil, errSetup("not a setup header")
	}
	var br bitReader
	br.init(p[7:])
	s := &setup{}
	var budget setupBudget

	nb := int(br.read(8)) + 1
	s.books = make([]*codebook, nb)
	for i := range s.books {
		cb, err := readCodebook(&br, &budget, build)
		if err != nil {
			return nil, err
		}
		s.books[i] = cb
	}
	// Time domain transforms: placeholders, must be zero.
	nt := int(br.read(6)) + 1
	for i := 0; i < nt; i++ {
		if br.read(16) != 0 {
			return nil, errSetup("bad time domain transform")
		}
	}
	nf := int(br.read(6)) + 1
	s.floors = make([]floor, nf)
	for i := range s.floors {
		if err := s.readFloor(&br, &s.floors[i]); err != nil {
			return nil, err
		}
	}
	nr := int(br.read(6)) + 1
	s.residues = make([]residue, nr)
	for i := range s.residues {
		if err := s.readResidue(&br, &s.residues[i]); err != nil {
			return nil, err
		}
	}
	nm := int(br.read(6)) + 1
	s.mappings = make([]mapping, nm)
	for i := range s.mappings {
		if err := s.readMapping(&br, &s.mappings[i], in.Channels); err != nil {
			return nil, err
		}
	}
	nmodes := int(br.read(6)) + 1
	s.modes = make([]mode, nmodes)
	for i := range s.modes {
		m := &s.modes[i]
		m.blockflag = br.readBool()
		wt := br.read(16)
		tt := br.read(16)
		m.mapping = int(br.read(8))
		if br.eop {
			return nil, errSetup("truncated modes")
		}
		if wt != 0 || tt != 0 || m.mapping >= nm {
			return nil, errSetup("bad mode")
		}
	}
	if !br.readBool() || br.eop {
		return nil, errSetup("setup framing bit")
	}
	s.modeBits = ilog(nmodes - 1)
	if build {
		if err := s.validate(in); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *setup) bookOK(b int) bool { return b >= 0 && b < len(s.books) }

func (s *setup) readFloor(br *bitReader, f *floor) error {
	f.typ = int(br.read(16))
	switch f.typ {
	case 0:
		f0 := &floor0{}
		f0.order = int(br.read(8))
		f0.rate = int(br.read(16))
		f0.barkMapSize = int(br.read(16))
		f0.ampBits = int(br.read(6))
		f0.ampOffset = int(br.read(8))
		n := int(br.read(4)) + 1
		if br.eop || f0.order < 1 || f0.rate < 1 || f0.barkMapSize < 1 || f0.ampBits > 32 {
			return errSetup("bad floor 0")
		}
		f0.books = make([]int, n)
		for i := range f0.books {
			b := int(br.read(8))
			if !s.bookOK(b) {
				return errSetup("bad floor 0 book")
			}
			f0.books[i] = b
		}
		f.f0 = f0
	case 1:
		f1 := &floor1{}
		np := int(br.read(5))
		f1.partClass = make([]uint8, np)
		maxClass := -1
		for i := range f1.partClass {
			c := uint8(br.read(4))
			f1.partClass[i] = c
			if int(c) > maxClass {
				maxClass = int(c)
			}
		}
		for c := 0; c <= maxClass; c++ {
			f1.classDim[c] = int(br.read(3)) + 1
			f1.classSub[c] = uint(br.read(2))
			if f1.classSub[c] > 0 {
				f1.classBook[c] = int(br.read(8))
				if !s.bookOK(f1.classBook[c]) {
					return errSetup("bad floor 1 class book")
				}
			}
			for k := 0; k < 1<<f1.classSub[c]; k++ {
				b := int(br.read(8)) - 1
				if b >= len(s.books) {
					return errSetup("bad floor 1 subclass book")
				}
				f1.subBook[c][k] = b
			}
		}
		f1.mult = int(br.read(2)) + 1
		rb := uint(br.read(4))
		f1.x = []int{0, 1 << rb}
		for _, c := range f1.partClass {
			for j := 0; j < f1.classDim[c]; j++ {
				if len(f1.x) >= maxFloor1Values {
					return errSetup("too many floor 1 posts")
				}
				f1.x = append(f1.x, int(br.read(rb)))
			}
		}
		if br.eop {
			return errSetup("truncated floor 1")
		}
		f1.sorted = make([]int, len(f1.x))
		for i := range f1.sorted {
			f1.sorted[i] = i
		}
		sort.SliceStable(f1.sorted, func(a, b int) bool { return f1.x[f1.sorted[a]] < f1.x[f1.sorted[b]] })
		for i := 1; i < len(f1.sorted); i++ {
			if f1.x[f1.sorted[i]] == f1.x[f1.sorted[i-1]] {
				return errSetup("duplicate floor 1 post")
			}
		}
		f1.low = make([]int, len(f1.x))
		f1.high = make([]int, len(f1.x))
		for i := 2; i < len(f1.x); i++ {
			lo, hi := 0, 1
			lx, hx := -1, 1<<30
			for j := 0; j < i; j++ {
				x := f1.x[j]
				if x < f1.x[i] && x > lx {
					lx, lo = x, j
				}
				if x > f1.x[i] && x < hx {
					hx, hi = x, j
				}
			}
			f1.low[i], f1.high[i] = lo, hi
		}
		f1.rangeValue = [4]int{256, 128, 86, 64}[f1.mult-1]
		f1.ybits = ilog(f1.rangeValue - 1)
		f.f1 = f1
	default:
		return errSetup("bad floor type")
	}
	return nil
}

func (s *setup) readResidue(br *bitReader, r *residue) error {
	r.typ = int(br.read(16))
	if r.typ > 2 {
		return errSetup("bad residue type")
	}
	r.begin = int(br.read(24))
	r.end = int(br.read(24))
	r.partSize = int(br.read(24)) + 1
	r.classifications = int(br.read(6)) + 1
	r.classbook = int(br.read(8))
	if !s.bookOK(r.classbook) {
		return errSetup("bad residue class book")
	}
	for i := 0; i < r.classifications; i++ {
		c := br.read(3)
		if br.readBool() {
			c |= br.read(5) << 3
		}
		r.cascade[i] = uint8(c)
	}
	for i := 0; i < r.classifications; i++ {
		for j := 0; j < 8; j++ {
			r.books[i][j] = -1
			if r.cascade[i]&(1<<j) != 0 {
				b := int(br.read(8))
				if !s.bookOK(b) {
					return errSetup("bad residue book")
				}
				r.books[i][j] = int16(b)
				if j+1 > r.passes {
					r.passes = j + 1
				}
			}
		}
	}
	if br.eop {
		return errSetup("truncated residue")
	}
	return nil
}

func (s *setup) readMapping(br *bitReader, m *mapping, channels int) error {
	if br.read(16) != 0 {
		return errSetup("bad mapping type")
	}
	m.submaps = 1
	if br.readBool() {
		m.submaps = int(br.read(4)) + 1
	}
	if br.readBool() {
		steps := int(br.read(8)) + 1
		w := ilog(channels - 1)
		m.couplingMag = make([]int, steps)
		m.couplingAng = make([]int, steps)
		for i := 0; i < steps; i++ {
			mg, an := int(br.read(w)), int(br.read(w))
			if mg == an || mg >= channels || an >= channels {
				return errSetup("bad channel coupling")
			}
			m.couplingMag[i], m.couplingAng[i] = mg, an
		}
	}
	if br.read(2) != 0 {
		return errSetup("bad mapping reserved bits")
	}
	m.mux = make([]int, channels)
	if m.submaps > 1 {
		for i := range m.mux {
			m.mux[i] = int(br.read(4))
			if m.mux[i] >= m.submaps {
				return errSetup("bad mapping mux")
			}
		}
	}
	m.subFloor = make([]int, m.submaps)
	m.subResidue = make([]int, m.submaps)
	for i := 0; i < m.submaps; i++ {
		br.read(8) // time configuration placeholder
		m.subFloor[i] = int(br.read(8))
		m.subResidue[i] = int(br.read(8))
		if m.subFloor[i] >= len(s.floors) || m.subResidue[i] >= len(s.residues) {
			return errSetup("bad mapping submap")
		}
	}
	if br.eop {
		return errSetup("truncated mapping")
	}
	return nil
}

// validate checks the cross references that need the built codebooks.
func (s *setup) validate(in *Info) error {
	for i := range s.floors {
		f := &s.floors[i]
		if f.f0 != nil {
			for _, b := range f.f0.books {
				if s.books[b].lookup == 0 {
					return errSetup("floor 0 book without values")
				}
			}
			for k, bs := range in.Blocksize {
				f.f0.maps[k] = floor0Map(f.f0, bs/2)
			}
		}
	}
	for i := range s.residues {
		r := &s.residues[i]
		for c := 0; c < r.classifications; c++ {
			for j := 0; j < 8; j++ {
				if b := r.books[c][j]; b >= 0 && s.books[b].lookup == 0 {
					return errSetup("residue book without values")
				}
			}
		}
		cb := s.books[r.classbook]
		pv := 1
		for d := 0; d < cb.dim; d++ {
			pv *= r.classifications
			if pv > cb.entries {
				return errSetup("residue class book too small")
			}
		}
		r.partVals = pv
	}
	return nil
}

// headerSet is a parsed set of the three headers.
type headerSet struct {
	info  Info
	setup *setup
}

func parseHeaders(id, setupPkt []byte) (*headerSet, error) {
	in, err := ParseIdentification(id)
	if err != nil {
		return nil, err
	}
	s, err := parseSetup(setupPkt, &in, true)
	if err != nil {
		return nil, err
	}
	return &headerSet{info: in, setup: s}, nil
}

// PacketSizer computes Vorbis packet block sizes from the mode table,
// for containers that derive timestamps from packet durations (Ogg).
type PacketSizer struct {
	Info      Info
	blockflag []bool
	modeBits  uint
}

// NewPacketSizer parses the identification and setup headers (the setup
// codebooks are skipped, not built).
func NewPacketSizer(id, setupPkt []byte) (*PacketSizer, error) {
	in, err := ParseIdentification(id)
	if err != nil {
		return nil, err
	}
	s, err := parseSetup(setupPkt, &in, false)
	if err != nil {
		return nil, err
	}
	ps := &PacketSizer{Info: in, modeBits: s.modeBits}
	for _, m := range s.modes {
		ps.blockflag = append(ps.blockflag, m.blockflag)
	}
	return ps, nil
}

// BlockSize returns the block size of an audio packet, or 0 for a header
// or invalid packet. A packet decodes to prev/4 + cur/4 samples, where
// prev is the previous packet's block size (none for the first packet).
func (ps *PacketSizer) BlockSize(p []byte) int {
	if len(p) == 0 || p[0]&1 != 0 {
		return 0
	}
	var br bitReader
	br.init(p)
	br.read(1)
	m := int(br.read(ps.modeBits))
	if br.eop || m >= len(ps.blockflag) {
		return 0
	}
	if ps.blockflag[m] {
		return ps.Info.Blocksize[1]
	}
	return ps.Info.Blocksize[0]
}

// IsHeader reports whether p is a Vorbis header packet of the given type
// (1 identification, 3 comment, 5 setup).
func IsHeader(p []byte, typ byte) bool { return checkHeaderPrefix(p, typ) }

// XiphLace builds the Matroska-style CodecPrivate from the three headers.
func XiphLace(id, comment, setupPkt []byte) []byte {
	var b bytes.Buffer
	b.WriteByte(2)
	for _, p := range [][]byte{id, comment} {
		n := len(p)
		for n >= 255 {
			b.WriteByte(255)
			n -= 255
		}
		b.WriteByte(byte(n))
	}
	b.Write(id)
	b.Write(comment)
	b.Write(setupPkt)
	return b.Bytes()
}

func (in Info) String() string {
	return fmt.Sprintf("vorbis %d Hz %d ch blocks %d/%d", in.SampleRate, in.Channels, in.Blocksize[0], in.Blocksize[1])
}
