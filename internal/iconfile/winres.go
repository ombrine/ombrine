package iconfile

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// Windows resources (.rsrc) in a COFF object file. A file named
// rsrc_windows_<arch>.syso in a main package is linked into the
// executable by the Go linker (internal linking, no cgo); its icon group
// becomes the file icon in Explorer and the default window class icon.

// Resource types and the language of every resource written.
const (
	rtIcon      = 3
	rtGroupIcon = 14
	langEnUS    = 0x0409
)

// COFF machine numbers and the relocation type giving an image-relative
// address (RVA) on each.
var coffArch = map[string]struct {
	machine, reloc uint16
}{
	"386":   {0x014c, 0x0007}, // IMAGE_REL_I386_DIR32NB
	"amd64": {0x8664, 0x0003}, // IMAGE_REL_AMD64_ADDR32NB
	"arm64": {0xaa64, 0x0002}, // IMAGE_REL_ARM64_ADDR32NB
}

// SysoArchs lists the GOARCH values ResourceObject supports.
var SysoArchs = []string{"386", "amd64", "arm64"}

// resource is one leaf of the resource tree.
type resource struct {
	typ, id uint16
	data    []byte
}

// ResourceObject returns a COFF object for GOARCH arch whose .rsrc
// section holds the images as one icon group (ID 1, RT_GROUP_ICON) and
// its PNG icons (IDs 1..n, RT_ICON), at most 256 pixels each.
func ResourceObject(arch string, icons []Image) ([]byte, error) {
	a, ok := coffArch[arch]
	if !ok {
		return nil, fmt.Errorf("iconfile: no COFF machine for %q", arch)
	}
	if err := checkImages(icons, 256); err != nil {
		return nil, err
	}
	le := binary.LittleEndian
	var res []resource
	group := make([]byte, 0, 6+14*len(icons))
	group = le.AppendUint16(group, 0)
	group = le.AppendUint16(group, 1)
	group = le.AppendUint16(group, uint16(len(icons)))
	for i, im := range icons {
		group = append(group, icoDim(im.Size), icoDim(im.Size), 0, 0)
		group = le.AppendUint16(group, 1)
		group = le.AppendUint16(group, 32)
		group = le.AppendUint32(group, uint32(len(im.PNG)))
		group = le.AppendUint16(group, uint16(i+1))
		res = append(res, resource{rtIcon, uint16(i + 1), im.PNG})
	}
	res = append(res, resource{rtGroupIcon, 1, group})
	sec, relocs := buildRsrc(res)

	const fileHdr, secHdr = 20, 40
	rawOff := fileHdr + secHdr
	relOff := rawOff + len(sec)
	symOff := relOff + 10*len(relocs)
	out := make([]byte, 0, symOff+18+4)
	// IMAGE_FILE_HEADER
	out = le.AppendUint16(out, a.machine)
	out = le.AppendUint16(out, 1) // sections
	out = le.AppendUint32(out, 0) // timestamp: reproducible
	out = le.AppendUint32(out, uint32(symOff))
	out = le.AppendUint32(out, 1) // symbols
	out = le.AppendUint16(out, 0) // optional header size
	out = le.AppendUint16(out, 0) // characteristics
	// IMAGE_SECTION_HEADER
	out = append(out, ".rsrc\x00\x00\x00"...)
	out = le.AppendUint32(out, 0) // virtual size
	out = le.AppendUint32(out, 0) // virtual address
	out = le.AppendUint32(out, uint32(len(sec)))
	out = le.AppendUint32(out, uint32(rawOff))
	out = le.AppendUint32(out, uint32(relOff))
	out = le.AppendUint32(out, 0) // line numbers
	out = le.AppendUint16(out, uint16(len(relocs)))
	out = le.AppendUint16(out, 0)
	out = le.AppendUint32(out, 0x40000040) // initialized data, readable
	out = append(out, sec...)
	// relocations: each data entry's OffsetToData becomes an RVA
	for _, off := range relocs {
		out = le.AppendUint32(out, off)
		out = le.AppendUint32(out, 0) // symbol 0: the section
		out = le.AppendUint16(out, a.reloc)
	}
	// symbol table: the section symbol
	out = append(out, ".rsrc\x00\x00\x00"...)
	out = le.AppendUint32(out, 0) // value
	out = le.AppendUint16(out, 1) // section number
	out = le.AppendUint16(out, 0) // type
	out = append(out, 3, 0)       // IMAGE_SYM_CLASS_STATIC, no aux symbols
	out = le.AppendUint32(out, 4) // empty string table
	return out, nil
}

