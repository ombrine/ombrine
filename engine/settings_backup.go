package engine

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"browser/internal/brand"
	"browser/internal/i18n"
	"browser/profile/backup"
	"browser/profile/vault"
)

// "Back up and restore" in about:settings: export the profile to one
// passphrase-encrypted file (profile/backup) in the download folder, and
// import such a file: open it with its passphrase, preview what it
// holds, then merge it into the profile or replace the chosen parts.
// The opened backup waits in memory (backupPending) between the preview
// and the import, so the passphrase is not sent back to the page.

func init() {
	RegisterSettingsSection(SettingsSection{ID: "backup", Title: "Back up and restore", TitleMsg: i18n.M("settings.section.backup", "Back up and restore"), Group: SettingsGroupYou, Order: 870,
		Keywords: "backup export import profile transfer migrate restore",
		Render:   renderBackup, Action: backupAction})
}

// backupPendingTTL is how long an opened backup waits for the import.
const backupPendingTTL = 10 * time.Minute

var backupPending struct {
	mu      sync.Mutex
	token   string
	b       *backup.Backup
	name    string
	expires time.Time
}

func pendingBackup(token string) (*backup.Backup, string, string) {
	backupPending.mu.Lock()
	defer backupPending.mu.Unlock()
	if backupPending.b != nil && time.Now().After(backupPending.expires) {
		backupPending.b, backupPending.token = nil, ""
	}
	if backupPending.b == nil || token != "" && token != backupPending.token {
		return nil, "", ""
	}
	return backupPending.b, backupPending.token, backupPending.name
}

func setPendingBackup(b *backup.Backup, name string) {
	var t [16]byte
	_, _ = rand.Read(t[:])
	backupPending.mu.Lock()
	backupPending.b, backupPending.name = b, name
	backupPending.token = hex.EncodeToString(t[:])
	backupPending.expires = time.Now().Add(backupPendingTTL)
	backupPending.mu.Unlock()
}

func clearPendingBackup() {
	backupPending.mu.Lock()
	backupPending.b, backupPending.token, backupPending.name = nil, "", ""
	backupPending.mu.Unlock()
}

func vaultOpen(v *vault.Vault) bool {
	if v == nil {
		return false
	}
	st, _ := v.State()
	return st == vault.StateOpen
}

func backupSources(c *SettingsContext) backup.Sources {
	src := backup.Sources{Profile: c.Profile}
	if vaultOpen(c.Vault) {
		src.Vault = c.Vault
	}
	if c.ContentBlocker != nil {
		src.Filters = c.ContentBlocker
	}
	return src
}

type backupRow struct {
	Key, Label, Desc string
	On, Disabled     bool
}

