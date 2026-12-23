# assistant: open items and cross-package needs

- agent: an in-process API to call tools (Controller.Call(ctx, session,
  name, args)) would replace the io.Pipe MCP session the assistant uses
  today (assistant/browser.go OpenBrowser); same checks, less copying.
- agent/engine: a hook that reports "this action submits a form / starts
  a download" from the engine itself (form submission algorithm, download
  decision) would make the always-ask gate exact. Today it is inferred
  before the call: submit controls found by a DOM query, download URLs
  by extension, consequential buttons by name (assistant/browser.go
  describe). A click on a non-button element with a script handler that
  submits a form is only caught by "ask before acting".
- agent: browser_snapshot with {ref, max_nodes:1} is used to name a
  click target for the confirmation; a dedicated "describe ref" call
  (role, name, form owner, submit/download flags) would be cheaper.
- Gemini: the OpenAI-compatible endpoint is not used; native
  generateContent covers tools and images. Revisit if Google changes
  thought-signature rules.
- Not live-tested against Anthropic, OpenAI, Gemini, Mistral, xAI or
  OpenRouter (no keys in the lab): fakes follow their documented wire
  formats. Live-tested: OpenCode Go (Chat Completions and Responses).
