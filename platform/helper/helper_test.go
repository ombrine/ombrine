package helper

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestParseFlags(t *testing.T) {
	f := Flags{Role: "gpu", Stage: 1, Mode: ModeLandlockOnly, Shm: 1 << 20, T0: 42, Arg: "up=4096,down=8192"}
	g, err := ParseFlags(f.Args())
	if err != nil || !reflect.DeepEqual(f, g) {
		t.Fatalf("round trip: %+v %v", g, err)
	}
	ft := Flags{Role: "media", Stage: 2, Mode: ModeFull, Shm: 4096, Test: true, Trap: true, Forbid: "exec", Home: "/home/x", BrowserPID: 7}
	if g, err := ParseFlags(ft.Args()); err != nil || !reflect.DeepEqual(ft, g) {
		t.Fatalf("test round trip: %+v %v", g, err)
	}
	base := []string{"role=gpu", "stage=1", "mode=full", "shm=4096"}
	bad := [][]string{
		nil,
		base[:3],
		append(append([]string{}, base...), "role=gpu"), // duplicate
		append(append([]string{}, base...), "trap=1"),   // test flag without test=1
		append(append([]string{}, base...), "bogus=1"),  // unknown
		append(append([]string{}, base...), "arg=a b"),  // bad alphabet
		append(append([]string{}, base...), "test=1", "forbid=reboot"),
		{"role=GPU", "stage=1", "mode=full", "shm=4096"},
		{"role=gpu", "stage=3", "mode=full", "shm=4096"},
		{"role=gpu", "stage=1", "mode=none", "shm=4096"},
		{"role=gpu", "stage=1", "mode=full", "shm=4097"},
		{"role=gpu", "stage=1", "mode=full", "shm=0"},
		{"role=gpu", "stage=1", "mode=full", "shm=2147483648"},
		{"role=gpu", "stage=1", "mode=full", "shm=4096", "noequals"},
		{"role=gpu", "stage=1", "mode=full", "shm=4096", "arg=" + strings.Repeat("a", 600)},
	}
	for _, a := range bad {
		if _, err := ParseFlags(a); err == nil {
			t.Errorf("accepted %q", a)
		}
	}
	many := append([]string{}, base...)
	for i := 0; i < 20; i++ {
		many = append(many, "t0=1")
	}
	if _, err := ParseFlags(many); err == nil {
		t.Error("accepted too many arguments")
	}
}

type payload struct {
	Name   string           `json:"name"`
	Timing map[string]int64 `json:"timing"`
	PID    int              `json:"pid"`
}

func TestReadyEnvelope(t *testing.T) {
	msg, err := encodeReady(payload{Name: "x", Timing: map[string]int64{"init": 5, "ready": 1}, PID: 99},
		Ready{PID: 3, Sandbox: "s", Timing: map[string]int64{"ready": 9}})
	if err != nil {
		t.Fatal(err)
	}
	var p payload
	r, err := decodeReady(msg, &p)
	if err != nil {
		t.Fatal(err)
	}
	if r.PID != 3 || r.Sandbox != "s" || r.Timing["ready"] != 9 || r.Timing["init"] != 5 || r.Err != "" {
		t.Errorf("generic fields %+v", r)
	}
	if p.Name != "x" || p.PID != 3 || p.Timing["init"] != 5 {
		t.Errorf("payload %+v", p)
	}
	msg, _ = encodeReady(nil, Ready{Err: "boom"})
	if r, err := decodeReady(msg, &p); err != nil || r.Err != "boom" {
		t.Errorf("error message: %+v %v", r, err)
	}
	if _, err := encodeReady(42, Ready{}); err == nil {
		t.Error("non-object payload accepted")
	}
	for _, m := range [][]byte{nil, {1, 2, 3}, {0, 0, 0, 0, '{', '}'}, append(msg[:4:4], "not json"...)} {
		if _, err := decodeReady(m, nil); err == nil {
			t.Errorf("decoded %q", m)
		}
	}
	if _, err := encodeReady(payload{Name: strings.Repeat("x", MaxReady)}, Ready{}); err == nil {
		t.Error("oversized ready message accepted")
	}
}

func TestBackoff(t *testing.T) {
	now := time.Unix(1000, 0)
	b := Backoff{Now: func() time.Time { return now }}
	if b.Delay() != 0 {
		t.Error("delay without losses")
	}
	want := []time.Duration{100, 200, 400}
	for i, w := range want {
		if b.Loss() {
			t.Fatalf("limit after %d losses", i+1)
		}
		if d := b.Delay(); d != w*time.Millisecond {
			t.Errorf("delay after %d losses = %v, want %v", i+1, d, w*time.Millisecond)
		}
	}
	now = now.Add(150 * time.Millisecond)
	if d := b.Delay(); d != 250*time.Millisecond {
		t.Errorf("delay counted from the last loss = %v", d)
	}
	if !b.Loss() {
		t.Error("4 losses within a minute did not reach the limit")
	}
	now = now.Add(2 * time.Minute)
	if b.Recent() != 0 || b.Delay() != 0 {
		t.Error("old losses not forgotten")
	}
	c := Backoff{Now: func() time.Time { return now }, Max: 100}
	for i := 0; i < 50; i++ {
		c.Loss()
	}
	if d := c.Delay(); d != 2*time.Second {
		t.Errorf("capped delay = %v", d)
	}
}

func TestRegister(t *testing.T) {
	spec := RoleSpec{Policy: func(*Flags) (*Policy, error) { return nil, nil }, Main: func(*Stage2) {}}
	if _, ok := lookup("regtest"); !ok { // (-count > 1 runs this again)
		Register("regtest", spec)
	}
	if _, ok := lookup("regtest"); !ok {
		t.Fatal("role not registered")
	}
	for _, c := range []struct {
		name string
		spec RoleSpec
	}{{"regtest", spec}, {"Bad", spec}, {"", spec}, {"nomain", RoleSpec{Policy: spec.Policy}}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("Register(%q) did not panic", c.name)
				}
			}()
			Register(c.name, c.spec)
		}()
	}
}

func TestSeccompExtra(t *testing.T) {
	a := ArchFor("amd64")
	base, _ := BuildSeccomp(a, SeccompOptions{})
	if p, err := BuildSeccomp(a, SeccompOptions{Extra: []string{"memfd_create"}}); err != nil || len(p) != len(base) {
		t.Errorf("extra already allowed syscall: %v", err)
	}
	if p, err := BuildSeccomp(a, SeccompOptions{Extra: []string{"mknodat"}}); err != nil || len(p) != len(base)+2 {
		t.Errorf("extra syscall: %v", err)
	}
	for _, bad := range []string{"execve", "socket", "no_such_call"} {
		if _, err := BuildSeccomp(a, SeccompOptions{Extra: []string{bad}}); err == nil {
			t.Errorf("extra %q accepted", bad)
		}
	}
}
