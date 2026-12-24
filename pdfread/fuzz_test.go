package pdfread

import (
	"testing"
)

// FuzzOpen parses documents (xref tables and streams, recovery, object
// streams, encryption) and walks their pages, outlines and annotations.
func FuzzOpen(f *testing.F) {
	f.Add(buildPDF([]string{"<< /Type /Catalog /Pages 2 0 R /Outlines 4 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 10 10] /Annots [<< /Subtype /Link /Rect [0 0 1 1] /Dest [3 0 R /Fit] >>] >>",
		"<< /First 5 0 R /Last 5 0 R >>", "<< /Title (x) /Parent 4 0 R /Dest [3 0 R /XYZ 0 0 0] >>"}, ""))
	f.Add([]byte("%PDF-1.4\n1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj 2 0 obj << /Type /Pages /Kids [2 0 R] /Count 1 >> endobj trailer << /Root 1 0 R >>"))
	f.Add([]byte("%PDF-1.5\n1 0 obj << /Type /XRef /W [1 2 1] /Size 3 /Root 2 0 R /Length 0 >> stream\n\nendstream endobj startxref 9 %%EOF"))
	f.Fuzz(func(t *testing.T, data []byte) {
		d, err := Open(data, Options{MaxObjects: 1 << 16})
		if err != nil {
			return
		}
		b := &Budget{MaxOps: 100000, MaxDecoded: 16 << 20}
		for i := 0; i < d.NumPages() && i < 4; i++ {
			p, err := d.Page(i)
			if err != nil {
				continue
			}
			if c, err := d.Contents(p, b); err == nil {
				cp := NewContentParser(c)
				for k := 0; k < 10000; k++ {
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
	})
}

// FuzzFilters runs every filter (and predictors) on fuzzed data.
func FuzzFilters(f *testing.F) {
	f.Add([]byte("87cURD]i,\"Ebo7~>"), byte(0), byte(0))
	f.Add([]byte("48656c6c6f>"), byte(1), byte(0))
	f.Add([]byte{0x80, 0x0b, 0x60, 0x50, 0x22, 0x0c, 0x0c, 0x85, 0x01}, byte(2), byte(1))
	f.Add([]byte{2, 'a', 'b', 'c', 254, 'x', 128}, byte(3), byte(0))
	f.Add([]byte{0x78, 0x9c, 0x63, 0x60, 0x00, 0x00, 0x00, 0x02, 0x00, 0x01}, byte(4), byte(2))
	doc, err := Open(buildPDF([]string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [] /Count 0 >>"}, ""), Options{})
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, data []byte, which, pred byte) {
		names := []Name{"ASCII85Decode", "ASCIIHexDecode", "LZWDecode", "RunLengthDecode", "FlateDecode", "CCITTFaxDecode", "JBIG2Decode", "DCTDecode"}
		dict := Dict{"Filter": names[int(which)%len(names)]}
		if pred%3 == 1 {
			dict["DecodeParms"] = Dict{"Predictor": 12, "Columns": int(pred%7) + 1, "Colors": 3}
		} else if pred%3 == 2 {
			dict["DecodeParms"] = Dict{"Predictor": 2, "Columns": int(pred) + 1, "BitsPerComponent": 4, "K": -1}
		}
		s := NewInlineStream(dict, data)
		b := &Budget{MaxDecoded: 8 << 20}
		doc.Decode(s, b)
		doc.DecodeImageData(s, b)
	})
}

// FuzzContent runs the content stream parser (inline images included).
func FuzzContent(f *testing.F) {
	f.Add([]byte("q 1 0 0 1 0 0 cm BT /F1 12 Tf (Hi) Tj [(a) 10 (b)] TJ ET Q BI /W 2 /H 2 /CS /G /BPC 8 ID \x00\x01\x02\x03 EI 0 0 m 1 1 l S"))
	f.Add([]byte("BI /W 4 /H 4 /F /AHx ID 00ff00ff> EI << /A [1 2 (x)] >> BDC EMC"))
	// an inline image size that wrapped in int (TestInlineImageSizeOverflow)
	f.Add([]byte("BI /W 1 /H 65536 /BPC 1125899906842609 /CS /G ID x EI Q"))
	f.Fuzz(func(t *testing.T, data []byte) {
		cp := NewContentParser(data)
		for k := 0; k < 100000; k++ {
			if _, _, ok := cp.Next(); !ok {
				break
			}
		}
	})
}
