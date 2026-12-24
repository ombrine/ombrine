package ui

import (
	"net/netip"
	"slices"
	"strconv"
	"testing"

	"browser/internal/dnssd"
)

// Windows device names the sanitizer missed: COM0, LPT0, CLOCK$ and the
// superscript digits, also before further dots.
func TestSanitizeFileNameMoreReserved(t *testing.T) {
	for _, in := range []string{"COM0", "lpt0.pdf", "CLOCK$", "clock$.x.pdf", "COM¹.pdf", "lpt³", "Com².a.b"} {
		if got := sanitizeFileName(in); got != "_"+in {
			t.Errorf("sanitizeFileName(%q) = %q", in, got)
		}
	}
	if got := sanitizeFileName("COM10.pdf"); got != "COM10.pdf" {
		t.Errorf("COM10 changed: %q", got)
	}
}

// One responder advertising many names cannot fill every slot.
func TestPickNetServicesPerHost(t *testing.T) {
	var svcs []dnssd.Service
	evil := netip.MustParseAddr("192.168.1.66")
	for i := 0; i < 40; i++ {
		svcs = append(svcs, dnssd.Service{Instance: "!" + strconv.Itoa(i), Host: "evil.local", Addrs: []netip.Addr{evil}})
	}
	for i := 0; i < 5; i++ {
		svcs = append(svcs, dnssd.Service{Instance: "Real " + strconv.Itoa(i), Host: "p" + strconv.Itoa(i) + ".local",
			Addrs: []netip.Addr{netip.AddrFrom4([4]byte{192, 168, 1, byte(10 + i)})}})
	}
	// the same address under other host names counts too
	svcs = append(svcs[:1], append([]dnssd.Service{{Instance: "!x", Host: "evil2.local", Addrs: []netip.Addr{evil}}}, svcs[1:]...)...)
	got := pickNetServices(svcs, netMaxPrinters)
	real := 0
	for _, s := range got {
		if s.Host != "evil.local" && s.Host != "evil2.local" {
			real++
		}
	}
	if real != 5 || len(got) != 5+netPerHost {
		t.Fatalf("picked %d (%d real): %+v", len(got), real, got)
	}
}

// Duplicates are dropped, sources with bidi controls too, and the
// default paper is matched after the same cleaning as paper names.
func TestSanitizeDestDedupe(t *testing.T) {
	d := sanitizeDest(PrintDestination{
		Name:         "P",
		Papers:       []PrinterPaper{{Name: "A4", W: 595, H: 842}},
		DefaultPaper: "A\u202e4",
		NumberUp:     []int{2, 2, 4, 4},
		Qualities:    []string{"high", "high"},
		Sources:      []string{"tray-1", "tray-1", "evil\u202etray", "tray-2"},
	})
	if d.DefaultPaper != "A4" {
		t.Errorf("default paper %q", d.DefaultPaper)
	}
	if !slices.Equal(d.NumberUp, []int{2, 4}) {
		t.Errorf("number-up %v", d.NumberUp)
	}
	if d.Qualities != nil {
		t.Errorf("qualities %v (one distinct value: no menu)", d.Qualities)
	}
	if !slices.Equal(d.Sources, []string{"tray-1", "tray-2"}) {
		t.Errorf("sources %q", d.Sources)
	}
}

// An uppercase URN:UUID: prefix is understood (dedup with CUPS queues).
func TestTXTUUIDCase(t *testing.T) {
	const u = "4509a320-00a0-008f-00b6-002507510eca"
	for _, in := range []string{u, "urn:uuid:" + u, "URN:UUID:4509A320-00A0-008F-00B6-002507510ECA"} {
		if got := txtUUID(in); got != u {
			t.Errorf("txtUUID(%q) = %q", in, got)
		}
	}
	if txtUUID("urn:uuid:nope") != "" {
		t.Error("malformed uuid accepted")
	}
}
