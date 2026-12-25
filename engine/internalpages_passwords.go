package engine

// about:passwords and about:addresses: the password manager and address
// autofill pages, plus the "Autofill and passwords" section of
// about:settings.
//
// Like the other internal pages they are fixed html/template templates
// (every value escaped), run without scripts in an opaque origin and are
// reachable only from the address bar and other internal pages. Every
// action needs an internal page as initiator plus a single-use token
// (internalpages.go). Forms that carry secrets (primary password,
// passwords, CSV paths) are POSTed: the body is parsed, zeroed and
// dropped from the request before the history entry is made, so neither
// session history, reload nor session restore keeps it, and a reload
// shows the locked list again.
//
// Passwords are shown only on the response to a reauthentication: the
// user ticks a click-through confirmation and, when the vault has one,
// enters the primary password (OS authentication is not available) in
// the browser's own prompt, never in this page (vaultprompt.go).

import (
	"bytes"
	"errors"
	htmltemplate "html/template"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"browser/internal/brand"
	"browser/internal/i18n"
	"browser/profile"
	"browser/profile/vault"
)

const (
	maxPasswordRows = 2000
	maxInternalBody = 256 << 10
)

// internalPage builds an internal page, handling the pages that accept
// POST bodies (passwords, addresses) here.
func (p *Page) internalPage(u *url.URL, nav *pendingNav, trusted bool) (string, bool) {
	switch aboutName(u) {
	case "passwords", "addresses":
	default:
		return p.internalPageHTML(u, trusted)
	}
	q := aboutQuery(u)
	req := &nav.req
	var form url.Values
	if strings.EqualFold(req.method, "POST") {
		if trusted && len(req.body) <= maxInternalBody && strings.HasPrefix(strings.ToLower(req.contentType), "application/x-www-form-urlencoded") {
			form, _ = url.ParseQuery(string(req.body))
		}
		// the body may hold the primary password or passwords: never
		// keep it in session history
		for i := range req.body {
			req.body[i] = 0
		}
		req.body, req.method, req.contentType = nil, "", ""
	}
	if form == nil {
		form = url.Values{}
	}
	// Require user activation after interstitialInputDelay on the shown
	// internal page (blocking history.back() double-click clickjacking).
	// The programmatic ?grant= redirect from vaultprompt.go uses grantTokenOK
	// after the user confirmed in the browser's own primary-password prompt.
	actionReady := req.source != nil && req.source == p.cur && req.source.activationAfterShown()
	tokenOK := func(v url.Values) bool { return trusted && actionReady && consumeActionToken(v.Get("token")) }
	grantTokenOK := func(v url.Values) bool { return trusted && consumeActionToken(v.Get("token")) }
	if aboutName(u) == "addresses" {
		return p.addressesPage(q, form, tokenOK), true
	}
	return p.passwordsPage(q, form, tokenOK, grantTokenOK), true
}

const pwCSS = `
table.pw{border-collapse:collapse;width:100%;font-size:14px}
table.pw th{text-align:left;color:#555;font-weight:normal;border-bottom:1px solid #ddd;padding:6px 4px}
table.pw td{border-bottom:1px solid #eee;padding:6px 4px;vertical-align:top;word-break:break-all}
table.pw td.act{white-space:nowrap;word-break:normal}
table.pw td.act a{margin-left:10px;font-size:13px}
.site{color:#1a0dab}
.secret{font-family:monospace}
.card{border:1px solid #ddd;border-radius:8px;padding:8px 16px 12px;margin:14px 0}
.card h2{font-size:16px;margin:8px 0}
input[type=text],input[type=password]{font-size:14px;padding:4px 6px;width:320px;max-width:100%}
.danger{color:#a00}
.small{font-size:12px;color:#666}
`

