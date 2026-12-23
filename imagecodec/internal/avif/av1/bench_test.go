package av1

import (
	"os"
	"path/filepath"
	"testing"
)

// BenchmarkDecode decodes the largest OBU vector, or the file named by
// AV1_BENCH_FILE (for profiling on larger, out-of-tree images).
func BenchmarkDecode(b *testing.B) {
	path := os.Getenv("AV1_BENCH_FILE")
	if path == "" {
		path = filepath.Join(vectorDir, "obu", "bench_1000x1000_aom_s6.obu")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		b.Skip(err)
	}
	if _, err := Decode(data, Options{}); err != nil {
		b.Fatal(err)
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Decode(data, Options{}); err != nil {
			b.Fatal(err)
		}
	}
}

// TestExternalVector compares the decode of AV1_EXT_FILE (an .obu) with
// AV1_EXT_FILE minus ".obu" plus ".yuv" (raw reference); used for local
// conformance runs on files kept outside the repository.
func TestExternalVector(t *testing.T) {
	path := os.Getenv("AV1_EXT_FILE")
	if path == "" {
		t.Skip("AV1_EXT_FILE not set")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fr, err := Decode(data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	ref, err := os.ReadFile(path[:len(path)-len(".obu")] + ".yuv")
	if err != nil {
		t.Fatal(err)
	}
	if msgs := compareFrame(fr, ref); len(msgs) > 0 {
		t.Fatal(msgs)
	}
}
