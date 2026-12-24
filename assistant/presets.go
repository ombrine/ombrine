package assistant

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"sort"
	"strings"
)

// Preset describes a provider the user can configure: its wire API,
// endpoint, authentication, quirks and default models. Default model
// lists are a fallback for when the endpoint's model list cannot be
// fetched; the settings page offers "Refresh models".
type Preset struct {
	ID       string
	Name     string
	API      API
	BaseURL  string
	Auth     AuthStyle // "" = the API's native style
	NeedsKey bool
	// KeyHint tells the user where keys come from (settings page).
	KeyHint string
	// Local: a server on this computer (no key, base URL editable).
	Local bool
	// Custom: the user gives the base URL and API.
	Custom bool
	Models []string
	// ModelsURL overrides {base}/models for the model list.
	ModelsURL string
	// Quirks of OpenAI-compatible servers.
	MaxTokensField  string
	NoStreamOptions bool
	ShortIDs        bool
	// SessionHeader names a header carrying a stable per-conversation id
	// (OpenCode Go requires x-opencode-session for routing and caching).
	SessionHeader string
	// Route picks the API and base URL for a model (gateways that serve
	// each model family through its native API).
	Route func(base, model string) (API, string)
}

// Presets lists the built-in providers in display order.
var Presets = []*Preset{
	{ID: "anthropic", Name: "Anthropic (Claude)", API: APIAnthropic, BaseURL: "https://api.anthropic.com/v1", NeedsKey: true,
		KeyHint: "Create a key in the Claude Console (platform.claude.com).",
		Models:  []string{"claude-sonnet-5-6", "claude-opus-5-6", "claude-haiku-5-5"}},
	{ID: "openai", Name: "OpenAI (ChatGPT models)", API: APIResponses, BaseURL: "https://api.openai.com/v1", NeedsKey: true,
		KeyHint: "Create a key on platform.openai.com. ChatGPT subscriptions do not include API access.",
		Models:  []string{"gpt-6.2-astra", "gpt-6.2-sol", "gpt-6.1-terra"}},
	{ID: "google", Name: "Google Gemini", API: APIGemini, BaseURL: "https://generativelanguage.googleapis.com/v1beta", NeedsKey: true,
		KeyHint: "Create a key in Google AI Studio (aistudio.google.com).",
		Models:  []string{"gemini-flash-latest", "gemini-4-neon", "gemini-4-hydrogen", "gemini-3.8-flash"}},
	{ID: "mistral", Name: "Mistral", API: APIOpenAI, BaseURL: "https://api.mistral.ai/v1", NeedsKey: true,
		KeyHint: "Create a key on console.mistral.ai.", MaxTokensField: "max_tokens", NoStreamOptions: true, ShortIDs: true,
		Models: []string{"mistral-large-latest", "mistral-medium-latest", "mistral-small-latest"}},
	{ID: "xai", Name: "xAI (Grok)", API: APIOpenAI, BaseURL: "https://api.grok.com/v1", NeedsKey: true, // xAI's documented base since docs.x.ai moved to docs.grok.com (api.x.ai still answers)
		KeyHint: "Create a key in the xAI console.", MaxTokensField: "max_tokens",
		Models: []string{"grok-4.7", "grok-4.6"}},
	{ID: "openrouter", Name: "OpenRouter", API: APIOpenAI, BaseURL: "https://openrouter.ai/api/v1", NeedsKey: true,
		KeyHint: "Create a key on openrouter.ai. Model IDs look like vendor/model.", MaxTokensField: "max_tokens"},
	{ID: "opencode-zen", Name: "OpenCode Zen", API: APIOpenAI, BaseURL: "https://opencode.ai/inference", NeedsKey: true,
		KeyHint: "Create a key on opencode.ai (Zen).", MaxTokensField: "max_tokens", ModelsURL: "https://opencode.ai/inference/v1/models",
		Route: openCodeRoute, SessionHeader: "x-opencode-session"},
	{ID: "opencode-go", Name: "OpenCode Go", API: APIOpenAI, BaseURL: "https://opencode.ai/inference/go", NeedsKey: true,
		KeyHint: "Use the API key of your OpenCode Go subscription.", MaxTokensField: "max_tokens", ModelsURL: "https://opencode.ai/inference/go/v1/models",
		Route: openCodeRoute, SessionHeader: "x-opencode-session", Models: []string{"deepseek-v4.1-flash", "kimi-k3", "glm-5.4", "qwen3.8-max"}},
	{ID: "ollama", Name: "Ollama (this computer)", API: APIOpenAI, BaseURL: "http://localhost:11434/v1", Local: true, MaxTokensField: "max_tokens"},
	{ID: "lmstudio", Name: "LM Studio (this computer)", API: APIOpenAI, BaseURL: "http://localhost:1234/v1", Local: true, MaxTokensField: "max_tokens"},
	{ID: "llamacpp", Name: "llama.cpp server (this computer)", API: APIOpenAI, BaseURL: "http://localhost:8080/v1", Local: true, MaxTokensField: "max_tokens"},
	{ID: "vllm", Name: "vLLM (this computer)", API: APIOpenAI, BaseURL: "http://localhost:8000/v1", Local: true, MaxTokensField: "max_tokens"},
	{ID: "custom", Name: "Custom (OpenAI-compatible)", API: APIOpenAI, Custom: true, MaxTokensField: "max_tokens"},
}

