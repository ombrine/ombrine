// Package assistant is the browser's built-in, provider-agnostic AI
// assistant: a common chat/tool schema, wire adapters for the model APIs
// (Anthropic Messages, OpenAI Chat Completions, OpenAI Responses, Google
// Gemini generateContent), provider presets (Anthropic, OpenAI, Mistral,
// xAI, Google, OpenRouter, OpenCode Zen/Go, local OpenAI-compatible
// servers), the agent loop (model ↔ tools with bounded iterations,
// cancellation, usage accounting and context trimming), the browser
// tools (the agent package's tools, called in process) and remote HTTP
// MCP servers' tools (package mcp's client), confirmation gates for
// consequential actions, the encrypted API key store and the settings
// model. The side panel that shows it is in package ui
// (ui/assistant*.go).
//
// Security model: engine/SECURITY.md, "AI assistant". In short:
//
//   - Everything an endpoint sends is untrusted: SSE and JSON are parsed
//     with byte, event, nesting and time bounds; a hostile endpoint can
//     make a turn fail but cannot panic, hang or exhaust memory.
//   - Page content reaches the model only inside the agent package's
//     <untrusted-page-content> blocks, and the system prompt tells the
//     model to treat it as data.
//   - Actions with side effects pass through a Gate before they run:
//     clicks, typing and navigation ask the user unless they turned
//     "ask before acting" off; form submissions, purchases, downloads,
//     uploads and script evaluation always ask.
//   - API keys live in the KeyStore (encrypted, the data key wrapped by
//     the OS keyring) and are sent only in the auth header of requests to
//     the endpoint they were entered for; they never appear in errors,
//     logs or prefs.
//
// The package uses only the standard library (net/http, encoding/json)
// besides other browser packages; no process is ever spawned.
package assistant
