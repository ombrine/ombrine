// Command mkapp assembles the macOS app bundle of the browser from
// darwin binaries, on any OS (see cmd/browser/darwin for the layout and
// the Info.plist template):
//
//	GOOS=darwin GOARCH=arm64 go build -o browser-arm64 ./cmd/browser
//	GOOS=darwin GOARCH=amd64 go build -o browser-amd64 ./cmd/browser
//	go run ./cmd/mkapp -o Ombrine.app -version 0.4.0 browser-arm64 browser-amd64
//
// Several binaries (one per architecture) make a universal binary. With
// -zip, the bundle is written as a reproducible zip archive instead (the
// release download; -mtime sets the entries' time, default
// $SOURCE_DATE_EPOCH or 1980-01-01). -resource adds a file to
// Contents/Resources (the licence files). On a Mac, seal a bundle with
// codesign --force --deep -s - Ombrine.app (or a Developer ID).
package main

import (
	"archive/zip"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	macbundle "browser/cmd/browser/darwin"
	"browser/internal/product"
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(s string) error { *l = append(*l, s); return nil }

func main() {
	out := flag.String("o", product.Name+".app", "bundle to create (must not exist)")
	zipOut := flag.String("zip", "", "write the bundle as this zip archive instead (must not exist)")
	universalOut := flag.String("universal", "", "merge darwin binaries into this universal Mach-O executable instead (must not exist)")
	packZipOut := flag.String("pack-zip", "", "pack input files into this reproducible zip archive instead (must not exist)")
	mtimeFlag := flag.String("mtime", "", "time of the zip entries (RFC 3339; default $SOURCE_DATE_EPOCH, else 1980-01-01)")
	version := flag.String("version", "", "version (CFBundleShortVersionString), default 0.0.0")
	build := flag.String("build", "", "build number (CFBundleVersion), default the version")
	icon := flag.String("icon", "", ".icns icon (default: the product logo, internal/brand)")
	var resources listFlag
	flag.Var(&resources, "resource", "file to add to Contents/Resources (repeatable)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: mkapp [flags] file [file...]\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	modes := 0
	for _, m := range []string{*zipOut, *universalOut, *packZipOut} {
		if m != "" {
			modes++
		}
	}
	if modes > 1 {
		fmt.Fprintln(os.Stderr, "mkapp: -zip, -universal and -pack-zip are mutually exclusive")
		os.Exit(2)
	}
	var err error
	switch {
	case *universalOut != "":
		err = writeUniversal(*universalOut, flag.Args())
	case *packZipOut != "":
		err = packZip(*packZipOut, *mtimeFlag, flag.Args())
	default:
		o := macbundle.Options{Binaries: flag.Args(), Version: *version, Build: *build, Icon: *icon, Resources: resources}
		err = run(*out, *zipOut, *mtimeFlag, o)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "mkapp:", err)
		os.Exit(1)
	}
}

func writeUniversal(out string, bins []string) error {
	data, err := macbundle.Universal(bins)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o755)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Println(out)
	return nil
}

// packZip writes paths into a reproducible zip archive at out (sorted by
// basename, fixed mtime, normalized 0755/0644 Unix permissions; .gz
// entries are stored uncompressed).
func packZip(out, mtimeFlag string, paths []string) error {
	if len(paths) == 0 {
		return errors.New("no input files")
	}
	mtime, err := zipTime(mtimeFlag)
	if err != nil {
		return err
	}
	type entry struct {
		name string
		path string
		mode os.FileMode
	}
	seen := make(map[string]bool, len(paths))
	entries := make([]entry, 0, len(paths))
	for _, p := range paths {
		base := filepath.Base(p)
		if base == "" || base == "." || base == ".." || seen[base] {
			return fmt.Errorf("bad or duplicate file name %q", p)
		}
		seen[base] = true
		fi, err := os.Stat(p)
		if err != nil {
			return err
		}
		if !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is not a regular file", p)
		}
		mode := os.FileMode(0o644)
		if fi.Mode()&0o111 != 0 {
			mode = 0o755
		}
		entries = append(entries, entry{name: base, path: p, mode: mode})
	}
	slices.SortFunc(entries, func(a, b entry) int { return strings.Compare(a.name, b.name) })
	f, err := os.OpenFile(out, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	zw := zip.NewWriter(f)
	for _, e := range entries {
		method := zip.Deflate
		if strings.HasSuffix(e.name, ".gz") {
			method = zip.Store
		}
		h := &zip.FileHeader{Name: e.name, Method: method, Modified: mtime}
		h.SetMode(e.mode)
		fw, err := zw.CreateHeader(h)
		if err != nil {
			zw.Close()
			f.Close()
			return err
		}
		src, err := os.Open(e.path)
		if err != nil {
			zw.Close()
			f.Close()
			return err
		}
		_, err = io.Copy(fw, src)
		src.Close()
		if err != nil {
			zw.Close()
			f.Close()
			return err
		}
	}
	if err := zw.Close(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Println(out)
	return nil
}

func run(out, zipOut, mtimeFlag string, o macbundle.Options) error {
	if zipOut == "" {
		if err := macbundle.Build(out, o); err != nil {
			return err
		}
		fmt.Println(out)
		return nil
	}
	mtime, err := zipTime(mtimeFlag)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(zipOut, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	if err := macbundle.Zip(f, product.Name+".app", o, mtime); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	fmt.Println(zipOut)
	return nil
}

// zipTime is the time stamped on zip entries: -mtime, else
// $SOURCE_DATE_EPOCH (the reproducible-builds convention), else the zip
// epoch.
func zipTime(flagValue string) (time.Time, error) {
	if flagValue != "" {
		return time.Parse(time.RFC3339, flagValue)
	}
	if s := os.Getenv("SOURCE_DATE_EPOCH"); s != "" {
		n, err := strconv.ParseInt(s, 10, 64)
		if err != nil {
			return time.Time{}, fmt.Errorf("SOURCE_DATE_EPOCH: %v", err)
		}
		return time.Unix(n, 0).UTC(), nil
	}
	return time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC), nil
}
