package avif

import (
	"slices"

	"browser/imagecodec/internal/common"
)

// Container parsing: ftyp, the 'meta' box of HEIF (ISO/IEC 23008-12) with
// its item graph, and (in track.go) the 'moov' box of animated files.

// Structural limits. They are far above anything a real AVIF file uses
// and keep hostile inputs from building huge item graphs.
const (
	maxItems       = 1 << 14 // items in iinf
	maxProperties  = 1 << 14 // boxes in ipco
	maxAssocs      = 1 << 16 // property associations over all items
	maxRefs        = 1 << 16 // item reference targets over all iref entries
	maxRefBoxes    = 1 << 15 // reference boxes in iref (empty ones too)
	maxExtents     = 1 << 14 // iloc extents over all items
	maxGridDim     = 256     // rows or columns of an image grid
	maxBrands      = 256     // compatible brands looked at in ftyp
	minTileCharged = 64 * 64 // pixels charged per decoded tile at least
)

type extent struct{ off, length uint64 }

type itemLoc struct {
	method  uint8 // construction_method: 0 file offset, 1 idat offset
	dataRef uint16
	extents []extent
}

type propAssoc struct {
	idx       int // index into meta.props
	essential bool
}

type item struct {
	id        uint32
	typ       string // item_type: av01, grid, Exif, mime, ...
	hidden    bool
	protected bool
	loc       *itemLoc
	props     []propAssoc
	ipmaSeen  bool
	pos       int // index in meta.items (file order)
}

// refKey selects the references of one type from (or to) one item.
type refKey struct {
	typ string
	id  uint32
}

// refEdge is one reference of type typ from item from to item to.
type refEdge struct {
	typ      string
	from, to uint32
}

type meta struct {
	primary    uint32
	hasPrimary bool
	items      []*item
	byID       map[uint32]*item
	props      []property
	// Item references (iref), indexed so that every lookup is a map
	// access: refsOut lists the targets from an item in file order,
	// refsIn the sources referring to an item, refSet every edge.
	refsOut map[refKey][]uint32
	refsIn  map[refKey][]uint32
	refSet  map[refEdge]struct{}
	idat    []byte
	hasIdat bool
}

// file is a parsed AVIF file.
type file struct {
	data  []byte
	major string
	// compat holds the compatible brands (bounded by maxBrands).
	compat []string
	meta   *meta
	moov   []byte // payload of the moov box, nil if absent
	// truncated reports that the top-level box list ended inside a box.
	truncated bool
}

func (f *file) hasBrand(b string) bool {
	if f.major == b {
		return true
	}
	for _, c := range f.compat {
		if c == b {
			return true
		}
	}
	return false
}

func fourCC(b []byte) string {
	if len(b) < 4 {
		return ""
	}
	return string(b[:4])
}

// Sniff reports whether header starts with an ftyp box whose major or
// compatible brands include "avif" (still images) or "avis" (image
// sequences). Plain HEIC files (heic/mif1 without an AVIF brand) are not
// claimed. Only the bytes present are examined.
func Sniff(header []byte) bool {
	if len(header) < 12 || string(header[4:8]) != "ftyp" {
		return false
	}
	size := uint64(header[0])<<24 | uint64(header[1])<<16 | uint64(header[2])<<8 | uint64(header[3])
	end := uint64(len(header))
	if size >= 16 && size < end {
		end = size
	}
	if size != 0 && size < 16 {
		return false
	}
	isAVIF := func(b string) bool { return b == "avif" || b == "avis" }
	if isAVIF(string(header[8:12])) {
		return true
	}
	// Compatible brands follow the 4-byte minor version.
	n := 0
	for off := uint64(16); off+4 <= end && n < maxBrands; off += 4 {
		if isAVIF(string(header[off : off+4])) {
			return true
		}
		n++
	}
	return false
}