var backupTemplates = htmltemplate.Must(htmltemplate.Must(settingsTemplates.Clone()).Funcs(i18n.Funcs()).Parse(`
{{define "s-backup"}}<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="export">
<p class="desc">{{T "settings.backup.intro" "Save bookmarks, passwords, settings and more in one file encrypted with a passphrase, to move them to another computer or keep a copy. Nothing is uploaded. Without the passphrase the file cannot be read, and it cannot be recovered."}}</p>
{{range .Export}}<div class="opt"><span class="lab">{{.Label}}{{if .Desc}}<div class="desc">{{.Desc}}</div>{{end}}</span><input type="checkbox" name="{{.Key}}"{{if .On}} checked{{end}}{{if .Disabled}} disabled{{end}}></div>
{{end}}<div class="opt"><span class="lab">{{T "settings.backup.passphrase" "Passphrase"}}<div class="desc">{{T "settings.backup.passphrase_desc" "At least 8 characters; a few unrelated words work well."}}</div></span><input type="password" name="pass" autocomplete="off" size="24"></div>
<div class="opt"><span class="lab">{{T "settings.backup.passphrase2" "Repeat the passphrase"}}</span><input type="password" name="pass2" autocomplete="off" size="24"></div>
<div class="btns"><input type="submit" value="{{T "settings.backup.export" "Export to the download folder"}}"></div></form>
<h4 style="margin:18px 0 4px">{{T "settings.backup.import_title" "Import a backup"}}</h4>
{{with .Pending}}<form action="about:settings" method="get">{{$.C.Hidden}}<input type="hidden" name="token" value="{{.Token}}">
<p>{{T "settings.backup.pending" "{name}, made {date}. Choose what to import:" "name" .Name "date" .Created}}</p>
{{range .Rows}}<div class="opt"><span class="lab">{{.Label}}<div class="desc">{{.Desc}}</div></span><input type="checkbox" name="{{.Key}}"{{if .On}} checked{{end}}{{if .Disabled}} disabled{{end}}></div>
{{end}}<div class="opt"><span class="lab">{{T "settings.backup.how" "How"}}</span><span class="radio"><label><input type="radio" name="mode" value="merge" checked> {{T "settings.backup.merge" "Add to this profile"}}</label><label><input type="radio" name="mode" value="replace"> {{T "settings.backup.replace" "Replace the chosen parts of this profile"}}</label></span></div>
<p class="desc">{{T "settings.backup.merge_desc" "Adding keeps what you have: bookmarks, history, passwords and filters are added, and for a password saved in both the newer one is kept. The backup's settings replace the current ones in both cases (the download folder is kept)."}}</p>
<div class="btns"><button type="submit" name="op" value="apply">{{T "settings.backup.import" "Import"}}</button> <button type="submit" name="op" value="cancel">{{T "common.cancel" "Cancel"}}</button></div></form>
{{else}}<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="open">
<div class="opt"><span class="lab">{{T "settings.backup.file" "Backup file"}}<input type="text" class="wide" name="path" value="{{.Path}}" placeholder="~/Downloads/ombrine-profile.bgprofile"></span></div>
<div class="opt"><span class="lab">{{T "settings.backup.passphrase" "Passphrase"}}</span><input type="password" name="pass" autocomplete="off" size="24"></div>
<div class="btns"><input type="submit" value="{{T "settings.backup.open" "Open backup…"}}"></div></form>
<p class="desc">{{.OtherImports}}</p>{{end}}{{end}}
`))

type backupPendingView struct {
	Token, Name, Created string
	Rows                 []backupRow
}

