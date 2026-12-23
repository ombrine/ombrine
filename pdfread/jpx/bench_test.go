package jpx

import (
	"os"
	"testing"
)

// BenchmarkFile decodes $JPX_BENCH (dev-only).
func BenchmarkFile(b *testing.B) {
	fn := os.Getenv("JPX_BENCH")
	if fn == "" {
		b.Skip("JPX_BENCH not set")
	}
	data, err := os.ReadFile(fn)
	if err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	for i := 0; i < b.N; i++ {
		if _, err := Decode(data, Options{}); err != nil {
			b.Fatal(err)
		}
	}
}
