package pdfread

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

// Regression tests for differences from Poppler and PDFium found by
// corpus differential runs.

// attachmentDoc builds an AES-256 (R6) document with user password pw
// whose streams and strings are in the clear (/StmF /StrF /Identity):
// only embedded files are encrypted (/EFF /StdCF, /AuthEvent /EFOpen).
// Object 6 is an embedded file encrypted through /EFF, object 7 one with
// an explicit /Crypt filter.
func attachmentDoc(t *testing.T, pw string) []byte {
	t.Helper()
	const r = 6
	fileKey := bytes.Repeat([]byte{9}, 32)
	vs, ks := []byte("vsaltvsa"), []byte("ksaltksa")
	u := append(append(hash2B(r, []byte(pw), vs, nil), vs...), ks...)
	k := hash2B(r, []byte(pw), ks, nil)
	b, _ := aes.NewCipher(k)
	ue := make([]byte, 32)
	cipher.NewCBCEncrypter(b, make([]byte, 16)).CryptBlocks(ue, fileKey)
	o := bytes.Repeat([]byte{1}, 48)
	att := aesEncrypt(fileKey, []byte("IVIVIVIVIVIVIVIV"), []byte("attached data"))
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		stream("", "0 0 1 rg"),
		fmt.Sprintf("<< /Filter /Standard /V 5 /R %d /Length 256 /CF << /StdCF << /CFM /AESV3 /AuthEvent /EFOpen /Length 32 >> >> /StmF /Identity /StrF /Identity /EFF /StdCF /O <%x> /U <%x> /OE <%x> /UE <%x> /P -4 >>", r, o, u, make([]byte, 32), ue),
		stream("/Type /EmbeddedFile", string(att)),
		stream("/Type /EmbeddedFile /Filter [/Crypt] /DecodeParms [<< /Name /StdCF >>]", string(att)),
		"<< /Title (Plain title) >>",
	}
	return buildPDF(objs, "/Encrypt 5 0 R /Info 8 0 R")
}

