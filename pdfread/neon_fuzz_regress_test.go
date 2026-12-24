package pdfread

import (
	"errors"
	"runtime"
	"strings"
	"testing"
)

// TestRC4OverlongKeyLength: /V 2 /R 3 /Length 256 asked for a 32-byte
// RC4 key from a 16-byte MD5 digest, a slice-bounds panic in Algorithm 2
// (recovered by Open, so the file failed as "internal error"). The key
// length is capped at the digest size for R <= 4.
func TestRC4OverlongKeyLength(t *testing.T) {
	o := strings.Repeat("A", 32)
	u := strings.Repeat("B", 32)
	for _, enc := range []string{
		"<< /Filter /Standard /V 2 /R 3 /Length 256 /P -4 /O (" + o + ") /U (" + u + ") >>",
		// (crypt filters for streams and strings: with both /Identity
		// the document opens without a password)
		"<< /Filter /Standard /V 5 /R 4 /Length 256 /P -4 /CF << /StdCF << /CFM /V2 >> >> /StmF /StdCF /StrF /StdCF /O (" + o + ") /U (" + u + ") >>",
	} {
		data := buildPDF([]string{
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [] /Count 0 >>",
			enc,
		}, "/Encrypt 3 0 R /ID [(0123456789abcdef) (0123456789abcdef)]")
		_, err := Open(data, Options{Password: "owner"})
		if err == nil || strings.Contains(err.Error(), "internal error") || !errors.Is(err, ErrPassword) {
			t.Errorf("%s: got %v, want ErrPassword", enc, err)
		}
	}
}

// TestPredictorRowBuffersFromTinyData: a PNG predictor with a huge
// /Columns·/Colors·/BitsPerComponent row (1 GiB) on empty or tiny decoded
// data allocated two row buffers of the declared row size before looking
// at the data (24 MiB from a 1-byte stream under a 64 KiB budget, up to
// 2 GiB).
func TestPredictorRowBuffersFromTinyData(t *testing.T) {
	parms := "/DecodeParms << /Predictor 12 /Colors 32 /BitsPerComponent 16 /Columns 16777216 >>"
	for _, body := range []string{flateStr(""), flateStr("\x02"), flateStr("\x01abc")} {
		d, err := Open(buildPDF([]string{
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [] /Count 0 >>",
			stream("/Filter /FlateDecode "+parms, body),
		}, ""), Options{})
		if err != nil {
			t.Fatal(err)
		}
		s := d.Stream(Ref{Num: 3})
		if s == nil {
			t.Fatal("no stream")
		}
		var m0, m1 runtime.MemStats
		runtime.ReadMemStats(&m0)
		out, err := d.Decode(s, &Budget{MaxDecoded: 64 << 10})
		runtime.ReadMemStats(&m1)
		if len(out) > len(body) {
			t.Errorf("predictor output %d bytes from %d", len(out), len(body))
		}
		if a := m1.TotalAlloc - m0.TotalAlloc; a > 4<<20 {
			t.Errorf("decode allocated %d MiB (err %v)", a>>20, err)
		}
	}
	// the truncated single row still decodes like before: Sub filter
	got, err := (&Document{}).predict([]byte{1, 1, 2, 3}, Dict{"Predictor": 12, "Columns": 1 << 20}, 1<<20)
	if err != nil || string(got) != "\x01\x03\x06" {
		t.Errorf("Sub row: %q %v", got, err)
	}
}

// TestContentsArrayCharged: a /Contents array repeating one stream
// thousands of times. Unfiltered entries used to be concatenated with
// no charge at all (MaxDecoded bypassed: 2 MiB under 256 KiB), and tiny
// broken Flate entries churned ~40 KiB of decoder state each while
// charging 0 bytes.
func TestContentsArrayCharged(t *testing.T) {
	refs := strings.Repeat("4 0 R ", 2000)
	for _, s := range []string{
		stream("", strings.Repeat("0 0 m ", 2730)), // 16 KiB raw
		stream("/Filter [/FlateDecode /FlateDecode]", "\x78\x9c\xff"),
	} {
		d, err := Open(buildPDF([]string{
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 10 10] /Contents [" + refs + "] >>",
			s,
		}, ""), Options{})
		if err != nil {
			t.Fatal(err)
		}
		p, err := d.Page(0)
		if err != nil {
			t.Fatal(err)
		}
		const budget = 256 << 10
		out, err := d.Contents(p, &Budget{MaxDecoded: budget})
		if !errors.Is(err, ErrBudget) {
			t.Errorf("Contents: err %v, want ErrBudget", err)
		}
		if len(out) > budget {
			t.Errorf("Contents returned %d bytes under a %d budget", len(out), budget)
		}
	}
	// a normal multi-stream page still fits a modest budget
	d, _ := Open(buildPDF([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 10 10] /Contents [4 0 R 5 0 R 4 0 R] >>",
		stream("", "q"),
		stream("/Filter /FlateDecode", flateStr("0 0 10 10 re f")),
	}, ""), Options{})
	p, _ := d.Page(0)
	if out, err := d.Contents(p, &Budget{MaxDecoded: 1 << 20}); err != nil || string(out) != "q\n0 0 10 10 re f\nq\n" {
		t.Errorf("Contents = %q, %v", out, err)
	}
}

// TestASCII85MaxOut: 'z' expands one byte to four before the chain
// charged the output; the decoder now stops at maxOut.
func TestASCII85MaxOut(t *testing.T) {
	if _, err := ascii85DecodeMax([]byte(strings.Repeat("z", 1<<16)), 1<<10); !errors.Is(err, ErrBudget) {
		t.Errorf("err %v, want ErrBudget", err)
	}
	if got, err := ascii85DecodeMax([]byte("<~87cURD]i,\"Ebo7~>"), 64); err != nil || string(got) != "Hello World" {
		t.Errorf("%q %v", got, err)
	}
}
