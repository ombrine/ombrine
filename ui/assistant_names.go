package ui

import (
	"browser/assistant"
	"browser/internal/i18n"
)

// Assistant texts that package assistant keeps in English (its key file,
// the model and MCP clients see them), translated by stable keys where
// the settings page shows them.

// assistBackendLabel is assistant.BackendLabel in the UI language: the
// keyring backend name (KeyStore.Backend) as it ends "API keys are
// encrypted with a key kept in {backend}".
func assistBackendLabel(name string) string {
	switch name {
	case "secret-service":
		return i18n.T("assistant_names.backend_secret_service", "your system keyring (Secret Service)")
	case "keychain":
		return i18n.T("assistant_names.backend_keychain", "the macOS Keychain")
	case "dpapi":
		return i18n.T("assistant_names.backend_dpapi", "Windows (DPAPI)")
	case "":
		return i18n.T("assistant_names.backend_none", "the system keyring")
	}
	return i18n.T("assistant_names.backend_other", "the system keyring ({name})", "name", name)
}

// assistKeyHint is a preset's KeyHint (where its API keys come from) in
// the UI language, by preset ID.
func assistKeyHint(p *assistant.Preset) string {
	switch p.ID {
	case "anthropic":
		return i18n.T("assistant_names.key_anthropic", "Create a key in the Claude Console (platform.claude.com).")
	case "openai":
		return i18n.T("assistant_names.key_openai", "Create a key on platform.openai.com. ChatGPT subscriptions do not include API access.")
	case "google":
		return i18n.T("assistant_names.key_google", "Create a key in Google AI Studio (aistudio.google.com).")
	case "mistral":
		return i18n.T("assistant_names.key_mistral", "Create a key on console.mistral.ai.")
	case "xai":
		return i18n.T("assistant_names.key_xai", "Create a key in the xAI console.")
	case "openrouter":
		return i18n.T("assistant_names.key_openrouter", "Create a key on openrouter.ai. Model IDs look like vendor/model.")
	case "opencode-zen":
		return i18n.T("assistant_names.key_opencode_zen", "Create a key on opencode.ai (Zen).")
	case "opencode-go":
		return i18n.T("assistant_names.key_opencode_go", "Use the API key of your OpenCode Go subscription.")
	}
	return p.KeyHint
}

// assistPresetName is a preset's name in the UI language, by preset ID:
// the descriptive ones ("Ollama (this computer)") are translated, the
// others are product names. A provider added from a preset keeps the
// English name it was saved with.
func assistPresetName(p *assistant.Preset) string {
	switch p.ID {
	case "openai":
		return i18n.T("assistant_names.preset_openai", "OpenAI (ChatGPT models)")
	case "ollama":
		return i18n.T("assistant_names.preset_ollama", "Ollama (this computer)")
	case "lmstudio":
		return i18n.T("assistant_names.preset_lmstudio", "LM Studio (this computer)")
	case "llamacpp":
		return i18n.T("assistant_names.preset_llamacpp", "llama.cpp server (this computer)")
	case "vllm":
		return i18n.T("assistant_names.preset_vllm", "vLLM (this computer)")
	case "custom":
		return i18n.T("assistant_names.preset_custom", "Custom (OpenAI-compatible)")
	}
	return p.Name
}