var pwTemplates = htmltemplate.Must(htmltemplate.New("pw").Funcs(i18n.Funcs()).Parse(`{{define "pwhead"}}<!DOCTYPE html>
<html lang="{{Lang}}"><head><meta charset="utf-8"><title>{{.Title}}</title><style>` + internalCSS + pwCSS + `</style></head><body>
<header><h1>{{.Title}}</h1><nav aria-label="{{T "abouthelp.your_pages" "Your pages"}}"><a href="about:passwords"{{if eq .Page "passwords"}} aria-current="page"{{end}}>{{T "internalpages_passwords.nav_passwords" "Passwords"}}</a><a href="about:passkeys">{{T "internalpages_passwords.nav_passkeys" "Passkeys"}}</a><a href="about:addresses"{{if eq .Page "addresses"}} aria-current="page"{{end}}>{{T "internalpages_passwords.nav_addresses" "Addresses"}}</a><a href="about:settings#autofill">{{T "common.settings" "Settings"}}</a><a href="about:history">{{T "internalpages.nav_history" "History"}}</a></nav></header>
<main>
{{if .Msg}}<p class="msg">{{.Msg}}</p>{{end}}{{if .Err}}<p class="warn">{{.Err}}</p>{{end}}{{end}}

{{define "passwords"}}{{template "pwhead" .}}
{{if .NoVault}}<p class="note">{{if .Private}}{{T "internalpages_passwords.no_vault_private" "Saved passwords are not available in this window (private window: nothing is saved)."}}{{else}}{{T "internalpages_passwords.no_vault" "Saved passwords are not available in this window."}}{{end}}</p>
{{else if eq .State "needs-setup"}}
<div class="card"><h2>{{T "internalpages_passwords.setup_title" "Protect your saved passwords"}}</h2>
<p>{{if .Linux}}{{T "internalpages_passwords.setup_no_keyring_linux" "No system keyring was found (a Secret Service provider such as GNOME Keyring, KWallet or KeePassXC)."}}{{else}}{{T "internalpages_passwords.setup_no_keyring" "No system keyring was found."}}{{end}} {{T "internalpages_passwords.setup_choose" "Choose how saved passwords are protected:"}}</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="setup-pp"><input type="hidden" name="token" value="{{.Token}}">
<p><b>{{T "internalpages_passwords.setup_pp" "Use a primary password"}}</b> {{T "internalpages_passwords.setup_pp_text" "(recommended). You will enter it once per session to unlock saved passwords. It cannot be recovered if you forget it."}}</p>
<label>{{T "internalpages_passwords.pp_min" "Primary password (at least 8 characters)"}}<br><input type="password" name="new" autocomplete="new-password"></label>
<label>{{T "internalpages_passwords.confirm" "Confirm"}}<br><input type="password" name="new2" autocomplete="new-password"></label>
<input type="submit" value="{{T "internalpages_passwords.set_pp" "Set primary password"}}"></form>
<hr><form action="about:passwords" method="post"><input type="hidden" name="do" value="plaintext"><input type="hidden" name="token" value="{{.Token}}">
<p><b>{{T "internalpages_passwords.plain" "Store without encryption."}}</b> {{T "internalpages_passwords.plain_text" "Passwords are kept in the profile directory protected only by file permissions: any program running as you can read them."}}</p>
<label><input type="checkbox" name="confirm"> {{T "internalpages_passwords.plain_confirm" "I understand that my passwords will not be encrypted"}}</label>
<input type="submit" value="{{T "internalpages_passwords.plain_button" "Store without encryption"}}"></form></div>
{{if .Pending}}<p class="note">{{T "internalpages_passwords.pending" "A password you chose to save is waiting until you decide."}}</p>{{end}}
{{else if eq .State "locked"}}
{{if .Primary}}<div class="card"><h2>{{T "internalpages_passwords.locked_title" "Saved passwords are locked"}}</h2>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="unlock"><input type="hidden" name="token" value="{{.Token}}">
<p class="small">{{T "internalpages_passwords.pp_in_prompt" "Your primary password is asked for in the browser's prompt under the address bar, never in this page."}}</p>
<input type="submit" value="{{T "internalpages_passwords.unlock" "Unlock…"}}"></form></div>
{{else if .PlainUnverified}}<div class="warn"><p><b>{{T "internalpages_passwords.plain_unverified" "The saved password file is not encrypted"}}</b>{{T "internalpages_passwords.plain_unverified_text" ", although a system keyring ({keyring}) is available. Storing without encryption is only offered when there is no keyring, so another program may have replaced the file." "keyring" .KeyringName}}</p>
<p>{{T "internalpages_passwords.plain_unverified_help" "If you chose \"Store without encryption\" earlier, encrypt the file with the keyring now, then check the saved passwords and delete any you do not recognise. Otherwise reset saved passwords."}}</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="protect-plain"><input type="hidden" name="token" value="{{.Token}}">
<label><input type="checkbox" name="confirm"> {{T "internalpages_passwords.these_are_mine" "These are my saved passwords"}}</label>
<input type="submit" value="{{T "internalpages_passwords.encrypt_keyring" "Encrypt with the system keyring"}}"></form></div>
{{else}}<div class="warn"><p><b>{{T "internalpages_passwords.cannot_open" "Saved passwords cannot be opened:"}}</b> {{if .KeyMismatch}}{{T "internalpages_passwords.key_mismatch" "the system keyring returned a different key for them (a duplicate or restored keyring entry, or another program answering for the keyring). The file itself is not damaged."}}{{else}}{{T "internalpages_passwords.keyring_refused" "the system keyring is not available or refused access."}}{{end}}</p><p class="small">{{.StateErr}}</p>
<p>{{if .Keyring}}{{T "internalpages_passwords.kept_retry" "They are kept unchanged; unlock your keyring and try again."}}{{else}}{{T "internalpages_passwords.kept_restart" "They are kept unchanged; unlock your keyring and restart the browser."}}{{end}}</p>
{{if .Keyring}}<form action="about:passwords" method="post"><input type="hidden" name="do" value="retry"><input type="hidden" name="token" value="{{.Token}}"><input type="submit" value="{{T "common.retry" "Try again"}}"></form>{{end}}</div>{{end}}
<p class="small"><a href="{{.ResetLink}}" class="danger">{{T "internalpages_passwords.forgot" "Forgot the primary password or lost the keyring? Reset saved passwords…"}}</a></p>
{{else if eq .State "broken"}}
<div class="warn"><p><b>{{T "internalpages_passwords.broken" "The saved password file is damaged or was modified"}}</b> {{T "internalpages_passwords.broken_text" "and cannot be used. Nothing is written to it."}}</p><p class="small">{{.StateErr}}</p>
<p><a href="{{.ResetLink}}" class="danger">{{T "internalpages_passwords.reset_link" "Reset saved passwords…"}}</a> {{T "internalpages_passwords.reset_copy" "(a copy of the damaged file is kept next to it)"}}</p></div>
{{else if .ConfirmReset}}
<div class="warn"><p><b>{{T "internalpages_passwords.reset_q" "Delete all saved passwords, never-save sites and addresses?"}}</b> {{T "internalpages_passwords.reset_q_text" "The current file is copied to passwords.vault.bad first."}}</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="reset"><input type="hidden" name="token" value="{{.Token}}"><input type="submit" value="{{T "common.reset" "Reset"}}"> <a href="about:passwords">{{T "common.cancel" "Cancel"}}</a></form></div>
{{else if .ConfirmDelete}}
<div class="warn"><p>{{.ConfirmText}}</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="delete"><input type="hidden" name="id" value="{{.ConfirmDelete.ID}}"><input type="hidden" name="token" value="{{.Token}}"><input type="submit" value="{{T "common.delete" "Delete"}}"> <a href="about:passwords">{{T "common.cancel" "Cancel"}}</a></form></div>
{{else if .Edit}}
<div class="card"><h2>{{T "internalpages_passwords.edit_title" "Edit password for {site}" "site" .Edit.Origin}}</h2>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="edit"><input type="hidden" name="id" value="{{.Edit.ID}}"><input type="hidden" name="token" value="{{.Token}}">
<label>{{T "internalpages_passwords.username" "Username"}}<br><input type="text" name="username" value="{{.Edit.Username}}"></label>
<label>{{T "internalpages_passwords.new_password_keep" "New password (empty: keep the current one)"}}<br><input type="password" name="password" autocomplete="off"></label>
<input type="submit" value="{{T "common.save" "Save"}}"> <a href="about:passwords">{{T "common.cancel" "Cancel"}}</a></form></div>
{{else}}
<form action="about:passwords" method="get"><input type="text" name="q" value="{{.Q}}" placeholder="{{T "internalpages_passwords.search_ph" "Search passwords"}}"> <input type="submit" value="{{T "common.search" "Search"}}"></form>
<p class="note">{{T "internalpages_passwords.count" "{n, plural, one {# saved password} other {# saved passwords}}" "n" .Count}}{{if .Q}} {{T "internalpages_passwords.matching" "({n} matching)" "n" (len .Rows)}}{{end}} · {{T "internalpages_passwords.protected_by" "protected by {mode}" "mode" .ModeText}}</p>
{{if .Rows}}<table class="pw"><tr><th>{{T "internalpages_passwords.col_site" "Site"}}</th><th>{{T "internalpages_passwords.username" "Username"}}</th><th>{{T "internalpages_passwords.password" "Password"}}</th><th></th></tr>
{{range .Rows}}<tr><td class="site">{{.Origin}}</td><td>{{.Username}}</td><td class="secret">{{if $.Reveal}}{{.Password}}{{else}}••••••••{{end}}</td><td class="act"><a href="{{.EditLink}}">{{T "common.edit" "Edit"}}</a><a href="{{.DelLink}}" class="danger">{{T "common.delete" "Delete"}}</a></td></tr>
{{end}}</table>{{if .Truncated}}<p class="note">{{T "internalpages_passwords.truncated" "Only the first {n} are shown; search to narrow the list." "n" (len .Rows)}}</p>{{end}}
{{if not .Reveal}}<div class="card"><h2>{{T "internalpages_passwords.show" "Show passwords"}}</h2>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="reveal"><input type="hidden" name="q" value="{{.Q}}"><input type="hidden" name="token" value="{{.Token}}">
<label><input type="checkbox" name="confirm"> {{T "internalpages_passwords.show_confirm" "Show my saved passwords on this screen"}}</label>
{{if .Primary}}<p class="small">{{T "internalpages_passwords.will_ask_pp" "You will be asked for your primary password in the browser's prompt under the address bar, never in this page."}}</p>{{end}}
<input type="submit" value="{{T "internalpages_passwords.show" "Show passwords"}}"></form></div>{{else}}<p class="note">{{T "internalpages_passwords.shown_here" "Passwords are shown on this page only:"}} <a href="about:passwords">{{T "internalpages_passwords.hide" "hide them"}}</a>.</p>{{end}}
{{end}}
<div class="card"><h2>{{T "internalpages_passwords.add_title" "Add a password"}}</h2>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="add"><input type="hidden" name="token" value="{{.Token}}">
<label>{{T "internalpages_passwords.site_example" "Site (https://example.com)"}}<br><input type="text" name="origin"></label>
<label>{{T "internalpages_passwords.username" "Username"}}<br><input type="text" name="username" autocomplete="off"></label>
<label>{{T "internalpages_passwords.password" "Password"}}<br><input type="password" name="password" autocomplete="off"></label>
<input type="submit" value="{{T "common.save" "Save"}}"></form></div>
{{if .Never}}<div class="card"><h2>{{T "internalpages_passwords.never_title" "Never saved"}}</h2><table class="pw">{{range .Never}}<tr><td class="site">{{.Origin}}</td><td class="act"><a href="{{.Link}}">{{T "common.remove" "Remove"}}</a></td></tr>{{end}}</table></div>{{end}}
<div class="card"><h2>{{T "internalpages_passwords.import_title" "Import passwords"}}</h2>
<p class="small">{{T "internalpages_passwords.import_text" "A CSV file in Chrome's format (name,url,username,password,note); Firefox and most password managers export it too."}}</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="import"><input type="hidden" name="token" value="{{.Token}}">
<label>{{T "internalpages_passwords.file" "File"}}<br><input type="text" name="path" value="{{.ImportPath}}" placeholder="/home/you/Downloads/passwords.csv"></label>
<label><input type="checkbox" name="replace"> {{T "internalpages_passwords.import_replace" "Replace saved passwords that differ"}}</label>
<input type="submit" value="{{T "internalpages_passwords.import" "Import"}}"></form>
<p class="small">{{T "internalpages_passwords.import_delete" "Delete the CSV file after importing: it holds your passwords in plain text."}}</p></div>
<div class="card"><h2>{{T "internalpages_passwords.export_title" "Export passwords"}}</h2>
<p class="warn">{{T "internalpages_passwords.export_warn" "The exported file contains all your passwords in plain text. Anyone or any program that can read it can see them."}}</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="export"><input type="hidden" name="token" value="{{.Token}}">
<label>{{T "internalpages_passwords.save_as" "Save as"}}<br><input type="text" name="path" value="{{.ExportPath}}"></label>
<label><input type="checkbox" name="confirm"> {{T "internalpages_passwords.export_confirm" "I understand that the file is not protected"}}</label>
{{if .Primary}}<p class="small">{{T "internalpages_passwords.will_ask_pp" "You will be asked for your primary password in the browser's prompt under the address bar, never in this page."}}</p>{{end}}
<input type="submit" value="{{T "internalpages_passwords.export" "Export"}}"></form></div>
<div class="card"><h2>{{T "internalpages_passwords.pp_title" "Primary password"}}</h2>
{{if .Primary}}<form action="about:passwords" method="post"><input type="hidden" name="do" value="setpp"><input type="hidden" name="token" value="{{.Token}}">
<label>{{if .Keyring}}{{T "internalpages_passwords.new_pp_remove" "New primary password (empty: remove it)"}}{{else}}{{T "internalpages_passwords.new_pp_remove_keyring" "New primary password (empty: remove it; needs a system keyring)"}}{{end}}<br><input type="password" name="new" autocomplete="new-password"></label>
<label>{{T "internalpages_passwords.confirm" "Confirm"}}<br><input type="password" name="new2" autocomplete="new-password"></label>
<p class="small">{{T "internalpages_passwords.current_pp_prompt" "Your current primary password is asked for in the browser's prompt under the address bar."}}</p>
<input type="submit" value="{{T "internalpages_passwords.change" "Change…"}}"></form>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="lock"><input type="hidden" name="token" value="{{.Token}}"><p><input type="submit" value="{{T "internalpages_passwords.lock_now" "Lock saved passwords now"}}"></p></form>
{{else}}<p class="small">{{if .Keyring}}{{T "internalpages_passwords.pp_about_keyring" "A primary password protects saved passwords with a password you enter once per session, instead of the system keyring ({keyring})." "keyring" .KeyringName}}{{else}}{{T "internalpages_passwords.pp_about" "A primary password protects saved passwords with a password you enter once per session."}}{{end}}</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="setpp"><input type="hidden" name="token" value="{{.Token}}">
<label>{{T "internalpages_passwords.new_pp_min" "New primary password (at least 8 characters)"}}<br><input type="password" name="new" autocomplete="new-password"></label>
<label>{{T "internalpages_passwords.confirm" "Confirm"}}<br><input type="password" name="new2" autocomplete="new-password"></label>
<input type="submit" value="{{T "internalpages_passwords.set_pp" "Set primary password"}}"></form>{{end}}</div>
{{end}}
</main></body></html>{{end}}

{{define "addresses"}}{{template "pwhead" .}}
{{if .NoVault}}<p class="note">{{if .Private}}{{T "internalpages_passwords.addr_no_vault_private" "Addresses are not available in this window (private window: nothing is saved)."}}{{else}}{{T "internalpages_passwords.addr_no_vault" "Addresses are not available in this window."}}{{end}}</p>
{{else if ne .State "open"}}<p class="note">{{T "internalpages_passwords.addr_locked" "Addresses are stored with your saved passwords, which are not available right now."}} <a href="about:passwords">{{T "internalpages_passwords.addr_open_pw" "Open saved passwords"}}</a>.</p>
{{else if .EditAddr}}
<div class="card"><h2>{{if .EditAddr.ID}}{{T "internalpages_passwords.addr_edit" "Edit address"}}{{else}}{{T "internalpages_passwords.addr_add" "Add address"}}{{end}}</h2>
<form action="about:addresses" method="post"><input type="hidden" name="do" value="save"><input type="hidden" name="id" value="{{.EditAddr.ID}}"><input type="hidden" name="token" value="{{.Token}}">
{{range .AddrFields}}<label>{{.Label}}<br>{{if eq .Key "street-address"}}<textarea name="{{.Key}}" rows="3" cols="40">{{.Value}}</textarea>{{else}}<input type="text" name="{{.Key}}" value="{{.Value}}">{{end}}</label>
{{end}}<input type="submit" value="{{T "common.save" "Save"}}"> <a href="about:addresses">{{T "common.cancel" "Cancel"}}</a></form></div>
{{else}}
{{if .Addrs}}<table class="pw"><tr><th>{{T "internalpages_passwords.col_address" "Address"}}</th><th>{{T "internalpages_passwords.col_email" "Email"}}</th><th>{{T "internalpages_passwords.col_phone" "Phone"}}</th><th></th></tr>
{{range .Addrs}}<tr><td>{{.Label}}</td><td>{{.Email}}</td><td>{{.Phone}}</td><td class="act"><a href="{{.EditLink}}">{{T "common.edit" "Edit"}}</a><a href="{{.DelLink}}" class="danger">{{T "common.delete" "Delete"}}</a></td></tr>
{{end}}</table>{{else}}<p class="note">{{T "internalpages_passwords.addr_none" "No saved addresses. Saved addresses are suggested in forms that ask for your name, email, phone or address."}}</p>{{end}}
<p><a href="about:addresses?add=1">{{T "internalpages_passwords.addr_add_link" "Add address…"}}</a></p>
{{end}}
</main></body></html>{{end}}`))

