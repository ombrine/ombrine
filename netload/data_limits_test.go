package netload

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"math/rand"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

// Regression tests for G3 of the 2026-12-24 fuzz-gap static review: a
// data: URL body was percent-decoded in full, copied without whitespace
// and base64-decoded (each a buffer the size of the URL) before its size
// was compared with the caller's limit, and the loops ignored request
// cancellation. Decoding is now one pass that stops at the limit.

func allocBytes(f func()) uint64 {
	var a, b runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&a)
	f()
	runtime.ReadMemStats(&b)
	return b.TotalAlloc - a.TotalAlloc
}

func TestDataBodyStopsAtLimit(t *testing.T) {
	const limit = 1 << 20
	b64 := strings.Repeat("QUFB", 8<<20)  // 32 MiB of base64: 24 MiB decoded
	plain := strings.Repeat("%41", 2<<20) // 6 MiB encoded: 2 MiB decoded
	for _, tc := range []struct {
		name string
		in   string
		b64  bool
	}{
		{"base64", b64, true},
		{"base64 with whitespace", " " + b64[:16<<20] + "\n", true},
		{"percent-encoded", plain, false},
		{"plain, longer than 3x the limit", strings.Repeat("a", 4*limit), false},
	} {
		var err error
		n := allocBytes(func() { _, err = decodeDataBody(context.Background(), tc.in, tc.b64, limit) })
		t.Logf("%s: %d MiB input, allocated %d KiB, err %v", tc.name, len(tc.in)>>20, n>>10, err)
		if !errors.Is(err, ErrTooLarge) {
			t.Errorf("%s: err = %v, want ErrTooLarge", tc.name, err)
		}
		if n > 4*limit {
			t.Errorf("%s: allocated %d KiB for a %d KiB limit", tc.name, n>>10, limit>>10)
		}
	}

	// The whole data: URL path (which also serializes the URL once).
	u, err := Resolve(nil, "data:;base64,"+b64)
	if err != nil {
		t.Fatal(err)
	}
	n := allocBytes(func() { _, err = decodeDataURL(u, limit) })
	t.Logf("data: URL of %d MiB: allocated %d MiB", len(b64)>>20, n>>20)
	if !errors.Is(err, ErrTooLarge) {
		t.Errorf("data: URL: err = %v, want ErrTooLarge", err)
	}
	if n > uint64(len(b64))+4*limit {
		t.Errorf("data: URL of %d MiB allocated %d MiB before rejecting it", len(b64)>>20, n>>20)
	}
}

func TestDataBodyCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	in := strings.Repeat("QUFB", 1<<20)
	if _, err := decodeDataBody(ctx, in, true, 1<<30); !errors.Is(err, context.Canceled) {
		t.Errorf("base64: err = %v, want context.Canceled", err)
	}
	if _, err := decodeDataBody(ctx, in, false, 1<<30); !errors.Is(err, context.Canceled) {
		t.Errorf("plain: err = %v, want context.Canceled", err)
	}
	// Small bodies finish without a poll.
	if d, err := decodeDataBody(ctx, "QUFB", true, 10); err != nil || string(d) != "AAA" {
		t.Errorf("small body: %q %v", d, err)
	}
	// Through the loader.
	l := NewLoader()
	u, _ := Resolve(nil, "data:;base64,"+in)
	if _, err := l.Fetch(ctx, Request{URL: u}); err == nil {
		t.Errorf("cancelled fetch of a data: URL succeeded")
	}
}

