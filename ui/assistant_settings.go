package ui

import (
	"bytes"
	"context"
	htmltemplate "html/template"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"browser/agent"
	"browser/assistant"
	"browser/engine"
)

// The about:settings section "AI assistant": model providers and their
// API keys (stored in the assistant's encrypted key store, never in the
// preferences, never shown again), the default model, the browser tool
// permissions (the MCP scope names), "ask before acting", private
// windows and remote MCP servers.

func init() {
	engine.RegisterSettingsSection(engine.SettingsSection{ID: "assistant", Title: "AI assistant", Group: "Advanced", Order: 840,
		Render: renderAssistSettings, Action: assistSettingsAction})
}

var assistSettingsTmpl = htmltemplate.Must(htmltemplate.New("assistant").Parse(`<p class="desc">The assistant in the side panel (toolbar button, {{.Shortcut}}) answers questions and can read and operate your tabs with your permission. It uses the model provider you choose below: your messages, and the content of the pages it reads, are sent to that provider. It is off until you add a provider, and nothing is sent anywhere before that.</p>
<div class="opt"><span class="lab">Key storage<div class="desc" id="assist-keys">{{.KeyStatus}}</div></span>{{if .KeyPlainOffer}}<form action="about:settings" method="get" style="margin:0">{{.C.Hidden}}<button type="submit" name="op" value="plainkeys">Store keys without the keyring</button></form>{{end}}{{if .KeyBroken}}<form action="about:settings" method="get" style="margin:0">{{.C.Hidden}}<button type="submit" name="op" value="resetkeys" data-guard>Forget saved keys</button></form>{{end}}</div>
<h4>Model providers</h4>
{{if .Providers}}<table class="sites" style="width:100%" id="assist-providers"><tr><th>Provider</th><th>Endpoint</th><th>API key</th><th>Models</th><th></th></tr>
{{range .Providers}}<tr><td>{{.Name}}</td><td style="word-break:break-all"><code>{{.Base}}</code> <span class="desc">({{.API}})</span></td><td>{{.Key}}</td><td>{{.Models}}</td>
<td><form action="about:settings" method="get" style="margin:0;display:inline">{{$.C.Hidden}}<input type="hidden" name="id" value="{{.ID}}"><button type="submit" name="op" value="refresh">Refresh models</button> <button type="submit" name="op" value="remove">Remove</button></form></td></tr>
<tr><td colspan="5"><form action="about:settings" method="get" style="margin:0;display:inline">{{$.C.Hidden}}<input type="hidden" name="op" value="setkey"><input type="hidden" name="id" value="{{.ID}}"><input type="password" name="key" size="28" autocomplete="off" placeholder="{{if .HasKey}}Replace the API key{{else}}API key{{end}}" aria-label="API key for {{.Name}}"> <button type="submit">Save key</button></form>
<form action="about:settings" method="get" style="margin:0;display:inline">{{$.C.Hidden}}<input type="hidden" name="op" value="addmodel"><input type="hidden" name="id" value="{{.ID}}"><input type="text" name="model" size="22" placeholder="Add a model id" aria-label="Add a model to {{.Name}}"> <button type="submit">Add model</button></form></td></tr>
{{end}}</table>{{else}}<p class="note">No provider yet: add one below.</p>{{end}}
<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="add">
<div class="opt"><span class="lab">Add a provider<div class="desc">{{range .Hints}}{{.}}<br>{{end}}</div></span></div>
<div class="opt"><span class="lab">Provider</span><select name="preset" aria-label="Provider">{{range .Presets}}<option value="{{.ID}}">{{.Name}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">API key<div class="desc">Stored encrypted on this computer and sent only to the provider's address. Not needed for servers on this computer.</div></span><input type="password" name="key" size="28" autocomplete="off" aria-label="API key"></div>
<div class="opt"><span class="lab">Address (local or custom servers)<div class="desc">For example http://127.0.0.1:11434/v1. Plain http only for this computer and your local network.</div></span><input type="text" class="wide" name="base" placeholder="https://…/v1" aria-label="Server address"></div>
<div class="opt"><span class="lab">Name and API (custom servers)</span><input type="text" name="name" size="16" placeholder="My server" aria-label="Name"> <select name="api" aria-label="API"><option value="openai">OpenAI Chat Completions</option><option value="responses">OpenAI Responses</option><option value="anthropic">Anthropic Messages</option><option value="gemini">Gemini generateContent</option></select></div>
<div class="btns"><button type="submit">Add provider</button></div>
</form>
{{if .Choices}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="default">
<div class="opt"><span class="lab">Model for new chats</span><select name="choice" aria-label="Model for new chats">{{range .Choices}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
</form>{{end}}
<h4>What the assistant may do</h4>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="ask">
<div class="opt"><span class="lab">Ask before acting<div class="desc">Ask before each click, typing or page opened. Form submissions, purchases, downloads, uploads and scripts always ask, whatever this setting.</div></span><input type="checkbox" name="on" aria-label="Ask before acting"{{if .Ask}} checked{{end}}></div>
</form>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="scopes">
{{range .Scopes}}<div class="opt"><span class="lab"><code>{{.Name}}</code><div class="desc">{{.Desc}}</div></span><input type="checkbox" name="scope" value="{{.Name}}" aria-label="{{.Name}}"{{if .On}} checked{{end}}></div>
{{end}}</form>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="private">
<div class="opt"><span class="lab">Allow in private windows<div class="desc">Off by default: in private windows the assistant cannot be used.</div></span><input type="checkbox" name="on" aria-label="Allow in private windows"{{if .S.PrivateWindows}} checked{{end}}></div>
</form>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="uploads">
<div class="opt"><span class="lab">Upload folder<div class="desc">With the <code>upload</code> permission, files may be uploaded to pages only from this folder (and each upload asks). Empty: uploads are off.</div><input type="text" class="wide" name="uploaddir" value="{{.S.UploadDir}}" aria-label="Upload folder"></span></div>
</form>
<h4>MCP servers</h4>
<p class="desc">Remote MCP servers (Streamable HTTP) whose tools the assistant may use. Their output is treated as untrusted. Tools a server does not mark read-only ask before running unless you trust the server.</p>
{{if .MCP}}<table class="sites" style="width:100%" id="assist-mcp"><tr><th>Name</th><th>Address</th><th>Token</th><th></th></tr>
{{range .MCP}}<tr><td>{{.Name}}{{if .Off}} <span class="desc">(off)</span>{{end}}{{if .Trusted}} <span class="desc">(trusted)</span>{{end}}</td><td style="word-break:break-all"><code>{{.URL}}</code></td><td>{{if .HasAuth}}set{{else}}none{{end}}</td>
<td><form action="about:settings" method="get" style="margin:0">{{$.C.Hidden}}<input type="hidden" name="url" value="{{.URL}}"><button type="submit" name="op" value="mcpoff">{{if .Off}}Turn on{{else}}Turn off{{end}}</button> <button type="submit" name="op" value="mcptrust">{{if .Trusted}}Don't trust{{else}}Trust{{end}}</button> <button type="submit" name="op" value="mcpremove">Remove</button></form></td></tr>
{{end}}</table>{{end}}
<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="mcpadd">
<div class="opt"><span class="lab">Add a server</span><input type="text" name="name" size="12" placeholder="Name" aria-label="MCP server name"> <input type="text" name="url" size="30" placeholder="https://example.com/mcp" aria-label="MCP server address"> <input type="password" name="token" size="16" autocomplete="off" placeholder="Bearer token (optional)" aria-label="MCP bearer token"> <button type="submit">Add</button></div>
</form>
{{if .Private}}<p class="desc">This profile is in memory: these settings and keys are forgotten when the browser closes.</p>{{end}}`))

