// Package macbundle assembles the macOS application bundle (.app) of the
// browser from darwin binaries, on any OS (cmd/mkapp). The bundle's
// Info.plist is the template next to this file; names and identifiers
// come from internal/product.
//
// Layout:
//
//	<name>.app/Contents/Info.plist
//	<name>.app/Contents/PkgInfo
//	<name>.app/Contents/MacOS/<executable>     (one binary, or a universal
//	                                            binary from amd64 + arm64)
//	<name>.app/Contents/Resources/AppIcon.icns (given, or the logo)
//	<name>.app/Contents/Resources/...          (Options.Resources: the
//	                                            licence files)
//
// Zip writes the same tree as a reproducible zip (the release download).
// LSMinimumSystemVersion is 12.0, the oldest macOS the Go toolchain
// supports.
//
// The Go linker signs darwin/arm64 binaries ad hoc; slices keep their
// signature in a universal binary. Seal the bundle on a Mac with
// `codesign --force --deep -s - <name>.app` (ad hoc) or a Developer ID
// for distribution, so that TCC and Gatekeeper see the bundle's
// Info.plist (usage strings) as part of the signed app.
package macbundle

import (
	"archive/zip"
	"bytes"
	"debug/macho"
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"text/template"
	"time"

	"browser/internal/brand"
	"browser/internal/iconfile"
	"browser/internal/product"
)

//go:embed Info.plist
var infoPlist string

// Options configure Build and Zip.
type Options struct {
	Binaries  []string // darwin executables (one per architecture)
	Version   string   // CFBundleShortVersionString ("0.4.0"); "" = "0.0.0"
	Build     string   // CFBundleVersion; "" = Version
	Icon      string   // .icns file; "" = the product logo (AppIcon)
	Resources []string // extra files for Contents/Resources (LICENSE, THIRD_PARTY_NOTICES.md)
}

// maxResourceBytes bounds one extra resource file.
const maxResourceBytes = 64 << 20

// InfoPlist renders the Info.plist template.
func InfoPlist(version, build string) ([]byte, error) {
	if version == "" {
		version = "0.0.0"
	}
	if build == "" {
		build = version
	}
	for _, s := range []string{version, build} {
		if strings.ContainsAny(s, "<>&\"'") || len(s) > 64 {
			return nil, fmt.Errorf("macbundle: bad version %q", s)
		}
	}
	t, err := template.New("Info.plist").Parse(infoPlist)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	err = t.Execute(&buf, map[string]string{
		"Name": product.Name, "BundleID": product.BundleID, "Executable": product.Executable,
		"Version": version, "Build": build,
	})
	return buf.Bytes(), err
}

// bundleFile is one file of the bundle; name is slash-separated,
// relative to the .app directory.
type bundleFile struct {
	name string
	data []byte
	mode os.FileMode
}

// bundleFiles assembles the bundle's files in memory.
func bundleFiles(o Options) ([]bundleFile, error) {
	if len(o.Binaries) == 0 {
		return nil, errors.New("macbundle: no binary")
	}
	plist, err := InfoPlist(o.Version, o.Build)
	if err != nil {
		return nil, err
	}
	exe, err := Universal(o.Binaries)
	if err != nil {
		return nil, err
	}
	icon, err := iconData(o.Icon)
	if err != nil {
		return nil, err
	}
	files := []bundleFile{
		{"Contents/Info.plist", plist, 0o644},
		{"Contents/PkgInfo", []byte("APPL????"), 0o644},
		{"Contents/MacOS/" + product.Executable, exe, 0o755},
		{"Contents/Resources/AppIcon.icns", icon, 0o644},
	}
	seen := map[string]bool{"AppIcon.icns": true}
	for _, r := range o.Resources {
		base := filepath.Base(r)
		if base == "." || base == ".." || seen[base] {
			return nil, fmt.Errorf("macbundle: resource %q: bad or duplicate name", r)
		}
		seen[base] = true
		fi, err := os.Stat(r)
		if err != nil {
			return nil, err
		}
		if !fi.Mode().IsRegular() || fi.Size() > maxResourceBytes {
			return nil, fmt.Errorf("macbundle: resource %q: not a regular file under %d bytes", r, maxResourceBytes)
		}
		b, err := os.ReadFile(r)
		if err != nil {
			return nil, err
		}
		files = append(files, bundleFile{"Contents/Resources/" + base, b, 0o644})
	}
	return files, nil
}