// parseFile parses the top-level boxes. A truncated file is not an error
// as long as the boxes needed later are complete; callers check f.meta /
// f.moov and f.truncated.
func parseFile(data []byte) (*file, error) {
	f := &file{data: data}
	it := boxIter{b: data}
	first := true
	for {
		bx, ok := it.next()
		if !ok {
			break
		}
		if first {
			if !bx.is("ftyp") {
				return nil, common.Errorf(common.ErrFormat, "avif: first box is %q, not ftyp", bx.typ[:])
			}
			first = false
			if bx.truncated || len(bx.payload) < 8 {
				return nil, common.Errorf(common.ErrTruncated, "avif: truncated ftyp")
			}
			f.major = fourCC(bx.payload)
			for off := 8; off+4 <= len(bx.payload) && len(f.compat) < maxBrands; off += 4 {
				f.compat = append(f.compat, fourCC(bx.payload[off:]))
			}
			continue
		}
		switch {
		case bx.is("meta"):
			if f.meta != nil {
				return nil, common.Errorf(common.ErrFormat, "avif: more than one meta box")
			}
			if bx.truncated {
				f.truncated = true
				return f, nil
			}
			m, err := parseMeta(bx.payload)
			if err != nil {
				return nil, err
			}
			f.meta = m
		case bx.is("moov"):
			if f.moov != nil {
				return nil, common.Errorf(common.ErrFormat, "avif: more than one moov box")
			}
			if bx.truncated {
				f.truncated = true
				return f, nil
			}
			f.moov = bx.payload
		}
		if bx.truncated {
			f.truncated = true
		}
	}
	if it.err != nil {
		return nil, it.err
	}
	if it.truncated {
		f.truncated = true
	}
	if first {
		if len(data) < 16 {
			return nil, common.Errorf(common.ErrTruncated, "avif: no ftyp box")
		}
		return nil, common.Errorf(common.ErrFormat, "avif: no ftyp box")
	}
	if !f.hasBrand("avif") && !f.hasBrand("avis") {
		return nil, common.Errorf(common.ErrFormat, "avif: ftyp has no avif or avis brand")
	}
	return f, nil
}

func parseMeta(b []byte) (*meta, error) {
	r := reader{b: b}
	version, _ := r.fullBox()
	if !r.ok() {
		return nil, common.Errorf(common.ErrFormat, "avif: short meta box")
	}
	if version != 0 {
		return nil, common.Errorf(common.ErrUnsupported, "avif: meta box version %d", version)
	}
	m := &meta{byID: map[uint32]*item{}}
	var hdlr, iloc, iinf, iprp, pitm, iref []byte
	var seen [6]bool
	it := boxIter{b: r.b}
	for {
		bx, ok := it.next()
		if !ok {
			break
		}
		if bx.truncated {
			return nil, common.Errorf(common.ErrFormat, "avif: box %q overruns meta", bx.typ[:])
		}
		var dst *[]byte
		k := -1
		switch {
		case bx.is("hdlr"):
			dst, k = &hdlr, 0
		case bx.is("iloc"):
			dst, k = &iloc, 1
		case bx.is("iinf"):
			dst, k = &iinf, 2
		case bx.is("iprp"):
			dst, k = &iprp, 3
		case bx.is("pitm"):
			dst, k = &pitm, 4
		case bx.is("iref"):
			dst, k = &iref, 5
		case bx.is("idat"):
			if m.hasIdat {
				return nil, common.Errorf(common.ErrFormat, "avif: duplicate idat box")
			}
			m.idat, m.hasIdat = bx.payload, true
		}
		if dst != nil {
			if seen[k] {
				return nil, common.Errorf(common.ErrFormat, "avif: duplicate %q box in meta", bx.typ[:])
			}
			seen[k] = true
			*dst = bx.payload
		}
	}
	if it.err != nil {
		return nil, it.err
	}
	if it.truncated {
		return nil, common.Errorf(common.ErrFormat, "avif: meta box contents truncated")
	}
	if !seen[0] {
		return nil, common.Errorf(common.ErrFormat, "avif: meta box without hdlr")
	}
	hr := reader{b: hdlr}
	hr.fullBox()
	hr.u32() // pre_defined
	handler := fourCC(hr.bytes(4))
	if !hr.ok() {
		return nil, common.Errorf(common.ErrFormat, "avif: short hdlr box")
	}
	if handler != "pict" {
		return nil, common.Errorf(common.ErrFormat, "avif: meta handler %q is not pict", handler)
	}
	if seen[2] {
		if err := m.parseIinf(iinf); err != nil {
			return nil, err
		}
	}
	if seen[4] {
		pr := reader{b: pitm}
		v, _ := pr.fullBox()
		if v == 0 {
			m.primary = uint32(pr.u16())
		} else {
			m.primary = pr.u32()
		}
		if !pr.ok() {
			return nil, common.Errorf(common.ErrFormat, "avif: short pitm box")
		}
		m.hasPrimary = true
	}
	if seen[1] {
		if err := m.parseIloc(iloc); err != nil {
			return nil, err
		}
	}
	if seen[3] {
		if err := m.parseIprp(iprp); err != nil {
			return nil, err
		}
	}
	if seen[5] {
		if err := m.parseIref(iref); err != nil {
			return nil, err
		}
	}
	return m, nil
}

