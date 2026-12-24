// Command mkicons writes the platform icon files of the browser from the
// logo in internal/brand (docs/releasing.md, "Icons"). It is a developer tool,
// never linked into the browser.
//
//	go run ./cmd/mkicons -syso cmd/browser      # Windows exe icon: rsrc_windows_<arch>.syso
//	go run ./cmd/mkicons -ico Ombrine.ico -icns Ombrine.icns
//	go run ./cmd/mkicons -xdg ~/.local/share -exec "$HOME/bin/ombrine"
//	go run ./cmd/mkicons -check ombrine.exe     # list a Windows exe's icons
//
// -xdg installs the Linux desktop integration under a data directory
// (~/.local/share for one user, /usr/share or a package staging root):
// applications/<app id>.desktop and the hicolor theme icons
// icons/hicolor/<n>x<n>/apps/<app id>.png and scalable/apps/<app id>.svg.
// The app id (brand.AppID) is also the Wayland app_id and the X11
// WM_CLASS, so the desktop shows this icon for the browser's windows.
// The macOS bundle's AppIcon.icns comes from cmd/mkapp.
package main

import (
	"debug/pe"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"browser/internal/brand"
	"browser/internal/iconfile"
)

// winSizes are the images of the .ico file and of the exe icon group.
var winSizes = []int{16, 24, 32, 48, 64, 128, 256}

// hicolorSizes are the hicolor theme sizes installed by -xdg.
var hicolorSizes = []int{16, 24, 32, 48, 64, 128, 256, 512}

func main() {
	syso := flag.String("syso", "", "write rsrc_windows_<arch>.syso (exe icon) into this package directory")
	ico := flag.String("ico", "", "write a Windows .ico file")
	icns := flag.String("icns", "", "write a macOS .icns file")
	xdg := flag.String("xdg", "", "install the .desktop file and hicolor icons under this data directory")
	execPath := flag.String("exec", brand.ID, "program for the .desktop file's Exec line (-xdg)")
	check := flag.String("check", "", "list the icon resources of a Windows executable")
	flag.Parse()
	if *syso == "" && *ico == "" && *icns == "" && *xdg == "" && *check == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*syso, *ico, *icns, *xdg, *execPath, *check); err != nil {
		fmt.Fprintln(os.Stderr, "mkicons:", err)
		os.Exit(1)
	}
}

func run(syso, ico, icns, xdg, execPath, check string) error {
	var win []iconfile.Image
	for _, n := range winSizes {
		win = append(win, iconfile.Image{Size: n, PNG: brand.IconPNG(n)})
	}
	if syso != "" {
		for _, arch := range iconfile.SysoArchs {
			obj, err := iconfile.ResourceObject(arch, win)
			if err != nil {
				return err
			}
			if err := write(filepath.Join(syso, "rsrc_windows_"+arch+".syso"), obj); err != nil {
				return err
			}
		}
	}
	if ico != "" {
		b, err := iconfile.EncodeICO(win)
		if err != nil {
			return err
		}
		if err := write(ico, b); err != nil {
			return err
		}
	}
	if icns != "" {
		b, err := iconfile.EncodeICNS(brand.MacIconPNG)
		if err != nil {
			return err
		}
		if err := write(icns, b); err != nil {
			return err
		}
	}
	if xdg != "" {
		if err := installXDG(xdg, execPath); err != nil {
			return err
		}
	}
	if check != "" {
		return checkExe(check)
	}
	return nil
}

func write(path string, b []byte) error {
	if err := os.WriteFile(path, b, 0o644); err != nil {
		return err
	}
	fmt.Println(path)
	return nil
}

// DesktopEntry returns the .desktop file launching execPath.
func DesktopEntry(execPath string) (string, error) {
	if execPath == "" || strings.ContainsAny(execPath, "\n\r\x00") {
		return "", errors.New("bad -exec program")
	}
	// Desktop Entry Specification: quote arguments with reserved
	// characters; inside quotes escape ", `, $ and \ with a backslash,
	// and every backslash again for the string value; % is %%.
	exe := strings.ReplaceAll(execPath, "%", "%%")
	if strings.ContainsAny(exe, " \t\"'\\><~|&;$*?#()`") {
		r := strings.NewReplacer(`\`, `\\\\`, `"`, `\\"`, "`", "\\\\`", `$`, `\\$`)
		exe = `"` + r.Replace(exe) + `"`
	}
	return "[Desktop Entry]\n" +
		"Type=Application\n" +
		"Name=" + brand.Name + "\n" +
		"GenericName=Web Browser\n" +
		"Comment=Browse the web\n" +
		"Exec=" + exe + " %u\n" +
		"Icon=" + brand.AppID + "\n" +
		"Terminal=false\n" +
		"StartupNotify=true\n" +
		"StartupWMClass=" + brand.AppID + "\n" +
		"Categories=Network;WebBrowser;\n" +
		"MimeType=text/html;application/xhtml+xml;x-scheme-handler/http;x-scheme-handler/https;\n", nil
}

func installXDG(dir, execPath string) error {
	desk, err := DesktopEntry(execPath)
	if err != nil {
		return err
	}
	put := func(rel string, b []byte) error {
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return write(p, b)
	}
	for _, n := range hicolorSizes {
		s := fmt.Sprintf("%dx%d", n, n)
		if err := put(filepath.Join("icons", "hicolor", s, "apps", brand.AppID+".png"), brand.IconPNG(n)); err != nil {
			return err
		}
	}
	if err := put(filepath.Join("icons", "hicolor", "scalable", "apps", brand.AppID+".svg"), brand.SVG("icon")); err != nil {
		return err
	}
	return put(filepath.Join("applications", brand.AppID+".desktop"), []byte(desk))
}

// checkExe prints the icon groups and icons of a Windows executable.
func checkExe(path string) error {
	f, err := pe.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	res, err := ExeResources(f)
	if err != nil {
		return err
	}
	icons := map[uint32]int{}
	for _, r := range res {
		if r.Type == 3 {
			icons[r.ID] = len(r.Data)
		}
	}
	groups := 0
	for _, r := range res {
		if r.Type != 14 {
			continue
		}
		g, err := iconfile.IconGroup(r.Data)
		if err != nil {
			return err
		}
		groups++
		fmt.Printf("icon group %d:", r.ID)
		for _, e := range g {
			n, ok := icons[uint32(e[1])]
			if !ok {
				return fmt.Errorf("icon group %d lists missing icon %d", r.ID, e[1])
			}
			fmt.Printf(" %dpx(%dB)", e[0], n)
		}
		fmt.Println()
	}
	if groups == 0 {
		return errors.New(path + " has no icon group")
	}
	return nil
}

// ExeResources returns the resources of a linked PE image.
func ExeResources(f *pe.File) ([]iconfile.Resource, error) {
	s := f.Section(".rsrc")
	if s == nil {
		return nil, errors.New("no .rsrc section")
	}
	data, err := s.Data()
	if err != nil {
		return nil, err
	}
	return iconfile.ParseResources(data, s.VirtualAddress)
}
