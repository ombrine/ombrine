package pdfread

import (
	"bytes"
	"compress/zlib"
	"encoding/binary"
	"fmt"
	"runtime/metrics"
	"strings"
	"testing"
	"time"
)

func heapAllocsBytes() uint64 {
	var s [1]metrics.Sample
	s[0].Name = "/gc/heap/allocs:bytes"
	metrics.Read(s[:])
	return s[0].Value.Uint64()
}

type byteCursor struct {
	b []byte
}

func (c *byteCursor) u8() byte {
	if len(c.b) == 0 {
		return 0
	}
	v := c.b[0]
	c.b = c.b[1:]
	return v
}

func (c *byteCursor) u16() uint16 {
	return uint16(c.u8())<<8 | uint16(c.u8())
}

func (c *byteCursor) u32() uint32 {
	return uint32(c.u16())<<16 | uint32(c.u16())
}

func (c *byteCursor) slice(maxLen int) []byte {
	n := int(c.u8())
	if n > maxLen {
		n = maxLen
	}
	if n > len(c.b) {
		n = len(c.b)
	}
	out := c.b[:n]
	c.b = c.b[n:]
	return out
}

func checkNoRecoveredPanic(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		return
	}
	msg := err.Error()
	if strings.Contains(msg, "internal error") || strings.Contains(msg, "decode panic") {
		t.Fatalf("%s recovered panic: %v", what, err)
	}
}

