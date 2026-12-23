package pdffont

import (
	"encoding/binary"
	"math"
	"os"
	"testing"
	"time"

	"browser/gfx/text/sfnt"
)

func checkOutlineInvariants(t *testing.T, what string, segs []sfnt.Segment) {
	t.Helper()
	if len(segs) > MaxSegments {
		t.Fatalf("%s: %d segments > MaxSegments %d", what, len(segs), MaxSegments)
	}
	for i, s := range segs {
		if i == 0 && s.Op != sfnt.SegMoveTo {
			t.Fatalf("%s: first segment op=%v, want SegMoveTo", what, s.Op)
		}
		npts := 1
		switch s.Op {
		case sfnt.SegQuadTo:
			npts = 2
		case sfnt.SegCubeTo:
			npts = 3
		}
		for k := 0; k < npts; k++ {
			p := s.Args[k]
			if math.IsNaN(p.X) || math.IsInf(p.X, 0) || math.IsNaN(p.Y) || math.IsInf(p.Y, 0) {
				t.Fatalf("%s: non-finite coord in seg %d: %+v", what, i, s)
			}
		}
	}
}

// FuzzType1Deep builds structured Type 1 fonts (PFB, hex eexec, binary eexec,
// unencrypted) with fuzzed Subrs (including recursive calls) and CharStrings
// (covering all T1 ops, escapes, flex, MM blends, seac, div), verifying no
// recovered panics (errInternal) and strict outline invariants.
func FuzzType1Deep(f *testing.F) {
	f.Add(uint8(0), int8(4), []byte{0, 100, 13, 10, 10, 21, 50, 0, 5, 0, 50, 5, 9, 14}, []byte{0, 10, 11}, []byte{10, 20, 30, 65, 194, 12, 6})
	f.Add(uint8(1), int8(-1), []byte{139, 248, 0, 13, 139, 139, 12, 16, 12, 17, 14}, []byte{139, 10, 11}, []byte{139, 200, 12, 12, 14})
	f.Add(uint8(2), int8(0), []byte{139, 140, 141, 142, 143, 144, 145, 146, 12, 16, 14}, []byte{140, 10, 11}, []byte{139, 12, 16, 14})

	f.Fuzz(func(t *testing.T, mode uint8, lenIV int8, csA, sub0, csB []byte) {
		if len(csA) > 1024 || len(sub0) > 512 || len(csB) > 1024 {
			return
		}
		tf := &t1Font{
			name:     "FuzzT1",
			lenIV:    int(lenIV) % 16,
			lenIVSet: true,
			subrs:    [][]byte{sub0, csEnc(0, opCall, opRet), csEnc(1, opCall, opRet)},
		}
		if mode&16 != 0 {
			tf.rd, tf.nd, tf.np = "-|", "|-", "|"
		}
		if mode&32 != 0 {
			tf.encoding = "256 array\n0 1 255 {1 index exch /.notdef put} for\ndup 65 /A put\ndup 194 /acute put\nreadonly def"
		}
		tf.glyph(".notdef", csEnc(0, 500, opHsbw, opEnd))
		tf.glyph("A", csA)
		tf.glyph("acute", csB)
		tf.glyph("Aacute", csEnc(0, 500, opHsbw, 0, 100, 200, 65, 194, opSeac))

		var data []byte
		switch mode & 3 {
		case 0:
			data = tf.binary()
		case 1:
			data = tf.hexForm()
		case 2:
			data = tf.pfb()
		default:
			data = append(tf.cleartext(), tf.private()...)
		}

		start := time.Now()
		_ = Sniff(data)
		ft, err := ParseType1(data)
		if err == errInternal {
			t.Fatalf("ParseType1 recovered panic")
		}
		if err != nil {
			return
		}
		for _, n := range ft.GlyphNames() {
			segs, w, gerr := ft.Glyph(n)
			if gerr == errInternal {
				t.Fatalf("Type1.Glyph(%q) recovered panic", n)
			}
			if math.IsNaN(w) || math.IsInf(w, 0) {
				t.Fatalf("Type1.Glyph(%q) non-finite width %v", n, w)
			}
			checkOutlineInvariants(t, "t1/"+n, segs)
			GlyphToUnicode(n)
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("slow Type1 input: %v", el)
		}
	})
}

