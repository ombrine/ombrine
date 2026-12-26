package ui

import (
	"bytes"
	"context"
	"encoding/json"
	htmltemplate "html/template"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"browser/agent"
	"browser/assistant"
	"browser/engine"
	"browser/internal/i18n"
	"browser/profile"
)

// The about:settings section "AI assistant": model providers and their
// API keys (stored in the assistant's encrypted key store, never in the
// preferences, never shown again), the default model, the browser tool
// permissions (the MCP scope names), "ask before acting", private
// windows and remote MCP servers.

// assistAutoRefresh fetches a provider's models right after it is added
// (a variable for tests, which must not contact real providers).
var assistAutoRefresh = true

func init() {
	engine.RegisterSettingsSection(engine.SettingsSection{ID: "assistant", Title: "AI assistant", TitleMsg: i18n.M("settings.section.assistant", "AI assistant"), Group: "Advanced", Order: 840, // i18n:ignore (TitleMsg is shown)
		Keywords: "copilot keyboard shortcut", // i18n:ignore (search keywords)
		Render:   renderAssistSettings, Action: assistSettingsAction})
}

var assistSettingsTmpl = htmltemplate.Must(htmltemplate.New("assistant").Funcs(i18n.Funcs()).Parse(`<p class="desc">{{T "settings.assistant.intro" "The assistant in the side panel (toolbar button, {shortcut}) answers questions and can read and operate your tabs with your permission. It uses the model provider you choose below: your messages, and the content of the pages it reads, are sent to that provider. It is off until you add a provider, and nothing is sent anywhere before that." "shortcut" .Shortcut}}</p>
<div class="opt"><span class="lab">{{T "settings.assistant.key_storage" "Key storage"}}<div class="desc" id="assist-keys">{{.KeyStatus}}</div></span>{{if .KeyPlainOffer}}<form action="about:settings" method="get" style="margin:0">{{.C.Hidden}}<button type="submit" name="op" value="plainkeys">{{T "settings.assistant.plain_keys" "Store keys without the keyring"}}</button></form>{{end}}{{if .KeyBroken}}<form action="about:settings" method="get" style="margin:0">{{.C.Hidden}}<button type="submit" name="op" value="resetkeys" data-guard>{{T "settings.assistant.forget_keys" "Forget saved keys"}}</button></form>{{end}}</div>
<h4>{{T "settings.assistant.providers" "Model providers"}}</h4>
{{if .Providers}}<table class="sites" style="width:100%" id="assist-providers"><tr><th>{{T "settings.assistant.provider" "Provider"}}</th><th>{{T "settings.assistant.endpoint" "Endpoint"}}</th><th>{{T "settings.assistant.api_key" "API key"}}</th><th>{{T "settings.assistant.models" "Models"}}</th><th></th></tr>
{{range .Providers}}<tr><td>{{.Name}}</td><td style="word-break:break-all"><code>{{.Base}}</code> <span class="desc">({{.API}})</span></td><td>{{.Key}}</td><td>{{.Models}}</td>
<td><form action="about:settings" method="get" style="margin:0;display:inline">{{$.C.Hidden}}<input type="hidden" name="id" value="{{.ID}}"><button type="submit" name="op" value="refresh">{{T "settings.assistant.refresh_models" "Refresh models"}}</button> <button type="submit" name="op" value="remove">{{T "common.remove" "Remove"}}</button></form></td></tr>
<tr><td colspan="5"><form action="about:settings" method="get" style="margin:0;display:inline">{{$.C.Hidden}}<input type="hidden" name="op" value="setkey"><input type="hidden" name="id" value="{{.ID}}"><input type="password" name="key" size="28" autocomplete="off" placeholder="{{if .HasKey}}{{T "settings.assistant.replace_key" "Replace the API key"}}{{else}}{{T "settings.assistant.api_key" "API key"}}{{end}}" aria-label="{{T "settings.assistant.api_key_for" "API key for {name}" "name" .Name}}"> <button type="submit">{{T "settings.assistant.save_key" "Save key"}}</button></form>
<form action="about:settings" method="get" style="margin:0;display:inline">{{$.C.Hidden}}<input type="hidden" name="op" value="addmodel"><input type="hidden" name="id" value="{{.ID}}"><input type="text" name="model" size="22" placeholder="{{T "settings.assistant.add_model_id" "Add a model ID"}}" aria-label="{{T "settings.assistant.add_model_to" "Add a model to {name}" "name" .Name}}"> <button type="submit">{{T "settings.assistant.add_model" "Add model"}}</button></form>
{{if .Custom}}<form action="about:settings" method="get" style="margin:6px 0 0">{{$.C.Hidden}}<input type="hidden" name="op" value="setheaders"><input type="hidden" name="id" value="{{.ID}}"><span class="desc">{{if .Headers}}{{T "settings.assistant.headers_list" "Extra headers: {names}" "names" .Headers}}{{else}}{{T "settings.assistant.headers_none" "Extra headers: none"}}{{end}}</span><br><textarea name="headers" rows="2" cols="40" placeholder="{{T "settings.assistant.headers_ph" "Name: value (one per line; empty removes them)"}}" aria-label="{{T "settings.assistant.headers_for" "Extra headers for {name}" "name" .Name}}"></textarea> <label><input type="checkbox" name="secret" value="on"> {{T "settings.assistant.secret_values" "secret values"}}</label> <button type="submit">{{T "settings.assistant.save_headers" "Save headers"}}</button></form>{{end}}</td></tr>
{{end}}</table>{{else}}<p class="note">{{T "settings.assistant.no_provider" "No provider yet: add one below."}}</p>{{end}}
<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="add">
<div class="opt"><span class="lab">{{T "settings.assistant.add_provider_title" "Add a provider"}}<div class="desc">{{range .Hints}}{{.}}<br>{{end}}</div></span></div>
<div class="opt"><span class="lab">{{T "settings.assistant.provider" "Provider"}}</span><select name="preset" aria-label="{{T "settings.assistant.provider" "Provider"}}">{{range .Presets}}<option value="{{.V}}">{{.L}}</option>{{end}}</select></div>
<div class="opt"><span class="lab">{{T "settings.assistant.api_key" "API key"}}<div class="desc">{{T "settings.assistant.api_key_desc" "Stored encrypted on this computer and sent only to the provider's address. Not needed for servers on this computer."}}</div></span><input type="password" name="key" size="28" autocomplete="off" aria-label="{{T "settings.assistant.api_key" "API key"}}"></div>
<div class="opt"><span class="lab">{{T "settings.assistant.address" "Address (local or custom servers)"}}<div class="desc">{{T "settings.assistant.address_desc" "For example {example}. Plain HTTP only for this computer and your local network." "example" "http://127.0.0.1:11434/v1"}}</div></span><input type="text" class="wide" name="base" placeholder="https://…/v1" aria-label="{{T "settings.assistant.server_address" "Server address"}}"></div>
<div class="opt"><span class="lab">{{T "settings.assistant.headers" "Extra headers (custom servers)"}}<div class="desc">{{T "settings.assistant.headers_desc" "One per line, as Name: value; {session} is replaced by the chat's random id (OpenCode needs x-opencode-session: {session}). Secret values are stored like the API key." "session" "{session}"}}</div></span><textarea name="headers" rows="2" cols="36" placeholder="x-opencode-session: {session}" aria-label="{{T "settings.assistant.extra_headers" "Extra headers"}}"></textarea> <label><input type="checkbox" name="secret" value="on"> {{T "settings.assistant.secret_values" "secret values"}}</label></div>
<div class="opt"><span class="lab">{{T "settings.assistant.name_api" "Name and API (custom servers)"}}</span><input type="text" name="name" size="16" placeholder="{{T "settings.assistant.my_server" "My server"}}" aria-label="{{T "settings.assistant.name" "Name"}}"> <select name="api" aria-label="API">{{range .APIs}}<option value="{{.V}}">{{.L}}</option>{{end}}</select></div>
<div class="btns"><button type="submit">{{T "settings.assistant.add_provider" "Add provider"}}</button></div>
</form>
{{if .Choices}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="default">
<div class="opt"><span class="lab">{{T "settings.assistant.default_model" "Model for new chats"}}</span><select name="choice" aria-label="{{T "settings.assistant.default_model" "Model for new chats"}}">{{range .Choices}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
</form>{{end}}
<h4>{{T "settings.assistant.may_do" "What the assistant may do"}}</h4>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="ask">
<div class="opt"><span class="lab">{{T "settings.assistant.ask" "Ask before acting"}}<div class="desc">{{T "settings.assistant.ask_desc" "Ask before each click, typing or page opened. Form submissions, purchases, downloads, uploads, scripts and data sent to other sites always ask, whatever this setting (except in YOLO mode). The panel's mode button changes this for one chat."}}</div></span><input type="checkbox" name="on" aria-label="{{T "settings.assistant.ask" "Ask before acting"}}"{{if .Ask}} checked{{end}}></div>
</form>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="scopes">
{{range .Scopes}}<div class="opt" data-keywords="{{.Name}}"><span class="lab">{{.Desc}}</span><input type="checkbox" name="scope" value="{{.Name}}" aria-label="{{.Desc}}"{{if .On}} checked{{end}}></div>
{{end}}</form>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="private">
<div class="opt"><span class="lab">{{T "settings.assistant.private" "Allow in private windows"}}<div class="desc">{{T "settings.assistant.private_desc" "Off by default: in private windows the assistant cannot be used."}}</div></span><input type="checkbox" name="on" aria-label="{{T "settings.assistant.private" "Allow in private windows"}}"{{if .S.PrivateWindows}} checked{{end}}></div>
</form>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="keepyolo">
<div class="opt"><span class="lab">{{T "settings.assistant.keep_yolo" "Keep YOLO on for this profile"}}<div class="desc"><strong>{{T "settings.assistant.warning" "Warning:"}}</strong> {{T "settings.assistant.keep_yolo_desc" "every new chat starts in YOLO mode, where the assistant acts without asking. It can submit forms, buy things, download files and send page data to other sites, and prompt injection on any page you visit can take over. Off by default, never in private windows. Without this, YOLO is turned on for one chat from the panel's mode button and ends with the chat."}}</div></span><input type="checkbox" name="on" aria-label="{{T "settings.assistant.keep_yolo" "Keep YOLO on for this profile"}}"{{if .S.KeepYolo}} checked{{end}}></div>
</form>
<h4>{{T "settings.assistant.panel" "Panel"}}</h4>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="translate">
<div class="opt"><span class="lab">{{T "settings.assistant.translate_to" "Translate pages to"}}<div class="desc">{{T "settings.assistant.translate_desc" "The language of the panel's Translate page button. The translation is made by your model provider and shown in the panel."}}</div></span><select name="lang" aria-label="{{T "settings.assistant.translate_to" "Translate pages to"}}"><option value=""{{if not .S.TranslateTo}} selected{{end}}>{{T "settings.assistant.browser_lang" "Browser language ({lang})" "lang" .BrowserLang}}</option>{{range .Langs}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
</form>
{{if not .Private}}<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="savechats">
<div class="opt"><span class="lab">{{T "settings.assistant.save_chats" "Save chats"}}<div class="desc">{{T "settings.assistant.save_chats_desc" "Off by default. Chats are kept in the profile folder (not encrypted) and listed by the panel's history button; private windows never save them."}}</div></span><input type="checkbox" name="on" aria-label="{{T "settings.assistant.save_chats" "Save chats"}}"{{if .S.SaveChats}} checked{{end}}></div>
</form>
{{if .SavedChats}}<form action="about:settings" method="get">{{.C.Hidden}}<div class="opt"><span class="lab">{{T "settings.assistant.saved_chats" "Saved chats"}}<div class="desc" id="assist-saved">{{T "settings.assistant.saved_n" "{n, plural, one {# chat saved} other {# chats saved}}" "n" .SavedChats}}</div></span><button type="submit" name="op" value="clearchats" data-guard>{{T "settings.assistant.delete_chats" "Delete saved chats"}}</button></div></form>{{end}}{{end}}
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="uploads">
<div class="opt"><span class="lab">{{T "settings.assistant.upload_folder" "Upload folder"}}<div class="desc">{{T "settings.assistant.upload_desc" "With \"{scope}\" on, files may be uploaded to pages only from this folder (and each upload asks). Empty: uploads are off." "scope" .UploadScope}}</div><input type="text" class="wide" name="uploaddir" value="{{.S.UploadDir}}" aria-label="{{T "settings.assistant.upload_folder" "Upload folder"}}"></span></div>
</form>
<form action="about:settings" method="get" data-apply="change">{{.C.Hidden}}<input type="hidden" name="op" value="copilot">
<div class="opt" data-keywords="copilot key keyboard shortcut f23"><span class="lab">{{T "settings.assistant.copilot_key" "Copilot key"}}<div class="desc">{{T "settings.assistant.copilot_key_desc" "Action for the keyboard's Copilot key (Shift+Super+F23 / Shift+Win+F23) when the browser window has focus. On Windows, the system may handle this key first if it is bound to another app."}}</div></span><select name="action" aria-label="{{T "settings.assistant.copilot_key" "Copilot key"}}">{{range .CopilotActions}}<option value="{{.V}}"{{if .Sel}} selected{{end}}>{{.L}}</option>{{end}}</select></div>
</form>
<h4>{{T "settings.assistant.mcp" "MCP servers"}}</h4>
<p class="desc">{{T "settings.assistant.mcp_desc" "Remote MCP servers (Streamable HTTP) whose tools the assistant may use. Their output is treated as untrusted. Tools a server does not mark read-only ask before running unless you trust the server."}}</p>
{{if .MCP}}<table class="sites" style="width:100%" id="assist-mcp"><tr><th>{{T "settings.assistant.name" "Name"}}</th><th>{{T "settings.assistant.mcp_address" "Address"}}</th><th>{{T "settings.assistant.token" "Token"}}</th><th></th></tr>
{{range .MCP}}<tr><td>{{.Name}}{{if .Off}} <span class="desc">{{T "settings.assistant.mcp_off" "(off)"}}</span>{{end}}{{if .Trusted}} <span class="desc">{{T "settings.assistant.mcp_trusted" "(trusted)"}}</span>{{end}}</td><td style="word-break:break-all"><code>{{.URL}}</code></td><td>{{if .HasAuth}}{{T "settings.assistant.token_set" "set"}}{{else}}{{T "settings.assistant.token_none" "none"}}{{end}}</td>
<td><form action="about:settings" method="get" style="margin:0">{{$.C.Hidden}}<input type="hidden" name="url" value="{{.URL}}"><button type="submit" name="op" value="mcpoff">{{if .Off}}{{T "settings.assistant.turn_on" "Turn on"}}{{else}}{{T "settings.assistant.turn_off" "Turn off"}}{{end}}</button> <button type="submit" name="op" value="mcptrust">{{if .Trusted}}{{T "settings.assistant.untrust" "Don't trust"}}{{else}}{{T "settings.assistant.trust" "Trust"}}{{end}}</button> <button type="submit" name="op" value="mcpremove">{{T "common.remove" "Remove"}}</button></form></td></tr>
{{end}}</table>{{end}}
<form action="about:settings" method="get">{{.C.Hidden}}<input type="hidden" name="op" value="mcpadd">
<div class="opt"><span class="lab">{{T "settings.assistant.add_server" "Add a server"}}</span><input type="text" name="name" size="12" placeholder="{{T "settings.assistant.name" "Name"}}" aria-label="{{T "settings.assistant.mcp_name" "MCP server name"}}"> <input type="text" name="url" size="30" placeholder="https://example.com/mcp" aria-label="{{T "settings.assistant.mcp_url" "MCP server address"}}"> <input type="password" name="token" size="16" autocomplete="off" placeholder="{{T "settings.assistant.token_ph" "Bearer token (optional)"}}" aria-label="{{T "settings.assistant.mcp_token" "MCP bearer token"}}"> <button type="submit">{{T "common.add" "Add"}}</button></div>
</form>
{{if .Private}}<p class="desc">{{T "settings.assistant.in_memory" "This profile is in memory: these settings and keys are forgotten when the browser closes."}}</p>{{end}}`))