type pwRow struct {
	ID, Origin, Username, Password string
	EditLink, DelLink              htmltemplate.URL
}

type pwNever struct {
	Origin string
	Link   htmltemplate.URL
}

type addrRow struct {
	Label, Email, Phone string
	EditLink, DelLink   htmltemplate.URL
}

type addrField struct{ Key, Label, Value string }

type pwData struct {
	Page            string
	Title, Msg, Err string
	NoVault         bool
	Private         bool
	Linux           bool
	State, StateErr string
	Primary         bool
	PlainUnverified bool // locked: plaintext file while a keyring exists
	KeyMismatch     bool // locked: the keyring returned another key
	Keyring         bool
	KeyringName     string
	ModeText        string
	Pending         bool
	Token           string
	Q               string
	Count           int
	Rows            []pwRow
	Truncated       bool
	Reveal          bool
	Never           []pwNever
	Edit            *vault.Login
	ConfirmDelete   *vault.Login
	ConfirmText     htmltemplate.HTML // the delete question
	ConfirmReset    bool
	ResetLink       htmltemplate.URL
	ImportPath      string
	ExportPath      string
	// addresses
	Addrs      []addrRow
	EditAddr   *vault.Address
	AddrFields []addrField
}

func renderPW(name string, d pwData) string {
	d.Page = name
	if c := d.ConfirmDelete; c != nil {
		d.ConfirmText = markupHTML(i18n.T("internalpages_passwords.confirm_delete", "Delete the saved password for {user} on {site}?", "user", emph(c.Username), "site", emph(c.Origin)))
	}
	var buf bytes.Buffer
	if err := pwTemplates.ExecuteTemplate(&buf, name, d); err != nil {
		return errorPageHTML("about:"+name, err)
	}
	return buf.String()
}

