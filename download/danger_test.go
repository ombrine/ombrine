package download

import "testing"

func TestDangerOf(t *testing.T) {
	dangerous := []string{
		"setup.exe", "SETUP.EXE", "a.com", "a.scr", "a.pif", "a.msi", "a.bat", "a.cmd",
		"a.ps1", "a.vbs", "a.js", "a.jse", "a.wsf", "a.hta", "a.reg", "a.lnk", "a.url",
		"a.scf", "a.inf", "a.jar", "a.jnlp", "a.appref-ms", "a.application",
		"a.settingcontent-ms", "a.dll", "a.sys", "a.cpl", "a.msc", "a.chm",
		"a.sh", "a.bash", "a.zsh", "a.command", "a.tool", "a.desktop", "a.run",
		"a.app", "a.pkg", "a.mpkg", "a.dmg", "a.deb", "a.rpm", "a.apk", "a.appimage",
		"a.py", "a.pl", "a.rb", "a.swf", "a.vhdx", "a.scpt", "a.webloc",
		"evil.txt.exe", "evil.exe.", "evil.exe  ", "evil.exe:stream", `dir\evil.exe`,
	}
	for _, n := range dangerous {
		if DangerOf(n) != DangerFile {
			t.Errorf("DangerOf(%q) = none, want dangerous", n)
		}
		if !IsExecutable(n) {
			t.Errorf("IsExecutable(%q) = false", n)
		}
	}
	safe := []string{
		"a.pdf", "a.txt", "a.zip", "a.tar.gz", "a.png", "a.html", "a.svg", "a.docx",
		"a.mp4", "a.bin", "noext", "", ".", "exe", "a.exe.download", "a.lnk.download",
		"a.exe_", "a.ex e", "com", "a.jsx", "a.json",
	}
	for _, n := range safe {
		if DangerOf(n) != DangerNone {
			t.Errorf("DangerOf(%q) = dangerous, want none", n)
		}
	}
	for _, n := range []string{"a.zip", "a.pdf", "a.txt", "a.png", "a.7z"} {
		if IsExecutable(n) {
			t.Errorf("IsExecutable(%q) = true", n)
		}
	}
	for _, n := range []string{"a.iso", "a.img", "lib.so", "a.crdownload", "a.lnk.download"} {
		if !IsExecutable(n) {
			t.Errorf("IsExecutable(%q) = false", n)
		}
	}
	if DangerFile.String() == DangerNone.String() {
		t.Error("Danger.String")
	}
}

// TestSanitizedDanger checks that sanitizing never turns a dangerous name
// into one that looks harmless while staying executable on Windows.
func TestSanitizedDanger(t *testing.T) {
	for _, n := range []string{"evil.exe.", "evil.exe ", "evil.exe\u200b", "evil\u202egpj.exe"} {
		s := SanitizeFilename(n)
		if fileExt(n) == "exe" && DangerOf(s) != DangerFile {
			t.Errorf("SanitizeFilename(%q) = %q lost its danger", n, s)
		}
	}
}
