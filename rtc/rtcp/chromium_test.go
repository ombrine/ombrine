package rtcp

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
)

// Conformance against Chromium's RTCP: the captures of
// testdata/rtc/pcap (format described in rtc/rtp/chromium_test.go) carry
// the clear compound packets Chromium 156 sent and received. Every one
// parses and every packet re-marshals to the same bytes (transport-cc
// included: our chunk encoder mirrors libwebrtc's).

func TestChromiumRTCP(t *testing.T) {
	files, _ := filepath.Glob("../../testdata/rtc/pcap/chromium-*.rtp.gz")
	if len(files) == 0 {
		t.Skip("no captures")
	}
	counts := map[string]int{}
	exact, tccTotal := 0, 0
	for _, path := range files {
		f, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		z, err := gzip.NewReader(f)
		if err != nil {
			t.Fatal(err)
		}
		r := bufio.NewReader(z)
		r.ReadString('\n')
		r.ReadString('\n')
		for {
			var h [3]byte
			if _, err := io.ReadFull(r, h[:]); err != nil {
				break
			}
			b := make([]byte, binary.BigEndian.Uint16(h[1:]))
			if _, err := io.ReadFull(r, b); err != nil {
				t.Fatal(err)
			}
			if !IsRTCP(b) {
				continue
			}
			// Split the compound by hand to compare each packet's bytes.
			for off := 0; off+4 <= len(b); {
				size := (int(binary.BigEndian.Uint16(b[off+2:])) + 1) * 4
				one := b[off : off+size]
				off += size
				var pkts []Packet
				if err := Unmarshal(one, func(p Packet) { pkts = append(pkts, p) }); err != nil {
					t.Fatalf("%s: %v (%x)", path, err, one)
				}
				if len(pkts) == 0 {
					counts[fmt.Sprintf("skipped pt%d fmt%d", one[1], one[0]&0x1F)]++
					continue
				}
				p := pkts[0]
				name := strings.TrimPrefix(fmt.Sprintf("%T", p), "*rtcp.")
				counts[name]++
				out, err := Marshal(nil, p)
				if err != nil {
					t.Fatalf("%s: re-marshal %s: %v", path, name, err)
				}
				if tcc, ok := p.(*TransportCC); ok {
					tccTotal++
					if !bytes.Equal(out, one) {
						t.Errorf("transport-cc chunk encoding differs from Chromium's:\n got %x\nwant %x", out, one)
					}
					var g *TransportCC
					if err := Unmarshal(out, func(p Packet) { g = p.(*TransportCC) }); err != nil || !reflect.DeepEqual(g, tcc) {
						t.Fatalf("transport-cc re-parse differs: %v", err)
					}
					continue
				}
				if !bytes.Equal(out, one) {
					t.Fatalf("%s: %s re-marshal\n got %x\nwant %x", path, name, out, one)
				}
				exact++
			}
		}
		f.Close()
	}
	var names []string
	for k, v := range counts {
		names = append(names, fmt.Sprintf("%s %d", k, v))
	}
	sort.Strings(names)
	t.Logf("Chromium RTCP: %s; byte-exact re-marshal %d, plus %d transport-cc", strings.Join(names, ", "), exact, tccTotal)
	if counts["TransportCC"] == 0 || counts["SenderReport"]+counts["ReceiverReport"] == 0 {
		t.Fatal("capture lacks transport-cc or reports")
	}
}
