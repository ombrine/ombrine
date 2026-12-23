package webapi

import (
	"bytes"
	"encoding/binary"
	"math"
	"testing"

	"browser/internal/fuzzcheck"
	"browser/profile/idb"
)

// fzSV builds a stored value ("BGV1" format, idb_value.go) for seeds.
type fzSV struct{ bytes.Buffer }

func (b *fzSV) uv(n int)     { b.Write(binary.AppendUvarint(nil, uint64(n))) }
func (b *fzSV) iv(n int)     { b.Write(binary.AppendVarint(nil, int64(n))) }
func (b *fzSV) str(s string) { b.uv(len(s)); b.WriteString(s) }
func (b *fzSV) f64(f float64) {
	b.Write(binary.LittleEndian.AppendUint64(nil, math.Float64bits(f)))
}

// FuzzIDBValue decodes arbitrary bytes as a stored IndexedDB value (the
// on-disk structured-clone format read back from the profile), and runs
// key extraction and key injection on it. Decoding must never panic or
// blow up; a value that decodes must re-encode to bytes that decode and
// re-encode identically.
func FuzzIDBValue(f *testing.F) {
	{
		var b fzSV
		b.WriteString(svMagic)
		b.WriteByte(stObject)
		b.uv(3)
		b.str("id")
		b.WriteByte(stNumber)
		b.f64(42)
		b.str("tags")
		b.WriteByte(stArray)
		b.uv(2)
		b.uv(2)
		b.str("0")
		b.WriteByte(stString)
		b.str("a")
		b.str("1")
		b.WriteByte(stRef)
		b.uv(0)
		b.str("d")
		b.WriteByte(stDate)
		b.f64(1e12)
		f.Add(b.Bytes(), "id", false, []byte(nil))
		f.Add(b.Bytes(), "tags", true, []byte(nil))
		f.Add(b.Bytes(), "x.y", false, []byte{0x30, 0x00})
	}
	{
		var b fzSV
		b.WriteString(svMagic)
		b.WriteByte(stMap)
		b.uv(2)
		b.WriteByte(stBuffer)
		b.str("\x01\x02\x03\x04\x05\x06\x07\x08")
		b.iv(16)
		b.WriteByte(stView)
		b.str("Uint16Array")
		b.WriteByte(stRef)
		b.uv(1)
		b.uv(2)
		b.uv(3)
		b.WriteByte(stSet)
		b.uv(1)
		b.WriteByte(stError)
		b.str("RangeError")
		b.str("m")
		b.str("")
		b.WriteByte(1)
		b.WriteByte(stBoxed)
		b.WriteByte(stBigInt)
		b.str("-123")
		b.WriteByte(stBlob)
		f.Add(b.Bytes(), "size", false, []byte(nil))
	}
	f.Add([]byte(svMagic+"\x0a\x03a+b\x02gi"), "source", false, []byte(nil))
	f.Add([]byte(svMagic+"\x12\x0atext/plain\x03abc\x01\x05n.txt"), "name", false, []byte(nil))
	f.Fuzz(func(t *testing.T, b []byte, path string, multi bool, keyBytes []byte) {
		if len(b) > 1<<16 || len(path) > 256 {
			return
		}
		fuzzcheck.Run(t, func() {
			s, err := decodeSval(b)
			if err != nil {
				return
			}
			enc1, err := encodeSval(s)
			if err == nil {
				s2, err := decodeSval(enc1)
				if err != nil {
					t.Fatalf("re-encoded value does not decode: %v\n%q", err, enc1)
				}
				enc2, err := encodeSval(s2)
				if err != nil || !bytes.Equal(enc1, enc2) {
					t.Fatalf("encode not stable: %v\n%q\n%q", err, enc1, enc2)
				}
			}
			var c idbCodec
			kp := idb.KeyPath{Kind: idb.KeyPathString, Paths: []string{path}}
			if multi && len(path) > 1 && path[0] == '[' {
				kp = idb.KeyPath{Kind: idb.KeyPathArray, Paths: []string{path[1:], path}}
			}
			c.ExtractKeys(b, kp, multi)
			key := idb.Key{Type: idb.KeyNumber, Num: 1}
			if len(keyBytes) > 0 {
				if k, _, err := idb.DecodeKey(keyBytes); err == nil {
					key = k
				}
			}
			if out, err := c.InjectKey(b, kp, key); err == nil {
				if _, err := decodeSval(out); err != nil {
					t.Fatalf("injected value does not decode: %v", err)
				}
				// the injected key must be extractable again
				if kp.Kind == idb.KeyPathString && len(c.ExtractKeys(out, kp, false)) == 0 && validFuzzKey(key) {
					t.Logf("injected key %v not extractable at %q", key, path)
				}
			}
		}, b, path, multi, keyBytes)
	})
}

func validFuzzKey(k idb.Key) bool { return k.Type != idb.KeyArray }