func (m *meta) parseIinf(b []byte) error {
	r := reader{b: b}
	v, _ := r.fullBox()
	if v == 0 {
		r.u16() // entry_count
	} else {
		r.u32()
	}
	if !r.ok() {
		return common.Errorf(common.ErrFormat, "avif: short iinf box")
	}
	// entry_count is not trusted: the infe boxes present are what counts.
	it := boxIter{b: r.b}
	for {
		bx, ok := it.next()
		if !ok {
			break
		}
		if bx.truncated {
			return common.Errorf(common.ErrFormat, "avif: infe overruns iinf")
		}
		if !bx.is("infe") {
			continue
		}
		if len(m.items) >= maxItems {
			return common.Errorf(common.ErrLimit, "avif: more than %d items", maxItems)
		}
		er := reader{b: bx.payload}
		ver, flags := er.fullBox()
		if ver < 2 {
			// Versions 0 and 1 carry no item_type; they cannot describe
			// image items. Skip them.
			continue
		}
		var id uint32
		if ver == 2 {
			id = uint32(er.u16())
		} else {
			id = er.u32()
		}
		prot := er.u16()
		typ := fourCC(er.bytes(4))
		if !er.ok() {
			return common.Errorf(common.ErrFormat, "avif: short infe box")
		}
		if _, dup := m.byID[id]; dup {
			return common.Errorf(common.ErrFormat, "avif: duplicate item id %d", id)
		}
		if id == 0 {
			return common.Errorf(common.ErrFormat, "avif: item id 0")
		}
		itm := &item{id: id, typ: typ, hidden: flags&1 != 0, protected: prot != 0, pos: len(m.items)}
		m.items = append(m.items, itm)
		m.byID[id] = itm
	}
	if it.err != nil {
		return it.err
	}
	if it.truncated {
		return common.Errorf(common.ErrFormat, "avif: iinf contents truncated")
	}
	return nil
}