// buildStructurePDF constructs a rich, valid-looking (or deliberately hostile)
// PDF from fuzz bytes: xref tables/streams/hybrid/Prev-cycles, object streams,
// lying /Length, reference cycles (/Parent, /Kids, /Outlines, /Dests, /Names,
// /PageLabels), filter chains with predictors, and /Contents amplification.
func buildStructurePDF(data []byte) ([]byte, string) {
	c := &byteCursor{b: data}
	mode := c.u8()
	flags := c.u8()
	pw := string(c.slice(16))

	var objs []string
	addObj := func(body string) int {
		objs = append(objs, body)
		return len(objs)
	}

	// Reserve obj 1 (Catalog) and obj 2 (Pages) and obj 3 (Page)
	addObj("")
	addObj("")
	addObj("")

	// Obj 4: stream with fuzzed filter chain, DecodeParms, and possibly lying /Length
	rawPayload := c.slice(128)
	if flags&2 != 0 && flags&4 != 0 && len(rawPayload) > 0 {
		// Unfiltered repeated /Contents stream: tile payload to 4 KiB to test Budget.MaxDecoded bypass
		rawPayload = bytes.Repeat(rawPayload, (4096/len(rawPayload))+1)[:4096]
	}
	if flags&1 != 0 {
		var zb bytes.Buffer
		zw := zlib.NewWriter(&zb)
		zw.Write(rawPayload)
		zw.Close()
		rawPayload = zb.Bytes()
	}
	filterNames := []string{
		"/FlateDecode", "/LZWDecode", "/ASCII85Decode", "/ASCIIHexDecode",
		"/RunLengthDecode", "/CCITTFaxDecode", "/JBIG2Decode", "/Crypt",
	}
	nFilters := int(c.u8()%4) + 1
	var flist, plist []string
	for i := 0; i < nFilters; i++ {
		fn := filterNames[int(c.u8())%len(filterNames)]
		flist = append(flist, fn)
		pmode := c.u8() % 5
		switch pmode {
		case 0:
			plist = append(plist, "null")
		case 1:
			cols := int(c.u32()%(1<<22)) + 1
			colors := int(c.u8()%32) + 1
			bpcs := []int{1, 2, 4, 8, 16}
			bpc := bpcs[int(c.u8())%len(bpcs)]
			pred := []int{1, 2, 10, 11, 12, 13, 14, 15}[int(c.u8())%8]
			plist = append(plist, fmt.Sprintf("<< /Predictor %d /Columns %d /Colors %d /BitsPerComponent %d >>", pred, cols, colors, bpc))
		case 2:
			k := int(int8(c.u8())) % 6
			cols := int(c.u16()) + 1
			rows := int(c.u16())
			plist = append(plist, fmt.Sprintf("<< /K %d /Columns %d /Rows %d /BlackIs1 %v /EndOfBlock %v >>", k, cols, rows, c.u8()&1 != 0, c.u8()&2 != 0))
		case 3:
			plist = append(plist, fmt.Sprintf("<< /EarlyChange %d >>", c.u8()%2))
		case 4:
			plist = append(plist, "<< /Name /StdCF >>")
		}
	}
	var sdict strings.Builder
	if flags&2 != 0 {
		// Unfiltered stream (tests uncompressed budget bypasses)
		fmt.Fprintf(&sdict, "/Width %d /Height %d", int(c.u16())+1, int(c.u16())+1)
	} else if nFilters == 1 {
		fmt.Fprintf(&sdict, "/Filter %s /DecodeParms %s /Width %d /Height %d", flist[0], plist[0], int(c.u8())+1, int(c.u8())+1)
	} else {
		fmt.Fprintf(&sdict, "/Filter [%s] /DecodeParms [%s]", strings.Join(flist, " "), strings.Join(plist, " "))
	}

	// Lying /Length modes
	lenSpec := fmt.Sprintf("/Length %d", len(rawPayload))
	switch c.u8() % 7 {
	case 1:
		lenSpec = "/Length 0"
	case 2:
		lenSpec = "/Length -5"
	case 3:
		lenSpec = "/Length 999999999"
	case 4:
		lenSpec = "/Length 4 0 R" // self-referencing indirect length
	case 5:
		lenObj := addObj(fmt.Sprintf("%d", len(rawPayload)+int(int8(c.u8()))))
		lenSpec = fmt.Sprintf("/Length %d 0 R", lenObj)
	case 6:
		lenSpec = "" // missing length
	}
	stmObj := fmt.Sprintf("<< %s %s >>\nstream\n%s\nendstream", sdict.String(), lenSpec, string(rawPayload))
	stmNum := addObj(stmObj)

	// Optional /Contents array repeating stmNum many times
	contentsRef := fmt.Sprintf("%d 0 R", stmNum)
	if flags&4 != 0 {
		rep := int(c.u16()%512) + 2
		var arr strings.Builder
		arr.WriteByte('[')
		for i := 0; i < rep; i++ {
			fmt.Fprintf(&arr, "%d 0 R ", stmNum)
		}
		arr.WriteByte(']')
		contentsRef = arr.String()
	}

	// Optional cyclic /Outlines, /Dests, /Names, /PageLabels, /Annots
	outlinesRef := ""
	if flags&8 != 0 {
		oRoot := addObj("")
		o1 := addObj("")
		o2 := addObj("")
		objs[oRoot-1] = fmt.Sprintf("<< /First %d 0 R /Last %d 0 R >>", o1, o2)
		objs[o1-1] = fmt.Sprintf("<< /Title (A) /Parent %d 0 R /Next %d 0 R /First %d 0 R /Dest /LoopDest >>", oRoot, o2, o1)
		objs[o2-1] = fmt.Sprintf("<< /Title <FEFF0042> /Parent %d 0 R /Next %d 0 R /A << /S /URI /URI (rel) >> >>", oRoot, o1)
		outlinesRef = fmt.Sprintf("/Outlines %d 0 R", oRoot)
	}

	destsRef := ""
	if flags&16 != 0 {
		dObj := addObj("<< /LoopDest /LoopDest2 /LoopDest2 << /D /LoopDest >> /P [3 0 R /XYZ 10 20 1] >>")
		ntObj := addObj("")
		objs[ntObj-1] = fmt.Sprintf("<< /Kids [%d 0 R] /Names [(k1) [3 0 R /Fit]] /Limits [(a) (z)] >>", ntObj)
		plObj := addObj("")
		objs[plObj-1] = fmt.Sprintf("<< /Kids [%d 0 R] /Nums [0 << /S /R /P (p) /St %d >>] >>", plObj, int(c.u16()))
		destsRef = fmt.Sprintf("/Dests %d 0 R /Names << /Dests %d 0 R >> /PageLabels %d 0 R /URI << /Base (https://example.com/) >>", dObj, ntObj, plObj)
	}

	// Page tree structure (normal, /Parent loop, /Kids cycle, deep chain)
	var kidsStr string
	switch mode % 5 {
	case 0:
		kidsStr = "[3 0 R]"
	case 1:
		// Self-loop + valid page
		kidsStr = "[2 0 R 3 0 R 2 0 R]"
	case 2:
		// Mutual /Kids cycle
		p2 := addObj("<< /Type /Pages /Kids [2 0 R 3 0 R] /Count 2 >>")
		kidsStr = fmt.Sprintf("[%d 0 R 3 0 R]", p2)
	case 3:
		// Deep chain exceeding maxTreeDepth
		cur := 3
		for d := 0; d < 72; d++ {
			cur = addObj(fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R] /Count 1 >>", cur))
		}
		kidsStr = fmt.Sprintf("[%d 0 R]", cur)
	case 4:
		// Nested direct dicts
		kidsStr = "[<< /Type /Pages /Kids [3 0 R] >>]"
	}

	parentRef := "2 0 R"
	if flags&32 != 0 {
		parentRef = "3 0 R" // self-parent loop
	}

	objs[0] = fmt.Sprintf("<< /Type /Catalog /Pages 2 0 R %s %s >>", outlinesRef, destsRef)
	objs[1] = fmt.Sprintf("<< /Type /Pages /Parent %s /Kids %s /Count 1 /MediaBox [0 0 200 200] >>", parentRef, kidsStr)
	objs[2] = fmt.Sprintf("<< /Type /Page /Parent %s /Contents %s /Annots [<< /Subtype /Link /Rect [0 0 10 10] /Dest /LoopDest >> << /Subtype /Link /Rect [0 0 10 10] /A << /S /GoTo /D /P >> >> << /Subtype /Link /Rect [0 0 10 10] /A << /S /URI /URI (page.html) >> >>] >>", parentRef, contentsRef)

	// Optional object stream referencing itself or real objects
	var compObjs map[int][2]int
	if flags&64 != 0 {
		inner := "3 0 << /Type /Page /Parent 2 0 R /Contents " + contentsRef + " >>"
		osNum := addObj(fmt.Sprintf("<< /Type /ObjStm /N 1 /First 4 /Length %d >>\nstream\n%s\nendstream", len(inner), inner))
		compObjs = map[int][2]int{3: {osNum, 0}}
	}

	// Build PDF container: classic xref, xref stream, Prev cycle, or broken/recovery
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}

	switch (mode / 5) % 4 {
	case 0:
		// Classic xref
		x := b.Len()
		fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
		for _, o := range offs {
			fmt.Fprintf(&b, "%010d 00000 n \n", o)
		}
		prev := ""
		if flags&128 != 0 {
			prev = fmt.Sprintf("/Prev %d", x) // xref Prev self-cycle
		}
		fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R %s >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, prev, x)
	case 1:
		// XRef stream (possibly with compressed object stream entries)
		xNum := len(objs) + 1
		xOff := b.Len()
		var xraw bytes.Buffer
		// Entry 0: free
		xraw.Write([]byte{0, 0, 0, 0, 0, 0})
		for i, o := range offs {
			num := i + 1
			if co, ok := compObjs[num]; ok {
				xraw.WriteByte(2)
				binary.Write(&xraw, binary.BigEndian, uint32(co[0]))
				xraw.WriteByte(byte(co[1]))
			} else {
				xraw.WriteByte(1)
				binary.Write(&xraw, binary.BigEndian, uint32(o))
				xraw.WriteByte(0)
			}
		}
		// XRef stream entry itself
		xraw.WriteByte(1)
		binary.Write(&xraw, binary.BigEndian, uint32(xOff))
		xraw.WriteByte(0)
		prev := ""
		if flags&128 != 0 {
			prev = fmt.Sprintf("/Prev %d", xOff)
		}
		fmt.Fprintf(&b, "%d 0 obj\n<< /Type /XRef /Size %d /W [1 4 1] /Root 1 0 R %s /Length %d >>\nstream\n%s\nendstream\nendobj\nstartxref\n%d\n%%%%EOF\n",
			xNum, xNum+1, prev, xraw.Len(), xraw.String(), xOff)
	case 2:
		// Hybrid xref table with /XRefStm pointing to self or xref stream
		x := b.Len()
		fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
		for _, o := range offs {
			fmt.Fprintf(&b, "%010d 00000 n \n", o)
		}
		fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R /XRefStm %d >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, x, x)
	case 3:
		// No xref -> forces recovery scan (including /ObjStm)
		fmt.Fprintf(&b, "trailer\n<< /Root 1 0 R >>\n")
	}

	return b.Bytes(), pw
}