func makeCFFIndex(items [][]byte) []byte {
	if len(items) == 0 {
		return []byte{0, 0}
	}
	total := 1
	for _, it := range items {
		total += len(it)
	}
	osz := 1
	for total >= 1<<(8*osz) {
		osz++
	}
	out := make([]byte, 0, 3+(len(items)+1)*osz+total)
	out = append(out, byte(len(items)>>8), byte(len(items)), byte(osz))
	put := func(v int) {
		for k := osz - 1; k >= 0; k-- {
			out = append(out, byte(v>>(8*k)))
		}
	}
	o := 1
	put(o)
	for _, it := range items {
		o += len(it)
		put(o)
	}
	for _, it := range items {
		out = append(out, it...)
	}
	return out
}

func cffInt(v int) []byte {
	return []byte{29, byte(v >> 24), byte(v >> 16), byte(v >> 8), byte(v)}
}

// buildStructuredCFF creates a bare CFF v1 program (name-keyed or CID-keyed)
// with fuzzed charstrings, global/local subrs, charset, encoding, and FDSelect.
func buildStructuredCFF(flags byte, cs0, cs1, gsub0, lsub0 []byte) []byte {
	isCID := flags&1 != 0
	nameIx := makeCFFIndex([][]byte{[]byte("FuzzCFF")})
	strIx := makeCFFIndex([][]byte{[]byte("Adobe"), []byte("Identity"), []byte("customA")})
	gsubIx := makeCFFIndex([][]byte{gsub0})
	csIx := makeCFFIndex([][]byte{cs0, cs1})
	lsubIx := makeCFFIndex([][]byte{lsub0})

	// Charset (fmt 0, 1, or 2)
	var charset []byte
	switch (flags >> 1) & 3 {
	case 0:
		charset = []byte{0, 0, 34} // gid 1 -> SID 34 ('A') or CID 34
	case 1:
		charset = []byte{1, 0, 34, 0}
	default:
		charset = []byte{2, 0, 34, 0, 0}
	}
	// Encoding (for non-CID)
	var enc []byte
	if flags&8 != 0 {
		enc = []byte{0x80, 1, 65, 1, 66, 0, 34} // format 0 + supplement
	} else {
		enc = []byte{1, 1, 65, 0} // format 1
	}

	// Private DICT + local subrs
	var priv []byte
	priv = append(priv, cffInt(500)...)
	priv = append(priv, 20) // defaultWidthX
	priv = append(priv, cffInt(400)...)
	priv = append(priv, 21) // nominalWidthX
	priv = append(priv, cffInt(len(priv)+6)...)
	priv = append(priv, 19) // Subrs offset from Private start
	privSize := len(priv)
	privWithSubrs := append(priv, lsubIx...)

	// FDSelect (format 0 or 3)
	var fdSel []byte
	if flags&16 != 0 {
		fdSel = []byte{0, 0, 0}
	} else {
		fdSel = []byte{3, 0, 1, 0, 0, 0, 0, 2}
	}

	mkFD := func(privOff int) []byte {
		var fd []byte
		fd = append(fd, cffInt(privSize)...)
		fd = append(fd, cffInt(privOff)...)
		fd = append(fd, 18) // Private
		return makeCFFIndex([][]byte{fd})
	}

	mkTop := func(csOff, chOff, encOff, privOff, faOff, fsOff int) []byte {
		var td []byte
		if isCID {
			td = append(td, cffInt(391)...)
			td = append(td, cffInt(392)...)
			td = append(td, 139, 12, 30) // ROS
			td = append(td, cffInt(chOff)...)
			td = append(td, 15) // charset
			td = append(td, cffInt(csOff)...)
			td = append(td, 17) // CharStrings
			td = append(td, cffInt(faOff)...)
			td = append(td, 12, 36) // FDArray
			td = append(td, cffInt(fsOff)...)
			td = append(td, 12, 37) // FDSelect
		} else {
			td = append(td, cffInt(chOff)...)
			td = append(td, 15) // charset
			td = append(td, cffInt(encOff)...)
			td = append(td, 16) // Encoding
			td = append(td, cffInt(csOff)...)
			td = append(td, 17) // CharStrings
			td = append(td, cffInt(privSize)...)
			td = append(td, cffInt(privOff)...)
			td = append(td, 18) // Private
		}
		return makeCFFIndex([][]byte{td})
	}

	// Layout pass (all ints are 5-byte fixed width, so lengths are constant!)
	topPlaceholder := mkTop(0, 0, 0, 0, 0, 0)
	pos := 4 + len(nameIx) + len(topPlaceholder) + len(strIx) + len(gsubIx)
	chOff := pos
	pos += len(charset)
	encOff := pos
	if !isCID {
		pos += len(enc)
	}
	csOff := pos
	pos += len(csIx)
	fsOff := pos
	faOff := pos
	var fdPlaceholder []byte
	if isCID {
		pos += len(fdSel)
		faOff = pos
		fdPlaceholder = mkFD(0)
		pos += len(fdPlaceholder)
	}
	privOff := pos

	topReal := mkTop(csOff, chOff, encOff, privOff, faOff, fsOff)
	var out []byte
	out = append(out, 1, 0, 4, 4)
	out = append(out, nameIx...)
	out = append(out, topReal...)
	out = append(out, strIx...)
	out = append(out, gsubIx...)
	out = append(out, charset...)
	if !isCID {
		out = append(out, enc...)
	}
	out = append(out, csIx...)
	if isCID {
		out = append(out, fdSel...)
		out = append(out, mkFD(privOff)...)
	}
	out = append(out, privWithSubrs...)
	return out
}

