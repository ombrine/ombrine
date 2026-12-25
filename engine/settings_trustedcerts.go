package engine

import (
	"crypto/x509"
	htmltemplate "html/template"
	"io"
	"net/url"
	"os"
	"strings"

	"browser/internal/i18n"
	"browser/netload"
)

// about:settings: Advanced > "Trusted certificates": certificate
// authorities the user adds for a home lab or an intranet
// (profile/trustedcerts.go, netload/trust.go). Added to the system roots,
// never replacing them. Only this page (a trusted user action) and the
// -extra-ca flag add roots; agents cannot open internal pages.

const trustedCertsTmpl = `
{{define "s-trusted-certs"}}
<p class="warn" role="note"><b>{{T "settings.trusted_certs.warn_title" "Only add a certificate authority you run or fully trust"}}</b> {{.Warning}}</p>
{{if .Process}}<h3 class="sub">{{T "settings.trusted_certs.cmdline" "From the command line (-extra-ca)"}}</h3>{{range .Process}}<div class="opt"><span class="lab">{{.Name}}<div class="desc">{{T "settings.trusted_certs.issued" "Issued by {issuer} · valid until {date}" "issuer" .Issuer "date" .Until}}<br>SHA-256 {{.FP}}</div></span></div>{{end}}{{end}}
<h3 class="sub">{{T "settings.trusted_certs.added_here" "Added in this profile"}}</h3>
{{if not .Certs}}<p class="note">{{T "settings.trusted_certs.none" "None."}}</p>{{end}}
{{range .Certs}}<form action="about:settings" method="get" class="opt" id="tc-{{.ID}}">{{$.C.Hidden}}<input type="hidden" name="fp" value="{{.FP}}"><span class="lab">{{.Name}}<div class="desc">{{T "settings.trusted_certs.issued" "Issued by {issuer} · valid until {date}" "issuer" .Issuer "date" .Until}}{{if .NotCA}} · {{T "settings.trusted_certs.not_ca" "not a CA certificate (trusted for its own site only)"}}{{end}}<br>SHA-256 {{.FP}}</div></span><button type="submit" class="link danger" name="op" value="remove">{{T "common.remove" "Remove"}}</button></form>
{{end}}
<form action="about:settings" method="get" id="tc-add">{{.C.Hidden}}
<div class="opt"><span class="lab">{{T "settings.trusted_certs.add" "Add a certificate authority"}}<div class="desc">{{T "settings.trusted_certs.add_desc" "Paste PEM text (-----BEGIN CERTIFICATE-----…), or give the path of a .pem or .crt file."}}</div>
<textarea class="wide" name="pem" rows="5" spellcheck="false" aria-label="{{T "settings.trusted_certs.pem" "PEM certificate"}}"></textarea>
<input type="text" class="wide" name="path" placeholder="/path/to/ca.pem" aria-label="{{T "settings.trusted_certs.path" "Certificate file path"}}"></span></div>
<div class="btns"><button type="submit" name="op" value="add">{{T "settings.trusted_certs.trust" "Trust this certificate authority"}}</button></div>
</form>
{{end}}`

var trustedCertsT = htmltemplate.Must(htmltemplate.New("tcerts").Funcs(i18n.Funcs()).Parse(trustedCertsTmpl))

type certRow struct {
	ID, Name, Issuer, Until, FP string
	NotCA                       bool
}

func certRows(cs []*x509.Certificate) []certRow {
	var out []certRow
	for i, c := range cs {
		name := c.Subject.CommonName
		if name == "" {
			name = c.Subject.String()
		}
		iss := c.Issuer.CommonName
		if iss == "" {
			iss = c.Issuer.String()
		}
		out = append(out, certRow{ID: itoa(i), Name: sdnsTrunc(name, 120), Issuer: sdnsTrunc(iss, 120),
			Until: i18n.Format(i18n.Date(c.NotAfter)), FP: netload.CertFingerprint(c), NotCA: !c.IsCA})
	}
	return out
}

func renderTrustedCertsSettings(c *SettingsContext) htmltemplate.HTML {
	if c.Profile == nil {
		return ""
	}
	var b strings.Builder
	warn := markupMsg(i18n.T("settings.trusted_certs.warn", "(your home lab, your company). It can vouch for {any} website: whoever holds its private key could impersonate any site to you, including your bank. Sites verified this way are marked “{label}” in the site information.",
		"any", markupArg(0), "label", i18n.T("siteinfo.user_ca", "Verified by a certificate you added")),
		markupTag("b", "", i18n.T("settings.trusted_certs.any", "any")))
	if err := trustedCertsT.ExecuteTemplate(&b, "s-trusted-certs", map[string]any{"C": c, "Warning": warn,
		"Certs": certRows(c.Profile.TrustedCertificates()), "Process": certRows(netload.ProcessExtraRoots())}); err != nil {
		return ""
	}
	return htmltemplate.HTML(b.String())
}

func trustedCertsSettingsAction(c *SettingsContext, f url.Values) string {
	if c.Profile == nil {
		return ""
	}
	switch f.Get("op") {
	case "remove":
		if err := c.Profile.RemoveTrustedCertificate(f.Get("fp")); err != nil {
			return savedMsg(err)
		}
		return i18n.T("settings.trusted_certs.removed", "Certificate removed.")
	case "add":
		data := []byte(strings.TrimSpace(f.Get("pem")))
		if len(data) == 0 {
			path := strings.TrimSpace(f.Get("path"))
			if path == "" {
				return i18n.T("settings.trusted_certs.need_input", "Paste a PEM certificate or give a file path.")
			}
			// Stat before Open so a FIFO/device cannot block the page loop.
			pre, err := os.Stat(path)
			if err != nil {
				return i18n.T("settings.trusted_certs.read_failed", "Cannot read the file: {err}", "err", err.Error())
			}
			if !pre.Mode().IsRegular() {
				return i18n.T("settings.trusted_certs.read_failed", "Cannot read the file: {err}", "err", i18n.T("internalpages_passwords.err_not_regular", "not a regular file"))
			}
			fh, err := os.Open(path)
			if err != nil {
				return i18n.T("settings.trusted_certs.read_failed", "Cannot read the file: {err}", "err", err.Error())
			}
			if fi, serr := fh.Stat(); serr != nil || !fi.Mode().IsRegular() {
				fh.Close()
				return i18n.T("settings.trusted_certs.read_failed", "Cannot read the file: {err}", "err", i18n.T("internalpages_passwords.err_not_regular", "not a regular file"))
			}
			data, err = io.ReadAll(io.LimitReader(fh, netload.MaxExtraRootsPEM+1))
			fh.Close()
			if err != nil {
				return i18n.T("settings.trusted_certs.read_failed", "Cannot read the file: {err}", "err", err.Error())
			}
		}
		n, err := c.Profile.AddTrustedCertificates(data)
		if err != nil {
			return i18n.T("settings.trusted_certs.not_added", "Not added: {err}", "err", err.Error())
		}
		if n == 0 {
			return i18n.T("settings.trusted_certs.already", "That certificate is already trusted.")
		}
		return i18n.T("settings.trusted_certs.added", "{n, plural, one {Certificate authority added.} other {# certificate authorities added.}} Reload pages that failed to load.", "n", n)
	}
	return ""
}

func init() {
	RegisterSettingsSection(SettingsSection{ID: "trusted-certs", Title: "Trusted certificates", TitleMsg: i18n.M("settings.section.trusted_certs", "Trusted certificates"), Group: SettingsGroupAdvanced, Order: 850,
		Render: renderTrustedCertsSettings, Action: trustedCertsSettingsAction})
}