func (m *meta) parseIloc(b []byte) error {
	r := reader{b: b}
	ver, _ := r.fullBox()
	if ver > 2 {
		return common.Errorf(common.ErrUnsupported, "avif: iloc version %d", ver)
	}
	s := r.u16()
	offSize, lenSize, baseSize, idxSize := int(s>>12), int(s>>8&15), int(s>>4&15), int(s&15)
	if ver == 0 {
		idxSize = 0
	}
	for _, n := range [...]int{offSize, lenSize, baseSize, idxSize} {
		if n != 0 && n != 4 && n != 8 {
			return common.Errorf(common.ErrFormat, "avif: iloc field size %d", n)
		}
	}
	var count uint32
	if ver < 2 {
		count = uint32(r.u16())
	} else {
		count = r.u32()
	}
	if !r.ok() {
		return common.Errorf(common.ErrFormat, "avif: short iloc box")
	}
	idSize := 2
	if ver == 2 {
		idSize = 4
	}
	// Every entry takes at least id + data_reference_index + extent_count
	// bytes, which bounds the loop by the payload size.
	minEntry := idSize + 2 + 2
	if ver > 0 {
		minEntry += 2
	}
	if uint64(count)*uint64(minEntry) > uint64(r.left()) {
		return common.Errorf(common.ErrFormat, "avif: iloc item count %d exceeds box size", count)
	}
	total := 0
	for i := uint32(0); i < count; i++ {
		var id uint32
		if idSize == 2 {
			id = uint32(r.u16())
		} else {
			id = r.u32()
		}
		loc := &itemLoc{}
		if ver > 0 {
			cm := r.u16()
			if cm>>4 != 0 {
				return common.Errorf(common.ErrFormat, "avif: iloc reserved bits set")
			}
			loc.method = uint8(cm & 15)
		}
		loc.dataRef = r.u16()
		base := r.uN(baseSize)
		n := int(r.u16())
		if !r.ok() {
			return common.Errorf(common.ErrFormat, "avif: short iloc box")
		}
		per := idxSize + offSize + lenSize
		if n*per > r.left() {
			return common.Errorf(common.ErrFormat, "avif: iloc extent count %d exceeds box size", n)
		}
		total += n
		if total > maxExtents {
			return common.Errorf(common.ErrLimit, "avif: more than %d extents", maxExtents)
		}
		if n > 0 {
			loc.extents = make([]extent, 0, n)
		}
		for e := 0; e < n; e++ {
			r.uN(idxSize) // item_reference_index (construction method 2 only)
			off := r.uN(offSize)
			ln := r.uN(lenSize)
			if off > ^uint64(0)-base {
				return common.Errorf(common.ErrFormat, "avif: iloc extent offset overflows")
			}
			loc.extents = append(loc.extents, extent{off: base + off, length: ln})
		}
		if !r.ok() {
			return common.Errorf(common.ErrFormat, "avif: short iloc box")
		}
		itm := m.byID[id]
		if itm == nil {
			continue // location of an item without infe: unusable
		}
		if itm.loc != nil {
			return common.Errorf(common.ErrFormat, "avif: duplicate iloc entry for item %d", id)
		}
		itm.loc = loc
	}
	return nil
}

