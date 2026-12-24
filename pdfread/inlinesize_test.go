package pdfread

import (
	"strings"
	"testing"
)

// inlineSizeOverflow is the re-audit reproducer: an unfiltered inline
// image whose BitsPerComponent makes (w*comps*bpc+7)/8*h wrap in int, so
// the computed end of the data fell before the stream and Next indexed
// out of range. A long prefix puts the data far into the stream.
var inlineSizeOverflow = []byte(strings.Repeat(" ", 70000) + "BI /W 1 /H 65536 /BPC 1125899906842609 /CS /G ID x EI Q")

// TestInlineImageSizeOverflow: malformed inline image sizes must not
// panic the exported content parser; the data is then found by its EI.
func TestInlineImageSizeOverflow(t *testing.T) {
	for _, src := range [][]byte{
		inlineSizeOverflow,
		[]byte("BI /W 1 /H 65536 /BPC 1125899906842609 /CS /G ID x EI Q"),
		[]byte("BI /W 65536 /H 65536 /BPC 9223372036854775807 /CS /RGB ID x EI Q"),
		[]byte("BI /W 65536 /H 65536 /BPC 16 /CS /CMYK ID x EI Q"),
		[]byte("BI /W 3 /H 3 /BPC 7 /CS /G ID x EI Q"),
	} {
		var ops []string
		func() {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("Next panicked on %.40q...: %v", strings.TrimSpace(string(src)), r)
				}
			}()
			cp := NewContentParser(src)
			for k := 0; k < 16; k++ {
				op, args, ok := cp.Next()
				if !ok {
					break
				}
				ops = append(ops, string(op))
				if string(op) == "BI" {
					var st *Stream
					if len(args) == 1 {
						st, _ = args[0].Obj.(*Stream)
					}
					if st == nil || string(st.Raw()) != "x" {
						t.Errorf("inline image data = %+v, want the 1 byte before EI", args)
					}
				}
			}
		}()
		if strings.Join(ops, " ") != "BI Q" {
			t.Errorf("ops = %q, want BI Q", ops)
		}
	}
}

func TestInlineImageSizeChecked(t *testing.T) {
	for _, tc := range []struct {
		d    Dict
		want int
	}{
		{Dict{"Width": 2, "Height": 2, "BitsPerComponent": 8, "ColorSpace": Name("DeviceGray")}, 4},
		{Dict{"Width": 3, "Height": 2, "BitsPerComponent": 1, "ColorSpace": Name("DeviceGray")}, 2},
		{Dict{"Width": 1, "Height": 65536, "BitsPerComponent": 1125899906842609, "ColorSpace": Name("DeviceGray")}, -1},
		{Dict{"Width": 1, "Height": 1, "BitsPerComponent": 7, "ColorSpace": Name("DeviceGray")}, -1},
		// 65536×65536 CMYK at 16 bits: 2^35 bytes, refused (cannot be in
		// a content stream anyway)
		{Dict{"Width": 65536, "Height": 65536, "BitsPerComponent": 16, "ColorSpace": Name("DeviceCMYK")}, -1},
	} {
		if got := inlineImageSize(tc.d); got != tc.want {
			t.Errorf("inlineImageSize(%v) = %d, want %d", tc.d, got, tc.want)
		}
	}
}
