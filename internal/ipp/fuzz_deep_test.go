package ipp

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"math"
	"net/http"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
)

// FuzzIPPDecodeStructured builds structure-aware IPP wire messages (valid
// header, groups, all value tags, nested collections, 1setOf, dateTime,
// resolution, range, *WithLanguage, out-of-band, extension tags) and tests
// Decode/Encode/Dump/printerFrom round-trip stability and resource bounds.
func FuzzIPPDecodeStructured(f *testing.F) {
	f.Add([]byte{0x01, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x01, 0x04, 0x21, 0x00, 0x01, 'a', 0x00, 0x04, 0, 0, 0, 1, 0x03})
	f.Add([]byte{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20})
	f.Add([]byte{0x34, 0x4A, 0x21, 0x37, 0x35, 0x31, 0x32, 0x33, 0x10, 0x7F, 0x03})

	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) > 1<<17 {
			return
		}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  500 * time.Millisecond,
			Alloc: 64 << 20,
			Hang:  10 * time.Second,
		}, func() {
			// 1. Raw decode.
			checkIPPBytes(t, data)
			// 2. Structure-aware wire message built from data.
			wire := buildStructuredIPP(data)
			checkIPPBytes(t, wire)
		}, data)
	})
}

func checkIPPBytes(t *testing.T, raw []byte) {
	t.Helper()
	m, err := Decode(raw)
	if err != nil {
		return
	}
	if len(m.Groups) > maxGroups {
		t.Fatalf("groups %d > maxGroups", len(m.Groups))
	}
	// Exercise query helpers and Dump.
	_ = m.Dump()
	for _, g := range m.GroupsOf(TagPrinterGroup) {
		p := printerFrom(g)
		_ = p.DisplayName()
		_ = p.SupportsPDF()
	}
	enc, err := m.Encode()
	if err != nil {
		return
	}
	m2, err := Decode(enc)
	if err != nil {
		t.Fatalf("re-decode failed: %v\n%s", err, m.Dump())
	}
	if m2.Dump() != m.Dump() {
		t.Fatalf("round-trip unstable:\n%s\nvs\n%s", m.Dump(), m2.Dump())
	}
}