// FuzzStructurePDF exercises xref tables/streams/cycles, object streams,
// lying /Length, reference cycles, recovery, and Contents budget enforcement.
func FuzzStructurePDF(f *testing.F) {
	f.Add([]byte{0, 0, 0, 1, 0, 0, 0, 0, 0})
	f.Add([]byte{1, 0xff, 3, 'p', 'w', 'd', 4, 'a', 'b', 'c', 'd', 0, 1, 0, 10, 0, 0, 0, 5})
	f.Add([]byte{6, 0x40, 0, 8, 1, 2, 3, 4, 5, 6, 7, 8, 2, 1, 1})
	f.Add([]byte{11, 0x06, 0, 64, 0x41, 0x41, 0x41, 0x41, 0, 0, 0, 1, 0}) // uncompressed repeated Contents
	f.Add([]byte{15, 0x18, 0, 2, 0x78, 0x9c, 1, 1, 0, 0x10, 0, 0, 1})

	f.Fuzz(func(t *testing.T, raw []byte) {
		if len(raw) > 4096 {
			return
		}
		pdfBytes, pw := buildStructurePDF(raw)
		start := time.Now()
		before := heapAllocsBytes()

		d, err := Open(pdfBytes, Options{Password: pw, MaxObjects: 1 << 14})
		checkNoRecoveredPanic(t, "Open", err)
		if err != nil {
			return
		}

		const maxDec = 256 << 10 // 256 KiB tight budget
		b := &Budget{
			MaxOps:     50000,
			MaxDecoded: maxDec,
			MaxPixels:  1 << 16,
			Deadline:   time.Now().Add(500 * time.Millisecond),
		}

		n := d.NumPages()
		if n > MaxPages {
			t.Fatalf("NumPages %d exceeds MaxPages", n)
		}
		for i := 0; i < n && i < 4; i++ {
			p, err := d.Page(i)
			if err != nil {
				continue
			}
			c, err := d.Contents(p, b)
			checkNoRecoveredPanic(t, "Contents", err)
			// Budget invariant: Contents must not return vastly more bytes than MaxDecoded
			if int64(len(c)) > maxDec*4+16384 {
				t.Fatalf("Contents bypassed Budget.MaxDecoded: got %d bytes (budget %d)", len(c), maxDec)
			}
			if len(c) > 0 {
				cp := NewContentParser(c)
				for k := 0; k < 2000; k++ {
					if _, _, ok := cp.Next(); !ok {
						break
					}
				}
			}
			d.Annotations(p)
			d.PageLabel(i)
		}
		d.Outline()
		d.Title()
		d.ResolveDest(Name("LoopDest"))

		after := heapAllocsBytes()
		allocDelta := after - before
		if allocDelta > 64<<20 {
			t.Fatalf("excessive allocation: %d bytes for %d-byte PDF under %d-byte budget", allocDelta, len(pdfBytes), maxDec)
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("slow input: %v", el)
		}
	})
}

