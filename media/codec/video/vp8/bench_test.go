package vp8

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"browser/media/codec/video"
)

// BenchmarkDecode decodes every VP8 clip (vp8-*.ivf / *.webm) in the
// directory $VP8_BENCH with 1, 4 and 8 threads and reports frames/s.
// $VP8_BENCH_THREADS overrides the thread list (e.g. "1,2").
func BenchmarkDecode(b *testing.B) {
	dir := os.Getenv("VP8_BENCH")
	if dir == "" {
		b.Skip("VP8_BENCH not set")
	}
	var clips []string
	for _, pat := range []string{"vp8-*.ivf", "vp8-*.webm"} {
		m, _ := filepath.Glob(filepath.Join(dir, pat))
		clips = append(clips, m...)
	}
	sort.Strings(clips)
	threads := []int{1, 4, 8}
	if v := os.Getenv("VP8_BENCH_THREADS"); v != "" {
		threads = threads[:0]
		for _, f := range strings.Split(v, ",") {
			var n int
			fmt.Sscan(f, &n)
			threads = append(threads, n)
		}
	}
	for _, clip := range clips {
		samples, err := readSamples(clip)
		if err != nil {
			b.Fatal(err)
		}
		name := strings.TrimSuffix(filepath.Base(clip), filepath.Ext(clip))
		for _, th := range threads {
			b.Run(fmt.Sprintf("%s/T%d", name, th), func(b *testing.B) {
				d := New(video.Options{Threads: th})
				defer d.Close()
				frames := 0
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					d.Flush()
					for _, s := range samples {
						fr, err := d.Decode(s)
						if err != nil {
							b.Fatal(err)
						}
						for _, f := range fr {
							frames++
							f.Release()
						}
					}
				}
				b.ReportMetric(float64(frames)/b.Elapsed().Seconds(), "fps")
			})
		}
	}
}
