package pdfread

import (
	"bytes"
	"compress/zlib"
	"crypto/aes"
	"crypto/cipher"
	"crypto/md5"
	"crypto/rc4"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// buildPDF assembles a PDF from object bodies (object i+1 = objs[i]) with
// a correct classic xref table. trailerExtra is added to the trailer.
func buildPDF(objs []string, trailerExtra string) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n%\xe2\xe3\xcf\xd3\n")
	offs := make([]int, len(objs))
	for i, o := range objs {
		offs[i] = b.Len()
		fmt.Fprintf(&b, "%d 0 obj\n%s\nendobj\n", i+1, o)
	}
	x := b.Len()
	fmt.Fprintf(&b, "xref\n0 %d\n0000000000 65535 f \n", len(objs)+1)
	for _, o := range offs {
		fmt.Fprintf(&b, "%010d 00000 n \n", o)
	}
	fmt.Fprintf(&b, "trailer\n<< /Size %d /Root 1 0 R %s >>\nstartxref\n%d\n%%%%EOF\n", len(objs)+1, trailerExtra, x)
	return b.Bytes()
}

func stream(dict, data string) string {
	return fmt.Sprintf("<< %s /Length %d >>\nstream\n%s\nendstream", dict, len(data), data)
}

func flateStr(s string) string {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	w.Write([]byte(s))
	w.Close()
	return b.String()
}

func simpleDoc(content string) []byte {
	return buildPDF([]string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 200 100] >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R /Resources << >> >>",
		stream("/Filter /FlateDecode", flateStr(content)),
	}, "")
}