func buildStructuredIPP(data []byte) []byte {
	if len(data) < 2 {
		return data
	}
	var b []byte
	b = append(b, 1, 1, 0, data[0]&0x0F, 0, 0, 0, 1) // IPP/1.1 header
	i := 1
	next := func() byte {
		v := data[i%len(data)]
		i++
		return v
	}
	nGroups := int(next()%4) + 1
	groupTags := []Tag{TagOperationGroup, TagJobGroup, TagPrinterGroup, TagUnsupportedGroup}
	valTags := []Tag{
		TagInteger, TagBoolean, TagEnum, TagOctetString, TagDateTime, TagResolution,
		TagRange, TagBeginCollection, TagTextLang, TagNameLang, TagText, TagName,
		TagKeyword, TagURI, TagCharset, TagLanguage, TagMimeType, TagUnsupportedValue,
		TagUnknown, TagNoValue, TagExtension,
	}
	attrNames := []string{
		"printer-name", "printer-uri-supported", "printer-state", "printer-is-accepting-jobs",
		"document-format-supported", "media-supported", "sides-supported", "print-color-mode-supported",
		"color-supported", "copies-supported", "job-id", "job-state", "job-state-reasons",
		"status-message", "col-attr",
	}

	var appendVal func(tag Tag, name string, depth int)
	appendVal = func(tag Tag, name string, depth int) {
		b = append(b, byte(tag))
		b = binary.BigEndian.AppendUint16(b, uint16(len(name)))
		b = append(b, name...)
		switch tag {
		case TagInteger, TagEnum:
			b = binary.BigEndian.AppendUint16(b, 4)
			b = append(b, next(), next(), next(), next())
		case TagBoolean:
			b = binary.BigEndian.AppendUint16(b, 1)
			b = append(b, next()&1)
		case TagRange:
			b = binary.BigEndian.AppendUint16(b, 8)
			for k := 0; k < 8; k++ {
				b = append(b, next())
			}
		case TagResolution:
			b = binary.BigEndian.AppendUint16(b, 9)
			for k := 0; k < 9; k++ {
				b = append(b, next())
			}
		case TagDateTime:
			b = binary.BigEndian.AppendUint16(b, 11)
			sign := byte('+')
			if next()&1 == 0 {
				sign = '-'
			}
			b = append(b, 0x07, 0xEA, (next()%12)+1, (next()%28)+1, next()%24, next()%60, next()%60, next()%10, sign, next()%14, next()%60)
		case TagTextLang, TagNameLang:
			lang := "en"
			txtLen := int(next() % 12)
			valLen := 2 + len(lang) + 2 + txtLen
			b = binary.BigEndian.AppendUint16(b, uint16(valLen))
			b = binary.BigEndian.AppendUint16(b, uint16(len(lang)))
			b = append(b, lang...)
			b = binary.BigEndian.AppendUint16(b, uint16(txtLen))
			for k := 0; k < txtLen; k++ {
				b = append(b, 'a'+(next()%26))
			}
		case TagBeginCollection:
			b = binary.BigEndian.AppendUint16(b, 0)
			if depth < 3 {
				nMem := int(next() % 3)
				for m := 0; m < nMem; m++ {
					mname := attrNames[int(next())%len(attrNames)]
					b = append(b, byte(TagMemberName), 0, 0)
					b = binary.BigEndian.AppendUint16(b, uint16(len(mname)))
					b = append(b, mname...)
					mt := valTags[int(next())%len(valTags)]
					if mt == TagBeginCollection && depth >= 2 {
						mt = TagKeyword
					}
					appendVal(mt, "", depth+1)
				}
			}
			b = append(b, byte(TagEndCollection), 0, 0, 0, 0)
		default:
			if outOfBand(tag) {
				b = binary.BigEndian.AppendUint16(b, 0)
			} else {
				vl := int(next() % 16)
				b = binary.BigEndian.AppendUint16(b, uint16(vl))
				for k := 0; k < vl; k++ {
					b = append(b, next())
				}
			}
		}
	}

	for g := 0; g < nGroups; g++ {
		b = append(b, byte(groupTags[int(next())%len(groupTags)]))
		nAttrs := int(next() % 8)
		for a := 0; a < nAttrs; a++ {
			name := attrNames[int(next())%len(attrNames)]
			tag := valTags[int(next())%len(valTags)]
			appendVal(tag, name, 0)
			// Optional 1setOf additional value
			if next()%3 == 0 {
				appendVal(valTags[int(next())%len(valTags)], "", 0)
			}
		}
	}
	b = append(b, byte(TagEnd))
	return b
}

type hostileRoundTripper struct {
	status      int
	contentType string
	body        []byte
	patchReqID  bool
}

func (h *hostileRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	reqBytes, _ := io.ReadAll(io.LimitReader(req.Body, 1<<20))
	respBody := append([]byte(nil), h.body...)
	// Optionally mirror the request's RequestID into the IPP header so
	// client response handlers (Printers, Printer, PrintPDF, JobState) are reached.
	if h.patchReqID && len(reqBytes) >= 8 && len(respBody) >= 8 {
		copy(respBody[4:8], reqBytes[4:8])
	}
	hdr := make(http.Header)
	if h.contentType != "" {
		hdr.Set("Content-Type", h.contentType)
	}
	return &http.Response{
		StatusCode: h.status,
		Status:     http.StatusText(h.status),
		Header:     hdr,
		Body:       io.NopCloser(bytes.NewReader(respBody)),
	}, nil
}

