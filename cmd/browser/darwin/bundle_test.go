package macbundle

import (
	"archive/zip"
	"bytes"
	"debug/macho"
	"encoding/binary"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"browser/internal/product"
)

// thinMachO writes a minimal 64-bit Mach-O executable header.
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

func TestInfoPlist(t *testing.T) {
	data, err := InfoPlist("1.2.3", "")
	if err != nil {
		t.Fatal(err)
	}
	s := string(data)
	for _, want := range []string{"<string>" + product.Name + "</string>", "<string>" + product.BundleID + "</string>",
		"NSCameraUsageDescription", "NSMicrophoneUsageDescription", "NSScreenCaptureUsageDescription",
		"NSHighResolutionCapable", "<string>1.2.3</string>",
		"<key>LSMinimumSystemVersion</key>\n\t<string>12.0</string>"} {
		if !strings.Contains(s, want) {
			t.Errorf("Info.plist lacks %s", want)
		}
	}
	d := xml.NewDecoder(bytes.NewReader(data))
	d.Strict = true
	for {
		if _, err := d.Token(); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("Info.plist is not well-formed: %v", err)
		}
	}
	if _, err := InfoPlist("1<2", ""); err == nil {
		t.Fatal("markup in the version must be refused")
	}
}

func TestBuildUniversal(t *testing.T) {
	dir := t.TempDir()
	a, b := thinMachO(t, dir, macho.CpuAmd64), thinMachO(t, dir, macho.CpuArm64)
	app := filepath.Join(dir, product.Name+".app")
	if err := Build(app, Options{Binaries: []string{a, b}, Version: "0.4"}); err != nil {
		t.Fatal(err)
	}
	exe := filepath.Join(app, "Contents", "MacOS", product.Executable)
	fi, err := os.Stat(exe)
	if err != nil || fi.Mode()&0o111 == 0 {
		t.Fatalf("executable: %v %v", fi, err)
	}
	f, err := macho.OpenFat(exe)
	if err != nil {
		t.Fatalf("not a universal binary: %v", err)
	}
	defer f.Close()
	if len(f.Arches) != 2 || f.Arches[0].Cpu != macho.CpuAmd64 || f.Arches[1].Cpu != macho.CpuArm64 {
		t.Fatalf("arches %+v", f.Arches)
	}
	for _, ar := range f.Arches {
		if ar.Offset%(1<<14) != 0 {
			t.Errorf("slice at %d not aligned", ar.Offset)
		}
	}
	icon, err := os.ReadFile(filepath.Join(app, "Contents", "Resources", "AppIcon.icns"))
	if err != nil || len(icon) < 8 || string(icon[:4]) != "icns" || int(binary.BigEndian.Uint32(icon[4:8])) != len(icon) {
		t.Fatalf("icon: %d bytes, %v", len(icon), err)
	}
	if pk, _ := os.ReadFile(filepath.Join(app, "Contents", "PkgInfo")); string(pk) != "APPL????" {
		t.Fatalf("PkgInfo %q", pk)
	}
	if err := Build(app, Options{Binaries: []string{a}}); err == nil {
		t.Fatal("building over an existing bundle must fail")
	}
	if err := Build(filepath.Join(dir, "x.app"), Options{Binaries: []string{a, a}}); err == nil {
		t.Fatal("two binaries of one architecture must fail")
	}
}

// TestZip: the release zip holds <name>.app with the executable bit, the
// licence resources and one fixed time, and is byte-identical across runs.
func TestZip(t *testing.T) {
	dir := t.TempDir()
	a := thinMachO(t, dir, macho.CpuArm64)
	lic := filepath.Join(dir, "LICENSE")
	if err := os.WriteFile(lic, []byte("Apache-2.0"), 0o600); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	o := Options{Binaries: []string{a}, Version: "0.5.0", Resources: []string{lic}}
	var z1, z2 bytes.Buffer
	if err := Zip(&z1, product.Name+".app", o, mtime); err != nil {
		t.Fatal(err)
	}
	if err := Zip(&z2, product.Name+".app", o, mtime); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(z1.Bytes(), z2.Bytes()) {
		t.Error("two zips of the same inputs differ")
	}
	r, err := zip.NewReader(bytes.NewReader(z1.Bytes()), int64(z1.Len()))
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*zip.File{}
	for _, f := range r.File {
		got[f.Name] = f
		if !f.Modified.Equal(mtime) {
			t.Errorf("%s: time %v", f.Name, f.Modified)
		}
	}
	root := product.Name + ".app/"
	exe := got[root+"Contents/MacOS/"+product.Executable]
	if exe == nil || exe.Mode().Perm() != 0o755 {
		t.Fatalf("executable entry %+v", exe)
	}
	if d := got[root+"Contents/"]; d == nil || !d.Mode().IsDir() {
		t.Error("no Contents directory entry")
	}
	for _, n := range []string{"Contents/Info.plist", "Contents/PkgInfo", "Contents/Resources/AppIcon.icns", "Contents/Resources/LICENSE"} {
		if got[root+n] == nil {
			t.Errorf("zip lacks %s", n)
		}
	}
	if rc, err := got[root+"Contents/Resources/LICENSE"].Open(); err == nil {
		b, _ := io.ReadAll(rc)
		rc.Close()
		if string(b) != "Apache-2.0" {
			t.Errorf("LICENSE = %q", b)
		}
	}
	for _, bad := range []string{"", "a/b.app", ".."} {
		if Zip(io.Discard, bad, o, mtime) == nil {
			t.Errorf("bundle name %q accepted", bad)
		}
	}
	o.Resources = []string{lic, lic}
	if Zip(io.Discard, "X.app", o, mtime) == nil {
		t.Error("duplicate resource accepted")
	}
}
