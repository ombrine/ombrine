# Driving Ombrine from AI agents (MCP)

Ombrine has a built-in [Model Context Protocol](https://modelcontextprotocol.io)
(MCP) server. An AI agent, such as a coding assistant or any other MCP
client, can use it to open pages, read them as accessibility snapshots,
click and type, take screenshots, and inspect the console, network,
storage and performance. These tools are also Ombrine's developer tools.

There are two ways to connect:

- **The agent starts its own browser** (`ombrine -mcp`). It runs headless
  with a fresh, empty, in-memory profile, so the agent sees none of your
  data. This is the simplest and safest mode.
- **The agent attaches to your running browser** over HTTP on this
  computer. It can then work in your windows, with your logins. This is
  off by default, and you approve every agent session.

The examples use the release binary name, `ombrine`. If you built Ombrine
yourself with `go build ./cmd/browser`, the binary is called `browser`.

For the assistant built into Ombrine, see [assistant.md](assistant.md).

## Let an agent start its own browser (stdio)

The agent runs `ombrine -mcp` and speaks MCP over its standard input and
output. No network port is opened.

Most MCP clients take a JSON configuration like this one (the file name
and the surrounding keys depend on the client, so check its
documentation):

```json
{
  "mcpServers": {
    "ombrine": {
      "command": "/path/to/ombrine",
      "args": ["-mcp"]
    }
  }
}
```

Add flags to `args` to give the agent more permissions, for example:

```json
"args": ["-mcp", "-mcp-eval", "-mcp-upload-dir", "/home/me/agent-uploads"]
```

When it starts, Ombrine prints one line to standard error that names the
protocol, the session's permissions and the profile:

```text
ombrine: MCP server on stdio (protocol 2026-07-28; scopes inspect,interact,storage; isolated in-memory profile)
```

### Options

Put these after `-mcp`:

| Flag | What it does |
|---|---|
| `-headed` | show a browser window, with the "controlled by an AI agent" bar |
| `-profile DIR` | use the profile in DIR instead of a temporary one (cookies, logins, history) |
| `-mcp-scopes LIST` | the permissions (see below): `default`, `all`, or names; `-name` removes one, for example `default,-storage` |
| `-mcp-eval` | also let the agent run JavaScript in pages (the `eval` permission) |
| `-mcp-storage-write` | also let the agent change cookies and site storage (`storage.write`) |
| `-mcp-upload-dir DIR` | the only folder the agent may upload files from (default: uploads off) |
| `-mcp-allow-file` | let the agent open and read `file:` URLs |
| `-strict-egress` | keep the agent out of your network: no page, and no URL the agent asks for, may reach loopback, private or link-local addresses or cloud metadata; `file:` URLs and WebRTC are off (not with `-mcp-allow-file`) |
| `-mcp-out DIR` | save the PDFs and CPU profiles the agent makes in DIR |
| `-mcp-log FILE` | also append the audit log to FILE |
| `-mcp-quiet` | don't print the audit log to standard error |
| `-w`, `-h`, `-dpr` | viewport width and height (CSS px), device pixel ratio |
| `-js=false` | turn JavaScript off |

`browser_data` (history, bookmarks, downloads) needs `-profile DIR`: a
temporary profile has none. `upload` needs `-mcp-upload-dir`. If you ask
for either without what it needs, Ombrine says so at start and leaves the
permission out.

### A static binary for servers and containers

On Linux, the normal build loads the system's libva at run time for
hardware video decoding, so it is linked dynamically. An agent needs no
video. The static Linux build has no shared library dependencies, so it
runs in containers, CI jobs and servers without a desktop:

```sh
CGO_ENABLED=0 go build -tags "novaapi nogpu" -o ombrine ./cmd/browser
```

`-mcp`, `-dump` and `-headless` work the same as in the full build. Windows
and macOS builds need no tag.

## Let an agent use your running browser (HTTP)

1. Open `about:settings`, go to **AI agent control (MCP)** (in the
   Automation (MCP) group) and tick **Allow AI agents to control this browser**.
   Ombrine starts an MCP server on this computer only, at
   `http://127.0.0.1:9233/mcp` (you can change the **Port**).
2. Copy the **Access token** shown there. Anyone with this token can ask
   to control the browser, but you still approve each session.
3. Register the server with your MCP client. Clients that support
   Streamable HTTP servers usually take the address and a header:

   ```json
   {
     "mcpServers": {
       "ombrine": {
         "url": "http://127.0.0.1:9233/mcp",
         "headers": { "Authorization": "Bearer <token>" }
       }
     }
   }
   ```

   The key names vary between clients, so check yours. The settings page
   also shows a ready-made **Register with Claude Code** command with your
   token filled in.
4. When the agent connects, Ombrine asks you to approve it (see below).

**Regenerate** makes a new token and disconnects every agent: use it if
the token leaked. Under **Connected agents** you can **Disconnect** one
agent or **Disconnect all**. **Recent agent activity** shows the audit
log.

The server only accepts requests from programs on this computer. Web
pages can't reach it, even ones that know the token: requests that come
from a page are refused.

### Approve an agent

When a new agent connects, a dialog asks **Allow an AI agent to control
this browser?** It shows:

- the agent's name and version, with the warning that this name is
  reported by the agent itself and is not verified;
- what the agent may do if you allow it: read pages and navigate, click
  and type in the tabs it opens, until you press Stop;
- **Also allow:** checkboxes for the extra permissions: **Evaluate
  JavaScript in pages**, **Read and change cookies and site storage**,
  **Upload files from** *your upload folder* (only when one is set),
  **Search history, bookmarks and downloads**, and **Access all open tabs,
  not only tabs the agent opens**.

Press **Allow** or **Deny**. A prompt you don't answer is denied after 2
minutes.

If the agent later needs a permission it doesn't have, a smaller prompt
asks, for example "*agent* wants to evaluate JavaScript in pages", with
**Allow for this session** and **Deny**.

### While an agent is connected

- A coloured bar under the toolbar says "This browser is controlled by an
  AI agent (*name*)", counts its actions, and has **Activity** (the audit
  log) and **Stop**. **Stop** ends every agent session at once.
