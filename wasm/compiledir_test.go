package wasm

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

// TestCompileDir compiles every *.wasm under $WASM_DIR (real-world
// modules) and translates all their functions, reporting failures and
// compile times. Skipped when the variable is unset.
func TestCompileDir(t *testing.T) {
	dir := os.Getenv("WASM_DIR")
	if dir == "" {
		t.Skip("WASM_DIR not set")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "*.wasm"))
	sort.Strings(files)
	ok, bad := 0, 0
	for _, f := range files {
		bin, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		t0 := time.Now()
		m, err := Compile(bin)
		dc := time.Since(t0)
		if err != nil {
			bad++
			t.Logf("FAIL %s (%d bytes): %v", filepath.Base(f), len(bin), err)
			continue
		}
		t1 := time.Now()
		ir := 0
		for i := range m.compiled {
			cf, err := m.compile(uint32(i))
			if err != nil {
				t.Errorf("translate %s func %d: %v", filepath.Base(f), i, err)
				continue
			}
			ir += len(cf.code) + len(cf.brTable)/4
		}
		var mods []string
		seen := map[string]bool{}
		for _, im := range m.Imports() {
			if !seen[im.Module] {
				seen[im.Module] = true
				mods = append(mods, im.Module)
			}
		}
		ok++
		t.Logf("ok   %s (%d bytes, %d funcs, IR %.2f instrs/byte): decode+validate %v, translate %v, imports from %s", filepath.Base(f), len(bin), len(m.compiled), float64(ir)/float64(len(bin)), dc.Round(time.Millisecond), time.Since(t1).Round(time.Millisecond), strings.Join(mods, ","))
	}
	t.Logf("%d ok, %d failed", ok, bad)
}