func defaultExportPath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	dir := filepath.Join(home, "Downloads")
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		dir = home
	}
	return filepath.Join(dir, brand.ID+"-passwords.csv")
}

func expandHome(p string) string {
	p = strings.TrimSpace(p)
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~"+string(filepath.Separator)) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

// readImportFile reads a CSV for import: a regular file, bounded.
func readImportFile(path string) ([]byte, error) {
	path = expandHome(path)
	if path == "" || !filepath.IsAbs(path) {
		return nil, errors.New(i18n.T("internalpages_passwords.err_csv_path", "enter the full path of the CSV file"))
	}
	// Stat before Open so a FIFO cannot block the page event loop.
	if pre, err := os.Stat(path); err != nil {
		return nil, err
	} else if !pre.Mode().IsRegular() {
		return nil, errors.New(i18n.T("internalpages_passwords.err_not_regular", "not a regular file"))
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, errors.New(i18n.T("internalpages_passwords.err_not_regular", "not a regular file"))
	}
	if st.Size() > vault.MaxCSVBytes {
		return nil, errors.New(i18n.T("internalpages_passwords.err_too_large", "the file is too large"))
	}
	buf := make([]byte, st.Size()+1)
	n, _ := f.Read(buf)
	total := n
	for total < len(buf) && n > 0 {
		n, _ = f.Read(buf[total:])
		total += n
	}
	if total > int(st.Size()) {
		return nil, errors.New(i18n.T("internalpages_passwords.err_changed", "the file changed while reading"))
	}
	return buf[:total], nil
}

// writeExportFile creates path (never overwriting: O_EXCL, no symlink
// following for the final component) with mode 0600.
func writeExportFile(path string, v *vault.Vault) (int, error) {
	path = expandHome(path)
	if path == "" || !filepath.IsAbs(path) {
		return 0, errors.New(i18n.T("internalpages_passwords.err_export_path", "enter the full path of the file to create"))
	}
	if !strings.EqualFold(filepath.Ext(path), ".csv") {
		return 0, errors.New(i18n.T("internalpages_passwords.err_csv_ext", "the file name must end in .csv"))
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return 0, errors.New(i18n.T("internalpages_passwords.err_exists", "the file already exists; choose another name"))
		}
		return 0, err
	}
	n, err := v.ExportCSV(f)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return n, err
}

