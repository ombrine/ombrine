package pdfread

import (
	"bytes"
	"testing"
)

func TestAppendObjectRoundTrip(t *testing.T) {
	o := Dict{"A": Array{1, 2.5, -0.125, true, nil, Name("a b#/c"), String("x(y)\\z\n"), String("\x00\x01\xff\xfe"), Ref{12, 0}},
		"Sub": Dict{"K": Name("V")}}
	b, err := AppendObject(nil, o)
	if err != nil {
		t.Fatal(err)
	}
	p := newParser(b, 0)
	got, err := p.object()
	if err != nil {
		t.Fatal(err)
	}
	b2, _ := AppendObject(nil, got)
	if !bytes.Equal(b, b2) {
		t.Errorf("round trip:\n%s\n%s", b, b2)
	}
	a := got.(Dict)["A"].(Array)
	if a[5] != Name("a b#/c") || a[6] != String("x(y)\\z\n") || a[7] != String("\x00\x01\xff\xfe") {
		t.Errorf("escapes: %q", b)
	}
}

func TestEncodeTextString(t *testing.T) {
	for _, s := range []string{"plain", "Zoë €", "日本語", "a\U0001F600b", ""} {
		if got := TextString(EncodeTextString(s)); got != s {
			t.Errorf("%q -> %q", s, got)
		}
	}
	if e := EncodeTextString("café"); e[0] == 0xfe {
		t.Errorf("Latin text encoded as UTF-16")
	}
}

func TestAppendNumber(t *testing.T) {
	for v, want := range map[float64]string{1: "1", 0.5: "0.5", -2.25: "-2.25", 1.0 / 3: "0.3333", 1e300: "0"} {
		if got := string(AppendNumber(nil, v)); got != want {
			t.Errorf("%v: %q", v, got)
		}
	}
}

func testDoc(xrefStream bool) []byte {
	var b bytes.Buffer
	b.WriteString("%PDF-1.7\n")
	objs := []string{"<< /Type /Catalog /Pages 2 0 R >>", "<< /Type /Pages /Kids [3 0 R] /Count 1 >>",
		"<< /Type /Page /Parent 2 0 R /MediaBox [0 0 100 100] /K (old) >>"}
	var offs []int
	for i, o := range objs {
		offs = append(offs, b.Len())
		b.WriteString(itoa(i+1) + " 0 obj\n" + o + "\nendobj\n")
	}
	x := b.Len()
	if xrefStream {
		data := []byte{0, 0, 0, 0, 0, 0xff, 0xff}
		for _, o := range append(offs, x) {
			data = append(data, 1, byte(o>>24), byte(o>>16), byte(o>>8), byte(o), 0, 0)
		}
		b.WriteString("4 0 obj\n<< /Type /XRef /Size 5 /W [1 4 2] /Root 1 0 R /Length " + itoa(len(data)) + " >>\nstream\n")
		b.Write(data)
		b.WriteString("\nendstream\nendobj\nstartxref\n" + itoa(x) + "\n%%EOF\n")
		return b.Bytes()
	}
	b.WriteString("xref\n0 4\n0000000000 65535 f \n")
	for _, o := range offs {
		s := itoa(o)
		for len(s) < 10 {
			s = "0" + s
		}
		b.WriteString(s + " 00000 n \n")
	}
	b.WriteString("trailer\n<< /Size 4 /Root 1 0 R >>\nstartxref\n" + itoa(x) + "\n%%EOF")
	return b.Bytes()
}

func TestWriteUpdate(t *testing.T) {
	for _, xs := range []bool{false, true} {
		orig := testDoc(xs)
		d, err := Open(orig, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if d.xrefStream != xs {
			t.Errorf("xrefStream = %v", d.xrefStream)
		}
		n := d.MaxObjectNumber() + 1
		page := Dict{}
		for k, v := range d.Dict(Ref{3, 0}) {
			page[k] = v
		}
		page["K"] = String("new")
		page["S"] = Ref{n, 0}
		out, err := d.WriteUpdate(map[Ref]Object{{3, 0}: page, {n, 0}: NewStream(Dict{}, []byte("BT ET"))})
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.HasPrefix(out, orig) {
			t.Fatal("original bytes changed")
		}
		d2, err := Open(out, Options{})
		if err != nil {
			t.Fatal(err)
		}
		if w := d2.Warnings(); len(w) > 0 {
			t.Errorf("xref stream %v: warnings %v", xs, w)
		}
		pg := d2.Dict(Ref{3, 0})
		if pg["K"] != String("new") {
			t.Errorf("K = %v", pg["K"])
		}
		s := d2.Stream(pg["S"])
		if s == nil || string(s.Raw()) != "BT ET" {
			t.Errorf("new stream %v", s)
		}
		if d2.NumPages() != 1 {
			t.Errorf("pages %d", d2.NumPages())
		}
	}
}

func TestWriteUpdateEncrypted(t *testing.T) {
	data := encryptRC4Doc(t, "", "owner", 3, 16)
	d, err := Open(data, Options{})
	if err != nil {
		t.Fatal(err)
	}
	n := d.MaxObjectNumber() + 1
	page := Dict{}
	for k, v := range d.Dict(Ref{3, 0}) {
		page[k] = v
	}
	page["K"] = String("secret value")
	page["S"] = Ref{n, 0}
	out, err := d.WriteUpdate(map[Ref]Object{{3, 0}: page, {n, 0}: NewStream(Dict{}, []byte("1 0 0 rg"))})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out[len(data):], []byte("secret value")) || bytes.Contains(out[len(data):], []byte("1 0 0 rg")) {
		t.Errorf("update written in the clear")
	}
	d2, err := Open(out, Options{})
	if err != nil {
		t.Fatal(err)
	}
	pg := d2.Dict(Ref{3, 0})
	if pg["K"] != String("secret value") {
		t.Errorf("K = %q", pg["K"])
	}
	s := d2.Stream(pg["S"])
	if s == nil {
		t.Fatal("no stream")
	}
	if b, err := d2.Decode(s, nil); err != nil || string(b) != "1 0 0 rg" {
		t.Errorf("stream %q %v", b, err)
	}
	if d2.Title() != "Secret title" {
		t.Errorf("title %q", d2.Title())
	}
}

func TestEncryptBytesAES(t *testing.T) {
	for _, m := range []cryptMethod{cmAESV2, cmAESV3, cmRC4} {
		s := &security{key: bytes.Repeat([]byte{3}, 32)}
		if m != cmAESV3 {
			s.key = s.key[:16]
		}
		for _, msg := range []string{"", "x", "exactly sixteen!", "a longer message over two blocks"} {
			enc := s.encryptBytes([]byte(msg), Ref{7, 0}, m)
			if got := string(s.decryptBytes(enc, Ref{7, 0}, m)); got != msg {
				t.Errorf("method %d: %q -> %q", m, msg, got)
			}
		}
	}
}