// openCodeRoute: OpenCode's gateways serve each model family through its
// native API under {base}/openai/v1 (Chat Completions, Responses for
// OpenAI-family models), {base}/anthropic/v1 and {base}/google/v1beta.
func openCodeRoute(base, model string) (API, string) {
	m := strings.ToLower(model)
	switch {
	case strings.HasPrefix(m, "claude-"):
		return APIAnthropic, base + "/anthropic/v1"
	case strings.HasPrefix(m, "gemini-"):
		return APIGemini, base + "/google/v1beta"
	case strings.HasPrefix(m, "gpt-"), strings.HasPrefix(m, "grok-"), strings.HasPrefix(m, "muse-"), strings.HasPrefix(m, "crouton-"):
		return APIResponses, base + "/openai/v1"
	}
	return APIOpenAI, base + "/openai/v1"
}

// PresetByID returns the preset with id, or nil.
func PresetByID(id string) *Preset {
	for _, p := range Presets {
		if p.ID == id {
			return p
		}
	}
	return nil
}

// ProviderConfig is one provider the user configured (stored in prefs;
// the key is in the KeyStore under ID).
type ProviderConfig struct {
	ID      string   `json:"id"`      // unique: the preset id, or "custom-N"
	Preset  string   `json:"preset"`  // Preset.ID
	Name    string   `json:"name"`    // display name (custom providers)
	BaseURL string   `json:"baseURL"` // override (local and custom providers)
	API     API      `json:"api"`     // override (custom providers)
	Models  []string `json:"models"`  // last fetched / user-added model ids
	// Vision: the models take images (screenshots). Default true for
	// cloud providers; local servers often run text-only models.
	NoVision bool `json:"noVision,omitempty"`
	// Headers are extra headers of a custom provider (headers.go);
	// SecretHeaders name those whose values are in the KeyStore
	// (HeaderKeyID), copied into HeaderValues before use.
	Headers       map[string]string `json:"headers,omitempty"`
	SecretHeaders []string          `json:"secretHeaders,omitempty"`
	HeaderValues  map[string]string `json:"-"`
}

// DisplayName is the provider's name for the UI.
func (c ProviderConfig) DisplayName() string {
	if c.Name != "" {
		return c.Name
	}
	if p := PresetByID(c.Preset); p != nil {
		return p.Name
	}
	return c.ID
}

// Base returns the configured base URL.
func (c ProviderConfig) Base() string {
	if c.BaseURL != "" {
		return c.BaseURL
	}
	if p := PresetByID(c.Preset); p != nil {
		return p.BaseURL
	}
	return ""
}

// ModelList returns the configured models, else the preset defaults.
func (c ProviderConfig) ModelList() []string {
	if len(c.Models) > 0 {
		return c.Models
	}
	if p := PresetByID(c.Preset); p != nil {
		return p.Models
	}
	return nil
}

