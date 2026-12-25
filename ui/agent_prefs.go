package ui

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"hash/fnv"
	htmltemplate "html/template"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"

	"browser/engine"
	"browser/internal/brand"
	"browser/internal/i18n"
	"browser/profile"
)

// AI agent control (MCP): the about:settings section "agent-control" and
// its preferences (PrefStore extra section "agentControl"). The server
// itself lives in agent_ctl.go.

const agentPrefsKey = "agentControl"

// Defaults and bounds of the agent control settings.
const (
	agentDefaultPort = 9233
	agentMinPort     = 1024
	agentMaxPort     = 65535
	agentAuditShown  = 50
)

// agentPrefs is the stored configuration. Token is the bearer token MCP
// clients must send; it is generated on first use and shown only on
// about:settings (an internal page: no script, opaque origin).
type agentPrefs struct {
	Enabled   bool   `json:"enabled"`
	Port      int    `json:"port,omitempty"`
	Token     string `json:"token,omitempty"`
	UploadDir string `json:"uploadDir,omitempty"`
}

func (p agentPrefs) port() int {
	if p.Port < agentMinPort || p.Port > agentMaxPort {
		return agentDefaultPort
	}
	return p.Port
}

func readAgentPrefs(ps *profile.PrefStore) agentPrefs {
	var p agentPrefs
	if ps != nil {
		if raw := ps.Extra(agentPrefsKey); len(raw) > 0 {
			_ = json.Unmarshal(raw, &p)
		}
	}
	if !validAgentToken(p.Token) {
		p.Token = ""
	}
	p.Port = p.port()
	return p
}

func writeAgentPrefs(ps *profile.PrefStore, p agentPrefs) error {
	if ps == nil {
		return errAgentNoProfile
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return ps.SetExtra(agentPrefsKey, b)
}

// newAgentToken returns 32 random bytes, hex-encoded.
func newAgentToken() string {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic("ui: crypto/rand failed: " + err.Error()) // cannot happen (Go 1.24+ never fails)
	}
	return hex.EncodeToString(b[:])
}

