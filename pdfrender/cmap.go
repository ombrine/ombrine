package pdfrender

import (
	"bytes"
	"sort"
	"unicode/utf16"

	"browser/pdfread"
)

// CMaps (PDF 32000-1 9.7.5, Adobe TN 5014/5411): codespace ranges, CID
// mappings (cidchar/cidrange, notdef ranges) and ToUnicode mappings
// (bfchar/bfrange). Ranges are stored unexpanded; the number of entries
// is bounded. Predefined CMaps: Identity-H/V and the Unicode ones
// (Uni*-UCS2-*, Uni*-UTF16-*), whose codes are taken as UTF-16BE.

const (
	maxCMapEntries = 1 << 17
	// maxCodespaces caps codespace ranges (real CMaps have a few; the
	// code splitter scans every range for every byte of shown text, so
	// 131072 of them made one Tj take tens of seconds)
	maxCodespaces = 256
	maxUseCMap    = 4
)

type codespace struct {
	n      int // bytes
	lo, hi [4]byte
}

type cidRange struct {
	lo, hi uint32
	n      int // code length in bytes (0: any)
	cid    uint32
}

type bfRange struct {
	lo, hi uint32
	dstOff uint32     // offset added to dst's last UTF-16 code unit at lo
	dst    []uint16   // UTF-16 base (incremented in the last unit by dstOff + (code - lo))
	arr    [][]uint16 // explicit array form
}

type cmap struct {
	name     string
	vertical bool
	spaces   []codespace
	cids     []cidRange // sorted by lo after finish
	bf       []bfRange
	bfFast   bool // bf is sorted by lo with non-overlapping ranges
	identity bool // Identity-H/V (2-byte, CID = code)
	unicode  bool // predefined Unicode CMap: code is UTF-16BE (CID unknown)
	entries  int
	bytes    int64 // retained slice bytes (dst/arr)
}

// predefinedCMap returns a predefined CMap by name.
func predefinedCMap(name string) *cmap {
	switch name {
	case "Identity-H", "Identity-V":
		return &cmap{name: name, identity: true, vertical: name == "Identity-V",
			spaces: []codespace{{n: 2, lo: [4]byte{0, 0}, hi: [4]byte{0xff, 0xff}}}}
	}
	if len(name) > 4 && name[:3] == "Uni" && (bytes.Contains([]byte(name), []byte("UCS2")) || bytes.Contains([]byte(name), []byte("UTF16"))) {
		return &cmap{name: name, unicode: true, vertical: name[len(name)-2:] == "-V",
			spaces: []codespace{{n: 2, lo: [4]byte{0, 0}, hi: [4]byte{0xff, 0xff}}}}
	}
	return nil
}

// next splits the next code off s: (code, length). Bytes that match no
// codespace consume the length of the shortest codespace (as Acrobat
// does) and map to CID 0.
func (c *cmap) next(s []byte) (code uint32, n int) {
	if len(c.spaces) == 0 {
		if len(s) >= 2 {
			return uint32(s[0])<<8 | uint32(s[1]), 2
		}
		return uint32(s[0]), 1
	}
	shortest := 4
	for k := 1; k <= 4 && k <= len(s); k++ {
		for _, sp := range c.spaces {
			if sp.n != k {
				continue
			}
			if sp.n < shortest {
				shortest = sp.n
			}
			ok := true
			for i := 0; i < k; i++ {
				if s[i] < sp.lo[i] || s[i] > sp.hi[i] {
					ok = false
					break
				}
			}
			if ok {
				var v uint32
				for i := 0; i < k; i++ {
					v = v<<8 | uint32(s[i])
				}
				return v, k
			}
		}
	}
	for _, sp := range c.spaces {
		if sp.n < shortest {
			shortest = sp.n
		}
	}
	n = min(shortest, len(s))
	var v uint32
	for i := 0; i < n; i++ {
		v = v<<8 | uint32(s[i])
	}
	return v, n
}

// cid maps a code to a CID.
func (c *cmap) cid(code uint32, n int) uint32 {
	if c.identity || c.unicode {
		return code
	}
	i := sort.Search(len(c.cids), func(i int) bool { return c.cids[i].lo > code })
	for k := i - 1; k >= 0 && k >= i-16; k-- {
		r := c.cids[k]
		if code >= r.lo && code <= r.hi && (r.n == 0 || r.n == n) {
			return r.cid + (code - r.lo)
		}
	}
	return 0
}

// toUnicode maps a code through bf mappings.
func (c *cmap) toUnicode(code uint32) (string, bool) {
	if c.bfFast {
		i := sort.Search(len(c.bf), func(i int) bool { return c.bf[i].lo > code }) - 1
		if i < 0 {
			return "", false
		}
		return bfLookup(&c.bf[i], code)
	}
	for i := len(c.bf) - 1; i >= 0; i-- {
		if s, ok := bfLookup(&c.bf[i], code); ok {
			return s, true
		}
	}
	return "", false
}

