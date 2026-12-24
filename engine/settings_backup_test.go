package engine

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"browser/profile"
	"browser/profile/vault"
)

func TestSettingsBackupExportImport(t *testing.T) {
	dl := t.TempDir()
	src, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	src.Prefs().Update(func(p *profile.Prefs) { p.DownloadDir = dl; p.Theme = profile.ThemeDark })
	src.Bookmarks().Add("https://backup.example/", "Backed up")
	v := vault.OpenMemory(vault.Options{})
	if err := v.SaveLogin("https://login.example", "me", "pw123456", false); err != nil {
		t.Fatal(err)
	}
	tp := newTestPage(t, false, withProfile(src), func(c *Config) { c.Vault = v })
	tp.load("about:settings")
	if !strings.Contains(docText(tp), "Back up and restore") {
		t.Fatal("no backup section")
	}
	exp := allOf(section("backup"), formWith("op", "export"))
	ipAct(tp, exp, map[string]string{"pass": "short", "pass2": "short"}, "")
	if !strings.Contains(toastText(tp), "at least 8") {
		t.Fatalf("weak passphrase: %q", toastText(tp))
	}
	ipAct(tp, exp, map[string]string{"pass": "a long passphrase", "pass2": "a long passphrase"}, "")
	if !strings.Contains(toastText(tp), "Profile exported to") {
		t.Fatalf("export: %q", toastText(tp))
	}
	files, _ := filepath.Glob(filepath.Join(dl, "*.bgprofile"))
	if len(files) != 1 {
		t.Fatalf("files %v", files)
	}
	if st, _ := os.Stat(files[0]); st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}

	// import into another profile
	dst, err := profile.Open(profile.Options{Dir: t.TempDir(), CacheBytes: -1})
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	dv := vault.OpenMemory(vault.Options{})
	tp2 := newTestPage(t, false, withProfile(dst), func(c *Config) { c.Vault = dv })
	tp2.load("about:settings")
	open := allOf(section("backup"), formWith("op", "open"))
	ipAct(tp2, open, map[string]string{"path": files[0], "pass": "wrong passphrase"}, "")
	if !strings.Contains(toastText(tp2), "Wrong passphrase") {
		t.Fatalf("wrong passphrase: %q", toastText(tp2))
	}
	ipAct(tp2, open, map[string]string{"path": files[0], "pass": "a long passphrase"}, "")
	txt := docText(tp2)
	if !strings.Contains(txt, "1 bookmark in 0 folders") || !strings.Contains(txt, "1 password") {
		t.Fatalf("preview: %q", txt)
	}
	_, tok, _ := pendingBackup("")
	ipAct(tp2, allOf(section("backup"), formWith("token", tok)), nil, "op=apply")
	if !strings.Contains(toastText(tp2), "Imported 1 bookmark") {
		t.Fatalf("import: %q", toastText(tp2))
	}
	if _, ok := dst.Bookmarks().Find("https://backup.example/"); !ok || dv.Count() != 1 || dst.Prefs().Get().Theme != profile.ThemeDark {
		t.Fatal("not imported")
	}
	if b, _, _ := pendingBackup(""); b != nil {
		t.Fatal("pending backup kept after import")
	}
}

func TestSettingsBackupPrivate(t *testing.T) {
	tp := newTestPage(t, false, withProfile(profile.OpenInMemory()))
	tp.load("about:settings")
	if !strings.Contains(docText(tp), "Backups are not available in private windows") {
		t.Fatal("private window offers backups")
	}
}