func TestOpenSimple(t *testing.T) {
	d, err := Open(simpleDoc("0 0 m 10 10 l S"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if n := d.NumPages(); n != 1 {
		t.Fatalf("pages %d", n)
	}
	p, err := d.Page(0)
	if err != nil {
		t.Fatal(err)
	}
	if p.MediaBox != (Rect{0, 0, 200, 100}) {
		t.Fatalf("mediabox %v", p.MediaBox)
	}
	c, err := d.Contents(p, nil)
	if err != nil || string(c) != "0 0 m 10 10 l S" {
		t.Fatalf("contents %q %v", c, err)
	}
	if len(d.Warnings()) != 0 {
		t.Fatalf("warnings %v", d.Warnings())
	}
}

func TestRecoverBrokenXref(t *testing.T) {
	data := simpleDoc("1 0 0 RG")
	// corrupt every xref offset
	i := bytes.Index(data, []byte("xref\n"))
	broken := append([]byte(nil), data[:i]...)
	broken = append(broken, bytes.ReplaceAll(data[i:], []byte("0000000"), []byte("0000001"))...)
	d, err := Open(broken, Options{})
	if err != nil {
		t.Fatal(err)
	}
	p, err := d.Page(0)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := d.Contents(p, nil)
	if string(c) != "1 0 0 RG" {
		t.Fatalf("contents %q", c)
	}
	// no xref at all, wrong stream length
	noX := bytes.Replace(data[:i], []byte("/Length "), []byte("/Length 9"), 1)
	noX = append(noX, []byte("trailer << /Root 1 0 R >>\n")...)
	d, err = Open(noX, Options{})
	if err != nil {
		t.Fatal(err)
	}
	p, _ = d.Page(0)
	if c, _ := d.Contents(p, nil); string(c) != "1 0 0 RG" {
		t.Fatalf("contents %q", c)
	}
	// no trailer either: the catalog is found by type
	noT := data[:i]
	if _, err := Open(noT, Options{}); err != nil {
		t.Fatal(err)
	}
}

func TestXrefStreamAndObjStm(t *testing.T) {
	// objects 2,3 in an object stream (obj 5); xref stream obj 6
	objstm := "2 0 3 66 " // offsets relative to First
	body2 := "<< /Type /Pages /Kids [3 0 R] /Count 1 /MediaBox [0 0 300 300] >>"
	pad := strings.Repeat(" ", 66-len(body2))
	body := body2 + pad + "<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>"
	first := len(objstm)
	var b bytes.Buffer
	b.WriteString("%PDF-1.5\n")
	off := map[int]int{}
	off[1] = b.Len()
	b.WriteString("1 0 obj << /Type /Catalog /Pages 2 0 R >> endobj\n")
	off[4] = b.Len()
	b.WriteString("4 0 obj " + stream("", "q Q") + " endobj\n")
	off[5] = b.Len()
	b.WriteString("5 0 obj " + stream(fmt.Sprintf("/Type /ObjStm /N 2 /First %d /Filter /FlateDecode", first), flateStr(objstm+body)) + " endobj\n")
	off[6] = b.Len()
	// xref stream rows: type(1) off(4) gen(1), with a PNG Up predictor
	rows := []([]byte){
		{0, 0, 0, 0, 0, 0},
		{1, 0, 0, byte(off[1] >> 8), byte(off[1]), 0},
		{2, 0, 0, 0, 5, 0},
		{2, 0, 0, 0, 5, 1},
		{1, 0, 0, byte(off[4] >> 8), byte(off[4]), 0},
		{1, 0, 0, byte(off[5] >> 8), byte(off[5]), 0},
		{1, 0, 0, byte(off[6] >> 8), byte(off[6]), 0},
	}
	var raw []byte
	prev := make([]byte, 6)
	for _, r := range rows {
		raw = append(raw, 2)
		for i := range r {
			raw = append(raw, r[i]-prev[i])
		}
		prev = r
	}
	b.WriteString("6 0 obj " + stream("/Type /XRef /Size 7 /W [1 4 1] /Root 1 0 R /Filter /FlateDecode /DecodeParms << /Predictor 12 /Columns 6 >>", flateStr(string(raw))) + " endobj\n")
	fmt.Fprintf(&b, "startxref\n%d\n%%%%EOF\n", off[6])
	d, err := Open(b.Bytes(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Warnings()) > 0 {
		t.Fatalf("warnings: %v", d.Warnings())
	}
	p, err := d.Page(0)
	if err != nil {
		t.Fatal(err)
	}
	if p.MediaBox.W() != 300 {
		t.Fatalf("mediabox %v", p.MediaBox)
	}
	if c, _ := d.Contents(p, nil); string(c) != "q Q" {
		t.Fatalf("contents %q", c)
	}
}

func TestFilters(t *testing.T) {
	if got := asciiHexDecode([]byte("48 65 6c6C6f7>")); string(got) != "Hellop" {
		t.Fatalf("hex %q", got)
	}
	if got, _ := ascii85Decode([]byte("<~87cURD]i,\"Ebo7~>")); string(got) != "Hello World" {
		t.Fatalf("a85 %q", got)
	}
	if got, _ := runLengthDecode([]byte{2, 'a', 'b', 'c', 254, 'x', 128}, 100); string(got) != "abcxxx" {
		t.Fatalf("rl %q", got)
	}
	// LZW: the example of PDF 32000-1 7.4.4.2
	lzw := []byte{0x80, 0x0B, 0x60, 0x50, 0x22, 0x0C, 0x0C, 0x85, 0x01}
	if got, err := lzwDecode(lzw, true, 100); string(got) != "-----A---B" {
		t.Fatalf("lzw %q %v", got, err)
	}
	// bomb: output limited
	big := flateStr(strings.Repeat("A", 1<<20))
	if _, err := inflate([]byte(big), 1000); err == nil {
		t.Fatal("expected budget error")
	}
}

func TestLexer(t *testing.T) {
	p := newParser([]byte(`<< /A (a\(b\)\101\n) /B <414> /C [1 -2.5 .5 --3 /N#20x] /D 5 0 R /E true /F null >>`), 0)
	o, err := p.object()
	if err != nil {
		t.Fatal(err)
	}
	d := o.(Dict)
	if d["A"] != String("a(b)A\n") || d["B"] != String("A@") {
		t.Fatalf("strings %q %q", d["A"], d["B"])
	}
	a := d["C"].(Array)
	if a[0] != 1 || a[1] != -2.5 || a[2] != 0.5 || a[3] != -3 || a[4] != Name("N x") {
		t.Fatalf("array %v", a)
	}
	if d["D"] != (Ref{5, 0}) || d["E"] != true {
		t.Fatalf("D/E %v %v", d["D"], d["E"])
	}
	if _, ok := d["F"]; ok {
		t.Fatal("null entry kept")
	}
	// deep nesting is bounded
	deep := strings.Repeat("[", 100000)
	p = newParser([]byte(deep), 0)
	p.object()
}

// ---- encryption ----

func encryptRC4Doc(t *testing.T, userPw, ownerPw string, r, keyBytes int) []byte {
	t.Helper()
	id0 := []byte("0123456789abcdef")
	p := uint32(0xfffff0c0)
	// O (Algorithm 3)
	opw := ownerPw
	if opw == "" {
		opw = userPw
	}
	sum := md5.Sum(padPassword([]byte(opw)))
	ok := sum[:]
	if r >= 3 {
		for i := 0; i < 50; i++ {
			s := md5.Sum(ok)
			ok = s[:]
		}
	}
	n := keyBytes
	if r == 2 {
		n = 5
	}
	ok = ok[:n]
	o := padPassword([]byte(userPw))
	c, _ := rc4.NewCipher(ok)
	c.XORKeyStream(o, o)
	if r >= 3 {
		for i := 1; i <= 19; i++ {
			k := make([]byte, len(ok))
			for j := range ok {
				k[j] = ok[j] ^ byte(i)
			}
			c, _ := rc4.NewCipher(k)
			c.XORKeyStream(o, o)
		}
	}
	key := rc4FileKey(r, n, []byte(userPw), o, p, id0, true)
	var u []byte
	if r == 2 {
		u = make([]byte, 32)
		c, _ := rc4.NewCipher(key)
		c.XORKeyStream(u, passwordPad)
	} else {
		h := md5.New()
		h.Write(passwordPad)
		h.Write(id0)
		x := h.Sum(nil)
		for i := 0; i < 20; i++ {
			k := make([]byte, len(key))
			for j := range key {
				k[j] = key[j] ^ byte(i)
			}
			c, _ := rc4.NewCipher(k)
			c.XORKeyStream(x, x)
		}
		u = append(x, make([]byte, 16)...)
	}
	sec := &security{key: key}
	enc := func(num int, s string) string {
		return string(sec.decryptBytes([]byte(s), Ref{num, 0}, cmRC4)) // RC4 is symmetric
	}
	content := "0 0 1 rg"
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R >>",
		"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
		stream("", enc(4, content)),
		fmt.Sprintf("<< /Filter /Standard /V %d /R %d /Length %d /O <%x> /U <%x> /P %d >>", map[bool]int{true: 2, false: 1}[r >= 3], r, n*8, o, u, int32(p)),
		fmt.Sprintf("<< /Title <%x> >>", enc(6, "Secret title")),
	}
	return buildPDF(objs, fmt.Sprintf("/Encrypt 5 0 R /Info 6 0 R /ID [<%x> <%x>]", id0, id0))
}

func TestRC4Encryption(t *testing.T) {
	for _, tc := range []struct{ r, n int }{{2, 5}, {3, 16}, {3, 7}} {
		data := encryptRC4Doc(t, "", "owner", tc.r, tc.n)
		d, err := Open(data, Options{})
		if err != nil {
			t.Fatalf("R%d: %v", tc.r, err)
		}
		p, _ := d.Page(0)
		if c, _ := d.Contents(p, nil); string(c) != "0 0 1 rg" {
			t.Fatalf("R%d contents %q", tc.r, c)
		}
		if d.Title() != "Secret title" {
			t.Fatalf("R%d title %q", tc.r, d.Title())
		}
	}
	// user password required
	data := encryptRC4Doc(t, "user", "owner", 3, 16)
	if _, err := Open(data, Options{}); err != ErrPassword {
		t.Fatalf("expected ErrPassword, got %v", err)
	}
	for _, pw := range []string{"user", "owner"} {
		d, err := Open(data, Options{Password: pw})
		if err != nil {
			t.Fatalf("pw %s: %v", pw, err)
		}
		p, _ := d.Page(0)
		if c, _ := d.Contents(p, nil); string(c) != "0 0 1 rg" {
			t.Fatalf("pw %s contents %q", pw, c)
		}
	}
}

func aesEncrypt(key, iv, plain []byte) []byte {
	pad := 16 - len(plain)%16
	p := append(append([]byte(nil), plain...), bytes.Repeat([]byte{byte(pad)}, pad)...)
	b, _ := aes.NewCipher(key)
	out := make([]byte, len(p))
	cipher.NewCBCEncrypter(b, iv).CryptBlocks(out, p)
	return append(append([]byte(nil), iv...), out...)
}

func TestAES256Encryption(t *testing.T) {
	for _, r := range []int{5, 6} {
		fileKey := bytes.Repeat([]byte{7}, 32)
		vs, ks := []byte("vsaltvsa"), []byte("ksaltksa")
		u := append(append(hash2B(r, nil, vs, nil), vs...), ks...)
		ue := func() []byte {
			k := hash2B(r, nil, ks, nil)
			b, _ := aes.NewCipher(k)
			out := make([]byte, 32)
			cipher.NewCBCEncrypter(b, make([]byte, 16)).CryptBlocks(out, fileKey)
			return out
		}()
		o := bytes.Repeat([]byte{1}, 48)
		iv := []byte("IVIVIVIVIVIVIVIV")
		content := aesEncrypt(fileKey, iv, []byte("1 0 0 rg"))
		objs := []string{
			"<< /Type /Catalog /Pages 2 0 R >>",
			"<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
			"<< /Type /Page /Parent 2 0 R /Contents 4 0 R >>",
			stream("", string(content)),
			fmt.Sprintf("<< /Filter /Standard /V 5 /R %d /Length 256 /CF << /StdCF << /CFM /AESV3 /Length 32 >> >> /StmF /StdCF /StrF /StdCF /O <%x> /U <%x> /OE <%x> /UE <%x> /P -4 >>", r, o, u, make([]byte, 32), ue),
		}
		d, err := Open(buildPDF(objs, "/Encrypt 5 0 R"), Options{})
		if err != nil {
			t.Fatalf("R%d: %v", r, err)
		}
		p, _ := d.Page(0)
		if c, _ := d.Contents(p, nil); string(c) != "1 0 0 rg" {
			t.Fatalf("R%d contents %q", r, c)
		}
	}
}

func TestContentParser(t *testing.T) {
	src := "q 1 0 0 1 10 20 cm BT /F1 12 Tf [(a) -20 (b)] TJ ET\nBI /W 2 /H 2 /CS /G /BPC 8 ID \x00\xffEI\x01 EI Q"
	c := NewContentParser([]byte(src))
	var ops []string
	for {
		op, args, ok := c.Next()
		if !ok {
			break
		}
		ops = append(ops, string(op))
		if string(op) == "BI" {
			s := args[0].Obj.(*Stream)
			if string(s.raw) != "\x00\xffEI\x01" {
				t.Fatalf("inline data %q", s.raw)
			}
			if s.Dict["ColorSpace"] != Name("DeviceGray") {
				t.Fatalf("inline dict %v", s.Dict)
			}
		}
		if string(op) == "cm" && (len(args) != 6 || args[5].Num != 20) {
			t.Fatalf("cm args %v", args)
		}
	}
	if got := strings.Join(ops, " "); got != "q cm BT Tf TJ ET BI Q" {
		t.Fatalf("ops %q", got)
	}
}

func TestOutlineAndDests(t *testing.T) {
	objs := []string{
		"<< /Type /Catalog /Pages 2 0 R /Outlines 5 0 R /Names << /Dests 8 0 R >> >>",
		"<< /Type /Pages /Kids [3 0 R 4 0 R] /Count 2 >>",
		"<< /Type /Page /Parent 2 0 R >>",
		"<< /Type /Page /Parent 2 0 R /Annots [9 0 R] >>",
		"<< /First 6 0 R /Last 7 0 R >>",
		"<< /Title (One) /Dest [4 0 R /XYZ 10 20 0] /Next 7 0 R >>",
		"<< /Title <FEFF00540077006F> /A << /S /GoTo /D (named) >> /Next 6 0 R >>", // cycle
		"<< /Names [(named) [3 0 R /Fit]] >>",
		"<< /Type /Annot /Subtype /Link /Rect [0 0 10 10] /A << /S /URI /URI (https://example.com/) >> >>",
	}
	d, err := Open(buildPDF(objs, ""), Options{})
	if err != nil {
		t.Fatal(err)
	}
	ol := d.Outline()
	if len(ol) != 2 || ol[0].Title != "One" || ol[0].Dest.Page != 1 || ol[0].Dest.Y != 20 || ol[1].Title != "Two" || ol[1].Dest.Page != 0 {
		t.Fatalf("outline %+v %+v", ol[0], ol[1])
	}
	p, _ := d.Page(1)
	an := d.Annotations(p)
	if len(an) != 1 || an[0].Action == nil || an[0].Action.URI != "https://example.com/" {
		t.Fatalf("annots %+v", an)
	}
}

// TestCorpus opens every PDF under $PDFREAD_CORPUS (dev-only).
func TestCorpus(t *testing.T) {
	dir := os.Getenv("PDFREAD_CORPUS")
	if dir == "" {
		t.Skip("PDFREAD_CORPUS not set")
	}
	var files []string
	filepath.Walk(dir, func(p string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && strings.HasSuffix(strings.ToLower(p), ".pdf") {
			files = append(files, p)
		}
		return nil
	})
	fail := 0
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		start := time.Now()
		d, err := Open(data, Options{})
		if err != nil {
			t.Logf("%s: open: %v", f, err)
			fail++
			continue
		}
		n := d.NumPages()
		for i := 0; i < n && i < 5; i++ {
			p, err := d.Page(i)
			if err != nil {
				t.Logf("%s: page %d: %v", f, i, err)
				fail++
				break
			}
			if _, err := d.Contents(p, nil); err != nil {
				t.Logf("%s: contents %d: %v", f, i, err)
			}
		}
		if len(d.Warnings()) > 0 {
			t.Logf("%s: warnings %v", f, d.Warnings())
		}
		if el := time.Since(start); el > 2*time.Second {
			t.Logf("%s: slow %v", f, el)
		}
	}
	t.Logf("%d files, %d failures", len(files), fail)
}
