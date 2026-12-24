package cbor

import (
	"bytes"
	"testing"
)

// FuzzDecode: hostile input never panics; whatever decodes re-encodes to
// a canonical form that decodes to the same item, and a canonical decode
// of canonical input round-trips byte for byte.
func FuzzDecode(f *testing.F) {
	for _, s := range []string{
		"a301020326200121582000", "a26161016162820203", "8301820203820405",
		"a363666d74646e6f6e656761747453746d74a068617574684461746140",
		"bf", "9f01ff", "c001", "1bffffffffffffffff", "f6", "a2010201",
	} {
		f.Add(mustHex(f, s))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		v, err := Decode(b, Limits{MaxItems: 512})
		if err != nil {
			return
		}
		enc, err := Encode(v)
		if err != nil {
			t.Fatalf("decoded value does not encode: %v", err)
		}
		v2, err := Decode(enc, Limits{MaxItems: 512, Canonical: true})
		if err != nil {
			t.Fatalf("canonical re-encoding does not decode: %v (%x)", err, enc)
		}
		if !Equal(v, v2) {
			t.Fatal("round trip changed the value")
		}
		if _, err := Decode(b, Limits{MaxItems: 512, Canonical: true}); err == nil && !bytes.Equal(enc, b) {
			t.Fatalf("canonical input %x re-encoded as %x", b, enc)
		}
	})
}
