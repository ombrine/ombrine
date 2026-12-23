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
// enters the primary password (OS authentication is not available).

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
	tokenOK := func(v url.Values) bool { return trusted && consumeActionToken(v.Get("token")) }
	if aboutName(u) == "addresses" {
		return p.addressesPage(q, form, tokenOK), true
	}
	return p.passwordsPage(q, form, tokenOK), true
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

var pwTemplates = htmltemplate.Must(htmltemplate.New("pw").Parse(`{{define "pwhead"}}<!DOCTYPE html>
<html><head><meta charset="utf-8"><title>{{.Title}}</title><style>` + internalCSS + pwCSS + `</style></head><body>
<header><h1>{{.Title}}</h1><nav><a href="about:passwords">Passwords</a><a href="about:addresses">Addresses</a><a href="about:settings#autofill">Settings</a><a href="about:history">History</a></nav></header>
<main>
{{if .Msg}}<p class="msg">{{.Msg}}</p>{{end}}{{if .Err}}<p class="warn">{{.Err}}</p>{{end}}{{end}}

{{define "passwords"}}{{template "pwhead" .}}
{{if .NoVault}}<p class="note">Saved passwords are not available in this window{{if .Private}} (private window: nothing is saved){{end}}.</p>
{{else if eq .State "needs-setup"}}
<div class="card"><h2>Protect your saved passwords</h2>
<p>No system keyring was found{{if .Linux}} (a Secret Service provider such as GNOME Keyring, KWallet or KeePassXC){{end}}. Choose how saved passwords are protected:</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="setup-pp"><input type="hidden" name="token" value="{{.Token}}">
<p><b>Use a primary password</b> (recommended). You will enter it once per session to unlock saved passwords. It cannot be recovered if you forget it.</p>
<label>Primary password (at least 8 characters)<br><input type="password" name="new" autocomplete="new-password"></label>
<label>Confirm<br><input type="password" name="new2" autocomplete="new-password"></label>
<input type="submit" value="Set primary password"></form>
<hr><form action="about:passwords" method="post"><input type="hidden" name="do" value="plaintext"><input type="hidden" name="token" value="{{.Token}}">
<p><b>Store without encryption.</b> Passwords are kept in the profile directory protected only by file permissions: any program running as you can read them.</p>
<label><input type="checkbox" name="confirm"> I understand that my passwords will not be encrypted</label>
<input type="submit" value="Store without encryption"></form></div>
{{if .Pending}}<p class="note">A password you chose to save is waiting until you decide.</p>{{end}}
{{else if eq .State "locked"}}
{{if .Primary}}<div class="card"><h2>Saved passwords are locked</h2>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="unlock"><input type="hidden" name="token" value="{{.Token}}">
<label>Primary password<br><input type="password" name="pp" autocomplete="current-password"></label>
<input type="submit" value="Unlock"></form></div>
{{else if .PlainUnverified}}<div class="warn"><p><b>The saved password file is not encrypted</b>, although a system keyring ({{.KeyringName}}) is available. Storing without encryption is only offered when there is no keyring, so another program may have replaced the file.</p>
<p>If you chose "Store without encryption" earlier, encrypt the file with the keyring now, then check the saved passwords and delete any you do not recognise. Otherwise reset saved passwords.</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="protect-plain"><input type="hidden" name="token" value="{{.Token}}">
<label><input type="checkbox" name="confirm"> These are my saved passwords</label>
<input type="submit" value="Encrypt with the system keyring"></form></div>
{{else}}<div class="warn"><p><b>Saved passwords cannot be opened:</b> {{if .KeyMismatch}}the system keyring returned a different key for them (a duplicate or restored keyring entry, or another program answering for the keyring). The file itself is not damaged.{{else}}the system keyring is not available or refused access.{{end}}</p><p class="small">{{.StateErr}}</p>
<p>They are kept unchanged; unlock your keyring{{if .Keyring}} and try again{{else}} and restart the browser{{end}}.</p>
{{if .Keyring}}<form action="about:passwords" method="post"><input type="hidden" name="do" value="retry"><input type="hidden" name="token" value="{{.Token}}"><input type="submit" value="Try again"></form>{{end}}</div>{{end}}
<p class="small"><a href="{{.ResetLink}}" class="danger">Forgot the primary password or lost the keyring? Reset saved passwords…</a></p>
{{else if eq .State "broken"}}
<div class="warn"><p><b>The saved password file is damaged or was modified</b> and cannot be used. Nothing is written to it.</p><p class="small">{{.StateErr}}</p>
<p><a href="{{.ResetLink}}" class="danger">Reset saved passwords…</a> (a copy of the damaged file is kept next to it)</p></div>
{{else if .ConfirmReset}}
<div class="warn"><p><b>Delete all saved passwords, never-save sites and addresses?</b> The current file is copied to passwords.vault.bad first.</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="reset"><input type="hidden" name="token" value="{{.Token}}"><input type="submit" value="Reset"> <a href="about:passwords">Cancel</a></form></div>
{{else if .ConfirmDelete}}
<div class="warn"><p>Delete the saved password for <b>{{.ConfirmDelete.Username}}</b> on <b>{{.ConfirmDelete.Origin}}</b>?</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="delete"><input type="hidden" name="id" value="{{.ConfirmDelete.ID}}"><input type="hidden" name="token" value="{{.Token}}"><input type="submit" value="Delete"> <a href="about:passwords">Cancel</a></form></div>
{{else if .Edit}}
<div class="card"><h2>Edit password for {{.Edit.Origin}}</h2>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="edit"><input type="hidden" name="id" value="{{.Edit.ID}}"><input type="hidden" name="token" value="{{.Token}}">
<label>Username<br><input type="text" name="username" value="{{.Edit.Username}}"></label>
<label>New password (empty: keep the current one)<br><input type="password" name="password" autocomplete="off"></label>
<input type="submit" value="Save"> <a href="about:passwords">Cancel</a></form></div>
{{else}}
<form action="about:passwords" method="get"><input type="text" name="q" value="{{.Q}}" placeholder="Search passwords"> <input type="submit" value="Search"></form>
<p class="note">{{.Count}} saved password{{if ne .Count 1}}s{{end}}{{if .Q}} ({{len .Rows}} matching){{end}} · protected by {{.ModeText}}</p>
{{if .Rows}}<table class="pw"><tr><th>Site</th><th>Username</th><th>Password</th><th></th></tr>
{{range .Rows}}<tr><td class="site">{{.Origin}}</td><td>{{.Username}}</td><td class="secret">{{if $.Reveal}}{{.Password}}{{else}}••••••••{{end}}</td><td class="act"><a href="{{.EditLink}}">Edit</a><a href="{{.DelLink}}" class="danger">Delete</a></td></tr>
{{end}}</table>{{if .Truncated}}<p class="note">Only the first {{len .Rows}} are shown; search to narrow the list.</p>{{end}}
{{if not .Reveal}}<div class="card"><h2>Show passwords</h2>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="reveal"><input type="hidden" name="q" value="{{.Q}}"><input type="hidden" name="token" value="{{.Token}}">
{{if .Primary}}<label>Primary password<br><input type="password" name="pp" autocomplete="current-password"></label>{{end}}
<label><input type="checkbox" name="confirm"> Show my saved passwords on this screen</label>
<input type="submit" value="Show passwords"></form></div>{{else}}<p class="note">Passwords are shown on this page only: <a href="about:passwords">hide them</a>.</p>{{end}}
{{end}}
<div class="card"><h2>Add a password</h2>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="add"><input type="hidden" name="token" value="{{.Token}}">
<label>Site (https://example.com)<br><input type="text" name="origin"></label>
<label>Username<br><input type="text" name="username" autocomplete="off"></label>
<label>Password<br><input type="password" name="password" autocomplete="off"></label>
<input type="submit" value="Save"></form></div>
{{if .Never}}<div class="card"><h2>Never saved</h2><table class="pw">{{range .Never}}<tr><td class="site">{{.Origin}}</td><td class="act"><a href="{{.Link}}">Remove</a></td></tr>{{end}}</table></div>{{end}}
<div class="card"><h2>Import passwords</h2>
<p class="small">A CSV file in Chrome's format (name,url,username,password,note); Firefox and most password managers export it too.</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="import"><input type="hidden" name="token" value="{{.Token}}">
<label>File<br><input type="text" name="path" value="{{.ImportPath}}" placeholder="/home/you/Downloads/passwords.csv"></label>
<label><input type="checkbox" name="replace"> Replace saved passwords that differ</label>
<input type="submit" value="Import"></form>
<p class="small">Delete the CSV file after importing: it holds your passwords in plain text.</p></div>
<div class="card"><h2>Export passwords</h2>
<p class="warn">The exported file contains all your passwords in plain text. Anyone or any program that can read it can see them.</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="export"><input type="hidden" name="token" value="{{.Token}}">
<label>Save as<br><input type="text" name="path" value="{{.ExportPath}}"></label>
{{if .Primary}}<label>Primary password<br><input type="password" name="pp" autocomplete="current-password"></label>{{end}}
<label><input type="checkbox" name="confirm"> I understand that the file is not protected</label>
<input type="submit" value="Export"></form></div>
<div class="card"><h2>Primary password</h2>
{{if .Primary}}<form action="about:passwords" method="post"><input type="hidden" name="do" value="setpp"><input type="hidden" name="token" value="{{.Token}}">
<label>Current primary password<br><input type="password" name="old" autocomplete="current-password"></label>
<label>New primary password (empty: remove it{{if not .Keyring}}; needs a system keyring{{end}})<br><input type="password" name="new" autocomplete="new-password"></label>
<label>Confirm<br><input type="password" name="new2" autocomplete="new-password"></label>
<input type="submit" value="Change"></form>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="lock"><input type="hidden" name="token" value="{{.Token}}"><p><input type="submit" value="Lock saved passwords now"></p></form>
{{else}}<p class="small">A primary password protects saved passwords with a password you enter once per session{{if .Keyring}}, instead of the system keyring ({{.KeyringName}}){{end}}.</p>
<form action="about:passwords" method="post"><input type="hidden" name="do" value="setpp"><input type="hidden" name="token" value="{{.Token}}">
<label>New primary password (at least 8 characters)<br><input type="password" name="new" autocomplete="new-password"></label>
<label>Confirm<br><input type="password" name="new2" autocomplete="new-password"></label>
<input type="submit" value="Set primary password"></form>{{end}}</div>
{{end}}
</main></body></html>{{end}}

{{define "addresses"}}{{template "pwhead" .}}
{{if .NoVault}}<p class="note">Addresses are not available in this window{{if .Private}} (private window: nothing is saved){{end}}.</p>
{{else if ne .State "open"}}<p class="note">Addresses are stored with your saved passwords, which are not available right now. <a href="about:passwords">Open saved passwords</a>.</p>
{{else if .EditAddr}}
<div class="card"><h2>{{if .EditAddr.ID}}Edit address{{else}}Add address{{end}}</h2>
<form action="about:addresses" method="post"><input type="hidden" name="do" value="save"><input type="hidden" name="id" value="{{.EditAddr.ID}}"><input type="hidden" name="token" value="{{.Token}}">
{{range .AddrFields}}<label>{{.Label}}<br>{{if eq .Key "street-address"}}<textarea name="{{.Key}}" rows="3" cols="40">{{.Value}}</textarea>{{else}}<input type="text" name="{{.Key}}" value="{{.Value}}">{{end}}</label>
{{end}}<input type="submit" value="Save"> <a href="about:addresses">Cancel</a></form></div>
{{else}}
{{if .Addrs}}<table class="pw"><tr><th>Address</th><th>Email</th><th>Phone</th><th></th></tr>
{{range .Addrs}}<tr><td>{{.Label}}</td><td>{{.Email}}</td><td>{{.Phone}}</td><td class="act"><a href="{{.EditLink}}">Edit</a><a href="{{.DelLink}}" class="danger">Delete</a></td></tr>
{{end}}</table>{{else}}<p class="note">No saved addresses. Saved addresses are suggested in forms that ask for your name, email, phone or address.</p>{{end}}
<p><a href="about:addresses?add=1">Add address…</a></p>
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
	return filepath.Join(dir, "browser-go-passwords.csv")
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
		return nil, errors.New("enter the full path of the CSV file")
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
		return nil, errors.New("not a regular file")
	}
	if st.Size() > vault.MaxCSVBytes {
		return nil, errors.New("the file is too large")
	}
	buf := make([]byte, st.Size()+1)
	n, _ := f.Read(buf)
	total := n
	for total < len(buf) && n > 0 {
		n, _ = f.Read(buf[total:])
		total += n
	}
	if total > int(st.Size()) {
		return nil, errors.New("the file changed while reading")
	}
	return buf[:total], nil
}

// writeExportFile creates path (never overwriting: O_EXCL, no symlink
// following for the final component) with mode 0600.
func writeExportFile(path string, v *vault.Vault) (int, error) {
	path = expandHome(path)
	if path == "" || !filepath.IsAbs(path) {
		return 0, errors.New("enter the full path of the file to create")
	}
	if !strings.EqualFold(filepath.Ext(path), ".csv") {
		return 0, errors.New("the file name must end in .csv")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return 0, errors.New("the file already exists; choose another name")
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

func (p *Page) passwordsPage(q, form url.Values, tokenOK func(url.Values) bool) string {
	d := pwData{Title: "Passwords", Linux: runtime.GOOS != "windows" && runtime.GOOS != "darwin"}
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
	expired := "This form has expired; please try again."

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
	case q.Get("unblock") != "":
		if !tokenOK(q) {
			d.Err = expired
		} else if err := v.Unblock(q.Get("unblock")); err != nil {
			d.Err = "Could not change the list: " + err.Error()
		} else {
			d.Msg = "Passwords for " + q.Get("unblock") + " can be saved again."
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
		d.ModeText = "your primary password"
	case vault.ModePlain:
		d.ModeText = "file permissions only (not encrypted)"
	default:
		if d.Keyring {
			d.ModeText = "the system keyring (" + d.KeyringName + ")"
		} else {
			d.ModeText = "nothing yet"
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
			return "", "Wrong primary password."
		}
		return "", prefix + ": " + err.Error()
	}
	switch do {
	case "unlock":
		if err := v.Unlock(f.Get("pp")); err != nil {
			return fail("Could not unlock", err)
		}
		p.afVaultChanged()
		return "Saved passwords unlocked.", ""
	case "retry":
		// asks the keyring again (bounded by the vault's keyring
		// timeout; no vault lock is held meanwhile)
		if err := v.Retry(); err != nil {
			return fail("Saved passwords are still locked", err)
		}
		p.afVaultChanged()
		return "Saved passwords opened.", ""
	case "protect-plain":
		if f.Get("confirm") != "on" {
			return "", "Tick the confirmation to keep this file."
		}
		if err := v.ProtectPlaintext(); err != nil {
			return fail("Not changed", err)
		}
		p.afVaultChanged()
		return "Saved passwords are now protected by the system keyring. Check the list and delete any password you do not recognise.", ""
	case "lock":
		v.Lock()
		p.afVaultChanged()
		return "Saved passwords locked.", ""
	case "setup-pp", "setpp":
		if f.Get("new") != f.Get("new2") {
			return "", "The new passwords do not match."
		}
		if err := v.SetPrimaryPassword(f.Get("old"), f.Get("new")); err != nil {
			return fail("Primary password not changed", err)
		}
		p.afVaultChanged()
		if f.Get("new") == "" {
			return "Primary password removed; saved passwords are protected by the system keyring.", ""
		}
		return "Primary password set.", ""
	case "plaintext":
		if f.Get("confirm") != "on" {
			return "", "Tick the confirmation to store passwords without encryption."
		}
		if err := v.UsePlaintext(); err != nil {
			return fail("Could not set up storage", err)
		}
		p.afVaultChanged()
		return "Passwords will be stored without encryption.", ""
	case "reveal":
		if f.Get("confirm") != "on" {
			return "", "Tick the confirmation to show passwords."
		}
		if err := v.CheckPrimaryPassword(f.Get("pp")); err != nil {
			return fail("Passwords not shown", err)
		}
		d.Reveal = true
		return "", ""
	case "edit":
		l, ok := v.Login(f.Get("id"))
		if !ok {
			return "", "That password no longer exists."
		}
		pw := f.Get("password")
		if pw == "" {
			pw = l.Password
		}
		if err := v.UpdateLogin(l.ID, f.Get("username"), pw); err != nil {
			return fail("Not saved", err)
		}
		p.afVaultChanged()
		return "Saved.", ""
	case "delete":
		if err := v.DeleteLogin(f.Get("id")); err != nil {
			return fail("Not deleted", err)
		}
		p.afVaultChanged()
		return "Password deleted.", ""
	case "add":
		o, ok := vault.NormalizeOrigin(f.Get("origin"))
		if !ok {
			if o2, ok2 := vault.NormalizeOrigin("https://" + strings.TrimSpace(f.Get("origin"))); ok2 && !strings.Contains(f.Get("origin"), "://") {
				o, ok = o2, true
			}
		}
		if !ok {
			return "", "Enter a site address such as https://example.com."
		}
		if f.Get("password") == "" {
			return "", "Enter a password."
		}
		if err := v.SaveLogin(o, f.Get("username"), f.Get("password"), false); err != nil {
			return fail("Not saved", err)
		}
		p.afVaultChanged()
		return "Password saved for " + o + ".", ""
	case "import":
		data, err := readImportFile(f.Get("path"))
		if err != nil {
			return fail("Import failed", err)
		}
		res, err := v.ImportCSV(data, f.Get("replace") == "on")
		for i := range data {
			data[i] = 0
		}
		if err != nil {
			return fail("Import failed", err)
		}
		p.afVaultChanged()
		d.ImportPath = ""
		m := "Imported " + strconv.Itoa(res.Added) + " password(s)"
		if res.Updated > 0 {
			m += ", replaced " + strconv.Itoa(res.Updated)
		}
		if res.Unchanged > 0 {
			m += ", " + strconv.Itoa(res.Unchanged) + " already saved"
		}
		if res.Conflicts > 0 {
			m += ", kept " + strconv.Itoa(res.Conflicts) + " saved password(s) that differ (tick \"Replace\" to overwrite)"
		}
		m += "."
		e := ""
		if res.Skipped > 0 {
			e = strconv.Itoa(res.Skipped) + " row(s) skipped"
			for i, re := range res.Errors {
				if i >= 5 {
					e += ", …"
					break
				}
				e += "; line " + strconv.Itoa(re.Row) + ": " + re.Reason
			}
			e += "."
		}
		return m, e
	case "export":
		if f.Get("confirm") != "on" {
			return "", "Tick the confirmation to export."
		}
		if err := v.CheckPrimaryPassword(f.Get("pp")); err != nil {
			return fail("Not exported", err)
		}
		n, err := writeExportFile(f.Get("path"), v)
		if err != nil {
			return fail("Export failed", err)
		}
		return "Exported " + strconv.Itoa(n) + " password(s) to " + expandHome(f.Get("path")) + " at " + time.Now().Format("15:04") + ". Delete the file when you no longer need it.", ""
	case "reset":
		if err := v.Reset(); err != nil {
			return fail("Reset failed", err)
		}
		p.afVaultChanged()
		return "Saved passwords were reset.", ""
	}
	return "", ""
}

// afVaultChanged refreshes the key icon after a vault change made on an
// internal page (other tabs learn through the UI's vault subscription).
func (p *Page) afVaultChanged() {
	p.af.sentOnce = false
}

func (p *Page) addressesPage(q, form url.Values, tokenOK func(url.Values) bool) string {
	d := pwData{Title: "Addresses"}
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
	expired := "This form has expired; please try again."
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
			d.Err = "Not saved: " + err.Error()
		} else {
			d.Msg = "Address saved."
		}
	}
	switch {
	case q.Get("delete") != "":
		if !tokenOK(q) {
			d.Err = expired
		} else if err := v.DeleteAddress(q.Get("delete")); err == nil {
			d.Msg = "Address deleted."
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
			d.AddrFields = append(d.AddrFields, addrField{Key: fd.Key, Label: fd.Label, Value: d.EditAddr.Get(fd.Key)})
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

// --- about:settings section -------------------------------------------------

var autofillSettingsTemplate = htmltemplate.Must(htmltemplate.New("s-autofill").Parse(`<form action="about:settings" method="get">{{.C.Hidden}}
<div class="opt"><span class="lab">Offer to save passwords<div class="desc">Ask to save passwords you type into sign-in forms. Saved passwords are suggested when you click a sign-in field.</div></span><input type="checkbox" name="save"{{if .Save}} checked{{end}}></div>
<div class="opt"><span class="lab">Save and fill addresses<div class="desc">Suggest saved names, emails, phone numbers and addresses in forms.</div></span><input type="checkbox" name="addr"{{if .Addr}} checked{{end}}></div>
<div class="btns"><input type="submit" value="Save"></div></form>
<p class="note"><a href="about:passwords">Manage passwords</a> · <a href="about:addresses">Manage addresses</a></p>`))

func autofillSettingsSection() SettingsSection {
	return SettingsSection{ID: "autofill", Title: "Autofill and passwords", Order: 280,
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
				return "Could not save the settings: " + err.Error()
			}
			return "Saved."
		}}
}

func init() { RegisterSettingsSection(autofillSettingsSection()) }