// FuzzCFFDeep builds structured name-keyed and CID-keyed CFF fonts and
// checks ParseCFF, Glyph, Width, GlyphByName, GlyphByCID, and outline invariants.
func FuzzCFFDeep(f *testing.F) {
	f.Add(byte(0), []byte{14}, []byte{139, 149, 21, 189, 6, 189, 7, 14}, []byte{11}, []byte{11})
	f.Add(byte(1), []byte{14}, []byte{189, 139, 149, 21, 139, 10, 14}, []byte{139, 29, 11}, []byte{139, 10, 11})
	f.Add(byte(0x1f), []byte{14}, []byte{139, 149, 159, 169, 179, 14}, []byte{11}, []byte{11})

	f.Fuzz(func(t *testing.T, flags byte, cs0, cs1, gsub0, lsub0 []byte) {
		if len(cs0) > 512 || len(cs1) > 512 || len(gsub0) > 256 || len(lsub0) > 256 {
			return
		}
		data := buildStructuredCFF(flags, cs0, cs1, gsub0, lsub0)
		start := time.Now()
		c, err := ParseCFF(data)
		if err == errInternal {
			t.Fatalf("ParseCFF recovered panic")
		}
		if err != nil {
			return
		}
		c.Name()
		c.IsCID()
		c.FontMatrix()
		c.Encoding()
		for g := 0; g < c.NumGlyphs() && g < 64; g++ {
			segs, w, gerr := c.Glyph(g)
			if gerr == errInternal {
				t.Fatalf("CFF.Glyph(%d) recovered panic", g)
			}
			if math.IsNaN(w) || math.IsInf(w, 0) {
				t.Fatalf("CFF.Glyph(%d) non-finite width %v", g, w)
			}
			checkOutlineInvariants(t, "cff", segs)
			w2 := c.Width(g)
			if math.IsNaN(w2) || math.IsInf(w2, 0) {
				t.Fatalf("CFF.Width(%d) non-finite %v", g, w2)
			}
			c.GlyphFontMatrix(g)
			if nm := c.GlyphName(g); nm != "" {
				if gid, ok := c.GlyphByName(nm); ok && (gid < 0 || gid >= c.NumGlyphs()) {
					t.Fatalf("GlyphByName(%q) = %d out of range", nm, gid)
				}
			}
			cid := c.GlyphCID(g)
			if gid, ok := c.GlyphByCID(cid); ok && (gid < 0 || gid >= c.NumGlyphs()) {
				t.Fatalf("GlyphByCID(%d) = %d out of range", cid, gid)
			}
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("slow CFF input: %v", el)
		}
	})
}