// Build writes the bundle at dir (which must not exist; it should end
// in ".app").
func Build(dir string, o Options) error {
	if _, err := os.Lstat(dir); err == nil {
		return fmt.Errorf("macbundle: %s exists", dir)
	}
	files, err := bundleFiles(o)
	if err != nil {
		return err
	}
	for _, d := range []string{"MacOS", "Resources"} {
		if err := os.MkdirAll(filepath.Join(dir, "Contents", d), 0o755); err != nil {
			return err
		}
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(f.name)), f.data, f.mode); err != nil {
			return err
		}
	}
	return nil
}

// Zip writes the bundle as a zip archive holding root (such as
// "Ombrine.app"), the usual way a Mac app is downloaded: Finder and
// Safari unpack it with the executable bit (Unix modes are stored). Every
// entry gets the time mtime, so the same inputs give the same bytes
// (reproducible releases). A DMG would need an HFS+ or APFS writer.
func Zip(w io.Writer, root string, o Options, mtime time.Time) error {
	if root == "" || strings.ContainsAny(root, "/\\") || root == "." || root == ".." {
		return fmt.Errorf("macbundle: bad bundle name %q", root)
	}
	files, err := bundleFiles(o)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(w)
	dir := func(name string) error {
		h := &zip.FileHeader{Name: name + "/", Method: zip.Store, Modified: mtime}
		h.SetMode(os.ModeDir | 0o755)
		_, err := zw.CreateHeader(h)
		return err
	}
	for _, d := range []string{root, root + "/Contents", root + "/Contents/MacOS", root + "/Contents/Resources"} {
		if err := dir(d); err != nil {
			return err
		}
	}
	for _, f := range files {
		h := &zip.FileHeader{Name: root + "/" + f.name, Method: zip.Deflate, Modified: mtime}
		h.SetMode(f.mode)
		fw, err := zw.CreateHeader(h)
		if err != nil {
			return err
		}
		if _, err := fw.Write(f.data); err != nil {
			return err
		}
	}
	return zw.Close()
}

// Universal returns the single binary, or merges several thin darwin
// Mach-O executables of different architectures into a universal (fat)
// binary.
func Universal(paths []string) ([]byte, error) {
	if len(paths) == 0 {
		return nil, errors.New("macbundle: no binary")
	}
	type slice struct {
		cpu, sub uint32
		data     []byte
	}
	var slices []slice
	for _, p := range paths {
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		f, err := macho.NewFile(bytes.NewReader(data))
		if err != nil {
			return nil, fmt.Errorf("macbundle: %s is not a thin Mach-O binary (build with GOOS=darwin): %v", p, err)
		}
		if f.Type != macho.TypeExec {
			return nil, fmt.Errorf("macbundle: %s is not an executable", p)
		}
		for _, s := range slices {
			if s.cpu == uint32(f.Cpu) {
				return nil, fmt.Errorf("macbundle: two binaries for %v", f.Cpu)
			}
		}
		slices = append(slices, slice{uint32(f.Cpu), f.SubCpu, data})
	}
	if len(slices) == 1 {
		return slices[0].data, nil
	}
	// fat_header + fat_arch entries (big-endian), slices aligned to 2^14
	const align = 14
	var buf bytes.Buffer
	binary.Write(&buf, binary.BigEndian, [2]uint32{0xcafebabe, uint32(len(slices))})
	off := uint32(8 + 20*len(slices))
	offsets := make([]uint32, len(slices))
	for i, s := range slices {
		off = (off + 1<<align - 1) &^ (1<<align - 1)
		offsets[i] = off
		if uint64(off)+uint64(len(s.data)) > math.MaxUint32 {
			return nil, errors.New("macbundle: universal binary over 4 GiB")
		}
		binary.Write(&buf, binary.BigEndian, [5]uint32{s.cpu, s.sub, off, uint32(len(s.data)), align})
		off += uint32(len(s.data))
	}
	for i, s := range slices {
		buf.Write(make([]byte, int(offsets[i])-buf.Len()))
		buf.Write(s.data)
	}
	return buf.Bytes(), nil
}

// iconData reads an .icns file or makes the product icon (AppIcon).
func iconData(path string) ([]byte, error) {
	if path != "" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, 64<<20))
		if err != nil {
			return nil, err
		}
		if len(data) < 8 || string(data[:4]) != "icns" {
			return nil, fmt.Errorf("macbundle: %s is not an .icns file", path)
		}
		return data, nil
	}
	return AppIcon()
}

// AppIcon returns the product's .icns: the macOS tile of the logo
// (brand.MacIconPNG, margin included) as PNG entries icp4/icp5, ic07–ic10
// and the @2x types ic11–ic14 (iconfile.ICNSTypes).
func AppIcon() ([]byte, error) {
	return iconfile.EncodeICNS(brand.MacIconPNG)
}
