package rtc

import (
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestDefaultLimitsComplete(t *testing.T) {
	// Every numeric field has a positive default, so WithDefaults of a
	// zero Limits equals DefaultLimits.
	d := DefaultLimits()
	v := reflect.ValueOf(d)
	for i := 0; i < v.NumField(); i++ {
		f := v.Field(i)
		switch f.Kind() {
		case reflect.Int, reflect.Int64:
			if f.Int() <= 0 {
				t.Errorf("%s has no default", v.Type().Field(i).Name)
			}
		}
	}
	if got := (Limits{}).WithDefaults(); got != d {
		t.Fatalf("WithDefaults(zero) != DefaultLimits:\n%+v\n%+v", got, d)
	}
	l := Limits{MaxDataChannels: 3, MDNSResolveTimeout: time.Second}.WithDefaults()
	if l.MaxDataChannels != 3 || l.MDNSResolveTimeout != time.Second || l.MaxSDPBytes != 1<<20 {
		t.Fatalf("override lost: %+v", l)
	}
	if d.MaxEncoderThreads < 1 || d.MaxEncoderThreads > 4 {
		t.Fatalf("encoder threads %d", d.MaxEncoderThreads)
	}
}

func TestBudgetHierarchy(t *testing.T) {
	l := Limits{MaxPeerConnectionsPerProcess: 3, MaxPeerConnectionsPerPage: 2, MaxSocketsPerPC: 2, MaxSocketsPerProcess: 3}
	proc := NewBudget(nil, ProcessCaps(l))
	page1 := NewBudget(proc, PageCaps(l))
	page2 := NewBudget(proc, PageCaps(l))
	if !page1.Charge(ResPeerConnections, 1) || !page1.Charge(ResPeerConnections, 1) {
		t.Fatal("charge under cap failed")
	}
	if page1.Charge(ResPeerConnections, 1) {
		t.Fatal("page cap not enforced")
	}
	if !page2.Charge(ResPeerConnections, 1) {
		t.Fatal("second page refused")
	}
	if page2.Charge(ResPeerConnections, 1) {
		t.Fatal("process cap not enforced")
	}
	if page2.Used(ResPeerConnections) != 1 || proc.Used(ResPeerConnections) != 3 {
		t.Fatal("failed charge leaked")
	}
	page1.Release(ResPeerConnections, 1)
	if !page2.Charge(ResPeerConnections, 1) {
		t.Fatal("release not propagated")
	}
	pc1 := NewBudget(page1, PeerConnectionCaps(l))
	pc2 := NewBudget(page2, PeerConnectionCaps(l))
	if !pc1.Charge(ResSockets, 2) || pc1.Charge(ResSockets, 1) {
		t.Fatal("per-PC socket cap")
	}
	if !pc2.Charge(ResSockets, 1) || pc2.Charge(ResSockets, 1) {
		t.Fatal("process socket cap")
	}
	pc1.Release(ResSockets, 100) // over-release clamps
	if pc1.Used(ResSockets) != 0 || proc.Used(ResSockets) != 1 {
		t.Fatalf("clamp: pc %d proc %d", pc1.Used(ResSockets), proc.Used(ResSockets))
	}
	var nilB *Budget
	if !nilB.Charge(ResSockets, 1) || pc1.Charge(Resource(99), 1) != true || !pc1.Charge(ResSockets, 0) {
		t.Fatal("nil/invalid/zero charge")
	}
	if pc1.Charge(ResBufferedBytes, 1<<62) || pc1.Charge(ResBufferedBytes, -1) != true {
		t.Fatal("huge charge or negative")
	}
}

func TestBudgetConcurrent(t *testing.T) {
	proc := NewBudget(nil, Caps{ResSockets: 100})
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			pcb := NewBudget(proc, Caps{ResSockets: 50})
			for i := 0; i < 100; i++ {
				if pcb.Charge(ResSockets, 1) {
					mu.Lock()
					ok++
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()
	if ok != 100 || proc.Used(ResSockets) != 100 {
		t.Fatalf("ok %d used %d", ok, proc.Used(ResSockets))
	}
}

func TestBuffer(t *testing.T) {
	b := GetBuffer()
	n := copy(b.Space(), "hello")
	b.SetLen(n)
	if string(b.Bytes()) != "hello" || b.Len() != 5 {
		t.Fatal("bytes")
	}
	b.SetLen(1 << 20)
	if b.Len() != BufferSize {
		t.Fatal("SetLen not clamped")
	}
	b.Retain()
	b.Release()
	b.Release()
	b.Release() // extra release ignored
	c := GetBuffer()
	if c.Len() != 0 {
		t.Fatal("recycled buffer not reset")
	}
	c.Release()
	var nb *Buffer
	nb.Release()
}

func TestPrefs(t *testing.T) {
	d := DefaultPrefs()
	if !d.Enabled || d.EnabledChosen || d.AllowInsecureContexts || d.DirectUDPWithProxy || d.IPHandling != IPHandlingDefault {
		t.Fatalf("defaults %+v", d)
	}
	if p := ParsePrefs(nil); p != d {
		t.Fatal("nil")
	}
	if p := ParsePrefs([]byte(`{"enabled":tru`)); p != d {
		t.Fatal("malformed")
	}
	p := ParsePrefs([]byte(`{"enabled":true,"ipHandling":"bogus"}`))
	if !p.Enabled || p.IPHandling != IPHandlingDefault {
		t.Fatalf("parsed %+v", p)
	}
	for _, q := range []Prefs{
		{Enabled: true, EnabledChosen: true, IPHandling: IPHandlingDisableNonProxiedUDP},
		{Enabled: false, EnabledChosen: true, IPHandling: IPHandlingDefault, AllowInsecureContexts: true},
		{Enabled: true, IPHandling: IPHandlingPublicInterfaceOnly},
	} {
		if got := ParsePrefs(q.Marshal()); got != q {
			t.Fatalf("round trip %+v: %+v", q, got)
		}
	}
	// a profile that never touched the switch follows the default
	if b := (Prefs{IPHandling: IPHandlingPublicInterfaceOnly}).Marshal(); strings.Contains(string(b), "enabled") {
		t.Fatalf("switch stored without a choice: %s", b)
	}
	// profiles written while WebRTC was off by default
	for raw, want := range map[string]bool{
		`{"enabled":false}`:                                             false, // only the switch could have changed
		`{"enabled":false,"ipHandling":"default"}`:                      false,
		`{"enabled":false,"allowInsecureContexts":true}`:                true, // another setting was saved
		`{"enabled":false,"ipHandling":"disable_non_proxied_udp"}`:      true,
		`{"enabled":true}`:                                              true,
		`{"enabled":false,"enabledSet":true,"directUDPWithProxy":true}`: false,
	} {
		if got := ParsePrefs([]byte(raw)); got.Enabled != want {
			t.Errorf("%s: enabled %v, want %v", raw, got.Enabled, want)
		}
	}
	cases := []struct {
		p             Prefs
		perm, proxied bool
		want          IPHandling
		mdns          bool
	}{
		{d, false, false, DefaultRouteAndPrivate, true},
		{d, true, false, AllInterfaces, false},
		{d, true, true, ProxiedOnly, false},
		{Prefs{DirectUDPWithProxy: true}, true, true, AllInterfaces, false},
		{Prefs{IPHandling: IPHandlingPublicInterfaceOnly}, true, false, DefaultRoutePublicOnly, false},
		{Prefs{IPHandling: IPHandlingDisableNonProxiedUDP}, false, false, ProxiedOnly, false},
	}
	for i, c := range cases {
		pol := c.p.BasePolicy(c.perm, c.proxied)
		if pol.IPHandling != c.want || pol.MDNSHost != c.mdns {
			t.Errorf("case %d: %+v", i, pol)
		}
	}
	var np *Policy
	if np.Blocked("x", 1, "stun") {
		t.Fatal("nil policy blocks")
	}
}
