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
- Usage cost: only Chat Completions responses with `usage.cost`
  (OpenRouter, some gateways) report a price; other APIs show tokens
  only. The browser never estimates prices.
- Network retries: connection failures are retried twice by
  Endpoint.do (1 s, 2 s); a stream that breaks after output started is
  not retried (Retry in the panel resumes instead).
- Data-flow gate (flow.go): origins come from the untrusted blocks'
  origin attribute; tools that wrap text without an origin (tab list,
  history search, element names in errors) count as "several sites",
  which makes every later cross-site navigation with data ask. If the
  agent package tagged the tab list's per-tab origins, the gate could be
  narrower.
- The model filter on Refresh models only understands OpenAI-style
  /models lists (type, capabilities, architecture.output_modalities);
  Anthropic and Gemini lists are taken as they are.
- "Error pages show as Loaded": fixed in the agent package (MCP-fix
  agent); summarize() shows the tool's error as soon as it reports one.

## Security review follow-ups (2026-12-23)

- The always-ask check for clicks finds the content of a submit button
  and labels of submit controls with DOM queries (at most 200 results
  each; past that a click on a non-button is not assumed to submit). An
  engine/agent helper naming the element a click would activate would
  be exact.
- Data-flow heuristics: subdomain data (a label part over 20 characters
  or 5+ digits), typed codes (5+ letters/digits with a digit) and
  three-word phrases sent to MCP servers are approximations; a model can
  still paraphrase page text. Script-opened windows and redirects are
  agent items (agent/TODO.md).
- In-page translation (translate.go): a reply whose placeholders come
  back in another order (languages that reorder phrases) falls back to
  the whole block in one text node, losing inline formatting (links stay
  but are emptied). A mapping that allows reordering (by moving the
  existing nodes) needs engine support. "Never translate <language>" is
  not offered (only "Never translate this site").