func pwLink(page string, kv ...string) htmltemplate.URL {
	q := url.Values{}
	for i := 0; i+1 < len(kv); i += 2 {
		q.Set(kv[i], kv[i+1])
	}
	return htmltemplate.URL("about:" + page + "?" + q.Encode())
}

func (p *Page) passwordsPage(q, form url.Values, tokenOK, grantTokenOK func(url.Values) bool) string {
	d := pwData{Title: i18n.T("internalpages_passwords.title", "Passwords"), Linux: runtime.GOOS != "windows" && runtime.GOOS != "darwin"}
	v := p.cfg.Vault
	if v == nil {
		d.NoVault = true
		d.Private = p.cfg.Profile != nil && p.cfg.Profile.InMemory()
		return renderPW("passwords", d)
	}
	st, _ := v.State()
	if st == vault.StateDisabled {
		d.NoVault, d.Private = true, true
		return renderPW("passwords", d)
	}
	d.Q = strings.TrimSpace(q.Get("q"))
	if f := form.Get("q"); f != "" {
		d.Q = strings.TrimSpace(f)
	}
	if len(d.Q) > 256 {
		d.Q = d.Q[:256]
	}
	d.ImportPath = strings.TrimSpace(form.Get("path"))
	d.ExportPath = defaultExportPath()
	expired := i18n.T("internalpages_passwords.expired", "This form has expired; please try again.")

	// POST actions
	if do := form.Get("do"); do != "" {
		if !tokenOK(form) {
			d.Err = expired
		} else {
			d.Msg, d.Err = p.passwordsAction(v, do, form, &d)
		}
	}
	// GET actions (links with a token)
	switch {
	case q.Get("edit") != "":
		if !tokenOK(q) {
			d.Err = expired
		} else if l, ok := v.Login(q.Get("edit")); ok {
			d.Edit = &l
		}
	case q.Get("delete") != "":
		if !tokenOK(q) {
			d.Err = expired
		} else if l, ok := v.Login(q.Get("delete")); ok {
			d.ConfirmDelete = &l
		}
	case q.Get("grant") != "":
		p.vpGrant(q, grantTokenOK, &d) // vaultprompt.go: result of the primary-password prompt
	case q.Get("unblock") != "":
		if !tokenOK(q) {
			d.Err = expired
		} else if err := v.Unblock(q.Get("unblock")); err != nil {
			d.Err = i18n.T("internalpages_passwords.unblock_failed", "Could not change the list: {err}", "err", err.Error())
		} else {
			d.Msg = i18n.T("internalpages_passwords.unblocked", "Passwords for {site} can be saved again.", "site", q.Get("unblock"))
		}
	case q.Get("reset") != "":
		if !tokenOK(q) {
			d.Err = expired
		} else {
			d.ConfirmReset = true
		}
	}

	st, stErr := v.State()
	d.State = st.String()
	if stErr != nil && st != vault.StateOpen {
		d.StateErr = stErr.Error()
	}
	d.Primary = v.HasPrimaryPassword()
	d.PlainUnverified = st == vault.StateLocked && errors.Is(stErr, vault.ErrPlainUnverified)
	d.KeyMismatch = st == vault.StateLocked && errors.Is(stErr, vault.ErrKeyMismatch)
	d.Keyring = v.HasKeyring()
	d.KeyringName = v.KeyringName()
	d.Pending = v.HasPending()
	switch v.Mode() {
	case vault.ModePrimary:
		d.ModeText = i18n.T("internalpages_passwords.mode_pp", "your primary password")
	case vault.ModePlain:
		d.ModeText = i18n.T("internalpages_passwords.mode_plain", "file permissions only (not encrypted)")
	default:
		if d.Keyring {
			d.ModeText = i18n.T("internalpages_passwords.mode_keyring", "the system keyring ({keyring})", "keyring", d.KeyringName)
		} else {
			d.ModeText = i18n.T("internalpages_passwords.mode_none", "nothing yet")
		}
	}
	d.Token = newActionToken()
	d.ResetLink = pwLink("passwords", "reset", "1", "token", d.Token)
	if st != vault.StateOpen {
		return renderPW("passwords", d)
	}
	all := v.Logins()
	d.Count = len(all)
	needle := strings.ToLower(d.Q)
	for _, l := range all {
		if needle != "" && !strings.Contains(strings.ToLower(l.Origin+" "+l.Username), needle) {
			continue
		}
		if len(d.Rows) >= maxPasswordRows {
			d.Truncated = true
			break
		}
		d.Rows = append(d.Rows, pwRow{ID: l.ID, Origin: l.Origin, Username: l.Username, Password: l.Password,
			EditLink: pwLink("passwords", "edit", l.ID, "token", d.Token),
			DelLink:  pwLink("passwords", "delete", l.ID, "token", d.Token)})
	}
	for _, o := range v.NeverList() {
		d.Never = append(d.Never, pwNever{Origin: o, Link: pwLink("passwords", "unblock", o, "token", d.Token)})
	}
	if !d.Reveal {
		for i := range d.Rows {
			d.Rows[i].Password = "" // never in the page unless revealed
		}
	}
	return renderPW("passwords", d)
}