// FuzzFilterChainResource tests multi-filter pipelines, predictors, and
// bilevel filters under a strict Budget, checking for panics, budget
// bypasses, and memory amplification.
func FuzzFilterChainResource(f *testing.F) {
	f.Add([]byte{0x78, 0x9c, 0x63, 0x00, 0x00, 0x00, 0x01, 0x00, 0x01}, []byte{0, 12, 0x00, 0x10, 0x00, 3, 8, 1, 1})
	f.Add([]byte("zzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzzz~>"), []byte{2, 0, 0, 0, 1, 1, 8, 1, 1})
	f.Add([]byte{0x00, 0x00, 0x00, 0x01, 0x30, 0x00, 0x01, 0x00, 0x00, 0x00, 0x13}, []byte{6, 0, 0, 0, 10, 1, 1, 10, 10})

	doc, err := Open(buildPDF([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [] /Count 0 >>",
	}, ""), Options{})
	if err != nil {
		f.Fatal(err)
	}

	f.Fuzz(func(t *testing.T, payload, cfg []byte) {
		if len(payload) > 4096 || len(cfg) > 64 {
			return
		}
		c := &byteCursor{b: cfg}
		names := []Name{
			"FlateDecode", "LZWDecode", "ASCII85Decode", "ASCIIHexDecode",
			"RunLengthDecode", "CCITTFaxDecode", "JBIG2Decode", "DCTDecode",
		}
		nFilters := int(c.u8()%3) + 1
		fArr := make(Array, 0, nFilters)
		pArr := make(Array, 0, nFilters)
		for i := 0; i < nFilters; i++ {
			fn := names[int(c.u8())%len(names)]
			fArr = append(fArr, fn)
			pred := int(c.u8() % 16)
			cols := int(c.u16())*int(c.u8()+1) + 1
			colors := int(c.u8()%32) + 1
			bpcs := []int{1, 2, 4, 8, 16}
			bpc := bpcs[int(c.u8())%len(bpcs)]
			k := int(int8(c.u8())) % 6
			rows := int(c.u16())
			pArr = append(pArr, Dict{
				"Predictor":        pred,
				"Columns":          cols,
				"Colors":           colors,
				"BitsPerComponent": bpc,
				"EarlyChange":      int(c.u8() % 2),
				"K":                k,
				"Rows":             rows,
				"BlackIs1":         c.u8()&1 != 0,
				"EndOfBlock":       c.u8()&2 != 0,
				"EncodedByteAlign": c.u8()&4 != 0,
			})
		}
		w := int(c.u16()%512) + 1
		h := int(c.u16()%512) + 1
		dict := Dict{
			"Filter":      fArr,
			"DecodeParms": pArr,
			"Width":       w,
			"Height":      h,
		}
		s := NewInlineStream(dict, payload)

		const maxDec = 64 << 10 // 64 KiB
		b := &Budget{MaxDecoded: maxDec, MaxPixels: 16384, Deadline: time.Now().Add(500 * time.Millisecond)}
		start := time.Now()
		before := heapAllocsBytes()

		out, err := doc.Decode(s, b)
		checkNoRecoveredPanic(t, "Decode", err)
		if int64(len(out)) > maxDec+4096 {
			t.Fatalf("Decode output %d exceeded MaxDecoded %d", len(out), maxDec)
		}

		b2 := &Budget{MaxDecoded: maxDec, MaxPixels: 16384, Deadline: time.Now().Add(500 * time.Millisecond)}
		out2, _, _, err2 := doc.DecodeImageData(s, b2)
		checkNoRecoveredPanic(t, "DecodeImageData", err2)
		if int64(len(out2)) > maxDec+4096 {
			t.Fatalf("DecodeImageData output %d exceeded MaxDecoded %d", len(out2), maxDec)
		}

		allocDelta := heapAllocsBytes() - before
		if allocDelta > 16<<20 {
			t.Fatalf("filter memory amplification: allocated %d bytes for %d-byte input (MaxDecoded=%d, dict=%v)",
				allocDelta, len(payload), maxDec, Format(dict))
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("slow filter input: %v", el)
		}
	})
}