func bfLookup(r *bfRange, code uint32) (string, bool) {
	if code < r.lo || code > r.hi {
		return "", false
	}
	off := code - r.lo
	if r.arr != nil {
		if int(off) < len(r.arr) {
			return string(utf16.Decode(r.arr[off])), true
		}
		return "", false
	}
	if len(r.dst) == 0 {
		return "", false
	}
	off += r.dstOff
	if len(r.dst) == 1 {
		ch := r.dst[0] + uint16(off)
		if ch < 0xd800 || ch > 0xdfff {
			return string(rune(ch)), true
		}
		return "\uFFFD", true
	}
	var stack [16]uint16
	var u []uint16
	if len(r.dst) <= len(stack) {
		u = stack[:len(r.dst)]
		copy(u, r.dst)
	} else {
		u = append([]uint16(nil), r.dst...)
	}
	u[len(u)-1] += uint16(off)
	return string(utf16.Decode(u)), true
}

// parseCMap parses an embedded CMap stream (CID or ToUnicode).
func (r *Renderer) parseCMap(data []byte, depth int) *cmap {
	c := &cmap{}
	p := pdfread.NewContentParser(data)
	codeOf := func(o pdfread.Object) (uint32, int, bool) {
		s, ok := o.(pdfread.String)
		if !ok || len(s) == 0 || len(s) > 4 {
			return 0, 0, false
		}
		var v uint32
		for i := 0; i < len(s); i++ {
			v = v<<8 | uint32(s[i])
		}
		return v, len(s), true
	}
	utf := func(o pdfread.Object) []uint16 {
		switch v := o.(type) {
		case pdfread.String:
			b := []byte(v)
			if len(b) > 512 {
				b = b[:512]
			}
			u := make([]uint16, 0, (len(b)+1)/2)
			if len(b) == 1 {
				return []uint16{uint16(b[0])}
			}
			for i := 0; i+1 < len(b); i += 2 {
				u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
			}
			return u
		case pdfread.Name:
			if s, ok := glyphNameUnicode(string(v)); ok {
				return utf16.Encode([]rune(s))
			}
		}
		return nil
	}
	var pending []pdfread.Operand
	for c.entries < maxCMapEntries {
		op, args, ok := p.Next()
		if !ok {
			break
		}
		switch string(op) {
		case "usecmap":
			c.entries++
			if len(args) > 0 && depth < maxUseCMap {
				if n, ok := args[len(args)-1].Obj.(pdfread.Name); ok {
					if base := predefinedCMap(string(n)); base != nil {
						c.identity = c.identity || base.identity
						c.unicode = c.unicode || base.unicode
						for _, sp := range base.spaces {
							if len(c.spaces) >= maxCodespaces {
								break
							}
							c.spaces = append(c.spaces, sp)
						}
					}
				}
			}
		case "begincodespacerange", "begincidrange", "begincidchar", "beginbfchar", "beginbfrange", "beginnotdefrange", "beginnotdefchar":
			pending = pending[:0]
		case "def":
			if len(args) >= 2 {
				if n, ok := args[0].Obj.(pdfread.Name); ok && n == "WMode" && args[1].IsNum && args[1].Num == 1 {
					c.vertical = true
				}
				if n, ok := args[0].Obj.(pdfread.Name); ok && n == "CMapName" {
					if v, ok := args[1].Obj.(pdfread.Name); ok {
						c.name = string(v)
					}
				}
			}
		case "endcodespacerange":
			for i := 0; i+1 < len(args); i += 2 {
				lo, ok1 := args[i].Obj.(pdfread.String)
				hi, ok2 := args[i+1].Obj.(pdfread.String)
				if !ok1 || !ok2 || len(lo) != len(hi) || len(lo) == 0 || len(lo) > 4 {
					continue
				}
				if len(c.spaces) >= maxCodespaces {
					break // next scans them all for every code
				}
				sp := codespace{n: len(lo)}
				copy(sp.lo[:], lo)
				copy(sp.hi[:], hi)
				c.spaces = append(c.spaces, sp)
				c.entries++
			}
		case "endcidrange", "endnotdefrange":
			for i := 0; i+2 < len(args) && c.entries < maxCMapEntries; i += 3 {
				lo, n, ok1 := codeOf(args[i].Obj)
				hi, _, ok2 := codeOf(args[i+1].Obj)
				if !ok1 || !ok2 || !args[i+2].IsNum || hi < lo {
					continue
				}
				c.cids = append(c.cids, cidRange{lo: lo, hi: hi, n: n, cid: uint32(max(0, args[i+2].Num))})
				c.entries++
			}
		case "endcidchar", "endnotdefchar":
			for i := 0; i+1 < len(args) && c.entries < maxCMapEntries; i += 2 {
				lo, n, ok := codeOf(args[i].Obj)
				if !ok || !args[i+1].IsNum {
					continue
				}
				c.cids = append(c.cids, cidRange{lo: lo, hi: lo, n: n, cid: uint32(max(0, args[i+1].Num))})
				c.entries++
			}
		case "endbfchar":
			for i := 0; i+1 < len(args) && c.entries < maxCMapEntries; i += 2 {
				lo, _, ok := codeOf(args[i].Obj)
				if !ok {
					continue
				}
				u := utf(args[i+1].Obj)
				c.bf = append(c.bf, bfRange{lo: lo, hi: lo, dst: u})
				c.bytes += 2 * int64(len(u))
				c.entries++
			}
		case "endbfrange":
			for i := 0; i+2 < len(args) && c.entries < maxCMapEntries; i += 3 {
				lo, _, ok1 := codeOf(args[i].Obj)
				hi, _, ok2 := codeOf(args[i+1].Obj)
				if !ok1 || !ok2 || hi < lo {
					continue
				}
				br := bfRange{lo: lo, hi: hi}
				if a, ok := args[i+2].Obj.(pdfread.Array); ok {
					for k, e := range a {
						if k > 65536 || c.entries >= maxCMapEntries {
							break
						}
						u := utf(e)
						br.arr = append(br.arr, u)
						c.bytes += 24 + 2*int64(len(u))
						c.entries++
					}
					if len(br.arr) > 0 {
						c.bf = append(c.bf, br)
					}
				} else {
					br.dst = utf(args[i+2].Obj)
					c.bytes += 2 * int64(len(br.dst))
					c.bf = append(c.bf, br)
					c.entries++
				}
			}
		}
	}
	_ = pending
	sort.SliceStable(c.cids, func(i, j int) bool { return c.cids[i].lo < c.cids[j].lo })
	if len(c.bf) > 0 {
		c.bf = resolveBFRanges(c.bf)
		c.bfFast = true
	}
	return c
}