// passwordsAction runs a verified POST action; it returns a message or
// an error text.
func (p *Page) passwordsAction(v *vault.Vault, do string, f url.Values, d *pwData) (msg, errText string) {
	fail := func(prefix string, err error) (string, string) {
		if errors.Is(err, vault.ErrWrongPassword) {
			return "", i18n.T("internalpages_passwords.wrong_pp", "Wrong primary password.")
		}
		return "", i18n.T("internalpages_passwords.fail", "{what}: {err}", "what", prefix, "err", err.Error())
	}
	// vaultprompt.go: the primary password goes into the browser's prompt
	if m, e, ok := p.vpAction(v, do, f, d); ok {
		return m, e
	}
	switch do {
	case "unlock":
		if err := v.Unlock(f.Get("pp")); err != nil {
			return fail(i18n.T("internalpages_passwords.f_unlock", "Could not unlock"), err)
		}
		p.afVaultChanged()
		return i18n.T("internalpages_passwords.unlocked", "Saved passwords unlocked."), ""
	case "retry":
		// asks the keyring again (bounded by the vault's keyring
		// timeout; no vault lock is held meanwhile)
		if err := v.Retry(); err != nil {
			return fail(i18n.T("internalpages_passwords.f_still_locked", "Saved passwords are still locked"), err)
		}
		p.afVaultChanged()
		return i18n.T("internalpages_passwords.opened", "Saved passwords opened."), ""
	case "protect-plain":
		if f.Get("confirm") != "on" {
			return "", i18n.T("internalpages_passwords.tick_keep", "Tick the confirmation to keep this file.")
		}
		if err := v.ProtectPlaintext(); err != nil {
			return fail(i18n.T("internalpages_passwords.f_not_changed", "Not changed"), err)
		}
		p.afVaultChanged()
		return i18n.T("internalpages_passwords.now_keyring", "Saved passwords are now protected by the system keyring. Check the list and delete any password you do not recognise."), ""
	case "lock":
		v.Lock()
		p.afVaultChanged()
		return i18n.T("internalpages_passwords.locked", "Saved passwords locked."), ""
	case "setup-pp", "setpp":
		if f.Get("new") != f.Get("new2") {
			return "", i18n.T("internalpages_passwords.no_match", "The new passwords do not match.")
		}
		if err := v.SetPrimaryPassword(f.Get("old"), f.Get("new")); err != nil {
			return fail(i18n.T("internalpages_passwords.f_pp_not_changed", "Primary password not changed"), err)
		}
		p.afVaultChanged()
		if f.Get("new") == "" {
			return i18n.T("internalpages_passwords.pp_removed", "Primary password removed; saved passwords are protected by the system keyring."), ""
		}
		return i18n.T("internalpages_passwords.pp_set", "Primary password set."), ""
	case "plaintext":
		if f.Get("confirm") != "on" {
			return "", i18n.T("internalpages_passwords.tick_plain", "Tick the confirmation to store passwords without encryption.")
		}
		if err := v.UsePlaintext(); err != nil {
			return fail(i18n.T("internalpages_passwords.f_setup", "Could not set up storage"), err)
		}
		p.afVaultChanged()
		return i18n.T("internalpages_passwords.plain_done", "Passwords will be stored without encryption."), ""
	case "reveal":
		if f.Get("confirm") != "on" {
			return "", i18n.T("internalpages_passwords.tick_show", "Tick the confirmation to show passwords.")
		}
		if err := v.CheckPrimaryPassword(f.Get("pp")); err != nil {
			return fail(i18n.T("internalpages_passwords.f_not_shown", "Passwords not shown"), err)
		}
		d.Reveal = true
		return "", ""
	case "edit":
		l, ok := v.Login(f.Get("id"))
		if !ok {
			return "", i18n.T("internalpages_passwords.gone", "That password no longer exists.")
		}
		pw := f.Get("password")
		if pw == "" {
			pw = l.Password
		}
		if err := v.UpdateLogin(l.ID, f.Get("username"), pw); err != nil {
			return fail(i18n.T("internalpages_passwords.f_not_saved", "Not saved"), err)
		}
		p.afVaultChanged()
		return i18n.T("common.saved", "Saved."), ""
	case "delete":
		if err := v.DeleteLogin(f.Get("id")); err != nil {
			return fail(i18n.T("internalpages_passwords.f_not_deleted", "Not deleted"), err)
		}
		p.afVaultChanged()
		return i18n.T("internalpages_passwords.deleted", "Password deleted."), ""
	case "add":
		o, ok := vault.NormalizeOrigin(f.Get("origin"))
		if !ok {
			if o2, ok2 := vault.NormalizeOrigin("https://" + strings.TrimSpace(f.Get("origin"))); ok2 && !strings.Contains(f.Get("origin"), "://") {
				o, ok = o2, true
			}
		}
		if !ok {
			return "", i18n.T("internalpages_passwords.need_site", "Enter a site address such as https://example.com.")
		}
		if f.Get("password") == "" {
			return "", i18n.T("internalpages_passwords.need_password", "Enter a password.")
		}
		if err := v.SaveLogin(o, f.Get("username"), f.Get("password"), false); err != nil {
			return fail(i18n.T("internalpages_passwords.f_not_saved", "Not saved"), err)
		}
		p.afVaultChanged()
		return i18n.T("internalpages_passwords.saved_for", "Password saved for {site}.", "site", o), ""
	case "import":
		data, err := readImportFile(f.Get("path"))
		if err != nil {
			return fail(i18n.T("internalpages_passwords.f_import", "Import failed"), err)
		}
		res, err := v.ImportCSV(data, f.Get("replace") == "on")
		for i := range data {
			data[i] = 0
		}
		if err != nil {
			return fail(i18n.T("internalpages_passwords.f_import", "Import failed"), err)
		}
		p.afVaultChanged()
		d.ImportPath = ""
		m := i18n.T("internalpages_passwords.imported", "Imported {n, plural, one {# password} other {# passwords}}", "n", res.Added)
		if res.Updated > 0 {
			m += i18n.T("internalpages_passwords.imported_replaced", ", replaced {n}", "n", res.Updated)
		}
		if res.Unchanged > 0 {
			m += i18n.T("internalpages_passwords.imported_unchanged", ", {n} already saved", "n", res.Unchanged)
		}
		if res.Conflicts > 0 {
			m += i18n.T("internalpages_passwords.imported_conflicts", ", kept {n, plural, one {# saved password} other {# saved passwords}} that differ (tick \"Replace\" to overwrite)", "n", res.Conflicts)
		}
		m += "."
		e := ""
		if res.Skipped > 0 {
			e = i18n.T("internalpages_passwords.rows_skipped", "{n, plural, one {# row skipped} other {# rows skipped}}", "n", res.Skipped)
			for i, re := range res.Errors {
				if i >= 5 {
					e += ", …"
					break
				}
				e += i18n.T("internalpages_passwords.row_error", "; line {line}: {reason}", "line", i18n.Raw(strconv.Itoa(re.Row)), "reason", re.Reason)
			}
			e += "."
		}
		return m, e
	case "export":
		if f.Get("confirm") != "on" {
			return "", i18n.T("internalpages_passwords.tick_export", "Tick the confirmation to export.")
		}
		if err := v.CheckPrimaryPassword(f.Get("pp")); err != nil {
			return fail(i18n.T("internalpages_passwords.f_not_exported", "Not exported"), err)
		}
		n, err := writeExportFile(f.Get("path"), v)
		if err != nil {
			return fail(i18n.T("internalpages_passwords.f_export", "Export failed"), err)
		}
		return i18n.T("internalpages_passwords.exported", "Exported {n, plural, one {# password} other {# passwords}} to {path} at {time}. Delete the file when you no longer need it.", "n", n, "path", expandHome(f.Get("path")), "time", i18n.Time(time.Now())), ""
	case "reset":
		if err := v.Reset(); err != nil {
			return fail(i18n.T("internalpages_passwords.f_reset", "Reset failed"), err)
		}
		p.afVaultChanged()
		return i18n.T("internalpages_passwords.reset_done", "Saved passwords were reset."), ""
	}
	return "", ""
}