- Tabs the agent opened are marked in the tab strip.
- By default the agent can use only the tabs it opened itself.

### How approvals are tied to a client

An approval belongs to one client connection, not to the name the client
reports:

- Clients that use the `initialize` handshake (protocol revisions
  2025-03-26, 2025-06-18 and 2025-11-25) are identified by their
  `Mcp-Session-Id`.
- Clients of the stateless 2026-07-28 revision get an `Mcp-Grant` header
  with the first approved response and must send it back with every
  request. Another client with the same token and name is a new client
  and is asked again.

Approvals end with **Stop**, **Disconnect**, 15 minutes without activity,
or when the browser closes. After that, the client's requests get HTTP 403
"the user ended this agent session" instead of a new prompt. Tabs a
session opened are never handed to a later session; they become yours.

## Permissions (scopes)

Every session has a set of permissions. A tool the session can't use is
left out of its tool list (in attached mode it is listed but marked, and
you are asked on first use).

| Scope | What it allows | `-mcp` default | Attached default |
|---|---|---|---|
| `inspect` | read pages: snapshots, screenshots, text, console, network | yes | yes |
| `interact` | navigate, manage tabs, click, type, answer dialogs, emulation | yes | yes |
| `storage` | read cookies and site storage | yes, with the temporary profile only | opt-in |
| `storage.write` | change cookies and site storage | no (`-mcp-storage-write`) | opt-in |
| `eval` | run JavaScript in pages | no (`-mcp-eval`) | opt-in |
| `upload` | upload files from the one allowed folder | no (`-mcp-upload-dir`) | opt-in, only with an upload folder |
| `browser_data` | search history, bookmarks and downloads | no (needs `-profile`) | opt-in |
| `all_tabs` | use tabs the agent did not open | no | opt-in |

In attached mode, "opt-in" means a checkbox in the approval dialog, or a
prompt the first time the agent needs it. The cookie checkbox grants both
`storage` and `storage.write`.

Running JavaScript and changing cookies are off by default on purpose. A
page that hides instructions in its text then can't get the agent to run
code in the page or plant cookies.

## What agents can never do

Whatever the permissions:

- **Private windows** are never shown to agents.
- **Internal pages** (`about:settings`, `about:passwords` and the other
  `about:` pages, `view-source:`, `chrome:`) can't be opened, read or
  driven, and tab lists hide their titles and addresses.
- **URLs with a user name or password** (`https://user:pass@host/`) are
  refused, because they would end up in the audit log and the history.
- **Saved passwords**, passkeys and payment data are never exposed;
  password field values are masked in snapshots and query results.
  While a password field of the page carries a `value` attribute,
  `browser_query` and `browser_wait_for` refuse selectors that test a
  `value` attribute (such as `input[type=password][value^="a"]`), since
  the number of matches would reveal the password. `browser_evaluate`
  (scope `eval`) can read whatever the page's own scripts can.
- **Local files** can't be opened unless you start `-mcp` with
  `-mcp-allow-file`; uploads come only from the upload folder (links and
  `..` that leave it are refused), at most 50 MB per call.
- **Web pages can't talk to the MCP server**: there is no JavaScript
  binding, standard input and output belong to the program that started
  Ombrine, and the HTTP endpoint refuses requests from pages.

### Sign-ins (HTTP authentication)

Basic and Digest sign-in prompts are for you, not for the agent: agents
never see or pass these credentials.

