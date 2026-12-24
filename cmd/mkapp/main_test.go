package main

import (
	"archive/zip"
	"bytes"
	"debug/macho"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func thinMachO(t *testing.T, dir string, cpu macho.Cpu) string {
	t.Helper()
	var b bytes.Buffer
	binary.Write(&b, binary.LittleEndian, [8]uint32{0xfeedfacf, uint32(cpu), 3, uint32(macho.TypeExec), 0, 0, 0, 0})
	b.WriteString("payload-" + cpu.String())
	p := filepath.Join(dir, cpu.String())
	if err := os.WriteFile(p, b.Bytes(), 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestZipTime(t *testing.T) {
	t.Setenv("SOURCE_DATE_EPOCH", "")
	if got, _ := zipTime(""); !got.Equal(time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("default %v", got)
	}
	t.Setenv("SOURCE_DATE_EPOCH", "1798106400")
	if got, _ := zipTime(""); got.Unix() != 1798106400 {
		t.Errorf("SOURCE_DATE_EPOCH %v", got)
	}
	if got, _ := zipTime("2026-12-24T10:00:00Z"); !got.Equal(time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)) {
		t.Errorf("-mtime %v", got)
	}
	if _, err := zipTime("yesterday"); err == nil {
		t.Error("bad -mtime accepted")
	}
	t.Setenv("SOURCE_DATE_EPOCH", "x")
	if _, err := zipTime(""); err == nil {
		t.Error("bad SOURCE_DATE_EPOCH accepted")
	}
}

func TestWriteUniversal(t *testing.T) {
	dir := t.TempDir()
	arm := thinMachO(t, dir, macho.CpuArm64)
	amd := thinMachO(t, dir, macho.CpuAmd64)
	out := filepath.Join(dir, "tool")
	if err := writeUniversal(out, []string{arm, amd}); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(out)
	if err != nil || fi.Mode().Perm() != 0o755 {
		t.Fatalf("mode = %v, err = %v", fi, err)
	}
	f, err := macho.OpenFat(out)
	if err != nil {
		t.Fatalf("macho.OpenFat: %v", err)
	}
	defer f.Close()
	if len(f.Arches) != 2 || f.Arches[0].Cpu != macho.CpuArm64 || f.Arches[1].Cpu != macho.CpuAmd64 {
		t.Fatalf("arches = %+v", f.Arches)
	}
	if err := writeUniversal(out, []string{arm, amd}); err == nil {
		t.Error("overwriting existing universal binary must fail")
	}
}

func TestPackZip(t *testing.T) {
	dir := t.TempDir()
	fTxt := filepath.Join(dir, "README.txt")
	fExe := filepath.Join(dir, "wasmdemo")
	fGz := filepath.Join(dir, "browser.wasm.gz")
	if err := os.WriteFile(fTxt, []byte("hello"), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fExe, []byte("exe"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fGz, []byte("gzbytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	z1 := filepath.Join(dir, "a.zip")
	z2 := filepath.Join(dir, "b.zip")
	const ts = "2026-12-24T10:00:00Z"
	if err := packZip(z1, ts, []string{fExe, fTxt, fGz}); err != nil {
		t.Fatal(err)
	}
	if err := packZip(z2, ts, []string{fGz, fExe, fTxt}); err != nil {
		t.Fatal(err)
	}
	b1, err := os.ReadFile(z1)
	if err != nil {
		t.Fatal(err)
	}
	b2, err := os.ReadFile(z2)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b1, b2) {
		t.Fatal("packZip is not deterministic across input order")
	}
	zr, err := zip.NewReader(bytes.NewReader(b1), int64(len(b1)))
	if err != nil {
		t.Fatal(err)
	}
	wantNames := []string{"README.txt", "browser.wasm.gz", "wasmdemo"}
	if len(zr.File) != len(wantNames) {
		t.Fatalf("got %d entries, want %d", len(zr.File), len(wantNames))
	}
	wantTime := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for i, zf := range zr.File {
		if zf.Name != wantNames[i] {
			t.Errorf("entry %d = %q, want %q", i, zf.Name, wantNames[i])
		}
		if !zf.Modified.Equal(wantTime) {
			t.Errorf("%s modified = %v, want %v", zf.Name, zf.Modified, wantTime)
		}
		switch zf.Name {
		case "wasmdemo":
			if zf.Mode().Perm() != 0o755 || zf.Method != zip.Deflate {
				t.Errorf("wasmdemo mode=%o method=%d", zf.Mode().Perm(), zf.Method)
			}
		case "browser.wasm.gz":
			if zf.Mode().Perm() != 0o644 || zf.Method != zip.Store {
				t.Errorf("browser.wasm.gz mode=%o method=%d", zf.Mode().Perm(), zf.Method)
			}
		case "README.txt":
			if zf.Mode().Perm() != 0o644 || zf.Method != zip.Deflate {
				t.Errorf("README.txt mode=%o method=%d", zf.Mode().Perm(), zf.Method)
			}
		}
	}
	if err := packZip(filepath.Join(dir, "dup.zip"), ts, []string{fTxt, fTxt}); err == nil {
		t.Error("duplicate basename must fail")
	}
}