// afVaultChanged refreshes the key icon after a vault change made on an
// internal page (other tabs learn through the UI's vault subscription).
func (p *Page) afVaultChanged() {
	p.af.sentOnce = false
}

func (p *Page) addressesPage(q, form url.Values, tokenOK func(url.Values) bool) string {
	d := pwData{Title: i18n.T("internalpages_passwords.addr_title", "Addresses")}
	v := p.cfg.Vault
	if v == nil {
		d.NoVault = true
		d.Private = p.cfg.Profile != nil && p.cfg.Profile.InMemory()
		return renderPW("addresses", d)
	}
	st, _ := v.State()
	if st == vault.StateDisabled {
		d.NoVault, d.Private = true, true
		return renderPW("addresses", d)
	}
	expired := i18n.T("internalpages_passwords.expired", "This form has expired; please try again.")
	switch form.Get("do") {
	case "save":
		if !tokenOK(form) {
			d.Err = expired
			break
		}
		var a vault.Address
		a.ID = form.Get("id")
		for _, fd := range vault.AddressFields {
			a.Set(fd.Key, strings.ReplaceAll(form.Get(fd.Key), "\r\n", "\n"))
		}
		if _, err := v.SaveAddress(a); err != nil {
			d.Err = i18n.T("internalpages_passwords.addr_not_saved", "Not saved: {err}", "err", err.Error())
		} else {
			d.Msg = i18n.T("internalpages_passwords.addr_saved", "Address saved.")
		}
	}
	switch {
	case q.Get("delete") != "":
		if !tokenOK(q) {
			d.Err = expired
		} else if err := v.DeleteAddress(q.Get("delete")); err == nil {
			d.Msg = i18n.T("internalpages_passwords.addr_deleted", "Address deleted.")
		}
	case q.Get("edit") != "":
		if a, ok := v.Address(q.Get("edit")); ok {
			d.EditAddr = &a
		}
	case q.Get("add") != "":
		d.EditAddr = &vault.Address{}
	}
	st, _ = v.State()
	d.State = st.String()
	d.Token = newActionToken()
	if d.EditAddr != nil {
		for _, fd := range vault.AddressFields {
			d.AddrFields = append(d.AddrFields, addrField{Key: fd.Key, Label: addrFieldLabel(fd.Key, fd.Label), Value: d.EditAddr.Get(fd.Key)})
		}
		return renderPW("addresses", d)
	}
	if st == vault.StateOpen {
		for _, a := range v.Addresses() {
			d.Addrs = append(d.Addrs, addrRow{Label: a.Label(), Email: a.Email, Phone: a.Phone,
				EditLink: pwLink("addresses", "edit", a.ID),
				DelLink:  pwLink("addresses", "delete", a.ID, "token", d.Token)})
		}
	}
	return renderPW("addresses", d)
}