// FuzzTrueTypeDeep mutates table combinations (cmap formats 0/2/4/6/10/12/13,
// post formats 1/2/2.5, loca/head/maxp mismatches triggering rebuildGlyf,
// ttcf collections) and checks for recovered panics and invariants.
func FuzzTrueTypeDeep(f *testing.F) {
	f.Add(uint8(0), uint8(4), []byte{0, 0, 0, 1, 0, 3, 0, 1, 0, 0, 0, 12, 0, 4, 0, 24, 0, 0, 0, 2, 0, 2, 0, 0, 0, 0, 0, 65, 0, 0, 0, 65, 0, 1, 0, 0}, []byte{0, 2, 0, 0})
	f.Add(uint8(3), uint8(2), []byte{0, 0, 0, 1, 0, 3, 0, 1, 0, 0, 0, 12, 0, 2, 0, 64}, []byte{0, 2, 0x50, 0, 0, 0, 0, 0})
	f.Add(uint8(7), uint8(12), []byte{0, 0, 0, 1, 0, 3, 0, 10, 0, 0, 0, 12, 0, 12, 0, 0, 0, 0, 0, 28, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 65, 0, 0, 0, 70, 0, 0, 0, 1}, []byte{})

	baseTTF, _ := os.ReadFile("testdata/dejavusub.ttf")
	baseTables, _ := readTables(baseTTF)

	f.Fuzz(func(t *testing.T, mode uint8, cmapFmt uint8, cmapRaw, postRaw []byte) {
		if len(cmapRaw) > 2048 || len(postRaw) > 2048 || len(baseTables) == 0 {
			return
		}
		repl := map[string][]byte{
			"cmap": cmapRaw,
		}
		if len(postRaw) > 0 {
			// Build a 32-byte header + postRaw
			post := make([]byte, 32+len(postRaw))
			switch mode & 3 {
			case 0:
				binary.BigEndian.PutUint32(post, 0x00010000)
			case 1:
				binary.BigEndian.PutUint32(post, 0x00020000)
			case 2:
				binary.BigEndian.PutUint32(post, 0x00025000)
			default:
				binary.BigEndian.PutUint32(post, 0x00030000)
			}
			copy(post[32:], postRaw)
			repl["post"] = post
		}
		if mode&4 != 0 {
			// Drop head or maxp to force rebuildGlyf + chooseLoca path
			repl["head"] = nil
		}
		if mode&8 != 0 {
			repl["maxp"] = nil
		}
		if mode&16 != 0 {
			repl["hhea"] = nil
		}
		data := rebuild(baseTables, repl)
		if mode&32 != 0 {
			// Wrap in ttcf collection header
			var ttc []byte
			ttc = append(ttc, "ttcf"...)
			ttc = append(ttc, 0, 1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 16)
			data = append(ttc, data...)
		}

		start := time.Now()
		tt, err := ParseTrueType(data)
		if err == errInternal {
			t.Fatalf("ParseTrueType recovered panic")
		}
		if err != nil {
			return
		}
		n := min(tt.NumGlyphs(), 64)
		for g := 0; g < n; g++ {
			segs, gerr := tt.Glyph(g)
			if gerr == errInternal {
				t.Fatalf("TrueType.Glyph(%d) recovered panic", g)
			}
			checkOutlineInvariants(t, "tt", segs)
			adv := tt.Advance(g)
			if math.IsNaN(adv) || math.IsInf(adv, 0) {
				t.Fatalf("TrueType.Advance(%d) non-finite %v", g, adv)
			}
			if nm := tt.GlyphName(g); nm != "" {
				if gid, ok := tt.GlyphByName(nm); ok && (gid < 0 || gid >= tt.NumGlyphs()) {
					t.Fatalf("GlyphByName(%q) = %d out of range", nm, gid)
				}
				GlyphToUnicode(nm)
			}
		}
		for _, cm := range tt.Cmaps() {
			for _, code := range []uint32{0, 1, 32, 65, 0x200, 0xF041, 0xFFFF, 0x1F600, 0xFFFFFFFF} {
				gid, ok := tt.CmapLookup(cm[0], cm[1], code)
				if ok && (gid <= 0 || gid >= tt.NumGlyphs()) {
					t.Fatalf("CmapLookup(%v, %#x) = %d out of range (numGlyphs=%d)", cm, code, gid, tt.NumGlyphs())
				}
			}
		}
		// Exercise AGL functions on fuzzed names/runes
		if len(postRaw) > 0 {
			GlyphToUnicode(string(postRaw[:min(len(postRaw), 64)]))
			UnicodeToGlyphName(rune(cmapFmt) << 8)
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("slow TrueType input: %v", el)
		}
	})
}
