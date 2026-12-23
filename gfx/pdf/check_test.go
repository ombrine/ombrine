package pdf

import (
	"bytes"
	"compress/zlib"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"testing"
)

// checkPDF is a structural self-check of writer output: the header, the
// cross-reference table (every in-use entry points at "N 0 obj"), stream
// lengths (each stream ends with endstream right after Length bytes),
// Flate streams inflate, and every indirect reference names a written
// object. It returns the objects by number.
func checkPDF(t testing.TB, data []byte) map[int][]byte {
	t.Helper()
	objs, err := parseStructure(data)
	if err != nil {
		t.Fatalf("structure: %v", err)
	}
	return objs
}

var (
	reStartXref = regexp.MustCompile(`startxref\n(\d+)\n%%EOF\n$`)
	reObj       = regexp.MustCompile(`^(\d+) 0 obj\n`)
	reRef       = regexp.MustCompile(`(\d+) 0 R`)
	reLength    = regexp.MustCompile(`/Length (\d+)`)
	reSize      = regexp.MustCompile(`/Size (\d+)`)
)

func parseStructure(data []byte) (map[int][]byte, error) {
	if !bytes.HasPrefix(data, []byte("%PDF-1.")) {
		return nil, fmt.Errorf("bad header")
	}
	m := reStartXref.FindSubmatch(data)
	if m == nil {
		return nil, fmt.Errorf("no startxref")
	}
	xref, _ := strconv.Atoi(string(m[1]))
	if xref <= 0 || xref >= len(data) || !bytes.HasPrefix(data[xref:], []byte("xref\n0 ")) {
		return nil, fmt.Errorf("startxref %d does not point at xref", xref)
	}
	p := xref + len("xref\n0 ")
	nl := bytes.IndexByte(data[p:], '\n')
	n, err := strconv.Atoi(string(data[p : p+nl]))
	if err != nil || n <= 0 {
		return nil, fmt.Errorf("bad xref count")
	}
	p += nl + 1
	objs := map[int][]byte{}
	for i := 0; i < n; i++ {
		if p+20 > len(data) {
			return nil, fmt.Errorf("short xref")
		}
		e := data[p : p+20]
		p += 20
		if e[17] == 'f' {
			continue
		}
		off, _ := strconv.Atoi(string(e[:10]))
		om := reObj.FindSubmatch(data[off:])
		if om == nil || string(om[1]) != strconv.Itoa(i) {
			return nil, fmt.Errorf("xref entry %d (offset %d) does not point at its object", i, off)
		}
		end := bytes.Index(data[off:], []byte("\nendobj\n"))
		if end < 0 {
			return nil, fmt.Errorf("object %d has no endobj", i)
		}
		body := data[off+len(om[0]) : off+end]
		// streams: check Length (the body may contain "endobj" inside
		// binary data, so locate the stream by its length)
		if si := bytes.Index(body, []byte(">>\nstream\n")); si >= 0 && bytes.HasPrefix(body, []byte("<<")) {
			lm := reLength.FindSubmatch(body[:si])
			if lm == nil {
				return nil, fmt.Errorf("object %d: stream without Length", i)
			}
			l, _ := strconv.Atoi(string(lm[1]))
			start := off + len(om[0]) + si + len(">>\nstream\n")
			if start+l+len("\nendstream\nendobj\n") > len(data) || !bytes.HasPrefix(data[start+l:], []byte("\nendstream\nendobj\n")) {
				return nil, fmt.Errorf("object %d: stream length %d wrong", i, l)
			}
			stream := data[start : start+l]
			dict := body[:si]
			if bytes.Contains(dict, []byte("/Filter/FlateDecode")) {
				zr, err := zlib.NewReader(bytes.NewReader(stream))
				if err != nil {
					return nil, fmt.Errorf("object %d: %v", i, err)
				}
				dec, err := io.ReadAll(zr)
				if err != nil {
					return nil, fmt.Errorf("object %d: inflate: %v", i, err)
				}
				stream = dec
			}
			body = append(append(append([]byte(nil), dict...), ">>\nstream\n"...), stream...)
		}
		objs[i] = body
	}
	trailer := data[p:]
	if !bytes.HasPrefix(trailer, []byte("trailer\n")) {
		return nil, fmt.Errorf("no trailer after xref")
	}
	sm := reSize.FindSubmatch(trailer)
	if sm == nil || string(sm[1]) != strconv.Itoa(n) {
		return nil, fmt.Errorf("trailer Size mismatch")
	}
	check := func(where string, b []byte) error {
		for _, rm := range reRef.FindAllSubmatch(b, -1) {
			r, _ := strconv.Atoi(string(rm[1]))
			if _, ok := objs[r]; !ok {
				return fmt.Errorf("%s references missing object %d", where, r)
			}
		}
		return nil
	}
	for i, b := range objs {
		// only the dictionary part of streams holds references
		if si := bytes.Index(b, []byte(">>\nstream\n")); si >= 0 {
			b = b[:si]
		}
		if err := check(fmt.Sprintf("object %d", i), b); err != nil {
			return nil, err
		}
	}
	if err := check("trailer", trailer); err != nil {
		return nil, err
	}
	return objs, nil
}
