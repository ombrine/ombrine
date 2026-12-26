package engine

// about:passkeys: the passkey manager (list, rename, delete, show hidden
// passkeys again). Passkeys live in the password vault
// (profile/vault/passkey.go); the page is an internal page of the action
// channel (internalchannel.go): a fixed html/template, no script, opaque
// origin, reachable from the address bar and other internal pages only,
// actions only from trusted presses past the input delay, deletion
// behind a data-guard confirmation. Private keys never reach the page.

import (
	"bytes"
	htmltemplate "html/template"
	"net/url"
	"strings"
	"time"

	"browser/internal/i18n"
	"browser/profile/vault"
)

func init() {
	channelPages["passkeys"] = (*Page).passkeysPage
	viewKeys["passkeys"] = map[string]bool{"q": true}
}

const maxPasskeyRows = 2000

type pkPageRow struct {
	ID, Site, Name, Detail, Created, Used, Alg string
	Container                                  string // container name ("" for ordinary tabs)
	Hidden                                     bool
	Day                                        string // site heading (first row of a site)
}

type pkPage struct {
	Q, Msg, Err      string
	NoVault, Private bool
	State            string
	Primary          bool
	Rows             []pkPageRow
	Total            int
	Rename, Confirm  *pkPageRow
	Truncated        bool
	// translated text with markup (renderPasskeys)
	LockedText, SetupText, BrokenText, NoMatch, ConfirmText htmltemplate.HTML
}