func (m *meta) parseIprp(b []byte) error {
	it := boxIter{b: b}
	var ipco []byte
	haveIpco := false
	var ipmas [][]byte
	for {
		bx, ok := it.next()
		if !ok {
			break
		}
		if bx.truncated {
			return common.Errorf(common.ErrFormat, "avif: box overruns iprp")
		}
		switch {
		case bx.is("ipco"):
			if haveIpco {
				return common.Errorf(common.ErrFormat, "avif: duplicate ipco box")
			}
			ipco, haveIpco = bx.payload, true
		case bx.is("ipma"):
			if len(ipmas) >= 16 {
				return common.Errorf(common.ErrFormat, "avif: too many ipma boxes")
			}
			ipmas = append(ipmas, bx.payload)
		}
	}
	if it.err != nil {
		return it.err
	}
	if it.truncated {
		return common.Errorf(common.ErrFormat, "avif: iprp contents truncated")
	}
	pit := boxIter{b: ipco}
	for {
		bx, ok := pit.next()
		if !ok {
			break
		}
		if bx.truncated {
			return common.Errorf(common.ErrFormat, "avif: property overruns ipco")
		}
		if len(m.props) >= maxProperties {
			return common.Errorf(common.ErrLimit, "avif: more than %d properties", maxProperties)
		}
		m.props = append(m.props, parseProperty(bx))
	}
	if pit.err != nil {
		return pit.err
	}
	if pit.truncated {
		return common.Errorf(common.ErrFormat, "avif: ipco contents truncated")
	}
	total := 0
	for _, pb := range ipmas {
		r := reader{b: pb}
		ver, flags := r.fullBox()
		count := r.u32()
		if !r.ok() {
			return common.Errorf(common.ErrFormat, "avif: short ipma box")
		}
		idSize, idxSize := 2, 1
		if ver >= 1 {
			idSize = 4
		}
		if flags&1 != 0 {
			idxSize = 2
		}
		if uint64(count)*uint64(idSize+1) > uint64(r.left()) {
			return common.Errorf(common.ErrFormat, "avif: ipma entry count %d exceeds box size", count)
		}
		var prev uint32
		for i := uint32(0); i < count; i++ {
			var id uint32
			if idSize == 2 {
				id = uint32(r.u16())
			} else {
				id = r.u32()
			}
			n := int(r.u8())
			if !r.ok() || n*idxSize > r.left() {
				return common.Errorf(common.ErrFormat, "avif: short ipma box")
			}
			if i > 0 && id <= prev {
				return common.Errorf(common.ErrFormat, "avif: ipma item ids not increasing")
			}
			prev = id
			itm := m.byID[id]
			if itm != nil {
				if itm.ipmaSeen {
					return common.Errorf(common.ErrFormat, "avif: duplicate ipma entry for item %d", id)
				}
				itm.ipmaSeen = true
			}
			total += n
			if total > maxAssocs {
				return common.Errorf(common.ErrLimit, "avif: more than %d property associations", maxAssocs)
			}
			for j := 0; j < n; j++ {
				var essential bool
				var idx int
				if idxSize == 1 {
					v := r.u8()
					essential, idx = v&0x80 != 0, int(v&0x7f)
				} else {
					v := r.u16()
					essential, idx = v&0x8000 != 0, int(v&0x7fff)
				}
				if idx == 0 {
					if essential {
						return common.Errorf(common.ErrFormat, "avif: essential property index 0")
					}
					continue
				}
				if idx > len(m.props) {
					return common.Errorf(common.ErrFormat, "avif: property index %d out of range (%d properties)", idx, len(m.props))
				}
				if itm != nil {
					itm.props = append(itm.props, propAssoc{idx: idx - 1, essential: essential})
				}
			}
		}
	}
	return nil
}

func (m *meta) parseIref(b []byte) error {
	r := reader{b: b}
	ver, _ := r.fullBox()
	if !r.ok() {
		return common.Errorf(common.ErrFormat, "avif: short iref box")
	}
	if ver > 1 {
		return common.Errorf(common.ErrUnsupported, "avif: iref version %d", ver)
	}
	idSize := 2
	if ver == 1 {
		idSize = 4
	}
	total, boxes := 0, 0
	it := boxIter{b: r.b}
	for {
		bx, ok := it.next()
		if !ok {
			break
		}
		if bx.truncated {
			return common.Errorf(common.ErrFormat, "avif: reference overruns iref")
		}
		er := reader{b: bx.payload}
		from := uint32(er.uN(idSize))
		n := int(er.u16())
		if !er.ok() || n*idSize > er.left() {
			return common.Errorf(common.ErrFormat, "avif: short %q reference", bx.typ[:])
		}
		// Boxes count too, empty ones included.
		boxes++
		total += n
		if total > maxRefs || boxes > maxRefBoxes {
			return common.Errorf(common.ErrLimit, "avif: more than %d item references", maxRefs)
		}
		if m.refsOut == nil {
			m.refsOut = map[refKey][]uint32{}
			m.refsIn = map[refKey][]uint32{}
			m.refSet = map[refEdge]struct{}{}
		}
		typ := string(bx.typ[:])
		out := refKey{typ, from}
		for i := 0; i < n; i++ {
			to := uint32(er.uN(idSize))
			m.refsOut[out] = append(m.refsOut[out], to)
			e := refEdge{typ, from, to}
			if _, dup := m.refSet[e]; !dup {
				m.refSet[e] = struct{}{}
				in := refKey{typ, to}
				m.refsIn[in] = append(m.refsIn[in], from)
			}
		}
	}
	if it.err != nil {
		return it.err
	}
	if it.truncated {
		return common.Errorf(common.ErrFormat, "avif: iref contents truncated")
	}
	return nil
}