// addrFieldLabel is the label of address field key in the UI language
// (label: the vault's English label).
func addrFieldLabel(key, label string) string {
	switch key {
	case "given-name":
		return i18n.T("internalpages_passwords.f_given_name", "First name")
	case "additional-name":
		return i18n.T("internalpages_passwords.f_middle_name", "Middle name")
	case "family-name":
		return i18n.T("internalpages_passwords.f_family_name", "Last name")
	case "organization":
		return i18n.T("internalpages_passwords.f_organization", "Organization")
	case "street-address":
		return i18n.T("internalpages_passwords.f_street", "Street address")
	case "address-level2":
		return i18n.T("internalpages_passwords.f_city", "City")
	case "address-level1":
		return i18n.T("internalpages_passwords.f_region", "State / province / region")
	case "postal-code":
		return i18n.T("internalpages_passwords.f_postal", "Postal code")
	case "country":
		return i18n.T("internalpages_passwords.f_country", "Country")
	case "email":
		return i18n.T("internalpages_passwords.col_email", "Email")
	case "tel":
		return i18n.T("internalpages_passwords.col_phone", "Phone")
	}
	return label
}

// --- about:settings section -------------------------------------------------

var autofillSettingsTemplate = htmltemplate.Must(htmltemplate.New("s-autofill").Funcs(i18n.Funcs()).Parse(`<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}
<div class="opt"><span class="lab">{{T "internalpages_passwords.set_offer" "Offer to save passwords"}}<div class="desc">{{T "internalpages_passwords.set_offer_desc" "Ask to save passwords you type into sign-in forms. Saved passwords are suggested when you click a sign-in field."}}</div></span><input type="checkbox" name="save"{{if .Save}} checked{{end}}></div>
<div class="opt"><span class="lab">{{T "internalpages_passwords.set_addr" "Save and fill addresses"}}<div class="desc">{{T "internalpages_passwords.set_addr_desc" "Suggest saved names, emails, phone numbers and addresses in forms."}}</div></span><input type="checkbox" name="addr"{{if .Addr}} checked{{end}}></div>
</form>
<p class="note"><a href="about:passwords">{{T "internalpages_passwords.manage_pw" "Manage passwords"}}</a> · <a href="about:passkeys">{{T "internalpages_passwords.manage_pk" "Manage passkeys"}}</a> · <a href="about:addresses">{{T "internalpages_passwords.manage_addr" "Manage addresses"}}</a></p>`))

func autofillSettingsSection() SettingsSection {
	return SettingsSection{ID: "autofill", Title: "Autofill and passwords", TitleMsg: i18n.M("internalpages_passwords.section_title", "Autofill and passwords"), Order: 280,
		Render: func(c *SettingsContext) htmltemplate.HTML {
			pr := c.Prefs.Get()
			var buf bytes.Buffer
			if err := autofillSettingsTemplate.Execute(&buf, map[string]any{"C": c, "Save": pr.OfferSavePasswords, "Addr": pr.AutofillAddresses}); err != nil {
				return ""
			}
			return htmltemplate.HTML(buf.String())
		},
		Action: func(c *SettingsContext, f url.Values) string {
			err := c.Prefs.Update(func(p *profile.Prefs) {
				p.OfferSavePasswords = f.Get("save") == "on"
				p.AutofillAddresses = f.Get("addr") == "on"
			})
			if err != nil {
				return i18n.T("internalpages_passwords.set_save_failed", "Could not save the settings: {err}", "err", err.Error())
			}
			return i18n.T("common.saved", "Saved.")
		}}
}

func init() { RegisterSettingsSection(autofillSettingsSection()) }