func renderBackup(c *SettingsContext) htmltemplate.HTML {
	if c.Profile == nil || c.Profile.InMemory() {
		return execSettings("s-placeholder", backupPrivateMsg())
	}
	pwDesc := i18n.T("settings.backup.passwords_desc", "Saved passwords and passkeys, sites never to save for, and addresses.")
	pwOK := vaultOpen(c.Vault)
	if !pwOK {
		pwDesc = i18n.T("settings.backup.passwords_locked", "The password store is locked or not set up: unlock it in Passwords first.")
	}
	d := map[string]any{"C": c, "Path": c.Query.Get("path")}
	d["OtherImports"] = markupMsg(i18n.T("settings.backup.other_imports", "Bookmarks exported from Firefox, Chrome, Safari or Edge (an HTML file) are imported in {bookmarks}; passwords from a CSV file in {passwords}.",
		"bookmarks", markupArg(0), "passwords", markupArg(1)),
		markupTag("a", "about:bookmarks", i18n.T("settings.backup.bookmarks_page", "Bookmarks")),
		markupTag("a", "about:passwords", i18n.T("settings.backup.passwords_page", "Passwords")))
	lBookmarks, lHistory := i18n.T("settings.backup.bookmarks", "Bookmarks"), i18n.T("settings.backup.history", "History")
	lPasswords := i18n.T("settings.backup.passwords", "Passwords, passkeys and addresses")
	lSettings := i18n.T("settings.backup.settings", "Settings and site settings")
	lFilters, lContainers := i18n.T("settings.backup.filters", "My filters and site styles"), i18n.T("settings.backup.containers", "Containers")
	d["Export"] = []backupRow{
		{Key: "bookmarks", Label: lBookmarks, On: true},
		{Key: "history", Label: lHistory, Desc: i18n.T("settings.backup.history_desc", "Every visit (up to {n}); makes the file larger.", "n", 100000)},
		{Key: "passwords", Label: lPasswords, Desc: pwDesc, On: pwOK, Disabled: !pwOK},
		{Key: "settings", Label: lSettings, Desc: i18n.T("settings.backup.settings_desc", "Includes remembered JavaScript choices, site permissions and the chosen filter lists."), On: true},
		{Key: "filters", Label: lFilters, Desc: i18n.T("settings.backup.filters_desc", "Your content-blocking rules and custom CSS for sites."), On: c.ContentBlocker != nil, Disabled: c.ContentBlocker == nil},
		{Key: "containers", Label: lContainers, Desc: i18n.T("settings.backup.containers_desc", "Their names, colors and the sites that always open in one (not their cookies or site data)."), On: true},
	}
	if b, token, name := pendingBackup(""); b != nil {
		s := b.Summary()
		pv := &backupPendingView{Token: token, Name: name, Created: i18n.Format(i18n.DateTime(s.Created.Local()))}
		add := func(has bool, key, label, desc string, ok bool) {
			if has {
				pv.Rows = append(pv.Rows, backupRow{Key: key, Label: label, Desc: desc, On: ok, Disabled: !ok})
			}
		}
		add(s.Has.Bookmarks, "bookmarks", lBookmarks, i18n.T("settings.backup.has_bookmarks", "{n, plural, one {# bookmark} other {# bookmarks}} in {f, plural, one {# folder} other {# folders}}",
			"n", s.Bookmarks, "f", s.Folders), true)
		add(s.Has.History, "history", lHistory, i18n.T("settings.backup.has_history", "{n, plural, one {# visit} other {# visits}}", "n", s.Visits), true)
		pd := i18n.T("settings.backup.has_passwords", "{logins, plural, one {# password} other {# passwords}}, {passkeys, plural, one {# passkey} other {# passkeys}}, {never, plural, one {# never-save site} other {# never-save sites}}, {addr, plural, one {# address} other {# addresses}}",
			"logins", s.Logins, "passkeys", s.Passkeys, "never", s.NeverSave, "addr", s.Addresses)
		if !pwOK {
			pd += " " + i18n.T("settings.backup.has_passwords_locked", "(unlock the password store in Passwords to import them)")
		}
		add(s.Has.Passwords, "passwords", lPasswords, pd, pwOK)
		add(s.Has.Settings, "settings", lSettings, i18n.T("settings.backup.has_settings", "{sites, plural, one {# site} other {# sites}} with own settings ({js} with a JavaScript choice), {lists, plural, one {# filter list} other {# filter lists}}",
			"sites", s.Sites, "js", s.JavaScriptSites, "lists", s.BlockLists), true)
		add(s.Has.Filters, "filters", lFilters, i18n.T("settings.backup.has_filters", "{n, plural, one {# filter} other {# filters}}, {styles, plural, one {# site style} other {# site styles}}",
			"n", s.FilterLines, "styles", s.UserStyles), c.ContentBlocker != nil)
		add(s.Has.Containers, "containers", lContainers, i18n.T("settings.backup.has_containers", "{n, plural, one {# container} other {# containers}}, {sites, plural, one {# assigned site} other {# assigned sites}}",
			"n", s.Containers, "sites", s.ContainerSites), true)
		d["Pending"] = pv
	}
	var buf bytes.Buffer
	if err := backupTemplates.ExecuteTemplate(&buf, "s-backup", d); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

// backupPrivateMsg says that backups need a regular window.
func backupPrivateMsg() string {
	return i18n.T("settings.backup.private", "Backups are not available in private windows.")
}

func backupSelection(f url.Values) backup.Selection {
	on := func(k string) bool { return f.Get(k) == "on" }
	return backup.Selection{Bookmarks: on("bookmarks"), History: on("history"), Passwords: on("passwords"), Settings: on("settings"), Filters: on("filters"), Containers: on("containers")}
}

func backupErr(err error) string {
	switch {
	case errors.Is(err, backup.ErrPassphrase):
		return i18n.T("settings.backup.err_passphrase", "Wrong passphrase, or the file was damaged or changed.")
	case errors.Is(err, backup.ErrNotBackup):
		return i18n.T("settings.backup.err_not_backup", "This file is not a browser profile backup.")
	case errors.Is(err, backup.ErrVersion):
		return i18n.T("settings.backup.err_version", "This backup was made by a newer version of the browser.")
	case errors.Is(err, backup.ErrTooLarge):
		return i18n.T("settings.backup.err_too_large", "The backup is too large.")
	case errors.Is(err, backup.ErrCorrupt):
		return i18n.T("settings.backup.err_corrupt", "The backup is damaged.")
	case errors.Is(err, backup.ErrWeakPassphrase):
		return i18n.T("settings.backup.err_weak", "Choose a passphrase of at least {n} characters.", "n", backup.MinPassphraseLen)
	case errors.Is(err, backup.ErrMismatch):
		return i18n.T("settings.backup.err_mismatch", "The two passphrases differ.")
	case errors.Is(err, backup.ErrVaultLocked):
		return i18n.T("settings.backup.err_vault_locked", "The password store is locked: unlock it in Passwords, or untick Passwords.")
	}
	return err.Error()
}

func backupNotExported(why string) string {
	return i18n.T("settings.backup.not_exported", "Not exported: {why}", "why", why)
}

func backupNotOpened(why string) string {
	return i18n.T("settings.backup.not_opened", "Could not open the backup: {why}", "why", why)
}

func backupAction(c *SettingsContext, f url.Values) string {
	if c.Profile == nil || c.Profile.InMemory() {
		return backupPrivateMsg()
	}
	switch f.Get("op") {
	case "export":
		sel := backupSelection(f)
		if sel == (backup.Selection{}) {
			return i18n.T("settings.backup.nothing_export", "Nothing to export: tick at least one item.")
		}
		if err := backup.CheckPassphrase(f.Get("pass"), f.Get("pass2")); err != nil {
			return backupNotExported(backupErr(err))
		}
		if sel.Passwords && !vaultOpen(c.Vault) {
			return backupNotExported(backupErr(backup.ErrVaultLocked))
		}
		contents, err := backup.Collect(backupSources(c), sel)
		if err != nil {
			return backupNotExported(backupErr(err))
		}
		data, err := backup.Seal(contents, f.Get("pass"), 0)
		if err != nil {
			return backupNotExported(backupErr(err))
		}
		path, err := writeBackupFile(c, data, time.Now())
		if err != nil {
			return backupNotExported(err.Error())
		}
		return i18n.T("settings.backup.exported", "Profile exported to {path}.", "path", path)
	case "open":
		path := expandUserPath(strings.TrimSpace(f.Get("path")))
		c.Query.Set("path", f.Get("path"))
		data, err := readBackupFile(path)
		if err != nil {
			return backupNotOpened(err.Error())
		}
		b, err := backup.OpenBytes(data, f.Get("pass"))
		if err != nil {
			return backupNotOpened(backupErr(err))
		}
		setPendingBackup(b, filepath.Base(path))
		c.Query.Del("path")
		return ""
	case "cancel":
		clearPendingBackup()
		return ""
	case "apply":
		b, _, _ := pendingBackup(f.Get("token"))
		if b == nil || f.Get("token") == "" {
			return i18n.T("settings.backup.expired", "The opened backup has expired; open it again.")
		}
		sel := backupSelection(f)
		if sel == (backup.Selection{}) {
			return i18n.T("settings.backup.nothing_import", "Nothing imported: tick at least one item.")
		}
		mode := backup.Merge
		if f.Get("mode") == "replace" {
			mode = backup.Replace
		}
		res := b.Apply(backupSources(c), sel, mode)
		clearPendingBackup()
		return backupResultMsg(res, sel)
	}
	return ""
}

func backupResultMsg(r backup.Result, sel backup.Selection) string {
	var parts []string
	if sel.Bookmarks {
		s := i18n.T("settings.backup.res_bookmarks", "{n, plural, one {# bookmark} other {# bookmarks}}", "n", r.Bookmarks.Bookmarks)
		if r.Bookmarks.Existing > 0 {
			s += " " + i18n.T("settings.backup.res_existing", "({n} already there)", "n", r.Bookmarks.Existing)
		}
		parts = append(parts, s)
	}
	if sel.History {
		parts = append(parts, i18n.T("settings.backup.res_history", "{n, plural, one {# history entry} other {# history entries}}", "n", r.Visits))
	}
	if sel.Passwords {
		s := i18n.T("settings.backup.res_passwords", "{n, plural, one {# password} other {# passwords}}", "n", r.Passwords.Added)
		if r.Passwords.Updated > 0 {
			s += ", " + i18n.T("settings.backup.res_updated", "{n} updated", "n", r.Passwords.Updated)
		}
		if r.Passwords.Conflicts > 0 {
			s += ", " + i18n.T("settings.backup.res_conflicts", "{n} newer saved ones kept", "n", r.Passwords.Conflicts)
		}
		if pk := r.Passwords.PasskeysAdded + r.Passwords.PasskeysUpdated; pk > 0 {
			s += ", " + i18n.T("settings.backup.res_passkeys", "{n, plural, one {# passkey} other {# passkeys}}", "n", pk)
		}
		parts = append(parts, s)
	}
	if sel.Settings && r.Settings {
		parts = append(parts, i18n.T("settings.backup.res_settings", "settings"))
	}
	if sel.Filters && r.Filters {
		parts = append(parts, i18n.T("settings.backup.res_filters", "filters and {n, plural, one {# site style} other {# site styles}}", "n", r.Styles))
	}
	if sel.Containers && (r.Containers > 0 || r.ContainerSites > 0) {
		parts = append(parts, i18n.T("settings.backup.res_containers", "{n, plural, one {# new container} other {# new containers}} and {sites, plural, one {# container site} other {# container sites}}",
			"n", r.Containers, "sites", r.ContainerSites))
	}
	msg := i18n.T("settings.backup.imported", "Imported {what}.", "what", strings.Join(parts, ", "))
	if len(r.Errors) > 0 {
		msg += " " + i18n.T("settings.backup.problems", "Problems: {list}.", "list", strings.Join(r.Errors, "; "))
	}
	return msg
}

// readBackupFile reads a backup for import: a regular file (checked
// before opening: a FIFO or device could block), at most
// backup.MaxFileBytes.
func readBackupFile(path string) ([]byte, error) {
	if path == "" || len(path) > 4096 || strings.ContainsRune(path, 0) || !filepath.IsAbs(path) {
		return nil, errors.New(i18n.T("settings.backup.need_path", "enter the full path of the backup file, e.g. {example}", "example", "~/Downloads/"+brand.ID+"-profile"+backup.Extension))
	}
	st, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New(i18n.T("settings.backup.not_regular", "{path} is not a regular file", "path", path))
	}
	if st.Size() > backup.MaxFileBytes {
		return nil, backup.ErrTooLarge
	}
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	if st, err := fh.Stat(); err != nil || !st.Mode().IsRegular() {
		return nil, errors.New(i18n.T("settings.backup.not_regular", "{path} is not a regular file", "path", path))
	}
	data, err := io.ReadAll(io.LimitReader(fh, backup.MaxFileBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > backup.MaxFileBytes {
		return nil, backup.ErrTooLarge
	}
	return data, nil
}

// writeBackupFile writes data to ombrine-profile_YYYY_MM_DD.bgprofile
// in the download folder (mode 0600), never replacing a file (" (1)"…),
// and returns its path.
func writeBackupFile(c *SettingsContext, data []byte, now time.Time) (string, error) {
	dir, err := bookmarkExportDir(c.Profile, true)
	if err != nil {
		return "", err
	}
	base := brand.ID + "-profile_" + now.Format("2006_01_02")
	for i := 0; i < 1000; i++ {
		name := base + backup.Extension
		if i > 0 {
			name = fmt.Sprintf("%s (%d)%s", base, i, backup.Extension)
		}
		path := filepath.Join(dir, name)
		fh, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		_, err = fh.Write(data)
		if cerr := fh.Close(); err == nil {
			err = cerr
		}
		return path, err
	}
	return "", errors.New(i18n.T("settings.backup.too_many", "too many backups in {dir}", "dir", dir))
}