func validAgentToken(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// ensureAgentToken gives p a token (generated and stored) if it has none.
func ensureAgentToken(ps *profile.PrefStore, p agentPrefs) agentPrefs {
	if p.Token == "" {
		p.Token = newAgentToken()
		_ = writeAgentPrefs(ps, p)
	}
	return p
}

// hasUnsafeDirPrefix reports Windows extended-length, device, or UNC path
// prefixes (including mixed-slash variants such as \/ and /\) that can bypass
// path checks or trigger remote SMB traffic.
func hasUnsafeDirPrefix(s string) bool {
	norm := strings.ReplaceAll(s, `\`, "/")
	return strings.HasPrefix(norm, "//") || strings.HasPrefix(norm, "/??/") || norm == "/??"
}

func pathWithinDir(path, root string) bool {
	p, r := filepath.Clean(path), filepath.Clean(root)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		p, r = strings.ToLower(p), strings.ToLower(r)
	}
	rel, err := filepath.Rel(r, p)
	return err == nil && (rel == "." || (rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)))
}

// resolvePathPrefix resolves symlinks in p, falling back to resolving its
// longest existing ancestor so containment checks still hold when p itself
// does not yet exist on disk.
func resolvePathPrefix(p string) string {
	p = filepath.Clean(p)
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	var tail []string
	cur := p
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				r = filepath.Join(r, tail[i])
			}
			return r
		}
	}
}

// checkUploadDir validates an upload directory: empty (uploads off) or
// an absolute path of an existing directory. It returns the cleaned path.
func checkUploadDir(s string, extraProtected ...string) (string, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	if len(s) > 4096 || strings.ContainsAny(s, "\x00\r\n") || hasUnsafeDirPrefix(s) {
		return "", i18n.T("settings.agent_control.bad_path", "Not a valid folder path.")
	}
	if !filepath.IsAbs(s) {
		return "", i18n.T("settings.agent_control.not_absolute", "The upload folder must be an absolute path.")
	}
	s = filepath.Clean(s)
	if filepath.Dir(s) == s {
		return "", i18n.T("settings.agent_control.bad_path", "Not a valid folder path.")
	}
	fi, err := os.Stat(s)
	if err != nil || !fi.IsDir() {
		return "", i18n.T("settings.agent_control.no_folder", "The upload folder does not exist or is not a folder.")
	}
	resolved := resolvePathPrefix(s)
	var protected []string
	for _, p := range extraProtected {
		if p != "" {
			protected = append(protected, p)
		}
	}
	if d, err := profile.DefaultDir(); err == nil {
		protected = append(protected, d)
	}
	if d, err := profile.DefaultCacheDir(); err == nil {
		protected = append(protected, d)
	}
	// Reject directories inside OR containing any protected directory:
	// upload tools read arbitrary relative subpaths under UploadDir.
	for _, p := range protected {
		rp := resolvePathPrefix(p)
		if pathWithinDir(resolved, rp) || pathWithinDir(s, p) ||
			pathWithinDir(rp, resolved) || pathWithinDir(p, s) {
			return "", i18n.T("settings.agent_control.bad_path", "Not a valid folder path.")
		}
	}
	return s, ""
}

// agentEndpoint is the MCP endpoint URL for port.
func agentEndpoint(port int) string { return "http://127.0.0.1:" + strconv.Itoa(port) + "/mcp" }

// agentRegistration is the command line that registers the browser with
// Claude Code.
func agentRegistration(port int, token string) string {
	return `claude mcp add --transport http ` + brand.ID + ` ` + agentEndpoint(port) + ` --header "Authorization: Bearer ` + token + `"` // i18n:ignore: a command line
}

// ---------------------------------------------------------------------------
// about:settings section

func init() {
	engine.RegisterSettingsSection(engine.SettingsSection{ID: "agent-control", Title: "AI agent control (MCP)", TitleMsg: i18n.M("settings.section.agent_control", "AI agent control (MCP)"), Group: "Advanced", Order: 850, // i18n:ignore: Title (TitleMsg is shown)
		Render: renderAgentSettings, Action: agentSettingsAction, Live: agentSettingsLive})
}

// agentSettingsLive summarizes the section's changing state (server
// status, connected agents, activity), so an open about:settings shows an
// agent as soon as it connects (engine.SettingsSection.Live).
func agentSettingsLive(prof *profile.Profile) uint64 {
	aa := lookupAgentApp(prof)
	if aa == nil {
		return 0
	}
	st := aa.status()
	h := fnv.New64a()
	h.Write([]byte(st.text + "\x00" + st.err))
	for _, s := range st.sessions {
		h.Write([]byte("\x00" + s.id + "\x00" + s.label + "\x00" + s.scopes))
	}
	aa.mu.Lock()
	n := len(aa.audits)
	var last int64
	if n > 0 {
		last = aa.audits[n-1].Time.UnixNano()
	}
	aa.mu.Unlock()
	h.Write([]byte(strconv.Itoa(n) + "\x00" + strconv.FormatInt(last, 10)))
	return h.Sum64()
}

// uploadDirExample is the upload folder field's placeholder, a path in
// the style of the OS.
func uploadDirExample() string {
	switch runtime.GOOS {
	case "windows":
		return `C:\Users\me\agent-uploads`
	case "darwin":
		return "/Users/me/agent-uploads"
	}
	return "/home/me/agent-uploads"
}

var agentSettingsTmpl = htmltemplate.Must(htmltemplate.New("agent").Funcs(i18n.Funcs()).Parse(`{{if .Stdio}}<p class="warn">{{if .StdioOn}}{{T "settings.agent_control.stdio_on" "This browser was started by an AI agent over stdio (browser -mcp -headed) and is controlled by it. The HTTP endpoint below is not used in this mode."}}{{else}}{{T "settings.agent_control.stdio" "This browser was started by an AI agent over stdio (browser -mcp -headed). The HTTP endpoint below is not used in this mode."}}{{end}}</p>{{end}}
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="toggle">
<div class="opt"><span class="lab">{{T "settings.agent_control.allow" "Allow AI agents to control this browser"}}<div class="desc">{{T "settings.agent_control.allow_desc" "Starts a Model Context Protocol (MCP) server on this computer only (127.0.0.1). An agent needs the token below, and you approve every new agent session. While an agent is connected, a colored bar below the toolbar says so and lets you stop it."}}</div></span><input type="checkbox" name="on" aria-label="{{T "settings.agent_control.allow" "Allow AI agents to control this browser"}}"{{if .P.Enabled}} checked{{end}}{{if .Stdio}} disabled{{end}}></div>
</form>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="port">
<div class="opt"><span class="lab">{{T "settings.agent_control.port" "Port"}}<div class="desc">{{T "settings.agent_control.port_desc" "{min}–{max}; default {def}." "min" .MinPort "max" .MaxPort "def" .DefPort}}</div></span><input type="text" name="port" value="{{.P.Port}}" size="6" maxlength="5" aria-label="{{T "settings.agent_control.port" "Port"}}"></div>
</form>
<div class="opt"><span class="lab">{{T "settings.agent_control.status" "Status"}}<div class="desc" id="agent-status">{{.Status}}</div></span></div>
{{if .Err}}<p class="warn" id="agent-error">{{.Err}}</p>{{end}}
<div class="opt"><span class="lab">{{T "settings.agent_control.endpoint" "Endpoint"}}<div class="desc"><code>{{.Endpoint}}</code></div></span></div>
<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="regen">
<div class="opt"><span class="lab">{{T "settings.agent_control.token" "Access token"}}<div class="desc">{{T "settings.agent_control.token_desc" "Anyone with this token can ask to control the browser (you still approve each session). Regenerating it disconnects every agent."}}</div><input type="text" class="wide" readonly value="{{.P.Token}}" id="agent-token" aria-label="{{T "settings.agent_control.token" "Access token"}}"></span><button type="submit">{{T "settings.agent_control.regenerate" "Regenerate"}}</button></div>
</form>
<div class="opt"><span class="lab">{{T "settings.agent_control.register" "Register with Claude Code"}}<div class="desc">{{T "settings.agent_control.register_desc" "Run this in a terminal:"}}</div><textarea class="wide" readonly rows="3" id="agent-reg" aria-label="{{T "settings.agent_control.register_cmd" "Registration command"}}" spellcheck="false" style="font-family:monospace;font-size:12px;resize:vertical;overflow-wrap:anywhere">{{.Reg}}</textarea></span></div>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="uploads">
<div class="opt"><span class="lab">{{T "settings.agent_control.upload" "Upload folder"}}<div class="desc">{{T "settings.agent_control.upload_desc" "Agents may upload files to web pages only from this folder, and only when you allow it for the session. Empty: uploads are off."}}</div><input type="text" class="wide" name="uploaddir" value="{{.P.UploadDir}}" placeholder="{{.UploadPH}}" aria-label="{{T "settings.agent_control.upload" "Upload folder"}}"></span></div>
</form>
<h4>{{T "settings.agent_control.connected" "Connected agents"}}</h4>
{{if .Sessions}}<table class="sites" style="width:100%"><tr><th>{{T "settings.agent_control.col_agent_self" "Agent (self-reported)"}}</th><th>{{T "settings.agent_control.col_connection" "Connection"}}</th><th>{{T "settings.agent_control.col_permissions" "Permissions"}}</th><th>{{T "settings.agent_control.col_since" "Since"}}</th><th></th></tr>
{{range .Sessions}}<tr><td style="word-break:break-all">{{.Label}}</td><td>{{.Transport}}</td><td>{{.Scopes}}</td><td>{{.Since}}</td>
<td><form action="about:settings" method="get" style="margin:0">{{$.C.Hidden}}<input type="hidden" name="op" value="disconnect"><input type="hidden" name="id" value="{{.ID}}"><button type="submit">{{T "settings.agent_control.disconnect" "Disconnect"}}</button></form></td></tr>
{{end}}</table>{{else}}<p class="note">{{T "settings.agent_control.none_connected" "No agent is connected."}}</p>{{end}}
<form action="about:settings" method="get" class="btns">{{.C.Hidden}}<button type="submit" name="op" value="refresh">{{T "settings.agent_control.refresh" "Refresh"}}</button>{{if .Sessions}} <button type="submit" name="op" value="stopall">{{T "settings.agent_control.disconnect_all" "Disconnect all"}}</button>{{end}}</form>
<h4>{{T "settings.agent_control.activity" "Recent agent activity"}}</h4>
{{if .Audit}}<table class="sites" style="width:100%;font-size:12px"><tr><th>{{T "settings.agent_control.col_time" "Time"}}</th><th>{{T "settings.agent_control.col_agent" "Agent"}}</th><th>{{T "settings.agent_control.col_action" "Action"}}</th><th>{{T "settings.agent_control.col_target" "Target"}}</th><th>{{T "settings.agent_control.col_result" "Result"}}</th></tr>
{{range .Audit}}<tr><td>{{.Time}}</td><td style="word-break:break-all">{{.Client}}</td><td>{{.Tool}}</td><td style="word-break:break-all">{{.Target}}</td><td style="word-break:break-all">{{.Outcome}}</td></tr>
{{end}}</table>{{else}}<p class="note">{{T "settings.agent_control.no_activity" "No agent activity in this session of the browser."}}</p>{{end}}
{{if .Private}}<p class="desc">{{T "settings.agent_control.in_memory" "This profile is in memory: these settings are forgotten when the browser closes."}}</p>{{end}}`))

type agentSessionView struct {
	ID, Label, Transport, Scopes, Since string
}

type agentAuditView struct {
	Time, Client, Tool, Target, Outcome string
}

func renderAgentSettings(c *engine.SettingsContext) htmltemplate.HTML {
	aa := lookupAgentApp(c.Profile)
	if aa == nil {
		return htmltemplate.HTML(`<p class="placeholder">` + htmltemplate.HTMLEscapeString(i18n.T("settings.agent_control.regular_only", "AI agent control is available in regular windows of the browser only.")) + `</p>`)
	}
	p := ensureAgentToken(c.Prefs, readAgentPrefs(c.Prefs))
	st := aa.status()
	data := map[string]any{
		"C": c, "P": p, "MinPort": strconv.Itoa(agentMinPort), "MaxPort": strconv.Itoa(agentMaxPort), "DefPort": strconv.Itoa(agentDefaultPort),
		"Endpoint": agentEndpoint(p.Port), "Reg": agentRegistration(p.Port, p.Token),
		"Status": st.text, "Err": st.err, "Stdio": st.stdio, "StdioOn": st.stdioOn,
		"Private":  c.Profile == nil || c.Profile.InMemory(),
		"UploadPH": uploadDirExample(),
	}
	var sv []agentSessionView
	for _, s := range st.sessions {
		sv = append(sv, agentSessionView{ID: s.id, Label: s.label, Transport: s.transport, Scopes: s.scopes,
			Since: s.since.Format("15:04:05")})
	}
	data["Sessions"] = sv
	var av []agentAuditView
	audit := aa.audit(agentAuditShown)
	for i := len(audit) - 1; i >= 0; i-- { // newest first
		e := audit[i]
		av = append(av, agentAuditView{Time: e.Time.Format("15:04:05"), Client: cleanAgentText(e.Client, 60),
			Tool: cleanAgentText(e.Tool, 60), Target: cleanAgentText(e.Target, 200), Outcome: cleanAgentText(e.Outcome, 200)})
	}
	data["Audit"] = av
	var buf bytes.Buffer
	if err := agentSettingsTmpl.Execute(&buf, data); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

// agentSettingsAction handles the section's forms (page loop goroutine).
// Settings are applied to the server synchronously, so the page rebuilt
// after the action shows the new state (listening, port in use, ...).
func agentSettingsAction(c *engine.SettingsContext, f url.Values) string {
	aa := lookupAgentApp(c.Profile)
	if aa == nil {
		return i18n.T("settings.agent_control.regular_only", "AI agent control is available in regular windows of the browser only.")
	}
	p := ensureAgentToken(c.Prefs, readAgentPrefs(c.Prefs))
	save := func(msg string) string {
		if err := writeAgentPrefs(c.Prefs, p); err != nil {
			return i18n.T("settings.agent_control.save_failed", "Could not save: {error}", "error", err.Error())
		}
		aa.applyPrefs(p)
		if e := aa.status().err; e != "" {
			return e
		}
		return msg
	}
	switch f.Get("op") {
	case "toggle":
		p.Enabled = f.Get("on") == "on"
		if p.Enabled {
			return save(i18n.T("settings.agent_control.on_msg", "AI agent control is on."))
		}
		return save(i18n.T("settings.agent_control.off_msg", "AI agent control is off."))
	case "port":
		n, err := strconv.Atoi(strings.TrimSpace(f.Get("port")))
		if err != nil || n < agentMinPort || n > agentMaxPort {
			return i18n.T("settings.agent_control.port_range", "The port must be a number from {min} to {max}.", "min", strconv.Itoa(agentMinPort), "max", strconv.Itoa(agentMaxPort))
		}
		if n == p.Port {
			return ""
		}
		p.Port = n
		return save(i18n.T("settings.agent_control.port_saved", "Port saved."))
	case "regen":
		p.Token = newAgentToken()
		return save(i18n.T("settings.agent_control.token_regen", "A new token was generated. Connected agents were disconnected."))
	case "uploads":
		var extra []string
		if c.Profile != nil && c.Profile.Dir() != "" {
			extra = append(extra, c.Profile.Dir())
		}
		d, msg := checkUploadDir(f.Get("uploaddir"), extra...)
		if msg != "" {
			return msg
		}
		if d == p.UploadDir {
			return ""
		}
		p.UploadDir = d
		return save(i18n.T("settings.agent_control.upload_saved", "Upload folder saved."))
	case "disconnect":
		if aa.disconnect(f.Get("id")) {
			return i18n.T("settings.agent_control.disconnected", "Disconnected.")
		}
		return ""
	case "stopall":
		aa.stopAll()
		return i18n.T("settings.agent_control.all_disconnected", "Every agent was disconnected.")
	}
	return ""
}

// cleanAgentText makes text from an agent or a page safe to show in the
// chrome or on internal pages: control and bidi formatting characters
// removed, at most n runes.
func cleanAgentText(s string, n int) string {
	if len(s) > 4*n+16 {
		s = s[:4*n+16]
	}
	return clipRunes(strings.TrimSpace(cleanDialogText(s, true)), n)
}