// buildRsrc lays out the three-level resource tree (type, ID, language)
// of res, which is sorted by type then ID, followed by the data. It
// returns the section and the offsets of the OffsetToData fields to
// relocate. Data offsets are written relative to the section start.
func buildRsrc(res []resource) ([]byte, []uint32) {
	le := binary.LittleEndian
	type typeDir struct {
		typ   uint16
		items []int // indexes into res
	}
	var types []typeDir
	for i, r := range res {
		if len(types) == 0 || types[len(types)-1].typ != r.typ {
			types = append(types, typeDir{typ: r.typ})
		}
		types[len(types)-1].items = append(types[len(types)-1].items, i)
	}
	dirSize := func(n int) int { return 16 + 8*n }
	// offsets
	off := dirSize(len(types))
	typeOff := make([]int, len(types))
	for i, t := range types {
		typeOff[i] = off
		off += dirSize(len(t.items))
	}
	langOff := make([]int, len(res))
	for i := range res {
		langOff[i] = off
		off += dirSize(1)
	}
	entryOff := make([]int, len(res))
	for i := range res {
		entryOff[i] = off
		off += 16
	}
	dataOff := make([]int, len(res))
	for i, r := range res {
		off = (off + 7) &^ 7
		dataOff[i] = off
		off += len(r.data)
	}
	sec := make([]byte, (off+7)&^7)
	dir := func(at, n int) int { // IMAGE_RESOURCE_DIRECTORY with n ID entries
		le.PutUint16(sec[at+14:], uint16(n))
		return at + 16
	}
	p := dir(0, len(types))
	for i, t := range types {
		le.PutUint32(sec[p:], uint32(t.typ))
		le.PutUint32(sec[p+4:], uint32(typeOff[i])|0x80000000)
		p += 8
		q := dir(typeOff[i], len(t.items))
		for _, ri := range t.items {
			le.PutUint32(sec[q:], uint32(res[ri].id))
			le.PutUint32(sec[q+4:], uint32(langOff[ri])|0x80000000)
			q += 8
		}
	}
	relocs := make([]uint32, len(res))
	for i, r := range res {
		q := dir(langOff[i], 1)
		le.PutUint32(sec[q:], langEnUS)
		le.PutUint32(sec[q+4:], uint32(entryOff[i])) // leaf: data entry
		e := entryOff[i]
		le.PutUint32(sec[e:], uint32(dataOff[i]))
		le.PutUint32(sec[e+4:], uint32(len(r.data)))
		relocs[i] = uint32(e)
		copy(sec[dataOff[i]:], r.data)
	}
	return sec, relocs
}

// Resource is a leaf found by ParseResources.
type Resource struct {
	Type, ID, Lang uint32
	Data           []byte
}

// ParseResources walks a resource section (from a COFF object, rva 0,
// or a linked PE image, rva = the section's virtual address) and returns
// its leaves with integer IDs. The walk is bounded and rejects loops.
func ParseResources(sec []byte, rva uint32) ([]Resource, error) {
	le := binary.LittleEndian
	var out []Resource
	var walk func(at uint32, depth int, path [3]uint32) error
	walk = func(at uint32, depth int, path [3]uint32) error {
		if depth > 2 {
			return errors.New("iconfile: resource tree too deep")
		}
		if uint64(at)+16 > uint64(len(sec)) {
			return errors.New("iconfile: resource directory out of bounds")
		}
		n := int(le.Uint16(sec[at+12:])) + int(le.Uint16(sec[at+14:]))
		if n > 4096 || uint64(at)+16+8*uint64(n) > uint64(len(sec)) {
			return errors.New("iconfile: bad resource directory")
		}
		for i := range n {
			e := at + 16 + 8*uint32(i)
			name, ptr := le.Uint32(sec[e:]), le.Uint32(sec[e+4:])
			path[depth] = name
			if ptr&0x80000000 != 0 {
				sub := ptr &^ 0x80000000
				if sub <= at { // offsets only grow: no loops
					return errors.New("iconfile: resource directory loop")
				}
				if err := walk(sub, depth+1, path); err != nil {
					return err
				}
				continue
			}
			if depth != 2 || uint64(ptr)+16 > uint64(len(sec)) {
				return errors.New("iconfile: bad resource data entry")
			}
			d, size := le.Uint32(sec[ptr:]), le.Uint32(sec[ptr+4:])
			if d < rva || uint64(d-rva)+uint64(size) > uint64(len(sec)) {
				return errors.New("iconfile: resource data out of bounds")
			}
			if len(out) >= 4096 {
				return errors.New("iconfile: too many resources")
			}
			out = append(out, Resource{Type: path[0], ID: path[1], Lang: path[2], Data: sec[d-rva : d-rva+size]})
		}
		return nil
	}
	if err := walk(0, 0, [3]uint32{}); err != nil {
		return nil, err
	}
	return out, nil
}

// IconGroup decodes an RT_GROUP_ICON resource into (size, icon ID) pairs.
func IconGroup(data []byte) ([][2]int, error) {
	le := binary.LittleEndian
	if len(data) < 6 || le.Uint16(data[2:]) != 1 {
		return nil, errors.New("iconfile: not an icon group")
	}
	n := int(le.Uint16(data[4:]))
	if len(data) < 6+14*n {
		return nil, errors.New("iconfile: truncated icon group")
	}
	out := make([][2]int, n)
	for i := range n {
		e := data[6+14*i:]
		size := int(e[0])
		if size == 0 {
			size = 256
		}
		out[i] = [2]int{size, int(le.Uint16(e[12:]))}
	}
	return out, nil
}