// FuzzEncryption builds encrypted PDFs covering V1/V2/V4/V5, R2..R6, varying
// /Length, /CF crypt filters, /EncryptMetadata, and passwords, asserting Open
// never recovers a panic and terminates promptly.
func FuzzEncryption(f *testing.F) {
	f.Add([]byte{2, 3, 255, 1, 0, 0}, []byte("password"), make([]byte, 48), make([]byte, 48))
	f.Add([]byte{4, 4, 16, 2, 1, 1}, []byte(""), make([]byte, 32), make([]byte, 32))
	f.Add([]byte{5, 6, 32, 3, 0, 2}, []byte("secret"), make([]byte, 48), make([]byte, 48))
	f.Add([]byte{1, 2, 5, 0, 1, 0}, []byte("user"), make([]byte, 32), make([]byte, 32))

	f.Fuzz(func(t *testing.T, cfg, pw, oBytes, uBytes []byte) {
		if len(oBytes) > 128 || len(uBytes) > 128 || len(pw) > 256 {
			return
		}
		c := &byteCursor{b: cfg}
		v := []int{0, 1, 2, 3, 4, 5, 6}[int(c.u8())%7]
		r := []int{1, 2, 3, 4, 5, 6, 7}[int(c.u8())%7]
		length := int(c.u8())*8 + 40
		if length > 256 {
			length = 256
		}
		cfm := []string{"None", "V2", "AESV2", "AESV3"}[int(c.u8())%4]
		cfLen := int(c.u8())
		encMD := c.u8()&1 != 0
		pVal := int32(c.u32())

		hexOf := func(b []byte) string {
			var sb strings.Builder
			sb.WriteByte('<')
			for _, x := range b {
				fmt.Fprintf(&sb, "%02x", x)
			}
			sb.WriteByte('>')
			return sb.String()
		}

		encDict := fmt.Sprintf(
			"<< /Filter /Standard /V %d /R %d /Length %d /P %d /O %s /U %s /OE %s /UE %s /EncryptMetadata %v /CF << /StdCF << /CFM /%s /Length %d >> >> /StmF /StdCF /StrF /StdCF >>",
			v, r, length, pVal, hexOf(oBytes), hexOf(uBytes), hexOf(oBytes), hexOf(uBytes), encMD, cfm, cfLen,
		)
		pdf := buildPDF([]string{
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
			stream("", "0 0 m 10 10 l S"),
			encDict,
		}, "/Encrypt 5 0 R /ID [<0123456789abcdef> <0123456789abcdef>]")

		start := time.Now()
		d, err := Open(pdf, Options{Password: string(pw), MaxObjects: 1024})
		checkNoRecoveredPanic(t, "Open(encrypted)", err)
		if d != nil {
			if p, err := d.Page(0); err == nil {
				_, err := d.Contents(p, &Budget{MaxDecoded: 64 << 10})
				checkNoRecoveredPanic(t, "Contents(encrypted)", err)
			}
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Fatalf("slow encryption Open: %v", el)
		}
	})
}
