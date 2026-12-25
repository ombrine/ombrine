package shell

import "testing"

// TestSRPrivilegedOpenRules verifies that Windows CLSID junctions and expanded
// dangerous extensions on Windows and macOS are refused.
func TestSRPrivilegedOpenRules(t *testing.T) {
	for _, bad := range []string{
		`C:\d\folder.{00021401-0000-0000-C000-000000000046}`,
		`C:\d\disk.vhd`,
		`C:\d\disk.vhdx`,
		`C:\d\image.iso`,
		`C:\d\app.jnlp`,
		`C:\d\book.docm`,
		`C:\d\sheet.xlsb`,
		`C:\d\cert.cer`,
	} {
		if checkOpenableWindows(bad, ".EXE") == nil {
			t.Errorf("checkOpenableWindows(%q) = nil, want error", bad)
		}
	}
	for _, badMac := range []string{
		"/Users/u/Downloads/installer.pkg",
		"/Users/u/Downloads/run.shortcut",
		"/Users/u/Downloads/link.webloc",
		"/Users/u/Downloads/profile.mobileconfig",
		"/Users/u/Downloads/app.jnlp",
	} {
		if checkOpenableDarwin(badMac) == nil {
			t.Errorf("checkOpenableDarwin(%q) = nil, want error", badMac)
		}
	}
}
