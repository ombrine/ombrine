package memstats

import "testing"

func TestRegisterSnapshot(t *testing.T) {
	Register("z/test", func() (int64, int64) { return 10, 2 })
	Register("a/test", func() (int64, int64) { return 1, 1 })
	Register("", func() (int64, int64) { return 1, 1 })
	Register("nil/test", nil)
	var got []Stat
	for _, s := range Snapshot() {
		if s.Name == "z/test" || s.Name == "a/test" || s.Name == "" || s.Name == "nil/test" {
			got = append(got, s)
		}
	}
	if len(got) != 2 || got[0].Name != "a/test" || got[1] != (Stat{"z/test", 10, 2}) {
		t.Fatalf("snapshot %+v", got)
	}
	Register("z/test", func() (int64, int64) { return 5, 1 }) // replaced
	for _, s := range Snapshot() {
		if s.Name == "z/test" && s.Bytes != 5 {
			t.Fatalf("not replaced: %+v", s)
		}
	}
}
