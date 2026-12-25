package netload

import (
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"runtime"
	"strings"
	"testing"

	"browser/internal/zstd"
)

func gzipBytes(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw, err := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TestSecNestedContentEncodingBomb verifies that nested Content-Encoding
// layers check bombRatio against the original wire size, not the
// already-decompressed intermediate layer.
func TestSecNestedContentEncodingBomb(t *testing.T) {
	// Build a valid two-member gzip stream whose first member is 500 KiB of
	// stored (NoCompression) zeros (~500 KiB intermediate <= bombMinBytes 10 MiB)
	// and second member is 12 MiB of compressed zeros (~12 KiB). Together,
	// layer2 is ~512 KiB, so 12.5 MiB / 512 KiB ~= 24x <= bombRatio (100),
	// bypassing per-layer ratio checks; yet outer gzip compresses layer2 to
	// ~13 KiB on the wire (12.5 MiB / 13 KiB ~= 960x > bombRatio).
	var layer2 bytes.Buffer
	zwStore, err := gzip.NewWriterLevel(&layer2, gzip.NoCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zwStore.Write(make([]byte, 500<<10)); err != nil {
		t.Fatal(err)
	}
	if err := zwStore.Close(); err != nil {
		t.Fatal(err)
	}
	zwComp, err := gzip.NewWriterLevel(&layer2, gzip.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zwComp.Write(make([]byte, 12<<20)); err != nil {
		t.Fatal(err)
	}
	if err := zwComp.Close(); err != nil {
		t.Fatal(err)
	}
	wire := gzipBytes(t, layer2.Bytes())
	if len(wire) > 50<<10 {
		t.Fatalf("unexpected wire size %d", len(wire))
	}
	_, err = decodeContent(wire, []string{"gzip", "gzip"}, 50<<20)
	if err != ErrDecompressionBomb {
		t.Fatalf("nested gzip bomb (wire=%d -> mid=%d -> out=12.5MiB) got err=%v, want ErrDecompressionBomb",
			len(wire), layer2.Len(), err)
	}
}

// TestSecDecodeWholeRespectsBufferedCeiling verifies that br/zstd
// decodeWhole honors MaxBufferedBodies.
func TestSecDecodeWholeRespectsBufferedCeiling(t *testing.T) {
	// Build a minimal valid zstd frame decoding to 2 MiB of zeros (using RLE block).
	// Alternatively use decodeWhole directly with a synthetic decoder callback.
	orig := MaxBufferedBodies.Load()
	MaxBufferedBodies.Store(512 << 10)
	defer MaxBufferedBodies.Store(orig)

	_, err := decodeWhole(make([]byte, 100), 10<<20, zstd.ErrTooLarge, func(_ []byte, maxOut int) ([]byte, error) {
		if maxOut > 512<<10 {
			return make([]byte, 1<<20), nil
		}
		return nil, zstd.ErrTooLarge
	})
	if err != ErrInsufficientResources {
		t.Fatalf("decodeWhole past MaxBufferedBodies: got %v, want ErrInsufficientResources", err)
	}
}

// TestSecDataURLNoHugePrealloc verifies that whitespace-only base64 data: URLs
// do not preallocate huge output buffers.
func TestSecDataURLNoHugePrealloc(t *testing.T) {
	raw := strings.Repeat(" ", 4<<20)
	runtime.GC()
	var m1, m2 runtime.MemStats
	runtime.ReadMemStats(&m1)
	out, err := decodeDataBody(context.Background(), raw, true, 50<<20)
	runtime.ReadMemStats(&m2)
	if err != nil {
		t.Fatalf("decodeDataBody error: %v", err)
	}
	if len(out) != 0 {
		t.Fatalf("expected empty output, got %d bytes", len(out))
	}
	if delta := m2.TotalAlloc - m1.TotalAlloc; delta > 2<<20 {
		t.Fatalf("whitespace base64 data: URL allocated %d bytes (expected <= 2 MiB)", delta)
	}
}

// TestSecMultiContentTypeHeaderHTMLDecode verifies that Response.Text uses
// all Content-Type headers consistently with finishType (last valid wins),
// even when an earlier header exceeds maxMIMELen.
func TestSecMultiContentTypeHeaderHTMLDecode(t *testing.T) {
	r := &Response{
		Status: 200,
		Header: http.Header{
			"Content-Type": []string{
				"text/html; charset=windows-1252",
				"text/html; charset=utf-8",
			},
		},
		Body: []byte("caf\xc3\xa9"), // UTF-8 "café"
	}
	r.finishType()
	if r.Charset != "utf-8" {
		t.Fatalf("finishType Charset = %q, want utf-8", r.Charset)
	}
	txt, err := r.Text()
	if err != nil {
		t.Fatal(err)
	}
	if txt != "café" {
		t.Fatalf("Response.Text() = %q, want %q (used first Content-Type header instead of joined headers)", txt, "café")
	}

	// An oversized first Content-Type header (> maxMIMELen) must not truncate
	// a second Content-Type header.
	rLong := &Response{
		Status: 200,
		Header: http.Header{
			"Content-Type": []string{
				"text/html; x=" + strings.Repeat("a", 5000),
				"text/html; charset=utf-8",
			},
		},
		Body: []byte("caf\xc3\xa9"),
	}
	rLong.finishType()
	if rLong.Charset != "utf-8" {
		t.Fatalf("finishType with oversized first header: Charset = %q, want utf-8", rLong.Charset)
	}
	txtLong, err := rLong.Text()
	if err != nil {
		t.Fatal(err)
	}
	if txtLong != "café" {
		t.Fatalf("Response.Text() with oversized first header = %q, want %q", txtLong, "café")
	}
}

// TestSecStreamPrefixLenBOMAndUnknownCharset verifies that FetchStream reads
// at least 3 bytes for BOM detection and falls back to sniffLen for unknown
// charset labels.
func TestSecStreamPrefixLenBOMAndUnknownCharset(t *testing.T) {
	if got := streamPrefixLen("text/html; charset=windows-1252"); got < 3 {
		t.Fatalf("streamPrefixLen(known charset) = %d, want >= 3 for BOM override", got)
	}
	if got := streamPrefixLen("text/html; charset=bogus-encoding"); got < sniffLen {
		t.Fatalf("streamPrefixLen(unknown charset) = %d, want >= %d for meta prescan", got, sniffLen)
	}
	if got := streamPrefixLen("text/html; x="+strings.Repeat("a", 5000), "text/html; charset=utf-8"); got != 3 {
		t.Fatalf("streamPrefixLen(oversized first header, utf-8 second) = %d, want 3", got)
	}

	// End-to-end chunked server sending UTF-8 BOM one byte at a time.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=windows-1252")
		fl, _ := w.(http.Flusher)
		for _, b := range [][]byte{{0xef}, {0xbb}, {0xbf}, []byte("caf\xc3\xa9")} {
			_, _ = w.Write(b)
			if fl != nil {
				fl.Flush()
			}
		}
	}))
	defer srv.Close()

	l := NewLoader()
	l.AllowPrivateNetwork = true
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	resp, st, err := l.FetchStream(context.Background(), Request{URL: u, Dest: DestDocument})
	if err != nil {
		t.Fatal(err)
	}
	if st != nil {
		defer st.Close()
	}
	if len(resp.Body) < 3 {
		t.Fatalf("FetchStream prefix len = %d, want >= 3 so BOM is sniffed", len(resp.Body))
	}
	enc, _ := SniffHTMLEncoding(resp.Body, resp.Header.Get("Content-Type"))
	if enc != "UTF-8" {
		t.Fatalf("SniffHTMLEncoding on streamed BOM prefix = %q, want UTF-8", enc)
	}
}