var passkeysTemplate = htmltemplate.Must(htmltemplate.New("passkeys").Funcs(i18n.Funcs()).Parse(`<!DOCTYPE html>
<html lang="{{Lang}}"><head><meta charset="utf-8"><title>{{T "internalpages_passkeys.title" "Passkeys"}}</title><style>` + internalCSS + `
.pk{display:flex;gap:14px;align-items:baseline;padding:10px 0;border-bottom:1px solid #eee}
.pk .bd{flex:1;min-width:0}
.pk .nm{font-size:15px;word-break:break-all}
.pk .dt{color:#555;font-size:13px;margin-top:2px;word-break:break-all}
.pk .tag{display:inline-block;font-size:11px;color:#8a5a00;border:1px solid #e0b060;border-radius:3px;padding:0 4px;margin-left:6px}
.pk form{margin:0}
.pk .acts{flex:none;font-size:13px}
.pk .acts button.link{margin-left:12px}
.site{margin:18px 0 2px;font-weight:bold;color:#1a0dab;word-break:break-all}
.tools{display:flex;gap:16px;align-items:center;margin:10px 0;color:#555;font-size:13px}
input.q{width:320px;max-width:60%}
input.lab{font-size:14px;padding:4px 6px;width:260px;max-width:100%}
</style></head><body>
<header><h1>{{T "internalpages_passkeys.title" "Passkeys"}}</h1><nav aria-label="{{T "abouthelp.your_pages" "Your pages"}}"><a href="about:passwords">{{T "internalpages_passwords.nav_passwords" "Passwords"}}</a><a href="about:passkeys" aria-current="page">{{T "internalpages_passwords.nav_passkeys" "Passkeys"}}</a><a href="about:addresses">{{T "internalpages_passwords.nav_addresses" "Addresses"}}</a><a href="about:settings#autofill">{{T "common.settings" "Settings"}}</a><a href="about:history">{{T "internalpages.nav_history" "History"}}</a></nav></header>
<main>
<form class="tools" action="about:passkeys" method="get"><input type="text" name="q" value="{{.Q}}" maxlength="256" placeholder="{{T "internalpages_passkeys.search_ph" "Search passkeys"}}" class="q"><input type="submit" value="{{T "common.search" "Search"}}"></form>
<p class="note">{{T "internalpages_passkeys.intro" "Passkeys let you sign in to sites without a password. They are kept on this device, encrypted together with your saved passwords, and are never synced; an encrypted profile backup (Settings) includes them."}}</p>
{{if .NoVault}}<p class="note">{{if .Private}}{{T "internalpages_passkeys.no_vault_private" "Passkeys are not available in this window (private window: nothing is saved)."}}{{else}}{{T "internalpages_passkeys.no_vault" "Passkeys are not available in this window."}}{{end}}</p>
{{else if eq .State "locked"}}<div class="warn"><p>{{.LockedText}}</p></div>
{{else if eq .State "needs-setup"}}<p class="note">{{.SetupText}}</p>
{{else if eq .State "broken"}}<div class="warn"><p>{{.BrokenText}}</p></div>
{{else}}
{{if not .Rows}}<p class="note">{{if .Q}}{{.NoMatch}}{{else}}{{T "internalpages_passkeys.none" "No passkeys yet. When a site offers to create a passkey, it appears here."}}{{end}}</p>{{end}}
{{range .Rows}}{{if .Day}}<div class="site" id="site-{{.ID}}">{{.Site}}</div>{{end}}
<div class="pk" id="pk{{.ID}}"><div class="bd">
{{if and $.Rename (eq $.Rename.ID .ID)}}<form action="about:passkeys" method="post"><input type="hidden" name="id" value="{{.ID}}"><label>{{T "internalpages_passkeys.name" "Name"}} <input class="lab" type="text" name="label" value="{{.Name}}" maxlength="128" autofocus></label> <button type="submit" name="do" value="rename">{{T "common.save" "Save"}}</button> <button type="submit" name="do" value="cancel">{{T "common.cancel" "Cancel"}}</button></form>
{{else}}<div class="nm">{{.Name}}{{if .Container}}<span class="tag">{{T "internalpages_passkeys.container" "Container: {name}" "name" .Container}}</span>{{end}}{{if .Hidden}}<span class="tag">{{T "internalpages_passkeys.hidden" "Hidden by the site"}}</span>{{end}}</div>{{end}}
<div class="dt">{{if .Detail}}{{.Detail}} · {{end}}{{.Alg}} · {{T "internalpages_passkeys.created" "created {date}" "date" .Created}}{{if .Used}} · {{T "internalpages_passkeys.last_used" "last used {date}" "date" .Used}}{{end}}</div></div>
<form class="acts" action="about:passkeys" method="post"><input type="hidden" name="id" value="{{.ID}}">{{if .Hidden}}<button type="submit" class="link" name="do" value="unhide">{{T "internalpages_passkeys.show_again" "Show again"}}</button>{{end}}<button type="submit" class="link" name="do" value="edit">{{T "internalpages_passkeys.rename" "Rename"}}</button><button type="submit" class="link danger" name="do" value="ask">{{T "common.delete" "Delete"}}</button></form></div>
{{end}}
{{if .Truncated}}<p class="note">{{T "internalpages_passkeys.truncated" "Showing {shown} of {total} passkeys." "shown" (len .Rows) "total" .Total}}</p>{{end}}
{{end}}
</main>
{{if .Confirm}}<div class="modal"><div class="dlg" role="dialog" aria-modal="true" aria-labelledby="dlgt"><h2 id="dlgt">{{T "internalpages_passkeys.confirm_title" "Delete this passkey?"}}</h2>
<p>{{.ConfirmText}}</p>
<form action="about:passkeys" method="post"><input type="hidden" name="id" value="{{.Confirm.ID}}"><div class="acts2"><button type="submit" name="do" value="cancel" data-cancel autofocus>{{T "common.cancel" "Cancel"}}</button><button type="submit" class="primary" name="do" value="delete" data-guard>{{T "common.delete" "Delete"}}</button></div></form></div></div>{{end}}
{{if .Err}}<div id="toast" class="toast" role="status">{{.Err}}</div>{{else if .Msg}}<div id="toast" class="toast" role="status">{{.Msg}}</div>{{end}}
</body></html>`))

func pkAlgName(a int64) string {
	switch a {
	case -7:
		return "ECDSA P-256"
	case -8, -19:
		return "Ed25519"
	}
	return i18n.T("internalpages_passkeys.unknown_alg", "unknown key type")
}

func pkDay(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return i18n.Format(i18n.Date(t.Local()))
}

