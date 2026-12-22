package otvar

// TablesFromFont extracts the variation-related tables of font index idx
// of an sfnt file or collection (TTF/OTF/TTC). Missing tables are nil.
func TablesFromFont(data []byte, idx int) (t Tables, err error) {
	defer func() {
		if r := recover(); r != nil {
			caught(r)
			t, err = Tables{}, errBad
		}
	}()
	off := 0
	if len(data) >= 12 && string(data[:4]) == "ttcf" {
		n := int(be32(data, 8))
		if idx < 0 || idx >= n || idx > (len(data)-16)/4 || !has(data, 12+4*idx, 4) {
			return t, errBad
		}
		off = int(be32(data, 12+4*idx))
	} else if idx != 0 {
		return t, errBad
	}
	if !has(data, off, 12) {
		return t, errBad
	}
	nt := int(be16(data, off+4))
	if !has(data, off+12, 16*nt) {
		return t, errBad
	}
	for i := 0; i < nt; i++ {
		r := off + 12 + 16*i
		o, l := int(be32(data, r+8)), int(be32(data, r+12))
		if !has(data, o, l) {
			continue
		}
		b := data[o : o+l : o+l]
		switch string(data[r : r+4]) {
		case "fvar":
			t.Fvar = b
		case "avar":
			t.Avar = b
		case "gvar":
			t.Gvar = b
		case "glyf":
			t.Glyf = b
		case "loca":
			t.Loca = b
		case "head":
			t.Head = b
		case "maxp":
			t.Maxp = b
		case "hhea":
			t.Hhea = b
		case "hmtx":
			t.Hmtx = b
		case "HVAR":
			t.HVAR = b
		case "MVAR":
			t.MVAR = b
		}
	}
	return t, nil
}