// refsFrom returns the targets of all references of type typ from item id,
// in file order (several boxes of one type are concatenated). The result
// must not be modified.
func (m *meta) refsFrom(typ string, id uint32) []uint32 {
	return m.refsOut[refKey{typ, id}]
}

// hasRef reports whether a reference of type typ goes from item from to
// item to.
func (m *meta) hasRef(typ string, from, to uint32) bool {
	_, ok := m.refSet[refEdge{typ, from, to}]
	return ok
}

// itemsReferring returns the items with a reference of type typ to item
// id, each once, in file (iinf) order. Unknown source ids are skipped.
func (m *meta) itemsReferring(typ string, id uint32) []*item {
	froms := m.refsIn[refKey{typ, id}]
	out := make([]*item, 0, len(froms))
	for _, f := range froms {
		if itm := m.byID[f]; itm != nil {
			out = append(out, itm)
		}
	}
	// refsIn holds each source once; order by position in iinf
	slices.SortFunc(out, func(a, b *item) int { return a.pos - b.pos })
	return out
}

// prop returns the first property of the given type associated with itm
// (HEIF: when a property type appears twice, the first one applies), or
// nil.
func (m *meta) prop(itm *item, typ string) *property {
	for _, a := range itm.props {
		if p := &m.props[a.idx]; p.typ == typ {
			return p
		}
	}
	return nil
}

// itemData returns the bytes of an item: its extents concatenated. A single
// extent is returned as a sub-slice without copying. budget bounds the
// bytes copied for multi-extent items over the whole decode.
func (f *file) itemData(itm *item, budget *int64) ([]byte, error) {
	loc := itm.loc
	if loc == nil {
		return nil, common.Errorf(common.ErrFormat, "avif: item %d has no location", itm.id)
	}
	if loc.dataRef != 0 {
		return nil, common.Errorf(common.ErrUnsupported, "avif: item %d stored in an external file", itm.id)
	}
	var src []byte
	switch loc.method {
	case 0:
		src = f.data
	case 1:
		if !f.meta.hasIdat {
			return nil, common.Errorf(common.ErrFormat, "avif: item %d in idat, but there is no idat box", itm.id)
		}
		src = f.meta.idat
	default:
		return nil, common.Errorf(common.ErrUnsupported, "avif: item %d uses construction method %d", itm.id, loc.method)
	}
	slice := func(e extent) ([]byte, error) {
		if e.off > uint64(len(src)) {
			return nil, f.outOfRange(loc.method, itm.id)
		}
		end := uint64(len(src))
		if e.length != 0 {
			if e.length > end-e.off {
				return nil, f.outOfRange(loc.method, itm.id)
			}
			end = e.off + e.length
		}
		return src[e.off:end], nil
	}
	switch len(loc.extents) {
	case 0:
		return nil, common.Errorf(common.ErrFormat, "avif: item %d has no extents", itm.id)
	case 1:
		return slice(loc.extents[0])
	}
	var total uint64
	parts := make([][]byte, 0, len(loc.extents))
	for _, e := range loc.extents {
		p, err := slice(e)
		if err != nil {
			return nil, err
		}
		total += uint64(len(p))
		if total > uint64(len(f.data)) {
			return nil, common.Errorf(common.ErrFormat, "avif: item %d extents add up to more than the file", itm.id)
		}
		parts = append(parts, p)
	}
	if int64(total) > *budget {
		return nil, common.Errorf(common.ErrLimit, "avif: item data copies exceed budget")
	}
	*budget -= int64(total)
	out := make([]byte, 0, total)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out, nil
}

func (f *file) outOfRange(method uint8, id uint32) error {
	if method == 0 {
		// The extent may lie beyond the part of the file we have.
		return common.Errorf(common.ErrTruncated, "avif: item %d data beyond end of file", id)
	}
	return common.Errorf(common.ErrFormat, "avif: item %d data beyond end of idat", id)
}