func (p *Page) passkeysPage(q url.Values, ic *ipCtx) string {
	d := pkPage{Q: clipUTF8(strings.TrimSpace(q.Get("q")), 256)}
	v := p.cfg.Vault
	if v == nil {
		d.NoVault = true
		d.Private = p.cfg.Profile != nil && p.cfg.Profile.InMemory()
		return renderPasskeys(d)
	}
	st, _ := v.State()
	d.State, d.Primary = st.String(), v.HasPrimaryPassword()
	if st == vault.StateDisabled {
		d.NoVault = true
		d.Private = p.cfg.Profile != nil && p.cfg.Profile.InMemory()
		return renderPasskeys(d)
	}
	if st != vault.StateOpen {
		return renderPasskeys(d)
	}
	id := q.Get("id")
	var rename, confirm bool
	if do := q.Get("do"); do != "" && ic.Action {
		k, ok := v.Passkey(id)
		switch {
		case do == "cancel":
		case !ok:
			d.Err = i18n.T("internalpages_passkeys.gone", "That passkey no longer exists.")
		case do == "edit":
			rename = true
		case do == "rename":
			if err := v.RenamePasskey(id, q.Get("label")); err != nil {
				d.Err = i18n.T("internalpages_passkeys.rename_failed", "The passkey could not be renamed: {err}", "err", err.Error())
			} else {
				d.Msg = i18n.T("internalpages_passkeys.renamed", "Passkey renamed.")
			}
		case do == "ask":
			confirm = true
		case do == "delete":
			if err := v.DeletePasskey(id); err != nil {
				d.Err = i18n.T("internalpages_passkeys.delete_failed", "The passkey could not be deleted: {err}", "err", err.Error())
			} else {
				d.Msg = i18n.T("internalpages_passkeys.deleted", "Passkey for {site} deleted.", "site", k.RPID)
			}
		case do == "unhide":
			if err := v.SetPasskeyHidden(id, false); err != nil {
				d.Err = err.Error()
			} else {
				d.Msg = i18n.T("internalpages_passkeys.unhidden", "The passkey is offered for sign-in again.")
			}
		}
	}
	q0 := strings.ToLower(d.Q)
	last := ""
	all := v.Passkeys()
	for _, k := range all {
		if q0 != "" && !strings.Contains(strings.ToLower(k.RPID+" "+k.Name()+" "+k.UserName+" "+k.DisplayName), q0) {
			continue
		}
		d.Total++
		if len(d.Rows) >= maxPasskeyRows {
			d.Truncated = true
			continue
		}
		r := pkPageRow{ID: k.ID, Site: k.RPID, Name: k.Name(), Detail: pkDetail(k), Created: pkDay(k.Created), Used: pkDay(k.LastUsed), Alg: pkAlgName(k.Alg), Hidden: k.Hidden, Container: p.pkContainerName(k.Container)}
		if r.Detail == r.Name {
			r.Detail = ""
		}
		if k.RPID != last {
			r.Day, last = k.RPID, k.RPID
		}
		d.Rows = append(d.Rows, r)
		if k.ID == id {
			rr := r
			if rename {
				d.Rename = &rr
			}
			if confirm {
				d.Confirm = &rr
			}
		}
	}
	return renderPasskeys(d)
}

func renderPasskeys(d pkPage) string {
	pw := linkArg(i18n.T("internalpages_passwords.nav_passwords", "Passwords"))
	switch d.State {
	case "locked":
		if d.Primary {
			d.LockedText = markupHTML(i18n.T("internalpages_passkeys.locked_pp", "Your passkeys are locked with your saved passwords. {link}.", "link", linkArg(i18n.T("internalpages_passkeys.unlock_pp", "Unlock them with your primary password"))), "about:passwords")
		} else {
			d.LockedText = markupHTML(i18n.T("internalpages_passkeys.locked_keyring", "Your passkeys are locked with your saved passwords. The system keyring is not available; see {passwords}.", "passwords", pw), "about:passwords")
		}
	case "needs-setup":
		d.SetupText = markupHTML(i18n.T("internalpages_passkeys.setup", "No passkeys yet. Passkeys are kept with your saved passwords: choose how they are protected on {passwords} before a site can create one.", "passwords", pw), "about:passwords")
	case "broken":
		d.BrokenText = markupHTML(i18n.T("internalpages_passkeys.broken", "The saved password file is damaged, so passkeys cannot be shown. See {passwords}.", "passwords", pw), "about:passwords")
	}
	if d.Q != "" {
		d.NoMatch = markupHTML(i18n.T("internalpages_passkeys.no_match", "No passkeys match {q}.", "q", emph(d.Q)))
	}
	if c := d.Confirm; c != nil {
		d.ConfirmText = markupHTML(i18n.T("internalpages_passkeys.confirm_text", "The passkey {name} for {site} is deleted from this device. You will not be able to sign in to that account with it again; the site may still list it until you remove it there too.", "name", emph(c.Name), "site", emph(c.Site)))
	}
	var buf bytes.Buffer
	if err := passkeysTemplate.Execute(&buf, d); err != nil {
		return errorPageHTML("about:passkeys", err)
	}
	return buf.String()
}

// pkContainerName is the display name of container id ("" for none).
func (p *Page) pkContainerName(id string) string {
	if id == "" {
		return ""
	}
	if pr := p.cfg.Profile; pr != nil {
		if cs := pr.Root().Containers(); cs != nil {
			if c, ok := cs.Get(id); ok && c.Name != "" {
				return ContainerName(c)
			}
		}
	}
	return id
}
