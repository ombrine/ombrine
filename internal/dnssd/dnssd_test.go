package dnssd

import (
	"context"
	"encoding/binary"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// --- packet building helpers (tests only) ---

func appendName(b []byte, name string) []byte {
	if name != "" {
		for _, l := range strings.Split(name, "|") { // '|' separates labels so labels may contain dots
			b = append(b, byte(len(l)))
			b = append(b, l...)
		}
	}
	return append(b, 0)
}

type rec struct {
	name string
	typ  uint16
	ttl  uint32
	data []byte
}

func respPacket(id uint16, recs []rec) []byte {
	b := make([]byte, 12)
	binary.BigEndian.PutUint16(b[0:], id)
	binary.BigEndian.PutUint16(b[2:], 0x8400)
	binary.BigEndian.PutUint16(b[6:], uint16(len(recs)))
	for _, r := range recs {
		b = appendName(b, r.name)
		b = binary.BigEndian.AppendUint16(b, r.typ)
		b = binary.BigEndian.AppendUint16(b, 0x8001)
		ttl := r.ttl
		if ttl == 0 {
			ttl = 10
		}
		b = binary.BigEndian.AppendUint32(b, ttl)
		b = binary.BigEndian.AppendUint16(b, uint16(len(r.data)))
		b = append(b, r.data...)
	}
	return b
}

func ptrData(target string) []byte { return appendName(nil, target) }

func srvData(port uint16, target string) []byte {
	b := []byte{0, 0, 0, 0}
	b = binary.BigEndian.AppendUint16(b, port)
	return appendName(b, target)
}

func txtData(kv ...string) []byte {
	var b []byte
	for _, s := range kv {
		b = append(b, byte(len(s)))
		b = append(b, s...)
	}
	return b
}

// queries returns the (name key, type) questions of a query packet.
func queries(t *testing.T, pkt []byte) (uint16, []string) {
	t.Helper()
	if len(pkt) < 12 {
		t.Fatalf("short query")
	}
	id := binary.BigEndian.Uint16(pkt)
	n := int(binary.BigEndian.Uint16(pkt[4:]))
	off := 12
	var out []string
	for i := 0; i < n; i++ {
		l, next, ok := readName(pkt, off)
		if !ok {
			t.Fatalf("bad query name")
		}
		typ := binary.BigEndian.Uint16(pkt[next:])
		out = append(out, nameKey(l)+"/"+itoa(int(typ)))
		off = next + 4
	}
	return id, out
}

func itoa(i int) string { return strconv.Itoa(i) }

// --- fake transport ---

type fakeNet struct {
	mu      sync.Mutex
	t       *testing.T
	respond func(id uint16, qs []string) []reply
	queue   []reply
	sent    [][]string
}

type reply struct {
	pkt  []byte
	from netip.AddrPort
}

func (f *fakeNet) Send(pkt []byte) error {
	id, qs := queries(f.t, pkt)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sent = append(f.sent, qs)
	if f.respond != nil {
		f.queue = append(f.queue, f.respond(id, qs)...)
	}
	return nil
}

func (f *fakeNet) Recv(buf []byte, deadline time.Time) (int, netip.AddrPort, error) {
	for {
		f.mu.Lock()
		if len(f.queue) > 0 {
			r := f.queue[0]
			f.queue = f.queue[1:]
			f.mu.Unlock()
			return copy(buf, r.pkt), r.from, nil
		}
		f.mu.Unlock()
		if !time.Now().Before(deadline) {
			return 0, netip.AddrPort{}, os.ErrDeadlineExceeded
		}
		time.Sleep(min(5*time.Millisecond, time.Until(deadline)))
	}
}

func (f *fakeNet) Close() error { return nil }

var printerAddr = netip.MustParseAddrPort("192.168.1.20:5353")

const svcName = "_ipp|_tcp|local"

func TestBrowseFullAnswer(t *testing.T) {
	t.Parallel()
	f := &fakeNet{t: t}
	f.respond = func(id uint16, qs []string) []reply {
		if len(qs) != 1 || qs[0] != "_ipp._tcp.local/12" {
			return nil
		}
		return []reply{{respPacket(id, []rec{
			{name: svcName, typ: typePTR, data: ptrData("Office Laser v1.2|" + svcName)},
			{name: "Office Laser v1.2|" + svcName, typ: typeSRV, data: srvData(631, "laser|local")},
			{name: "Office Laser v1.2|" + svcName, typ: typeTXT, data: txtData("txtvers=1", "rp=ipp/print", "Color=T", "pdl=application/pdf,image/pwg-raster", "RP=dup", "flag")},
			{name: "laser|local", typ: typeA, data: []byte{192, 168, 1, 20}},
			{name: "laser|local", typ: typeAAAA, data: netip.MustParseAddr("fe80::1").AsSlice()},
			{name: "laser|local", typ: typeA, data: []byte{8, 8, 8, 8}}, // public: dropped
		}), printerAddr}}
	}
	got, err := Browse(context.Background(), "_ipp._tcp", Options{Timeout: 300 * time.Millisecond, Net: f})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("got %d services", len(got))
	}
	s := got[0]
	if s.Instance != "Office Laser v1.2" || s.Type != "_ipp._tcp" || s.Host != "laser.local" || s.Port != 631 {
		t.Fatalf("service %+v", s)
	}
	if len(s.Addrs) != 1 || s.Addrs[0] != netip.MustParseAddr("192.168.1.20") {
		t.Fatalf("addrs %v (v6 link-local from a zoneless v4 source must be dropped)", s.Addrs)
	}
	if s.TXT["rp"] != "ipp/print" || s.TXT["color"] != "T" || s.TXT["flag"] != "" || len(s.TXT) != 5 {
		t.Fatalf("txt %v", s.TXT)
	}
}