type assistProviderView struct {
	ID, Name, Base, API, Key, Models string
	HasKey                           bool
	Custom                           bool
	Headers                          string // extra header names (custom providers)
}

type assistOption struct {
	V, L string
	Sel  bool
}

type assistScopeView struct {
	Name, Desc string
	On         bool
}

func assistShortcut() string { return accelLabel(true, "Y") }

func renderAssistSettings(c *engine.SettingsContext) htmltemplate.HTML {
	x := lookupAssistApp(c.Profile)
	if x == nil {
		return htmltemplate.HTML(`<p class="placeholder">` + htmltemplate.HTMLEscapeString(i18n.T("settings.assistant.regular_only", "The AI assistant is set up in regular windows of the browser.")) + `</p>`)
	}
	ks := x.keyStore(3 * time.Second)
	s := readAssistSettings(c.Prefs)
	data := map[string]any{"C": c, "S": s, "Shortcut": assistShortcut(), "Ask": s.AskBeforeActing(),
		"Private": c.Profile == nil || c.Profile.InMemory()}
	switch {
	case ks == nil:
		data["KeyStatus"] = i18n.T("settings.assistant.keys_opening", "Opening the key store… (your system may ask to unlock its keyring)")
	case ks.Err() != nil:
		data["KeyStatus"] = i18n.T("settings.assistant.keys_broken", "The saved keys can't be read: {err}. New keys can't be saved until you forget them.", "err", oneLine(ks.Err().Error(), 200))
		data["KeyBroken"] = true
	case ks.Mode() == assistant.KeyModeKeyring:
		data["KeyStatus"] = i18n.T("settings.assistant.keys_keyring", "API keys are encrypted with a key kept in {backend}.", "backend", assistBackendLabel(ks.Backend()))
	case ks.Mode() == assistant.KeyModePlain:
		data["KeyStatus"] = i18n.T("settings.assistant.keys_plain", "API keys are stored in the profile folder without the system keyring (obfuscated, not protected from programs that can read your files).")
	default:
		data["KeyStatus"] = i18n.T("settings.assistant.keys_memory", "No system keyring is available: API keys are kept in memory only and forgotten when the browser closes.")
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
			api = i18n.T("settings.assistant.api_per_model", "per model")
		}
		v := assistProviderView{ID: p.ID, Name: p.DisplayName(), Base: p.Base(), API: api}
		v.HasKey = ks != nil && ks.Has(p.ID)
		switch {
		case pre != nil && !pre.NeedsKey && !v.HasKey:
			v.Key = i18n.T("settings.assistant.key_not_needed", "not needed")
		case v.HasKey:
			v.Key = i18n.T("settings.assistant.key_saved", "saved")
		default:
			v.Key = i18n.T("settings.assistant.key_missing", "missing")
		}
		v.Models = strconv.Itoa(len(p.ModelList()))
		if pre != nil && pre.Custom {
			v.Custom = true
			var hs []string
			for _, n := range p.HeaderNames() {
				for _, sn := range p.SecretHeaders {
					if sn == n {
						n = i18n.T("settings.assistant.header_secret", "{name} (secret)", "name", n)
						break
					}
				}
				hs = append(hs, n)
			}
			v.Headers = strings.Join(hs, ", ")
		}
		pv = append(pv, v)
	}
	data["Providers"] = pv
	var presets []assistOption // assistant_names.go
	var hints []string
	for _, p := range assistant.Presets {
		presets = append(presets, assistOption{V: p.ID, L: assistPresetName(p)})
		if p.KeyHint != "" {
			hints = append(hints, assistPresetName(p)+": "+assistKeyHint(p))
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
		sv = append(sv, assistScopeView{Name: string(k), Desc: assistScopeLabel(k), On: sc[k]})
	}
	data["Scopes"] = sv
	data["UploadScope"] = assistScopeLabel(agent.ScopeUpload)
	data["MCP"] = s.MCPServers
	data["BrowserLang"] = langNameOfEnglish(assistBrowserLang())
	var langs []assistOption
	for _, l := range assistant.Languages {
		langs = append(langs, assistOption{V: l.Tag, L: langLabel(l.Tag), Sel: l.Tag == s.TranslateTo})
	}
	data["Langs"] = langs
	data["APIs"] = []assistOption{ // API names (not translated)
		{V: "openai", L: "OpenAI Chat Completions"}, // i18n:ignore
		{V: "responses", L: "OpenAI Responses"},     // i18n:ignore
		{V: "anthropic", L: "Anthropic Messages"},   // i18n:ignore
		{V: "gemini", L: "Gemini generateContent"},  // i18n:ignore
	}
	data["SavedChats"] = x.chatCount()
	var copilotCur string
	if c.Prefs != nil {
		copilotCur = c.Prefs.Get().CopilotKey
	}
	data["CopilotActions"] = copilotActionOptions(copilotCur)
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
		return i18n.T("settings.assistant.regular_only", "The AI assistant is set up in regular windows of the browser.")
	}
	s := readAssistSettings(c.Prefs)
	saveFailed := false
	save := func(msg string) string {
		if err := writeAssistSettings(c.Prefs, s); err != nil {
			saveFailed = true
			return i18n.T("settings.assistant.save_failed", "Could not save: {err}", "err", err.Error())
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
			return i18n.T("settings.assistant.bad_key", "That doesn't look like an API key.")
		}
		if ks == nil {
			return i18n.T("settings.assistant.keys_not_ready", "The key store is not ready yet: try again in a moment.")
		}
		if err := ks.Set(id, key); err != nil {
			return i18n.T("settings.assistant.key_save_failed", "Could not save the key: {err}", "err", oneLine(err.Error(), 200))
		}
		return ""
	}
	// setHeaders stores a custom provider's extra headers: in the
	// settings, or (secret) like its key.
	setHeaders := func(p *assistant.ProviderConfig, h map[string]string, secret bool) string {
		p.Headers, p.SecretHeaders = nil, nil
		if ks != nil {
			_ = ks.Delete(assistant.HeaderKeyID(p.ID))
		}
		if len(h) == 0 {
			return ""
		}
		if !secret {
			p.Headers = h
			return ""
		}
		if ks == nil {
			return i18n.T("settings.assistant.keys_not_ready", "The key store is not ready yet: try again in a moment.")
		}
		raw, _ := json.Marshal(h)
		if err := ks.Set(assistant.HeaderKeyID(p.ID), string(raw)); err != nil {
			return i18n.T("settings.assistant.headers_save_failed", "Could not save the headers: {err}", "err", oneLine(err.Error(), 200))
		}
		for k := range h {
			p.SecretHeaders = append(p.SecretHeaders, k)
		}
		sort.Strings(p.SecretHeaders)
		return ""
	}
	switch f.Get("op") {
	case "add":
		pre := assistant.PresetByID(f.Get("preset"))
		if pre == nil {
			return i18n.T("settings.assistant.choose_provider", "Choose a provider.")
		}
		if len(s.Providers) >= assistant.MaxProviders {
			return i18n.T("settings.assistant.too_many_providers", "Too many providers.")
		}
		p := assistant.ProviderConfig{ID: s.NextCustomID(pre.ID), Preset: pre.ID}
		if base := strings.TrimSpace(f.Get("base")); base != "" || pre.Custom {
			if !pre.Local && !pre.Custom {
				return i18n.T("settings.assistant.address_fixed", "The address can only be changed for local and custom servers.")
			}
			u, err := assistant.CheckBaseURL(base)
			if err != nil {
				return oneLine(err.Error(), 200)
			}
			p.BaseURL = u
		}
		var hdrs map[string]string
		if pre.Custom {
			p.Name = cleanAgentText(f.Get("name"), 60)
			p.API = assistant.API(f.Get("api"))
			if !p.API.Valid() {
				return i18n.T("settings.assistant.choose_api", "Choose the server's API.")
			}
			h, err := assistant.ParseExtraHeaders(f.Get("headers"))
			if err != nil {
				return i18n.T("settings.assistant.headers_bad", "Extra headers: {err}.", "err", oneLine(err.Error(), 200))
			}
			hdrs = h
		} else if strings.TrimSpace(f.Get("headers")) != "" {
			return i18n.T("settings.assistant.headers_custom_only", "Extra headers are only for custom servers.")
		}
		key := strings.TrimSpace(f.Get("key"))
		if pre.NeedsKey && key == "" {
			return i18n.T("settings.assistant.needs_key", "This provider needs an API key.")
		}
		if msg := setKey(p.ID, key); msg != "" {
			return msg
		}
		if msg := setHeaders(&p, hdrs, f.Get("secret") == "on"); msg != "" {
			return msg
		}
		s.Providers = append(s.Providers, p)
		if s.DefaultProvider == "" {
			s.DefaultProvider = p.ID
		}
		msg := save(i18n.T("settings.assistant.added", "{name} was added.", "name", p.DisplayName()))
		if !assistAutoRefresh || saveFailed || pre.NeedsKey && key == "" {
			return msg
		}
		// fetch the model list now that the key is saved
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if n, err := x.refreshModels(ctx, p.ID); err != nil {
			msg += " " + i18n.T("settings.assistant.added_no_models", "Its model list could not be fetched ({err}): press Refresh models, or add a model by hand.", "err", oneLine(err.Error(), 160))
		} else {
			msg += " " + i18n.T("settings.assistant.models_found", "{n, plural, one {# model found.} other {# models found.}}", "n", n)
		}
		x.changed()
		return msg
	case "setheaders":
		i := -1
		for j := range s.Providers {
			if s.Providers[j].ID == f.Get("id") {
				i = j
			}
		}
		if i < 0 {
			return ""
		}
		if pre := assistant.PresetByID(s.Providers[i].Preset); pre == nil || !pre.Custom {
			return i18n.T("settings.assistant.headers_custom_only", "Extra headers are only for custom servers.")
		}
		h, err := assistant.ParseExtraHeaders(f.Get("headers"))
		if err != nil {
			return i18n.T("settings.assistant.headers_bad", "Extra headers: {err}.", "err", oneLine(err.Error(), 200))
		}
		if msg := setHeaders(&s.Providers[i], h, f.Get("secret") == "on"); msg != "" {
			return msg
		}
		return save(i18n.T("settings.assistant.headers_saved", "Headers saved."))
	case "setkey":
		id := f.Get("id")
		if _, ok := s.Provider(id); !ok {
			return ""
		}
		if strings.TrimSpace(f.Get("key")) == "" {
			return i18n.T("settings.assistant.type_key", "Type the key first.")
		}
		if msg := setKey(id, f.Get("key")); msg != "" {
			return msg
		}
		x.changed()
		return i18n.T("settings.assistant.key_saved_msg", "Key saved.")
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
			_ = ks.Delete(assistant.HeaderKeyID(id))
		}
		if s.DefaultProvider == id {
			s.DefaultProvider, s.DefaultModel = "", ""
		}
		return save(i18n.T("settings.assistant.provider_removed", "Provider removed."))
	case "refresh":
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		n, err := x.refreshModels(ctx, f.Get("id"))
		if err != nil {
			return i18n.T("settings.assistant.models_failed", "Could not get the model list: {err}", "err", oneLine(err.Error(), 240))
		}
		x.changed()
		return i18n.T("settings.assistant.models_found", "{n, plural, one {# model found.} other {# models found.}}", "n", n)
	case "addmodel":
		m := assistant.CleanModelID(f.Get("model"))
		if m == "" {
			return i18n.T("settings.assistant.bad_model", "Not a valid model id.")
		}
		for i := range s.Providers {
			if s.Providers[i].ID == f.Get("id") {
				ms := s.Providers[i].ModelList()
				s.Providers[i].Models = append([]string{m}, ms...)
			}
		}
		return save(i18n.T("settings.assistant.model_added", "Model added."))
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
	case "keepyolo":
		s.KeepYolo = f.Get("on") == "on"
		if s.KeepYolo {
			return save(i18n.T("settings.assistant.yolo_on", "YOLO mode is on for every new chat: the assistant will act without asking."))
		}
		return save("")
	case "translate":
		lang := f.Get("lang")
		if lang != "" && assistant.LanguageName(lang) == "" {
			return ""
		}
		s.TranslateTo = lang
		return save("")
	case "savechats":
		if c.Profile == nil || c.Profile.InMemory() {
			return i18n.T("settings.assistant.chats_private", "Chats are not saved in private windows.")
		}
		s.SaveChats = f.Get("on") == "on"
		return save("")
	case "clearchats":
		if err := x.chatStore().DeleteAll(); err != nil {
			return i18n.T("settings.assistant.chats_delete_failed", "Could not delete the saved chats: {err}", "err", oneLine(err.Error(), 200))
		}
		x.chatsChanged()
		return i18n.T("settings.assistant.chats_deleted", "Saved chats deleted.")
	case "uploads":
		var extra []string
		if c.Profile != nil && c.Profile.Dir() != "" {
			extra = append(extra, c.Profile.Dir())
		}
		d, msg := checkUploadDir(f.Get("uploaddir"), extra...)
		if msg != "" {
			return msg
		}
		s.UploadDir = d
		return save("")
	case "copilot":
		if c.Prefs == nil {
			return ""
		}
		act := f.Get("action")
		if !copilotValidID(act) {
			return ""
		}
		if err := c.Prefs.Update(func(p *profile.Prefs) {
			if act == copilotActionAssistant {
				p.CopilotKey = ""
			} else {
				p.CopilotKey = act
			}
		}); err != nil {
			return i18n.T("settings.assistant.save_failed", "Could not save: {err}", "err", err.Error())
		}
		return ""
	case "mcpadd":
		u, err := assistant.CheckMCPURL(f.Get("url"))
		if err != nil {
			return oneLine(err.Error(), 200)
		}
		if len(s.MCPServers) >= assistant.MaxMCPServers {
			return i18n.T("settings.assistant.too_many_mcp", "Too many MCP servers.")
		}
		for _, m := range s.MCPServers {
			if m.URL == u {
				return i18n.T("settings.assistant.mcp_dup", "This server is already in the list.")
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
		return save(i18n.T("settings.assistant.mcp_added", "MCP server added."))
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
		return i18n.T("settings.assistant.keys_plain_on", "Keys will be stored in the profile folder.")
	case "resetkeys":
		if ks == nil {
			return ""
		}
		if err := ks.Reset(); err != nil {
			return oneLine(err.Error(), 200)
		}
		x.changed()
		return i18n.T("settings.assistant.keys_forgotten", "The saved keys were forgotten.")
	}
	return ""
}