// CheckBaseURL validates a user-given base URL: http(s), a host, no
// credentials, query or fragment. Plain http is allowed only for
// loopback and private-network hosts (self-hosted servers); keys are
// never sent over plain http to public hosts.
func CheckBaseURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 2048 {
		return "", errors.New("enter the server's base URL, e.g. http://localhost:11434/v1")
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return "", errors.New("the base URL must be an http:// or https:// URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("the base URL must not contain a user name, query or fragment")
	}
	if u.Scheme == "http" && !privateHost(u.Hostname()) {
		return "", errors.New("use https:// for servers that are not on this computer or your local network")
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// privateHost reports loopback, link-local and private (RFC 1918, ULA)
// addresses and the localhost/.local/.lan names.
func privateHost(h string) bool {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	if h == "localhost" || strings.HasSuffix(h, ".localhost") || strings.HasSuffix(h, ".local") || strings.HasSuffix(h, ".lan") || strings.HasSuffix(h, ".home.arpa") {
		return true
	}
	ip := parseIP(h)
	if ip == nil {
		return false
	}
	return ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast()
}

// NewProvider builds the provider for cfg and model with key (a fresh
// conversation id where the provider wants one).
func NewProvider(cfg ProviderConfig, key, model string) (Provider, error) {
	return NewProviderSession(cfg, key, model, "")
}

// NewProviderSession is NewProvider for conversation session (a stable
// random id per chat, sent to gateways that route by it; "" = random).
func NewProviderSession(cfg ProviderConfig, key, model, session string) (Provider, error) {
	p := PresetByID(cfg.Preset)
	if p == nil {
		return nil, fmt.Errorf("assistant: unknown provider %q", oneLineCut(cfg.Preset, 40))
	}
	base := cfg.Base()
	if base == "" {
		return nil, errors.New("assistant: the provider has no base URL")
	}
	api := p.API
	if p.Custom && cfg.API.Valid() {
		api = cfg.API
	}
	if p.Route != nil && model != "" {
		api, base = p.Route(strings.TrimRight(base, "/"), model)
	}
	if p.NeedsKey && key == "" {
		return nil, ErrNoKey
	}
	ep := Endpoint{BaseURL: strings.TrimRight(base, "/"), Key: key, Auth: p.Auth}
	if session == "" {
		session = NewSessionID()
	}
	if p.Custom {
		ep.Headers = cfg.extraHeaders(session)
		ep.Secrets = cfg.secretHeaderValues(session)
	}
	if p.SessionHeader != "" {
		if ep.Headers == nil {
			ep.Headers = map[string]string{}
		}
		ep.Headers[p.SessionHeader] = session
	}
	switch api {
	case APIAnthropic:
		return &Anthropic{Endpoint: ep}, nil
	case APIResponses:
		return &Responses{Endpoint: ep, NoImages: cfg.NoVision}, nil
	case APIGemini:
		return &Gemini{Endpoint: ep}, nil
	default:
		return &OpenAIChat{Endpoint: ep, MaxTokensField: p.MaxTokensField, NoStreamOptions: p.NoStreamOptions, ShortIDs: p.ShortIDs, NoImages: cfg.NoVision}, nil
	}
}

// ModelLister returns a provider whose ListModels serves cfg's model list
// (the gateway's models URL when the preset has one).
func ModelLister(cfg ProviderConfig, key string) (Provider, error) {
	p := PresetByID(cfg.Preset)
	if p == nil {
		return nil, fmt.Errorf("assistant: unknown provider %q", oneLineCut(cfg.Preset, 40))
	}
	if p.ModelsURL != "" {
		if p.NeedsKey && key == "" {
			return nil, ErrNoKey
		}
		base := strings.TrimSuffix(p.ModelsURL, "/models")
		ep := Endpoint{BaseURL: base, Key: key}
		if p.SessionHeader != "" {
			ep.Headers = map[string]string{p.SessionHeader: NewSessionID()}
		}
		return &OpenAIChat{Endpoint: ep}, nil
	}
	cfg2 := cfg
	return NewProvider(cfg2, key, "")
}

// cleanModelID returns id if it is a plausible model id ("" otherwise).
func cleanModelID(id string) string {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 200 {
		return ""
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("-_.:/@+~", c)) {
			return ""
		}
	}
	return id
}

// CleanModelID is cleanModelID for other packages (settings forms).
func CleanModelID(id string) string { return cleanModelID(id) }

const maxModels = 2000

// capModels deduplicates, sorts and caps a model list.
func capModels(ms []ModelInfo) []ModelInfo {
	seen := map[string]bool{}
	out := ms[:0]
	for _, m := range ms {
		if !seen[m.ID] {
			seen[m.ID] = true
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	if len(out) > maxModels {
		out = out[:maxModels]
	}
	return out
}

func parseIP(h string) net.IP { return net.ParseIP(strings.Trim(h, "[]")) }

// NewSessionID returns a random conversation id.
func NewSessionID() string { return "bgo-" + randomHex(12) }

// OrderModels puts the preset's own models (its default first) ahead of
// the rest of a fetched list, so a refresh keeps the preset's default
// model for new chats instead of the alphabetically first id.
func (c ProviderConfig) OrderModels(ids []string) []string {
	p := PresetByID(c.Preset)
	if p == nil || len(p.Models) == 0 {
		return ids
	}
	have := map[string]bool{}
	for _, id := range ids {
		have[id] = true
	}
	out := make([]string, 0, len(ids))
	used := map[string]bool{}
	for _, m := range p.Models {
		if have[m] && !used[m] {
			used[m] = true
			out = append(out, m)
		}
	}
	for _, id := range ids {
		if !used[id] {
			out = append(out, id)
		}
	}
	return out
}