func TestBrowseFollowUps(t *testing.T) {
	t.Parallel()
	f := &fakeNet{t: t}
	inst := "Inkjet|" + svcName
	f.respond = func(id uint16, qs []string) []reply {
		var recs []rec
		for _, q := range qs {
			switch q {
			case "_ipp._tcp.local/12":
				recs = append(recs, rec{name: svcName, typ: typePTR, data: ptrData(inst)})
			case "inkjet._ipp._tcp.local/33":
				recs = append(recs, rec{name: inst, typ: typeSRV, data: srvData(8631, "ink|local")})
			case "inkjet._ipp._tcp.local/16":
				recs = append(recs, rec{name: inst, typ: typeTXT, data: txtData("rp=ipp/print")})
			case "ink.local/1":
				recs = append(recs, rec{name: "ink|local", typ: typeA, data: []byte{10, 0, 0, 7}})
			case "ink.local/28":
				recs = append(recs, rec{name: "ink|local", typ: typeAAAA, data: netip.MustParseAddr("fd00::7").AsSlice()})
			}
		}
		if recs == nil {
			return nil
		}
		return []reply{{respPacket(id, recs), netip.MustParseAddrPort("[fe80::7%eth0]:5353")}}
	}
	got, err := Browse(context.Background(), "_ipp._tcp.local.", Options{Timeout: 400 * time.Millisecond, Net: f})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Port != 8631 || len(got[0].Addrs) != 2 || !got[0].Addrs[0].Is4() || got[0].TXT["rp"] != "ipp/print" {
		t.Fatalf("got %+v", got)
	}
}

func TestBrowseRejects(t *testing.T) {
	t.Parallel()
	f := &fakeNet{t: t}
	good := func(id uint16, name string) []byte {
		return respPacket(id, []rec{
			{name: svcName, typ: typePTR, data: ptrData(name + "|" + svcName)},
			{name: name + "|" + svcName, typ: typeSRV, data: srvData(631, "h|local")},
			{name: "h|local", typ: typeA, data: []byte{192, 168, 0, 9}},
		})
	}
	f.respond = func(id uint16, qs []string) []reply {
		if len(qs) == 0 || qs[0] != "_ipp._tcp.local/12" {
			return nil
		}
		return []reply{
			{good(id+1, "WrongID"), printerAddr},
			{good(id, "Public"), netip.MustParseAddrPort("8.8.8.8:5353")},
			{good(id, "WrongPort"), netip.MustParseAddrPort("192.168.1.2:9999")},
			{good(id, "Real"), printerAddr},
		}
	}
	got, _ := Browse(context.Background(), "_ipp._tcp", Options{Timeout: 300 * time.Millisecond, Net: f})
	if len(got) != 1 || got[0].Instance != "Real" {
		t.Fatalf("got %+v", got)
	}
}

func TestBrowseHostile(t *testing.T) {
	t.Parallel()
	f := &fakeNet{t: t}
	f.respond = func(id uint16, qs []string) []reply {
		var out []reply
		// thousands of records claimed and many present
		var recs []rec
		for i := 0; i < 700; i++ {
			recs = append(recs, rec{name: svcName, typ: typePTR, data: ptrData("P" + itoa(i) + "|" + svcName)})
		}
		big := respPacket(id, recs)
		if len(big) > maxPacket {
			big = big[:maxPacket]
		}
		binary.BigEndian.PutUint16(big[6:], 0xFFFF)
		out = append(out, reply{big, printerAddr})
		// compression loop in the PTR target
		loop := respPacket(id, nil)
		binary.BigEndian.PutUint16(loop[6:], 1)
		loop = appendName(loop, svcName)
		loop = append(loop, 0, typePTR, 0, 1, 0, 0, 0, 10, 0, 2)
		p := len(loop)
		loop = append(loop, 0xC0|byte(p>>8), byte(p)) // points at itself
		out = append(out, reply{loop, printerAddr})
		// huge TXT: 300 keys
		var kv []string
		for i := 0; i < 300; i++ {
			kv = append(kv, "k"+itoa(i)+"=v")
		}
		out = append(out, reply{respPacket(id, []rec{{name: "X|" + svcName, typ: typeTXT, data: txtData(kv...)}}), printerAddr})
		return out
	}
	start := time.Now()
	got, err := Browse(context.Background(), "_ipp._tcp", Options{Timeout: 300 * time.Millisecond, MaxServices: 8, Net: f})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("services without SRV returned: %d", len(got))
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("too slow")
	}
}