// assistScopeLabel is the user-facing text of a browser tool scope
// (agent.ScopeDescription, translated).
func assistScopeLabel(s agent.Scope) string {
	switch s {
	case agent.ScopeInspect:
		return i18n.T("settings.assistant.scope_inspect", "Read pages (snapshots, screenshots, console, network)")
	case agent.ScopeInteract:
		return i18n.T("settings.assistant.scope_interact", "Navigate, click, type and manage tabs")
	case agent.ScopeEval:
		return i18n.T("settings.assistant.scope_eval", "Run JavaScript in pages")
	case agent.ScopeStorage:
		return i18n.T("settings.assistant.scope_storage", "Read cookies and site storage")
	case agent.ScopeStorageWrite:
		return i18n.T("settings.assistant.scope_storage_write", "Change cookies and site storage")
	case agent.ScopeUpload:
		return i18n.T("settings.assistant.scope_upload", "Upload files from the allowed folder")
	case agent.ScopeBrowserData:
		return i18n.T("settings.assistant.scope_browser_data", "Search history, bookmarks and downloads")
	case agent.ScopeAllTabs:
		return i18n.T("settings.assistant.scope_all_tabs", "Access all open tabs, not only tabs the agent opens")
	}
	return agent.ScopeDescription(s)
}

// changed repaints the panels of the windows (provider or key changed).
func (x *assistApp) changed() {
	if x.a == nil {
		return
	}
	x.a.eachWindow(func(w *Browser) {
		if w.as != nil && w.as.open {
			w.as.dirty = true
		}
	})
}