type assistProviderView struct {
	ID, Name, Base, API, Key, Models string
	HasKey                           bool
}

type assistOption struct {
	V, L string
	Sel  bool
}

type assistScopeView struct {
	Name, Desc string
	On         bool
}

func assistShortcut() string {
	if runtime.GOOS == "darwin" {
		return "⌘⇧Y"
	}
	return "Ctrl+Shift+Y"
}

func renderAssistSettings(c *engine.SettingsContext) htmltemplate.HTML {
	x := lookupAssistApp(c.Profile)
	if x == nil {
		return htmltemplate.HTML(`<p class="placeholder">The AI assistant is set up in regular windows of the browser.</p>`)
	}
	ks := x.keyStore(3 * time.Second)
	s := readAssistSettings(c.Prefs)
	data := map[string]any{"C": c, "S": s, "Shortcut": assistShortcut(), "Ask": s.AskBeforeActing(),
		"Private": c.Profile == nil || c.Profile.InMemory()}
	switch {
	case ks == nil:
		data["KeyStatus"] = "Opening the key store… (your system may ask to unlock its keyring)"
	case ks.Err() != nil:
		data["KeyStatus"] = "The saved keys can't be read: " + oneLine(ks.Err().Error(), 200) + ". New keys can't be saved until you forget them."
		data["KeyBroken"] = true
	case ks.Mode() == assistant.KeyModeKeyring:
		data["KeyStatus"] = "API keys are encrypted with a key kept in " + ks.Backend() + "."
	case ks.Mode() == assistant.KeyModePlain:
		data["KeyStatus"] = "API keys are stored in the profile folder without the system keyring (obfuscated, not protected from programs that can read your files)."
	default:
		data["KeyStatus"] = "No system keyring is available: API keys are kept in memory only and forgotten when the browser closes."
		data["KeyPlainOffer"] = c.Profile != nil && !c.Profile.InMemory()
	}
	var pv []assistProviderView
	for _, p := range s.Providers {
		pre := assistant.PresetByID(p.Preset)
		api := string(p.API)
		if api == "" && pre != nil {
			api = string(pre.API)
		}
		if p.Preset == "opencode-zen" || p.Preset == "opencode-go" {
			api = "per model"
		}
		v := assistProviderView{ID: p.ID, Name: p.DisplayName(), Base: p.Base(), API: api}
		v.HasKey = ks != nil && ks.Has(p.ID)
		switch {
		case pre != nil && !pre.NeedsKey && !v.HasKey:
			v.Key = "not needed"
		case v.HasKey:
			v.Key = "saved"
		default:
			v.Key = "missing"
		}
		v.Models = strconv.Itoa(len(p.ModelList()))
		pv = append(pv, v)
	}
	data["Providers"] = pv
	var presets []*assistant.Preset
	var hints []string
	for _, p := range assistant.Presets {
		presets = append(presets, p)
		if p.KeyHint != "" {
			hints = append(hints, p.Name+": "+p.KeyHint)
		}
	}
	data["Presets"] = presets
	data["Hints"] = hints
	var opts []assistOption
	def, _ := x.defaultChoice(s)
	for _, ch := range x.modelChoices(s) {
		opts = append(opts, assistOption{V: ch.provider + "|" + ch.model, L: ch.label, Sel: ch == def})
	}
	data["Choices"] = opts
	sc := s.AgentScopes()
	var sv []assistScopeView
	for _, k := range agent.AllScopes {
		sv = append(sv, assistScopeView{Name: string(k), Desc: agent.ScopeDescription(k), On: sc[k]})
	}
	data["Scopes"] = sv
	data["MCP"] = s.MCPServers
	var buf bytes.Buffer
	if err := assistSettingsTmpl.Execute(&buf, data); err != nil {
		return htmltemplate.HTML(`<p class="warn">` + htmltemplate.HTMLEscapeString(err.Error()) + `</p>`)
	}
	return htmltemplate.HTML(buf.String())
}