// resolveBFRanges normalizes and resolves overlapping bf ranges into a sorted,
// strictly disjoint slice with last-wins semantics so toUnicode is always O(log N).
func resolveBFRanges(raw []bfRange) []bfRange {
	valid := raw[:0]
	for _, r := range raw {
		if r.arr != nil {
			if len(r.arr) == 0 {
				continue
			}
			if maxHi := uint64(r.lo) + uint64(len(r.arr)) - 1; maxHi < uint64(r.hi) {
				r.hi = uint32(maxHi)
			}
		} else if len(r.dst) == 0 {
			continue
		}
		valid = append(valid, r)
	}
	if len(valid) == 0 {
		return nil
	}
	sorted := append([]bfRange(nil), valid...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].lo < sorted[j].lo })
	overlap := false
	for i := 1; i < len(sorted); i++ {
		if sorted[i].lo <= sorted[i-1].hi {
			overlap = true
			break
		}
	}
	if !overlap {
		return sorted
	}

	type bfEvent struct {
		pos uint64
		idx int // index in valid; higher index wins on overlap
		end bool
	}
	events := make([]bfEvent, 0, len(valid)*2)
	for i, r := range valid {
		events = append(events,
			bfEvent{pos: uint64(r.lo), idx: i, end: false},
			bfEvent{pos: uint64(r.hi) + 1, idx: i, end: true},
		)
	}
	sort.Slice(events, func(i, j int) bool { return events[i].pos < events[j].pos })

	dead := make([]bool, len(valid))
	var heap []int
	pushHeap := func(v int) {
		heap = append(heap, v)
		for k := len(heap) - 1; k > 0; {
			p := (k - 1) / 2
			if heap[p] >= heap[k] {
				break
			}
			heap[p], heap[k] = heap[k], heap[p]
			k = p
		}
	}
	popHeap := func() int {
		top := heap[0]
		last := heap[len(heap)-1]
		heap = heap[:len(heap)-1]
		if len(heap) > 0 {
			heap[0] = last
			for k := 0; ; {
				l, r := 2*k+1, 2*k+2
				big := k
				if l < len(heap) && heap[l] > heap[big] {
					big = l
				}
				if r < len(heap) && heap[r] > heap[big] {
					big = r
				}
				if big == k {
					break
				}
				heap[k], heap[big] = heap[big], heap[k]
				k = big
			}
		}
		return top
	}

	out := make([]bfRange, 0, len(valid))
	curW := -1
	curStart := uint64(0)
	for i := 0; i < len(events); {
		pos := events[i].pos
		for i < len(events) && events[i].pos == pos {
			ev := events[i]
			if ev.end {
				dead[ev.idx] = true
			} else {
				pushHeap(ev.idx)
			}
			i++
		}
		for len(heap) > 0 && dead[heap[0]] {
			popHeap()
		}
		newW := -1
		if len(heap) > 0 {
			newW = heap[0]
		}
		if newW != curW {
			if curW >= 0 && curStart < pos {
				out = append(out, sliceBFRange(&valid[curW], uint32(curStart), uint32(pos-1)))
			}
			curW = newW
			curStart = pos
		}
	}
	return out
}

func sliceBFRange(r *bfRange, lo, hi uint32) bfRange {
	if lo == r.lo && hi == r.hi {
		return *r
	}
	off := lo - r.lo
	if r.arr != nil {
		return bfRange{lo: lo, hi: hi, arr: r.arr[off : off+(hi-lo)+1]}
	}
	return bfRange{lo: lo, hi: hi, dst: r.dst, dstOff: r.dstOff + off}
}