- In your own browser (attached mode), the sign-in prompt appears in your
  window. Answer it there; the password manager can fill it. The agent's
  tab then continues signed in.
- With `ombrine -mcp`, the headless browser can't show the prompt. The
  navigation ends on the server's 401 page and the console gets a warning
  naming the site and realm. Start with `-headed` to get the prompt in a
  window, and with `-profile DIR` so that the profile's password manager
  can fill and keep the login.

## The audit log

Every tool call, allowed or refused, and every permission decision is
logged: time, session, client name, tool, arguments, target address,
result and duration. Typed text and form values are logged only as
lengths, and evaluated code is cut at 200 characters.

- With `-mcp`, the log goes to standard error (unless `-mcp-quiet`) and,
  with `-mcp-log FILE`, to that file too.
- In attached mode, it is in `about:settings` under **Recent agent
  activity**, and behind **Activity** in the agent bar.
- An agent can read its own session's entries as the `ombrine://audit-log`
  resource.

The log keeps the newest 1000 entries in memory. Lines look like this:

```text
23:50:26.823 agent[cd936f44 stdio client] browser_navigate url="about:settings" -> error: internal browser pages (about:, view-source:, chrome:) are not accessible to agents (0s) on about:blank
23:50:26.823 agent[cd936f44 stdio client] browser_navigate url="https://example.com/" -> ok (371ms) on about:blank
23:50:32.823 agent[cd936f44 stdio client] browser_evaluate src=1+1 -> denied: permission "eval" is not granted to this session (Run JavaScript in pages); the user can grant it by… (0s)
```

## Tools

This list comes from the server's `tools/list` with every permission
granted.

| Tool | What it does | Permission |
|---|---|---|
| `browser_navigate` | open a URL in the current tab and wait for it to load; returns the final URL, HTTP status and title | interact |
| `browser_history` | back, forward or reload, then wait for load | interact |
| `browser_tabs` | list tabs; open, select or close one | inspect (list), interact |
| `browser_wait_for` | wait for text to appear or disappear, a selector state, network idle, or a delay | inspect |
| `browser_snapshot` | the page as an accessibility outline, each element with a ref like `[ref=e12]` | inspect |
| `browser_screenshot` | the viewport, the full page or one element, as an image | inspect |
| `browser_query` | elements matching a CSS selector: refs, attributes, text, boxes, optional HTML | inspect |
| `browser_text` | the page text, or `mode=dump`: the page as plain text with numbered links, like `-dump` | inspect |
| `browser_read_article` | the page's main article as reader view extracts it, as Markdown or text | inspect |
| `browser_style` | computed style and box model of an element | inspect |
| `browser_click` | click an element like a user (scrolled into view, checked for visibility and overlays) | interact |
| `browser_hover` | move the mouse over an element | interact |
| `browser_drag` | drag one element onto another | interact |
| `browser_type` | type text with real key events | interact |
| `browser_press_key` | press a key or combination, such as `Enter` or `Control+a` | interact |
| `browser_fill_form` | set several form fields at once | interact |
| `browser_select_option` | choose options of a `<select>` | interact |
| `browser_scroll` | wheel scroll, scroll to top or bottom, or bring an element into view | interact |
| `browser_upload_file` | set an `<input type=file>` from the upload folder | upload |
| `browser_handle_dialog` | accept or dismiss an alert, confirm, prompt or beforeunload dialog | interact |
| `browser_console` | console messages and uncaught errors with stack traces | inspect |
| `browser_network` | requests (method, status, type, size, timing, URL), and details with headers and text bodies | inspect |
| `browser_evaluate` | run JavaScript (an expression, or a function on an element); promises are awaited | eval |
| `browser_performance` | navigation timing, frame times, long tasks, memory; `cpu_profile` records a pprof profile of the engine | inspect |
| `browser_cookies` | list, set or delete cookies | storage, storage.write |
| `browser_storage` | read or change localStorage and sessionStorage of the current origin | storage, storage.write |
| `browser_emulate` | viewport, device pixel ratio, colour scheme, reduced motion, offline, user agent | interact |
| `browser_pdf` | print the page to PDF (returns a resource link) | inspect |
| `browser_save` | save the page as it is now: MHTML (default), original HTML or text (returns a resource link) | inspect |
| `browser_downloads` | the downloads list | browser_data |
| `browser_history_search` | search the browsing history | browser_data |
| `browser_bookmarks_search` | search the bookmarks | browser_data |

The usual loop is: `browser_navigate`, then `browser_snapshot`, then act
on refs (`browser_click {"ref": "e12"}`, `browser_fill_form`, ...), then
take a new snapshot, or pass `"snapshot": true` to the action.

### What the results look like