// assistSettingsAction handles the section's forms (page loop goroutine).
func assistSettingsAction(c *engine.SettingsContext, f url.Values) string {
	x := lookupAssistApp(c.Profile)
	if x == nil {
		return "The AI assistant is set up in regular windows of the browser."
	}
	s := readAssistSettings(c.Prefs)
	save := func(msg string) string {
		if err := writeAssistSettings(c.Prefs, s); err != nil {
			return "Could not save: " + err.Error()
		}
		x.changed()
		return msg
	}
	ks := x.keyStore(5 * time.Second)
	setKey := func(id, key string) string {
		key = strings.TrimSpace(key)
		if key == "" {
			return ""
		}
		if len(key) > 4096 || strings.ContainsAny(key, "\r\n\x00") {
			return "That doesn't look like an API key."
		}
		if ks == nil {
			return "The key store is not ready yet: try again in a moment."
		}
		if err := ks.Set(id, key); err != nil {
			return "Could not save the key: " + oneLine(err.Error(), 200)
		}
		return ""
	}
	switch f.Get("op") {
	case "add":
		pre := assistant.PresetByID(f.Get("preset"))
		if pre == nil {
			return "Choose a provider."
		}
		if len(s.Providers) >= assistant.MaxProviders {
			return "Too many providers."
		}
		p := assistant.ProviderConfig{ID: s.NextCustomID(pre.ID), Preset: pre.ID}
		if base := strings.TrimSpace(f.Get("base")); base != "" || pre.Custom {
			if !pre.Local && !pre.Custom {
				return "The address can only be changed for local and custom servers."
			}
			u, err := assistant.CheckBaseURL(base)
			if err != nil {
				return oneLine(err.Error(), 200)
			}
			p.BaseURL = u
		}
		if pre.Custom {
			p.Name = cleanAgentText(f.Get("name"), 60)
			p.API = assistant.API(f.Get("api"))
			if !p.API.Valid() {
				return "Choose the server's API."
			}
		}
		key := strings.TrimSpace(f.Get("key"))
		if pre.NeedsKey && key == "" {
			return "This provider needs an API key."
		}
		if msg := setKey(p.ID, key); msg != "" {
			return msg
		}
		s.Providers = append(s.Providers, p)
		if s.DefaultProvider == "" {
			s.DefaultProvider = p.ID
		}
		return save(p.DisplayName() + " was added.")
	case "setkey":
		id := f.Get("id")
		if _, ok := s.Provider(id); !ok {
			return ""
		}
		if strings.TrimSpace(f.Get("key")) == "" {
			return "Type the key first."
		}
		if msg := setKey(id, f.Get("key")); msg != "" {
			return msg
		}
		x.changed()
		return "Key saved."
	case "remove":
		id := f.Get("id")
		var keep []assistant.ProviderConfig
		for _, p := range s.Providers {
			if p.ID != id {
				keep = append(keep, p)
			}
		}
		s.Providers = keep
		if ks != nil {
			_ = ks.Delete(id)
		}
		if s.DefaultProvider == id {
			s.DefaultProvider, s.DefaultModel = "", ""
		}
		return save("Provider removed.")
	case "refresh":
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		n, err := x.refreshModels(ctx, f.Get("id"))
		if err != nil {
			return "Could not get the model list: " + oneLine(err.Error(), 240)
		}
		x.changed()
		return strconv.Itoa(n) + " models found."
	case "addmodel":
		m := assistant.CleanModelID(f.Get("model"))
		if m == "" {
			return "Not a valid model id."
		}
		for i := range s.Providers {
			if s.Providers[i].ID == f.Get("id") {
				ms := s.Providers[i].ModelList()
				s.Providers[i].Models = append([]string{m}, ms...)
			}
		}
		return save("Model added.")
	case "default":
		pid, model, _ := strings.Cut(f.Get("choice"), "|")
		if _, ok := s.Provider(pid); !ok {
			return ""
		}
		s.DefaultProvider, s.DefaultModel = pid, assistant.CleanModelID(model)
		return save("")
	case "ask":
		s.ActWithoutAsking = f.Get("on") != "on"
		return save("")
	case "scopes":
		parsed, _ := agent.ParseScopes(strings.Join(f["scope"], ","))
		s.SetScopes(parsed)
		return save("")
	case "private":
		s.PrivateWindows = f.Get("on") == "on"
		return save("")
	case "uploads":
		d, msg := checkUploadDir(f.Get("uploaddir"))
		if msg != "" {
			return msg
		}
		s.UploadDir = d
		return save("")
	case "mcpadd":
		u, err := assistant.CheckMCPURL(f.Get("url"))
		if err != nil {
			return oneLine(err.Error(), 200)
		}
		if len(s.MCPServers) >= assistant.MaxMCPServers {
			return "Too many MCP servers."
		}
		for _, m := range s.MCPServers {
			if m.URL == u {
				return "This server is already in the list."
			}
		}
		name := cleanAgentText(f.Get("name"), 24)
		if name == "" {
			if pu, err := url.Parse(u); err == nil {
				name = pu.Hostname()
			}
		}
		srv := assistant.MCPServer{Name: name, URL: u}
		if tok := strings.TrimSpace(f.Get("token")); tok != "" {
			if msg := setKey(assistant.MCPKeyID(u), tok); msg != "" {
				return msg
			}
			srv.HasAuth = true
		}
		s.MCPServers = append(s.MCPServers, srv)
		return save("MCP server added.")
	case "mcpoff", "mcptrust", "mcpremove":
		u := f.Get("url")
		var keep []assistant.MCPServer
		for _, m := range s.MCPServers {
			if m.URL == u {
				switch f.Get("op") {
				case "mcpoff":
					m.Off = !m.Off
				case "mcptrust":
					m.Trusted = !m.Trusted
				case "mcpremove":
					if ks != nil {
						_ = ks.Delete(assistant.MCPKeyID(u))
					}
					continue
				}
			}
			keep = append(keep, m)
		}
		s.MCPServers = keep
		return save("")
	case "plainkeys":
		if ks == nil {
			return ""
		}
		if err := ks.UsePlaintext(); err != nil {
			return oneLine(err.Error(), 200)
		}
		return "Keys will be stored in the profile folder."
	case "resetkeys":
		if ks == nil {
			return ""
		}
		if err := ks.Reset(); err != nil {
			return oneLine(err.Error(), 200)
		}
		x.changed()
		return "The saved keys were forgotten."
	}
	return ""
}

// changed repaints the panels of the windows (provider or key changed).
func (x *assistApp) changed() {
	if x.a == nil {
		return
	}
	x.a.eachWindow(func(w *Browser) {
		if w.as.open {
			w.as.dirty = true
		}
	})
}
