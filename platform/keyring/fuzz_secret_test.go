//go:build !windows && !darwin

package keyring

import (
	"bytes"
	"crypto/aes"
	"testing"
	"time"

	"browser/internal/fuzzcheck"
	"browser/platform/internal/dbus"
)

// FuzzSecretDecode feeds hostile Secret Service secrets to the plain and
// AES session decoders (output bounded) and round-trips encode/decode.
func FuzzSecretDecode(f *testing.F) {
	f.Add(false, []byte{}, []byte("secret-key-32-bytes-0123456789ab"))
	f.Add(true, bytes.Repeat([]byte{1}, 16), bytes.Repeat([]byte{0x10}, 16))
	f.Add(true, bytes.Repeat([]byte{2}, 16), bytes.Repeat([]byte{0x00}, 32))
	f.Add(true, []byte{1, 2}, []byte{3, 4})

	key := bytes.Repeat([]byte{0x42}, 16)
	f.Fuzz(func(t *testing.T, encrypted bool, iv, val []byte) {
		fuzzcheck.RunLimits(t, fuzzcheck.Limits{Slow: 200 * time.Millisecond, Alloc: 8 << 20}, func() {
			ss := &session{path: "/org/freedesktop/secrets/session/s1"}
			if encrypted {
				ss.key = key
			}
			// 1. Hostile decode must never panic and must bound output length.
			out, err := ss.decode(dbus.Struct{ss.path, iv, val, "application/octet-stream"})
			if err == nil && len(out) > maxKeyBytes+aes.BlockSize {
				t.Fatalf("decoded secret length %d exceeds bound", len(out))
			}
			// Also malformed shapes.
			_, _ = ss.decode(dbus.Struct{ss.path, iv})
			_, _ = ss.decode("not-a-struct")
			_, _ = ss.decode(dbus.Struct{ss.path, "bad-iv", "bad-val", ""})

			// 2. Round-trip invariant for valid key lengths.
			if len(val) > 0 && len(val) <= maxKeyBytes {
				enc, err := ss.encode(val)
				if err != nil {
					t.Fatalf("encode failed: %v", err)
				}
				dec, err := ss.decode(enc)
				if err != nil {
					t.Fatalf("decode(encode) failed: %v", err)
				}
				if !bytes.Equal(dec, val) {
					t.Fatalf("round-trip mismatch: got %d bytes, want %d bytes", len(dec), len(val))
				}
			}
		}, encrypted, iv, val)
	})
}