func TestInstanceBound(t *testing.T) {
	b := newBrowser([]string{"_ipp", "_tcp", "local"}, 4)
	b.sentIDs[1] = true
	var recs []rec
	for i := 0; i < 60; i++ {
		recs = append(recs, rec{name: svcName, typ: typePTR, data: ptrData("N" + itoa(i) + "|" + svcName)})
	}
	b.handle(respPacket(1, recs), printerAddr)
	if len(b.insts) != 8 {
		t.Fatalf("instances %d, want cap 8", len(b.insts))
	}
}

func TestParseTXT(t *testing.T) {
	m := parseTXTRData(txtData("A=1", "a=2", "=x", "b", "c=", "d=x=y", "e=\x01bad\u202eok", "\xffkey=1"))
	want := map[string]string{"a": "1", "b": "", "c": "", "d": "x=y", "e": "badok"}
	if len(m) != len(want) {
		t.Fatalf("got %q", m)
	}
	for k, v := range want {
		if m[k] != v {
			t.Fatalf("%s: got %q want %q", k, m[k], v)
		}
	}
	// truncated string: stops
	if m := parseTXTRData([]byte{5, 'a', '=', '1'}); len(m) != 0 {
		t.Fatalf("truncated: %q", m)
	}
}

func TestNameKeyAndInstance(t *testing.T) {
	if k := nameKey([]string{"My.Printer\\ A\x01", "_IPP", "local"}); k != `my\.printer\\\032a\001._ipp.local` {
		t.Fatalf("key %q", k)
	}
	if s := cleanInstance(" \u202eHP\x00 LaserJet\x7f "); s != "HP LaserJet" {
		t.Fatalf("clean %q", s)
	}
	if s := cleanInstance(strings.Repeat("é", 40)); len(s) > 63 || !strings.HasPrefix(s, "é") {
		t.Fatalf("long %q", s)
	}
}

func TestServiceType(t *testing.T) {
	for _, s := range []string{"_ipp._tcp", "_IPPS._tcp.local", "_ipp._tcp.local."} {
		if _, _, ok := parseServiceType(s); !ok {
			t.Errorf("%q rejected", s)
		}
	}
	for _, s := range []string{"", "ipp._tcp", "_ipp._x", "_i p._tcp", "a._ipp._tcp"} {
		if _, _, ok := parseServiceType(s); ok {
			t.Errorf("%q accepted", s)
		}
	}
	if _, err := Browse(context.Background(), "bad", Options{}); err != ErrBadServiceType {
		t.Fatal(err)
	}
}

func TestReadNameRejectsForwardPointer(t *testing.T) {
	msg := []byte{0xC0, 2, 1, 'a', 0}
	if _, _, ok := readName(msg, 0); ok {
		t.Fatal("forward pointer accepted")
	}
	// (pointers are offsets in a message, after its 12-byte header)
	msg = append(make([]byte, 12), 1, 'a', 0, 1, 'b', 0xC0, 12)
	l, next, ok := readName(msg, 15)
	if !ok || len(l) != 2 || l[1] != "a" || next != 19 {
		t.Fatalf("%v %d %v", l, next, ok)
	}
}

func TestCtxCancel(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Browse(ctx, "_ipp._tcp", Options{Timeout: 3 * time.Second, Net: &fakeNet{t: t}})
	if err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("cancel took %v", d)
	}
}

// TestLiveBrowse browses the real LAN (read-only), only with
// DNSSD_LIVE=1 (DNSSD_TYPES=a,b overrides the service types).
func TestLiveBrowse(t *testing.T) {
	if os.Getenv("DNSSD_LIVE") != "1" {
		t.Skip("DNSSD_LIVE=1 to browse the local network")
	}
	types := []string{"_ipp._tcp", "_ipps._tcp"}
	if v := os.Getenv("DNSSD_TYPES"); v != "" {
		types = strings.Split(v, ",")
	}
	for _, typ := range types {
		got, err := Browse(context.Background(), typ, Options{Timeout: 3 * time.Second})
		t.Logf("%s: %d services, err %v", typ, len(got), err)
		for _, s := range got {
			t.Logf("  %q %s:%d %v txt=%d keys rp=%q pdl=%q", s.Instance, s.Host, s.Port, s.Addrs, len(s.TXT), s.TXT["rp"], s.TXT["pdl"])
		}
	}
}
