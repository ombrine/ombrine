package dnssd

import (
	"net/netip"
	"testing"
)

func FuzzParseTXT(f *testing.F) {
	f.Add(txtData("txtvers=1", "rp=ipp/print", "Color=T"))
	f.Add([]byte{255, 'a'})
	f.Add([]byte{0, 0, 3, 'a', '=', 0xff})
	f.Fuzz(func(t *testing.T, b []byte) {
		m := parseTXTRData(b)
		if len(m) > maxTXTKeys {
			t.Fatalf("%d keys", len(m))
		}
		for k, v := range m {
			if k == "" || len(k) > 255 || len(v) > 255*3 {
				t.Fatalf("bad entry %q=%q", k, v)
			}
		}
	})
}

func FuzzHandlePacket(f *testing.F) {
	f.Add(respPacket(7, []rec{
		{name: svcName, typ: typePTR, data: ptrData("A|" + svcName)},
		{name: "A|" + svcName, typ: typeSRV, data: srvData(631, "h|local")},
		{name: "A|" + svcName, typ: typeTXT, data: txtData("rp=ipp/print")},
		{name: "h|local", typ: typeA, data: []byte{10, 1, 2, 3}},
		{name: "h|local", typ: typeAAAA, data: netip.MustParseAddr("fe80::1").AsSlice()},
	}))
	f.Add([]byte{0, 7, 0x84, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0xC0, 12})
	f.Fuzz(func(t *testing.T, b []byte) {
		br := newBrowser([]string{"_ipp", "_tcp", "local"}, 4)
		br.sentIDs[7] = true
		from := netip.MustParseAddrPort("[fe80::2%eth0]:5353")
		for i := 0; i < 3; i++ {
			br.handle(b, from)
		}
		if len(br.insts) > br.maxInst || len(br.hosts) > br.maxHosts {
			t.Fatal("bounds exceeded")
		}
		for _, l := range br.hosts {
			if len(l) > maxAddrsPerHost {
				t.Fatal("addrs exceeded")
			}
		}
		_ = br.followUps()
		for _, s := range br.results("_ipp._tcp", 4) {
			if len(s.Instance) > maxLabel || len(s.Addrs) == 0 {
				t.Fatalf("bad service %+v", s)
			}
			for _, a := range s.Addrs {
				if !usable(a) {
					t.Fatalf("unusable %v", a)
				}
			}
		}
	})
}
