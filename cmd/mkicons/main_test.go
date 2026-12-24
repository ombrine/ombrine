package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/internal/brand"
	"browser/internal/iconfile"
)

func TestDesktopEntry(t *testing.T) {
	d, err := DesktopEntry("/opt/ombrine/ombrine")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Exec=/opt/ombrine/ombrine %u\n", "Icon=" + brand.AppID + "\n",
		"StartupWMClass=" + brand.AppID + "\n", "Name=" + brand.Name + "\n"} {
		if !strings.Contains(d, want) {
			t.Errorf("missing %q in\n%s", want, d)
		}
	}
	d, _ = DesktopEntry(`/home/a b/x$y"z%`)
	if !strings.Contains(d, "Exec=\"/home/a b/x\\\\$y\\\\\"z%%\" %u\n") {
		t.Errorf("quoting:\n%s", d)
	}
	if _, err := DesktopEntry("a\nTerminal=true"); err == nil {
		t.Error("newline in -exec accepted")
	}
}

func TestRunWritesFiles(t *testing.T) {
	dir := t.TempDir()
	if err := run(dir, filepath.Join(dir, "a.ico"), filepath.Join(dir, "a.icns"), filepath.Join(dir, "share"), "ombrine", ""); err != nil {
		t.Fatal(err)
	}
	for _, arch := range iconfile.SysoArchs {
		if _, err := os.Stat(filepath.Join(dir, "rsrc_windows_"+arch+".syso")); err != nil {
			t.Error(err)
		}
	}
	b, _ := os.ReadFile(filepath.Join(dir, "a.ico"))
	if imgs, err := iconfile.ParseICO(b); err != nil || len(imgs) != len(winSizes) {
		t.Errorf("ico: %v, %d images", err, len(imgs))
	}
	b, _ = os.ReadFile(filepath.Join(dir, "a.icns"))
	if ents, err := iconfile.ParseICNS(b); err != nil || len(ents) != len(iconfile.ICNSTypes) {
		t.Errorf("icns: %v, %d entries", err, len(ents))
	}
	for _, n := range hicolorSizes {
		p := filepath.Join(dir, "share", "icons", "hicolor", itoa(n)+"x"+itoa(n), "apps", brand.AppID+".png")
		b, err := os.ReadFile(p)
		if err != nil || !bytes.Equal(b, brand.IconPNG(n)) {
			t.Errorf("%s: %v", p, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "share", "icons", "hicolor", "scalable", "apps", brand.AppID+".svg")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "share", "applications", brand.AppID+".desktop")); err != nil {
		t.Error(err)
	}
}

func itoa(n int) string {
	s := ""
	for ; n > 0; n /= 10 {
		s = string(rune('0'+n%10)) + s
	}
	return s
}

// The exe icon objects in cmd/browser match the logo
// (go run ./cmd/mkicons -syso cmd/browser regenerates them).
func TestBrowserSysoUpToDate(t *testing.T) {
	var win []iconfile.Image
	for _, n := range winSizes {
		win = append(win, iconfile.Image{Size: n, PNG: brand.IconPNG(n)})
	}
	for _, arch := range iconfile.SysoArchs {
		want, err := iconfile.ResourceObject(arch, win)
		if err != nil {
			t.Fatal(err)
		}
		p := filepath.Join("..", "browser", "rsrc_windows_"+arch+".syso")
		got, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("%v (run: go run ./cmd/mkicons -syso cmd/browser)", err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s is stale: run go run ./cmd/mkicons -syso cmd/browser", p)
		}
	}
}
