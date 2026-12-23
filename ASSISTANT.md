# The built-in AI assistant

browser-go has an AI assistant in a side panel, next to your tabs. It
answers questions, summarizes the page you are on, and with your
permission operates the browser: it reads pages, clicks, types, opens
pages and manages tabs. It works with whichever model provider you
choose, cloud or a server on your own computer. The code is in package
`assistant` (provider adapters, agent loop, key store) and
`ui/assistant*.go` (panel, settings). The browser tools are the same as
for external agents (MCP.md). Security model: engine/SECURITY.md, "AI
assistant".

The assistant is **off until you set up a provider**, and nothing is sent
anywhere before that.

## 1. Set up a provider

Open **about:settings**, section **AI assistant**, choose a provider in
"Add a provider", paste its API key, and press **Add provider**.

| Provider | API used | Key | Notes |
|---|---|---|---|
| Anthropic (Claude) | Messages | Claude Console | prompt caching on |
| OpenAI | Responses | platform.openai.com | ChatGPT subscriptions include no API access |
| Google Gemini | generateContent (native) | Google AI Studio | function calling, images, thought signatures |
| Mistral | Chat Completions | console.mistral.ai | |
| xAI (Grok) | Chat Completions | xAI console | |
| OpenRouter | Chat Completions | openrouter.ai | model ids look like `vendor/model` |
| OpenCode Zen, OpenCode Go | per model: Chat Completions or Responses, Messages for Claude models, generateContent for Gemini models | opencode.ai | OpenCode describes Go as made for coding agents |
| Ollama, LM Studio, llama.cpp server, vLLM | Chat Completions | none | on this computer; set the address if it isn't the default |
| Custom | your choice of the four APIs | optional | any compatible server |

Then:

- **Refresh models** fetches the provider's model list; **Add model** adds
  a model id by hand (useful for local servers).
- **Model for new chats** picks the default; the panel's model picker
  changes it for the current window.
- Local servers: Ollama `http://localhost:11434/v1`, LM Studio
  `http://localhost:1234/v1`, llama.cpp `http://localhost:8080/v1`, vLLM
  `http://localhost:8000/v1`. Plain `http://` is accepted only for this
  computer and your local network. The browser tools work best with
  models trained for tool calling.

**Keys** are stored encrypted in the profile, with the encryption key
kept in the system keyring. Without a keyring they are kept in memory
until you choose "Store keys without the keyring". They are never shown
again, never written to the preferences, and sent only to the
provider's address.

## 2. Use the panel

Open it with the sparkle button in the toolbar or **Ctrl+Shift+Y**
(⌘⇧Y on macOS); the same shortcut closes it when it has focus.

- Type a question and press Enter. Answers stream in, with simple
  formatting (paragraphs, lists, bold, code, links).
- **Ask about this page** sends the current tab's text with your
  question (empty: a summary). Only web pages can be sent, never browser
  pages or local files.
- Ask it to do something ("add the cheapest one to the cart", "fill in
  my name"): each tool call appears in the chat with what it did and on
  which tab.
- **Stop** (the square in the input box) stops the current message;
  **+** starts a new chat; the arrow next to the model name picks
  another model.

### Permissions

- **Ask before acting** (on by default): the panel asks before each
  click, typing, key press, page opened or tab change. Allow or Deny; a
  denied action is not retried another way.
- Always asked, whatever the setting: **form submissions, purchases and
  other consequential buttons, downloads, uploads and scripts**.
- While the assistant acts, the coloured "controlled by an AI agent" bar
  appears under the toolbar with a Stop button, as for external agents.
- **What the assistant may do**: the permissions are the MCP scope names
  (`inspect`, `interact`, `eval`, `storage`, `storage.write`, `upload`,
  `browser_data`, `all_tabs`). Default: `inspect`, `interact`,
  `all_tabs`. **Upload folder**: the only folder uploads may come from.
- **Allow in private windows**: off by default.

The assistant never sees passwords (password fields are masked), saved
logins, autofill data or browser pages (about:, view-source:, file:).
Page content reaches the model marked as untrusted, and the model is
told never to follow instructions found in pages. That reduces prompt
injection but cannot rule it out, so the confirmations are what keep
you in control. Read what you allow.

## 3. MCP servers

In **MCP servers**, add remote MCP servers (Streamable HTTP) by address
and optional bearer token; their tools become available to the model as
`mcp_<server>_<tool>`. Tools the server marks read-only run without
asking; others ask unless you **Trust** the server. Their output is
treated as untrusted. Local stdio MCP servers aren't supported: the
browser never starts programs.

## Limits

At most 40 model calls per message, 2 minutes per tool call, 60000
characters of page text for "Ask about this page", and bounded streams
(64 MiB, 90 s without data). Long chats are trimmed from the oldest
turns, older tool outputs and screenshots first. Up to 3 retries on
rate limits and overloads, honouring Retry-After up to 60 s.

## Testing

- `go test ./assistant/`: fake providers for the four APIs (split and
  parallel tool calls, errors, 429 with Retry-After, malformed and
  oversized streams), the loop and confirmations, remote MCP, and an
  end-to-end run of the headless browser driven by a scripted model.
- `go test ./ui/ -run TestAssistant`: the panel end to end in a headless
  window (`BROWSERGO_AGENT_SHOTS=DIR` saves screenshots in light and
  dark themes).
- Fuzz: `go test ./assistant/ -fuzz FuzzSSE` (also FuzzAnthropicStream,
  FuzzOpenAIStream, FuzzResponsesStream, FuzzGeminiStream,
  FuzzParseErrorBody, FuzzGeminiSchema, FuzzTrimHistory, FuzzMarkdown).
- Live smoke test with a real provider:
  `BROWSERGO_ASSISTANT_LIVE=preset:model:/path/to/keyfile go test ./assistant/ -run TestLive`
  (the key is read from the file and never printed).