// TestSecPrescanScriptDataEscaped verifies that PrescanMeta tracks script data
// escaped / double-escaped states (including <!--> and <!---> immediate exits)
// and does not adopt a <meta charset> inside a script block, and that
// xmlDeclEncoding applies metaFixup.
func TestSecPrescanScriptDataEscaped(t *testing.T) {
	html := `<!doctype html><head><script><!-- <script>var s = "</script><meta charset=ISO-2022-JP>"; </script></head><body>ok</body>`
	if got := PrescanMeta([]byte(html)); got != "" {
		t.Fatalf("PrescanMeta adopted charset %q from inside script data double-escaped state", got)
	}

	// <!--> and <!---> immediately exit script data escaped state back to script
	// data (HTML5 §13.2.5.17-20), so a following <script> does not enter
	// double-escaped state and </script> closes the script element.
	for _, marker := range []string{"<!-->", "<!--->"} {
		h := `<!doctype html><head><script>` + marker + `<script>var s = "</script><meta charset=windows-1252>";</script></head>`
		if got := PrescanMeta([]byte(h)); got != "windows-1252" {
			t.Fatalf("PrescanMeta with %s = %q, want windows-1252", marker, got)
		}
	}

	xml := `<?xml version="1.0" encoding="x-user-defined"?><html/>`
	if got := xmlDeclEncoding([]byte(xml)); got != "windows-1252" {
		t.Fatalf("xmlDeclEncoding(x-user-defined) = %q, want windows-1252", got)
	}
}

// TestSecParseIPv4NumberDotFlood verifies that parseIPv4Number does not
// allocate a huge slice for dot-flooded hostnames.
func TestSecParseIPv4NumberDotFlood(t *testing.T) {
	in := strings.Repeat(".", 400_000) + "1"
	runtime.GC()
	var m1, m2 runtime.MemStats
	runtime.ReadMemStats(&m1)
	_, ok := parseIPv4Number(in)
	runtime.ReadMemStats(&m2)
	if ok {
		t.Fatal("dot-flooded IPv4 unexpectedly parsed")
	}
	if delta := m2.TotalAlloc - m1.TotalAlloc; delta > 1<<20 {
		t.Fatalf("parseIPv4Number dot-flood allocated %d bytes (expected < 1 MiB)", delta)
	}
}
