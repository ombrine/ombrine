package pipewire

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"os"
	"strings"
	"testing"
)

// TestRecordedPayloadsDecode checks the POD codec against every message
// of the recorded daemon exchange (testdata/*.trace): each payload must
// decode and re-encode to the same bytes, and no recorded string may
// identify the recording host (the recorder redacts them).
func TestRecordedPayloadsDecode(t *testing.T) {
	f, err := os.Open("testdata/videotestsrc-uyvy.trace")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, 1<<20)
	n := 0
	for sc.Scan() {
		p := strings.Fields(sc.Text())
		if len(p) < 4 {
			continue
		}
		hx := p[3]
		if p[0] == "<" {
			hx = p[4]
		}
		b, err := hex.DecodeString(hx)
		if err != nil {
			t.Fatal(err)
		}
		v, rest, err := Decode(b)
		if err != nil || len(rest) != 0 {
			t.Fatalf("line %d: %v (%d bytes left)", n+1, err, len(rest))
		}
		e, err := Encode(v)
		if err != nil || !bytes.Equal(e, b) {
			t.Fatalf("line %d: re-encoding differs (%v)", n+1, err)
		}
		for _, bad := range []string{"/home/", "/run/user/"} {
			if bytes.Contains(b, []byte(bad)) {
				t.Errorf("line %d holds %q", n+1, bad)
			}
		}
		n++
	}
	if n < 40 {
		t.Fatalf("only %d recorded messages", n)
	}
}