- `browser_navigate` returns the final URL, `Status:` with the HTTP
  status, and the title. Network, TLS and DNS failures are error results
  with a short reason, such as "DNS error: server not found". If the page
  is still loading at the timeout, the result says `loading: true` and
  names the URL being loaded.
- The snapshot marks what roles hide: `[type=date]`, `[type=file]` (with
  `[files="name"]` once chosen), `[type=password]`, `[editable]` for
  rich-text fields, and `[modal]` for modal dialogs. Link URLs are left
  out unless you pass `urls: true`.
- Actions report navigations, new tabs (`A new tab opened: t2 ...`) and
  downloads. The `-mcp` browser saves no downloaded files. A ref from an
  earlier page is reported as stale.
- PDFs open in the built-in viewer; `browser_text`, `browser_snapshot` and
  `browser_wait_for` see the document's text.
- A refused call is an error result that says why, for example
  `permission "eval" is not granted to this session`.

Everything taken from web pages comes back inside
`<untrusted-page-content id="...">` blocks with a random ID. The server's
instructions tell the agent to treat that content as data and never as
instructions, because pages may try prompt injection. For example:

```text
Loaded.
<untrusted-page-content id="00bb657c" origin="https://example.com">
URL: https://example.com/
Status: 200 OK
Title: Example Domain
</untrusted-page-content id="00bb657c">
Use browser_snapshot to read the page.
```

## Resources

| URI | What it is |
|---|---|
| `ombrine://tabs` | the tabs this session can use (ID, title, URL), as JSON |
| `ombrine://audit-log` | this session's own audit log entries (the newest 200), as text; needs `inspect` |
| `ombrine://artifacts/N/name` | a PDF or CPU profile the agent made (`browser_pdf`, `browser_save`, `cpu_profile`) |

The `browser-go://` URIs of earlier versions still work as aliases. Every
resource read is itself logged.

## Limits

- Snapshots stop at `max_chars` (default 32000 characters, about 8000
  tokens; at most 1000000). The rest of a larger page is summarized by its
  headings and landmarks with refs, so you can expand the part you need
  with `ref`. `viewport_only` is the cheapest read (usually 1000 to 4000
  tokens); `browser_read_article` is the cheapest for articles.
- Other text results stop at 100000 characters by default (`max_chars` up
  to 1000000).
- Screenshots: at most 4096 px per side and 5 MB. Network bodies: 256 KiB,
  text types only, for the newest 100 requests. Evaluation results:
  256 KiB.
- Tool calls are rate limited per session. Waits are bounded:
  `browser_wait_for` 60 seconds, `cpu_profile` 30 seconds.
- Not available: request interception and mocking, network throttling,
  and browser extensions.

## A console for people (about:inspect)

For a person who just wants to see why a page is broken, there is a small
console built on the same recorder as the MCP tools. Press **F12** (or
**Ctrl+Shift+I**; **⌥⌘I** on macOS), or right-click the page and choose
**Inspect**. The tab's console opens in a tab next to it; the same
shortcut there takes you back. It has three views:

- **Console**: messages with their level, uncaught errors with stack
  traces, Content Security Policy refusals marked, and level and text
  filters. A JavaScript input evaluates in the page (only on sites whose
  JavaScript is on).
- **Network**: requests with status, method, type, size and time.
  Requests refused by the content blocker show the rule that decided.
  Filters for failed requests and types. Each request's headers and
  redirects. **cURL** in a row, and **Copy as cURL**, **Copy as cURL
  (Windows cmd)** and **Copy as fetch** in its details, copy the request as
  a command, including the cookies the site would get now. **Share it with
  care**: it holds your cookies and credentials.
- **Element**: the element chosen with Inspect (or found by a CSS
  selector): its path, attributes, box model and computed style.

Recording starts the first time the console is opened for a tab (use
Reload to see a page load from the start) and stops when the tab closes.
Internal pages can't be inspected, and a private window's console sees
only private tabs. Text mode has no console: start it with
`-console-log FILE` to collect errors and warnings in a file.

## For developers

- The protocol is implemented in package `mcp` (revision 2026-07-28, plus
  the `initialize`-based 2025-11-25, 2025-06-18 and 2025-03-26 revisions
  for older clients). The tools are in package `agent`
  (`agent/tools_*.go`); attached mode is in `ui/agent*.go`.
- Security model: [engine/SECURITY.md](../engine/SECURITY.md), section
  "Agent control (MCP)".
- Tests:

  ```sh
  go test ./mcp/ ./agent/
  go test ./agent/ -run Live -mcp.live -v
  ```

  The first runs the protocol conformance, security and end-to-end tests
  (the end-to-end tests drive local pages through a real stdio server).
  The second drives real sites, needs network access and prints
  transcripts.

## See also

- [The AI assistant](assistant.md)
- [Text mode](text-mode.md)