// refForgivingBase64 is the previous (whole-buffer) implementation, kept
// as the reference for the incremental decoder.
func refForgivingBase64(b []byte) ([]byte, bool) {
	var clean []byte
	for _, c := range b {
		if !isASCIIWS(c) {
			clean = append(clean, c)
		}
	}
	if len(clean)%4 == 0 {
		if len(clean) >= 2 && clean[len(clean)-1] == '=' && clean[len(clean)-2] == '=' {
			clean = clean[:len(clean)-2]
		} else if len(clean) >= 1 && clean[len(clean)-1] == '=' {
			clean = clean[:len(clean)-1]
		}
	}
	if len(clean)%4 == 1 {
		return nil, false
	}
	for _, c := range clean {
		if !(isASCIIAlpha(c) || c >= '0' && c <= '9' || c == '+' || c == '/') {
			return nil, false
		}
	}
	out := make([]byte, base64.RawStdEncoding.DecodedLen(len(clean)))
	n, err := base64.RawStdEncoding.Decode(out, clean)
	if err != nil {
		return nil, false
	}
	return out[:n], true
}

func refPercentDecode(s string) []byte {
	var out []byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]) {
			out = append(out, unhex(s[i+1])<<4|unhex(s[i+2]))
			i += 2
			continue
		}
		out = append(out, c)
	}
	return out
}

func checkDataBodyEquiv(t *testing.T, s string) {
	t.Helper()
	got, err := ForgivingBase64Decode([]byte(s))
	want, ok := refForgivingBase64([]byte(s))
	if ok != (err == nil) || ok && !bytes.Equal(got, want) {
		t.Fatalf("ForgivingBase64Decode(%q) = %q, %v; reference %q, %v", s, got, err, want, ok)
	}
	for _, limit := range []int64{0, 1, 3, 1 << 20} {
		for _, b64 := range []bool{false, true} {
			got, err := decodeDataBody(context.Background(), s, b64, limit)
			want := refPercentDecode(s)
			ok := true
			if b64 {
				want, ok = refForgivingBase64(want)
			}
			switch {
			case !ok:
				if err == nil {
					t.Fatalf("decodeDataBody(%q, b64 %v, %d) accepted invalid input: %q", s, b64, limit, got)
				}
			case int64(len(want)) > limit:
				if !errors.Is(err, ErrTooLarge) && !errors.Is(err, ErrBadDataURL) {
					t.Fatalf("decodeDataBody(%q, b64 %v, %d) = %q, %v; want ErrTooLarge", s, b64, limit, got, err)
				}
			default:
				if err != nil || !bytes.Equal(got, want) {
					t.Fatalf("decodeDataBody(%q, b64 %v, %d) = %q, %v; want %q", s, b64, limit, got, err, want)
				}
			}
		}
	}
}

// The incremental decoders agree with the previous whole-buffer ones.
func TestDataBodyMatchesReference(t *testing.T) {
	alpha := "AQZaz09+/=  \n%2B%3d%41%zA$"
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 200000; i++ {
		n := r.Intn(14)
		var b strings.Builder
		for k := 0; k < n; k++ {
			b.WriteByte(alpha[r.Intn(len(alpha))])
		}
		checkDataBodyEquiv(t, b.String())
	}
	for _, s := range []string{"", "YQ", "YQ==", " Y Q = = ", "YQ=", "Y", "YQ===", "Y=Q=", "=", "==", "====", "YWJj%3D", "YW%4Aj"} {
		checkDataBodyEquiv(t, s)
	}
}

func FuzzDataBody(f *testing.F) {
	for _, s := range []string{"YQ==", " Y Q = = ", "YW%4Aj", "%41%4", "Y=Q="} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if len(s) > 1<<12 {
			return
		}
		checkDataBodyEquiv(t, s)
	})
}

// TestWriteDataSeeds writes the FuzzDataURL seed for this fix when
// NETLOAD_WRITE_SEEDS=1.
func TestWriteDataSeeds(t *testing.T) {
	if os.Getenv("NETLOAD_WRITE_SEEDS") != "1" {
		t.Skip("NETLOAD_WRITE_SEEDS not set")
	}
	dir := filepath.Join("testdata", "fuzz", "FuzzDataURL")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	s := "data:;base64, " + strings.Repeat("QUFB", 64) + " ==%3D"
	body := "go test fuzz v1\nstring(" + strconv.Quote(s) + ")\n"
	if err := os.WriteFile(filepath.Join(dir, "gapfix-g3-base64-limit"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}
