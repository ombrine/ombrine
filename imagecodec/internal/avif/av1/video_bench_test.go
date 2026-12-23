package av1

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// BenchmarkVideoDecode decodes each av1-*.ivf clip in $AV1_BENCH completely
// with 1, 4 and 8 threads and reports decoded frames per second:
//
//	AV1_BENCH=/dir go test -run '^$' -bench BenchmarkVideoDecode -benchtime 3x ./imagecodec/internal/avif/av1/
func BenchmarkVideoDecode(b *testing.B) {
	dir := os.Getenv("AV1_BENCH")
	if dir == "" {
		b.Skip("AV1_BENCH not set")
	}
	// The shared bench dir also holds VP9 clips: only av1-*.ivf.
	paths, _ := filepath.Glob(filepath.Join(dir, "av1-*.ivf"))
	sort.Strings(paths)
	if len(paths) == 0 {
		b.Skip("no av1-*.ivf clips in AV1_BENCH")
	}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			b.Fatal(err)
		}
		tus, err := readIVF(data)
		if err != nil {
			b.Fatalf("%s: %v", path, err)
		}
		name := strings.TrimSuffix(filepath.Base(path), ".ivf")
		for _, threads := range []int{1, 4, 8} {
			b.Run(fmt.Sprintf("%s/threads=%d", name, threads), func(b *testing.B) {
				b.SetBytes(int64(len(data)))
				b.ReportAllocs()
				frames := 0
				for i := 0; i < b.N; i++ {
					v := NewVideoDecoder(VideoOptions{Threads: threads})
					for j, tu := range tus {
						frs, err := v.Decode(tu)
						if err != nil {
							b.Fatalf("TU %d: %v", j, err)
						}
						for _, f := range frs {
							f.Release()
						}
						frames += len(frs)
					}
					v.Close()
				}
				b.ReportMetric(float64(frames)/b.Elapsed().Seconds(), "fps")
			})
		}
	}
}
