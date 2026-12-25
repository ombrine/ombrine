package png

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	stdpng "image/png"
	"testing"

	"browser/imagecodec/internal/common"
)

func pngChunk(typ string, body []byte) []byte {
	var b bytes.Buffer
	binary.Write(&b, binary.BigEndian, uint32(len(body)))
	b.WriteString(typ)
	b.Write(body)
	c := crc32.NewIEEE()
	c.Write([]byte(typ))
	c.Write(body)
	binary.Write(&b, binary.BigEndian, c.Sum32())
	return b.Bytes()
}

func makeAPNGWithManyFCTL(t *testing.T, nFctl int) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := stdpng.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	// Insert acTL after IHDR (offset 8 + 25 = 33), and nFctl fcTL chunks before IEND.
	ihdrEnd := 8 + 4 + 4 + 13 + 4
	iendStart := len(raw) - 12
	var out bytes.Buffer
	out.Write(raw[:ihdrEnd])
	actl := make([]byte, 8)
	binary.BigEndian.PutUint32(actl[0:], uint32(nFctl+1))
	out.Write(pngChunk("acTL", actl))
	out.Write(raw[ihdrEnd:iendStart])
	for i := 0; i < nFctl; i++ {
		fctl := make([]byte, 26)
		binary.BigEndian.PutUint32(fctl[0:], uint32(i)) // seq
		binary.BigEndian.PutUint32(fctl[4:], 1)         // w
		binary.BigEndian.PutUint32(fctl[8:], 1)         // h
		out.Write(pngChunk("fcTL", fctl))
	}
	out.Write(raw[iendStart:])
	return out.Bytes()
}

// TestSecAPNGScanRespectsMaxFrames verifies that scan does not buffer fcTL/fdAT
// beyond maxFrames (and still Decode does not buffer any fcTL frames).
func TestSecAPNGScanRespectsMaxFrames(t *testing.T) {
	data := makeAPNGWithManyFCTL(t, 5000)
	o := common.Options{Limits: common.Limits{MaxFrames: 5}}.Norm()
	f := scan(data, &o, false)
	if len(f.frames) > o.Limits.MaxFrames+1 {
		t.Fatalf("scan buffered %d frames despite MaxFrames=%d", len(f.frames), o.Limits.MaxFrames)
	}
}

// TestSecAPNGNegativeOffsetCheck verifies that signed-int truncation of fcTL
// offsets on 32-bit platforms cannot pass frame bounds validation.
func TestSecAPNGNegativeOffsetCheck(t *testing.T) {
	var buf bytes.Buffer
	if err := stdpng.Encode(&buf, image.NewNRGBA(image.Rect(0, 0, 1, 1))); err != nil {
		t.Fatal(err)
	}
	raw := buf.Bytes()
	ihdrEnd := 8 + 4 + 4 + 13 + 4
	iendStart := len(raw) - 12
	var out bytes.Buffer
	out.Write(raw[:ihdrEnd])
	actl := make([]byte, 8)
	binary.BigEndian.PutUint32(actl[0:], 2)
	out.Write(pngChunk("acTL", actl))
	out.Write(raw[ihdrEnd:iendStart])
	// Construct fcTL with x = 0xfffffff0 (-16 as int32), w = 16, h = 1.
	fctl := make([]byte, 26)
	binary.BigEndian.PutUint32(fctl[0:], 0)
	binary.BigEndian.PutUint32(fctl[4:], 16)
	binary.BigEndian.PutUint32(fctl[8:], 1)
	binary.BigEndian.PutUint32(fctl[12:], 0xfffffff0)
	out.Write(pngChunk("fcTL", fctl))
	out.Write(raw[iendStart:])

	o := common.Options{}.Norm()
	f := scan(out.Bytes(), &o, false)
	if len(f.frames) != 0 {
		t.Fatalf("fcTL with huge/negative x offset should be rejected, got %d frames", len(f.frames))
	}
}
