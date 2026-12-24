package shell

import "testing"

func TestOpenRulesHardening(t *testing.T) {
	// Windows: auto-mounted disk images and CLSID folders.
	winDenied := []string{
		`C:\Users\u\Downloads\disc.iso`,
		`C:\Users\u\Downloads\disc.img`,
		`C:\Users\u\Downloads\drive.vhd`,
		`C:\Users\u\Downloads\drive.vhdx`,
		`C:\Users\u\Downloads\image.wim`,
		`C:\Users\u\Downloads\folder.{21EC2020-3AEA-1069-A2DD-08002B30309D}`,
	}
	for _, p := range winDenied {
		if err := checkOpenableWindows(p, ".EXE;.COM;.BAT"); err == nil {
			t.Errorf("checkOpenableWindows(%q) = nil, want error", p)
		}
	}

	// macOS: installers, scripts, internet locations, disk images, ancestor bundles.
	macDenied := []string{
		"/Users/u/Downloads/install.pkg",
		"/Users/u/Downloads/install.mpkg",
		"/Users/u/Downloads/run.scpt",
		"/Users/u/Downloads/run.applescript",
		"/Users/u/Downloads/site.webloc",
		"/Users/u/Downloads/site.url",
		"/Users/u/Downloads/disk.iso",
		"/Users/u/Downloads/profile.mobileconfig",
		"/Users/u/Downloads/Evil.app/Contents/MacOS/readme.txt",
		"/Users/u/Downloads/Evil.bundle/Contents/info.txt",
	}
	for _, p := range macDenied {
		if err := checkOpenableDarwin(p); err == nil {
			t.Errorf("checkOpenableDarwin(%q) = nil, want error", p)
		}
	}
}
