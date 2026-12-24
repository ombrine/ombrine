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
	"flag"
	"fmt"
	"os"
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
	mtimeFlag := flag.String("mtime", "", "time of the zip entries (RFC 3339; default $SOURCE_DATE_EPOCH, else 1980-01-01)")
	version := flag.String("version", "", "version (CFBundleShortVersionString), default 0.0.0")
	build := flag.String("build", "", "build number (CFBundleVersion), default the version")
	icon := flag.String("icon", "", ".icns icon (default: the product logo, internal/brand)")
	var resources listFlag
	flag.Var(&resources, "resource", "file to add to Contents/Resources (repeatable)")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: mkapp [flags] darwin-binary [darwin-binary...]\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}
	o := macbundle.Options{Binaries: flag.Args(), Version: *version, Build: *build, Icon: *icon, Resources: resources}
	if err := run(*out, *zipOut, *mtimeFlag, o); err != nil {
		fmt.Fprintln(os.Stderr, "mkapp:", err)
		os.Exit(1)
	}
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