// FuzzIPPHostilePrinter exercises Client.Printers, DefaultPrinter, Printer,
// PrintPDF, and JobState against a hostile IPP server returning fuzzed HTTP
// status codes, Content-Type headers, and IPP payloads.
func FuzzIPPHostilePrinter(f *testing.F) {
	f.Add(uint8(0), "application/ipp", []byte{1, 1, 0, 0, 0, 0, 0, 1, 0x04, 0x42, 0, 12, 'p', 'r', 'i', 'n', 't', 'e', 'r', '-', 'n', 'a', 'm', 'e', 0, 1, 'p', 0x03})
	f.Add(uint8(1), "application/ipp", []byte{1, 1, 0, 0, 0, 0, 0, 1, 0x02, 0x21, 0, 6, 'j', 'o', 'b', '-', 'i', 'd', 0, 4, 0, 0, 0, 7, 0x03})
	f.Add(uint8(2), "text/html", []byte("<html>error</html>"))
	f.Add(uint8(3), "", []byte{1, 1, 0x04, 0x06, 0, 0, 0, 1, 0x03})

	f.Fuzz(func(t *testing.T, mode uint8, ct string, raw []byte) {
		if len(ct) > 256 || len(raw) > 1<<17 {
			return
		}
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{
			Slow:  500 * time.Millisecond,
			Alloc: 64 << 20,
			Hang:  10 * time.Second,
		}, func() {
			statuses := []int{200, 200, 200, 401, 426, 500}
			status := statuses[int(mode>>3)%len(statuses)]
			body := raw
			if mode&4 != 0 && len(raw) >= 2 {
				body = buildStructuredIPP(raw)
			}
			rt := &hostileRoundTripper{
				status:      status,
				contentType: ct,
				body:        body,
				patchReqID:  mode&1 == 0,
			}
			c := NewClientConfig(Config{
				Server:     "localhost:631",
				HTTPClient: &http.Client{Transport: rt},
				User:       "fuzzuser",
			})
			ctx := context.Background()

			if ps, err := c.Printers(ctx); err == nil {
				for _, p := range ps {
					if p.Name == "" {
						t.Fatal("Printers returned printer with empty Name")
					}
					if p.MaxCopies < 0 {
						t.Fatalf("negative MaxCopies %d from hostile printer", p.MaxCopies)
					}
				}
			}
			_, _ = c.DefaultPrinter(ctx)
			if p, err := c.Printer(ctx, "test-queue"); err == nil {
				if p.MaxCopies < 0 {
					t.Fatalf("Printer returned negative MaxCopies %d", p.MaxCopies)
				}
			}
			if id, err := c.PrintPDF(ctx, "test-queue", []byte("%PDF-1.4\n%%EOF\n"), JobOptions{
				Name:       "doc",
				Copies:     2,
				Media:      MediaA4,
				Sides:      SidesLongEdge,
				PageRanges: [][2]int{{1, 5}},
			}); err == nil && id <= 0 {
				t.Fatalf("PrintPDF succeeded with non-positive job ID %d", id)
			}
			_, _ = c.JobState(ctx, "test-queue", 1)
		}, mode, ct, raw)
	})
}

// FuzzIPPMedia checks MediaName and MediaSize round-trip and edge float safety.
func FuzzIPPMedia(f *testing.F) {
	f.Add("iso_a4_210x297mm", 210.0, 297.0)
	f.Add("na_letter_8.5x11in", 215.9, 279.4)
	f.Add("custom_200x300mm_200x300mm", math.NaN(), math.Inf(1))
	f.Add("x_NaNx10mm", -1.0, 1e9)

	f.Fuzz(func(t *testing.T, name string, w, h float64) {
		if len(name) > 512 {
			return
		}
		if wm, hm, ok := MediaSize(name); ok {
			if !(wm > 0) || !(hm > 0) || math.IsNaN(wm) || math.IsInf(wm, 0) || math.IsNaN(hm) || math.IsInf(hm, 0) {
				t.Fatalf("MediaSize(%q) returned invalid dims %v x %v", name, wm, hm)
			}
		}
		mn := MediaName(w, h)
		if mn != "" {
			wm, hm, ok := MediaSize(mn)
			if !ok || !(wm > 0) || !(hm > 0) {
				t.Fatalf("MediaName(%v, %v) = %q failed MediaSize round-trip", w, h, mn)
			}
		}
	})
}