func TestEncryptedAttachmentsOnly(t *testing.T) {
	data := attachmentDoc(t, "secret")
	d, err := Open(data, Options{})
	if err != nil {
		t.Fatalf("open without password: %v", err)
	}
	if d.NumPages() != 1 || d.Title() != "Plain title" {
		t.Fatalf("pages %d title %q", d.NumPages(), d.Title())
	}
	p, err := d.Page(0)
	if err != nil {
		t.Fatal(err)
	}
	if c, err := d.Contents(p, nil); err != nil || string(c) != "0 0 1 rg" {
		t.Fatalf("contents %q %v", c, err)
	}
	for _, n := range []int{6, 7} {
		if out, err := d.Decode(d.Stream(Ref{n, 0}), nil); !errors.Is(err, ErrPassword) {
			t.Errorf("attachment %d without password: %q %v, want ErrPassword", n, out, err)
		}
	}
	d, err = Open(data, Options{Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{6, 7} {
		if out, err := d.Decode(d.Stream(Ref{n, 0}), nil); err != nil || string(out) != "attached data" {
			t.Errorf("attachment %d with password: %q %v", n, out, err)
		}
	}
	if p, err := d.Page(0); err != nil {
		t.Fatal(err)
	} else if c, err := d.Contents(p, nil); err != nil || string(c) != "0 0 1 rg" {
		t.Fatalf("contents with password %q %v", c, err)
	}
	// Encrypted streams still need the password.
	enc := bytes.Replace(data, []byte("/StmF /Identity"), []byte("/StmF /StdCF   "), 1)
	if _, err := Open(enc, Options{}); !errors.Is(err, ErrPassword) {
		t.Fatalf("encrypted streams: %v, want ErrPassword", err)
	}
}

// pagesDoc builds a document from a catalog (object 1) and the given
// page tree objects (2...).
func pagesDoc(objs ...string) []byte {
	return buildPDF(append([]string{"<< /Type /Catalog /Pages 2 0 R >>"}, objs...), "")
}

func TestDuplicatePageRefs(t *testing.T) {
	check := func(name string, data []byte, want int, rotate []int) {
		t.Helper()
		d, err := Open(data, Options{})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if n := d.NumPages(); n != want {
			t.Fatalf("%s: %d pages, want %d", name, n, want)
		}
		for i, r := range rotate {
			p, err := d.Page(i)
			if err != nil || p.Rotate != r {
				t.Errorf("%s: page %d rotate %v %v, want %d", name, i, p, err, r)
			}
		}
	}
	// The same page twice (Poppler and PDFium show 2 pages).
	check("page twice", pagesDoc(
		"<< /Type /Pages /Kids [3 0 R 3 0 R] /Count 2 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 200 200] >>"), 2, nil)
	// A page listed five times and once more after another page.
	check("page five times", pagesDoc(
		"<< /Type /Pages /Kids [3 0 R 3 0 R 3 0 R 3 0 R 3 0 R 4 0 R 3 0 R] /Count 7 >>",
		"<< /Type /Page /Parent 2 0 R >>",
		"<< /Type /Page /Parent 2 0 R /Rotate 90 >>"), 7, []int{0, 0, 0, 0, 0, 90, 0})
	// A repeated intermediate node; the page inherits from each parent.
	check("repeated subtree", pagesDoc(
		"<< /Type /Pages /Kids [3 0 R 4 0 R 3 0 R] /Count 4 >>",
		"<< /Type /Pages /Kids [5 0 R] /Count 1 /Rotate 180 >>",
		"<< /Type /Pages /Kids [5 0 R 5 0 R] /Count 2 /Rotate 270 >>",
		"<< /Type /Page >>"), 4, []int{180, 270, 270, 180})
	d, _ := Open(pagesDoc(
		"<< /Type /Pages /Kids [3 0 R 4 0 R 3 0 R] /Count 3 >>",
		"<< /Type /Page /Parent 2 0 R >>",
		"<< /Type /Page /Parent 2 0 R >>"), Options{})
	if i, j := d.PageIndex(Ref{3, 0}), d.PageIndex(Ref{4, 0}); i != 0 || j != 1 {
		t.Errorf("PageIndex %d %d, want first occurrences 0 1", i, j)
	}
	// Cycles are still cut: a node among its own ancestors is skipped.
	check("cycle", pagesDoc(
		"<< /Type /Pages /Kids [3 0 R 2 0 R 4 0 R] /Count 2 >>",
		"<< /Type /Page >>",
		"<< /Type /Pages /Kids [2 0 R 4 0 R 3 0 R] >>"), 2, nil)
}

// A page tree that is a DAG of repeated references stays bounded: in
// pages, in nodes walked (no exponential walk when no page is reached) and
// in dictionary entries copied for repeated large pages.
func TestDuplicatePageRefsBounded(t *testing.T) {
	const depth = 60
	chain := func(leaf string) []byte {
		objs := []string{}
		for i := 0; i < depth; i++ {
			n := i + 3
			objs = append(objs, fmt.Sprintf("<< /Type /Pages /Kids [%d 0 R %d 0 R %d 0 R] >>", n, n, n))
		}
		return pagesDoc(append(objs, leaf)...)
	}
	big := new(strings.Builder)
	big.WriteString("<< /Type /Page")
	for i := 0; i < 5000; i++ {
		fmt.Fprintf(big, " /K%d %d", i, i)
	}
	big.WriteString(" >>")
	for _, c := range []struct {
		name     string
		data     []byte
		min, max int
	}{
		{"pages", chain("<< /Type /Page >>"), MaxPages, MaxPages},
		{"no pages", chain("<< /Type /Pages /Kids [] >>"), 0, 0},
		{"large page", chain(big.String()), 1, maxDupEntries/5000 + 1},
	} {
		start := time.Now()
		d, err := Open(c.data, Options{})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		n := d.NumPages()
		if n < c.min || n > c.max {
			t.Errorf("%s: %d pages, want %d to %d", c.name, n, c.min, c.max)
		}
		if el := time.Since(start); el > 20*time.Second {
			t.Errorf("%s: took %v", c.name, el)
		}
	}
}

// An xref subsection whose start overflows the object number range is
// broken: the file is recovered by scanning, as Poppler does.
func TestXrefSubsectionOverflowRecovers(t *testing.T) {
	data := simpleDoc("1 0 0 RG")
	i := bytes.Index(data, []byte("xref\n0 5\n"))
	if i < 0 {
		t.Fatal("no xref")
	}
	// "0 5" -> "0 2" + "4294967296 3": objects 2-4 land at bogus numbers.
	lines := strings.Split(string(data[i:]), "\n")
	tail := []string{lines[0], "0 2", lines[2], lines[3], "4294967296 3"}
	tail = append(tail, lines[4:]...)
	broken := append(append([]byte(nil), data[:i]...), strings.Join(tail, "\n")...)
	// startxref is unchanged: the section still starts at i.
	for _, doc := range [][]byte{broken, bytes.Replace(broken, []byte("4294967296 3"), []byte("2147483647 3"), 1)} {
		d, err := Open(doc, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if d.NumPages() != 1 {
			t.Fatalf("%d pages, want 1 (warnings %q)", d.NumPages(), d.Warnings())
		}
		p, _ := d.Page(0)
		if c, _ := d.Contents(p, nil); string(c) != "1 0 0 RG" {
			t.Fatalf("contents %q", c)
		}
	}
	// A valid xref whose page tree root cannot be read is recovered too.
	j := bytes.Index(data, []byte("xref\n"))
	k := j + len("xref\n0 5\n0000000000 65535 f \n") + 20 // object 2's entry
	bad := append([]byte(nil), data...)
	copy(bad[k:], "0000000001")
	d, err := Open(bad, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if d.NumPages() != 1 {
		t.Fatalf("unreadable /Pages: %d pages, want 1", d.NumPages())
	}
}
