package assistant

import (
	"encoding/json"
	"strings"

	"browser/agent"
)

// Settings is the assistant's configuration (profile prefs, section
// "assistant"). API keys and MCP tokens are not here: they live in the
// KeyStore.
type Settings struct {
	Providers []ProviderConfig `json:"providers,omitempty"`
	// DefaultProvider/DefaultModel are used for new chats.
	DefaultProvider string `json:"defaultProvider,omitempty"`
	DefaultModel    string `json:"defaultModel,omitempty"`
	// Scopes are the agent scopes the assistant's browser tools get (the
	// MCP scope names). nil: DefaultScopes; empty (not nil): none. Never
	// omitted when empty: "scopes":[] (every permission turned off) must
	// not come back as the defaults (null or absent does).
	Scopes []string `json:"scopes"`
	// ActWithoutAsking turns "ask before acting" off for clicks, typing
	// and navigation (consequential actions always ask).
	ActWithoutAsking bool `json:"actWithoutAsking,omitempty"`
	// PrivateWindows enables the assistant in private windows.
	PrivateWindows bool        `json:"privateWindows,omitempty"`
	MCPServers     []MCPServer `json:"mcpServers,omitempty"`
	// UploadDir is the only folder uploads may come from ("" = off).
	UploadDir string `json:"uploadDir,omitempty"`
	// MaxSteps bounds the model calls per message (0 = default).
	MaxSteps int `json:"maxSteps,omitempty"`
	// PanelWidth is the side panel's width in chrome px (0 = default),
	// set by dragging its edge.
	PanelWidth int `json:"panelWidth,omitempty"`
	// SaveChats keeps chats in the profile (ChatStore); off by default
	// and never in private windows.
	SaveChats bool `json:"saveChats,omitempty"`
	// TranslateTo is the language tag "Translate page" uses ("" = the
	// browser's language).
	TranslateTo string `json:"translateTo,omitempty"`
	// KeepYolo starts every chat of the profile in YOLO mode (no
	// confirmations at all; ui/assistant_mode.go). Off by default; never
	// in private windows.
	KeepYolo bool `json:"keepYolo,omitempty"`
	// TranslateAlways are the languages (primary subtags) whose pages are
	// translated in place without a click (translate_prefs.go; opt-in,
	// never in private windows); TranslateNever the sites never
	// translated; TranslateAutoOK: the user acknowledged that automatic
	// translation sends page text to the provider; TranslateRecent the
	// target languages chosen in the translation bar, newest last.
	TranslateAlways []string `json:"translateAlways,omitempty"`
	TranslateNever  []string `json:"translateNever,omitempty"`
	TranslateAutoOK bool     `json:"translateAutoOK,omitempty"`
	TranslateRecent []string `json:"translateRecent,omitempty"`
}

// Bounds of stored settings (a damaged or hostile prefs file is cut to
// them).
const (
	MaxProviders    = 32
	MaxMCPServers   = 32
	maxStoredModels = 500
)

// DefaultScopes: read pages, act on them, all tabs (the assistant works
// on the tab the user is looking at). Not: JavaScript, storage, uploads,
// browsing data.
func DefaultScopes() agent.Scopes {
	return agent.Scopes{agent.ScopeInspect: true, agent.ScopeInteract: true, agent.ScopeAllTabs: true}
}

// AgentScopes returns the configured scopes. Unknown names grant
// nothing (a damaged list never widens to the defaults).
func (s *Settings) AgentScopes() agent.Scopes {
	if s.Scopes == nil {
		return DefaultScopes()
	}
	sc := agent.Scopes{}
	for _, n := range s.Scopes {
		for _, k := range agent.AllScopes {
			if string(k) == strings.TrimSpace(n) {
				sc[k] = true
			}
		}
	}
	return sc
}

// SetScopes stores sc.
func (s *Settings) SetScopes(sc agent.Scopes) {
	s.Scopes = []string{}
	for _, k := range agent.AllScopes {
		if sc[k] {
			s.Scopes = append(s.Scopes, string(k))
		}
	}
}

// AskBeforeActing reports whether RiskAct calls are confirmed.
func (s *Settings) AskBeforeActing() bool { return !s.ActWithoutAsking }

// Provider returns the configured provider with id.
func (s *Settings) Provider(id string) (ProviderConfig, bool) {
	for _, p := range s.Providers {
		if p.ID == id {
			return p, true
		}
	}
	return ProviderConfig{}, false
}

// ParseSettings decodes stored settings, dropping invalid entries.
func ParseSettings(raw []byte) Settings {
	var s Settings
	if len(raw) == 0 || len(raw) > 4<<20 || json.Unmarshal(raw, &s) != nil {
		return Settings{}
	}
	s.normalize()
	return s
}

// Marshal encodes s for the prefs.
func (s Settings) Marshal() ([]byte, error) {
	s.normalize()
	return json.Marshal(s)
}

func (s *Settings) normalize() {
	var ps []ProviderConfig
	seen := map[string]bool{}
	for _, p := range s.Providers {
		pre := PresetByID(p.Preset)
		if pre == nil || p.ID == "" || len(p.ID) > 64 || seen[p.ID] || len(ps) >= MaxProviders {
			continue
		}
		seen[p.ID] = true
		p.Name = oneLineCut(p.Name, 60)
		if p.BaseURL != "" {
			if u, err := CheckBaseURL(p.BaseURL); err == nil && (pre.Local || pre.Custom) {
				p.BaseURL = u
			} else {
				p.BaseURL = ""
			}
		}
		if !p.API.Valid() || !pre.Custom {
			p.API = ""
		}
		var ms []string
		for _, m := range p.Models {
			if m = cleanModelID(m); m != "" && len(ms) < maxStoredModels {
				ms = append(ms, m)
			}
		}
		p.Models = ms
		p.normalizeHeaders(pre.Custom)
		ps = append(ps, p)
	}
	s.Providers = ps
	if _, ok := s.Provider(s.DefaultProvider); !ok {
		s.DefaultProvider = ""
		if len(ps) > 0 {
			s.DefaultProvider = ps[0].ID
		}
	}
	s.DefaultModel = cleanModelID(s.DefaultModel)
	if s.Scopes != nil {
		s.SetScopes(s.AgentScopes())
	}
	var ms []MCPServer
	for _, m := range s.MCPServers {
		u, err := CheckMCPURL(m.URL)
		if err != nil || len(ms) >= MaxMCPServers {
			continue
		}
		m.URL = u
		m.Name = toolName(oneLineCut(m.Name, 24))
		ms = append(ms, m)
	}
	s.MCPServers = ms
	if s.MaxSteps < 0 || s.MaxSteps > 200 {
		s.MaxSteps = 0
	}
	if len(s.UploadDir) > 4096 {
		s.UploadDir = ""
	}
	if s.PanelWidth < 0 || s.PanelWidth > 4000 {
		s.PanelWidth = 0
	}
	if LanguageName(s.TranslateTo) == "" {
		s.TranslateTo = ""
	}
	s.normalizeTranslate() // translate_prefs.go
}

// NextCustomID returns an unused id for a new provider of preset.
func (s *Settings) NextCustomID(preset string) string {
	if _, used := s.Provider(preset); !used {
		return preset
	}
	for i := 2; i < 1000; i++ {
		id := preset + "-" + itoa(i)
		if _, used := s.Provider(id); !used {
			return id
		}
	}
	return preset + "-" + randomHex(4)
}

func itoa(i int) string {
	b, _ := json.Marshal(i)
	return string(b)
}
