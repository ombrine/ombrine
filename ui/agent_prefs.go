package ui

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	htmltemplate "html/template"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"browser/engine"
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

// checkUploadDir validates an upload directory: empty (uploads off) or
// an absolute path of an existing directory. It returns the cleaned path.
func checkUploadDir(s string) (string, string) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", ""
	}
	if len(s) > 4096 || strings.ContainsAny(s, "\x00\r\n") {
		return "", "Not a valid folder path."
	}
	if !filepath.IsAbs(s) {
		return "", "The upload folder must be an absolute path."
	}
	s = filepath.Clean(s)
	fi, err := os.Stat(s)
	if err != nil || !fi.IsDir() {
		return "", "The upload folder does not exist or is not a folder."
	}
	return s, ""
}

// agentEndpoint is the MCP endpoint URL for port.
func agentEndpoint(port int) string { return "http://127.0.0.1:" + strconv.Itoa(port) + "/mcp" }

// agentRegistration is the command line that registers the browser with
// Claude Code.
func agentRegistration(port int, token string) string {
	return `claude mcp add --transport http browser-go ` + agentEndpoint(port) + ` --header "Authorization: Bearer ` + token + `"`
}

// ---------------------------------------------------------------------------
// about:settings section

func init() {
	engine.RegisterSettingsSection(engine.SettingsSection{ID: "agent-control", Title: "AI agent control (MCP)", Group: "Advanced", Order: 850,
		Render: renderAgentSettings, Action: agentSettingsAction})
}

var agentSettingsTmpl = htmltemplate.Must(htmltemplate.New("agent").Parse(`{{if .Stdio}}<p class="warn">This browser was started by an AI agent over stdio (browser -mcp -headed){{if .StdioOn}} and is controlled by it{{end}}. The HTTP endpoint below is not used in this mode.</p>{{end}}
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="toggle">
<div class="opt"><span class="lab">Allow AI agents to control this browser<div class="desc">Starts a Model Context Protocol (MCP) server on this computer only (127.0.0.1). An agent needs the token below, and you approve every new agent session. While an agent is connected, a coloured bar below the toolbar says so and lets you stop it.</div></span><input type="checkbox" name="on" aria-label="Allow AI agents to control this browser"{{if .P.Enabled}} checked{{end}}{{if .Stdio}} disabled{{end}}></div>
</form>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="port">
<div class="opt"><span class="lab">Port<div class="desc">{{.MinPort}}–{{.MaxPort}}; default {{.DefPort}}.</div></span><input type="text" name="port" value="{{.P.Port}}" size="6" maxlength="5" aria-label="Port"></div>
</form>
<div class="opt"><span class="lab">Status<div class="desc" id="agent-status">{{.Status}}</div></span></div>
{{if .Err}}<p class="warn" id="agent-error">{{.Err}}</p>{{end}}
<div class="opt"><span class="lab">Endpoint<div class="desc"><code>{{.Endpoint}}</code></div></span></div>
<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="regen">
<div class="opt"><span class="lab">Access token<div class="desc">Anyone with this token can ask to control the browser (you still approve each session). Regenerating it disconnects every agent.</div><input type="text" class="wide" readonly value="{{.P.Token}}" id="agent-token" aria-label="Access token"></span><button type="submit">Regenerate</button></div>
</form>
<div class="opt"><span class="lab">Register with Claude Code<div class="desc">Run this in a terminal:</div><input type="text" class="wide" readonly value="{{.Reg}}" id="agent-reg" aria-label="Registration command"></span></div>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="uploads">
<div class="opt"><span class="lab">Upload folder<div class="desc">Agents may upload files to web pages only from this folder, and only when you allow it for the session. Empty: uploads are off.</div><input type="text" class="wide" name="uploaddir" value="{{.P.UploadDir}}" placeholder="/home/me/agent-uploads" aria-label="Upload folder"></span></div>
</form>
<h4>Connected agents</h4>
{{if .Sessions}}<table class="sites" style="width:100%"><tr><th>Agent (self-reported)</th><th>Connection</th><th>Permissions</th><th>Since</th><th></th></tr>
{{range .Sessions}}<tr><td style="word-break:break-all">{{.Label}}</td><td>{{.Transport}}</td><td>{{.Scopes}}</td><td>{{.Since}}</td>
<td><form action="about:settings" method="get" style="margin:0">{{$.C.Hidden}}<input type="hidden" name="op" value="disconnect"><input type="hidden" name="id" value="{{.ID}}"><button type="submit">Disconnect</button></form></td></tr>
{{end}}</table>{{else}}<p class="note">No agent is connected.</p>{{end}}
<form action="about:settings" method="get" class="btns">{{.C.Hidden}}<button type="submit" name="op" value="refresh">Refresh</button>{{if .Sessions}} <button type="submit" name="op" value="stopall">Disconnect all</button>{{end}}</form>
<h4>Recent agent activity</h4>
{{if .Audit}}<table class="sites" style="width:100%;font-size:12px"><tr><th>Time</th><th>Agent</th><th>Action</th><th>Target</th><th>Result</th></tr>
{{range .Audit}}<tr><td>{{.Time}}</td><td style="word-break:break-all">{{.Client}}</td><td>{{.Tool}}</td><td style="word-break:break-all">{{.Target}}</td><td style="word-break:break-all">{{.Outcome}}</td></tr>
{{end}}</table>{{else}}<p class="note">No agent activity in this session of the browser.</p>{{end}}
{{if .Private}}<p class="desc">This profile is in memory: these settings are forgotten when the browser closes.</p>{{end}}`))

type agentSessionView struct {
	ID, Label, Transport, Scopes, Since string
}

type agentAuditView struct {
	Time, Client, Tool, Target, Outcome string
}

func renderAgentSettings(c *engine.SettingsContext) htmltemplate.HTML {
	aa := lookupAgentApp(c.Profile)
	if aa == nil {
		return htmltemplate.HTML(`<p class="placeholder">AI agent control is available in regular windows of the browser only.</p>`)
	}
	p := ensureAgentToken(c.Prefs, readAgentPrefs(c.Prefs))
	st := aa.status()
	data := map[string]any{
		"C": c, "P": p, "MinPort": agentMinPort, "MaxPort": agentMaxPort, "DefPort": agentDefaultPort,
		"Endpoint": agentEndpoint(p.Port), "Reg": agentRegistration(p.Port, p.Token),
		"Status": st.text, "Err": st.err, "Stdio": st.stdio, "StdioOn": st.stdioOn,
		"Private": c.Profile == nil || c.Profile.InMemory(),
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
		return "AI agent control is available in regular windows of the browser only."
	}
	p := ensureAgentToken(c.Prefs, readAgentPrefs(c.Prefs))
	save := func(msg string) string {
		if err := writeAgentPrefs(c.Prefs, p); err != nil {
			return "Could not save: " + err.Error()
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
			return save("AI agent control is on.")
		}
		return save("AI agent control is off.")
	case "port":
		n, err := strconv.Atoi(strings.TrimSpace(f.Get("port")))
		if err != nil || n < agentMinPort || n > agentMaxPort {
			return "The port must be a number from " + strconv.Itoa(agentMinPort) + " to " + strconv.Itoa(agentMaxPort) + "."
		}
		if n == p.Port {
			return ""
		}
		p.Port = n
		return save("Port saved.")
	case "regen":
		p.Token = newAgentToken()
		return save("A new token was generated. Connected agents were disconnected.")
	case "uploads":
		d, msg := checkUploadDir(f.Get("uploaddir"))
		if msg != "" {
			return msg
		}
		if d == p.UploadDir {
			return ""
		}
		p.UploadDir = d
		return save("Upload folder saved.")
	case "disconnect":
		if aa.disconnect(f.Get("id")) {
			return "Disconnected."
		}
		return ""
	case "stopall":
		aa.stopAll()
		return "Every agent was disconnected."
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
