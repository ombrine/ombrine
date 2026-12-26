# Privacy statement

This page lists every network connection Ombrine makes on its own, as
opposed to the connections that the pages you open make. It also says what
Ombrine stores on your computer. It describes the code as it is; if you find
a difference, please report it as a bug.

## In short

- **No telemetry.** Ombrine collects no usage statistics, sends no crash
  reports and has no analytics. There is no account and no sync service.
- **Nothing about the pages you visit is sent to the Ombrine project** or to
  anyone else on its behalf. The phishing and malware checks happen on your
  computer.
- **Nothing is downloaded until you act.** On a new profile the browser
  window makes no connection at all until you choose a starting point on the welcome page,
  press **Start browsing**, or open a site yourself. The welcome page says
  what each starting point downloads, and from where.
- Ombrine contacts a few public servers to download **filter lists** and,
  the first time you use a text field, a **spelling dictionary**, and,
  depending on your settings, a **secure DNS** provider. Everything else
  happens only after you turn a feature on or ask for it.

## Connections at a glance

| What | Server | When | What is sent |
|---|---|---|---|
| Ad and tracker lists (EasyList, EasyPrivacy) | `easylist.to` | At start (on a new profile: once you choose a starting point, press Start browsing or open a site), then when each list asks to be refreshed (every 6 hours to 14 days) | A plain download request |
| uBlock filters and uBlock filters – Quick fixes | `ublockorigin.github.io` | While the lists are on. The Strict and Balanced starting points turn them on, so a new profile has them; then when each list asks to be refreshed (Quick fixes every few hours) | A plain download request |
| Phishing and malware lists | `ublockorigin.github.io`, `malware-filter.gitlab.io` (and `phish.co.za` if you turn on Phishing.Database) | Only while a list is on. Every starting point turns on the three recommended lists, so a new profile has them; they're downloaded like the ad lists | A plain download request |
| Optional filter lists | `pgl.yoyo.org`, `ublockorigin.github.io`, `secure.fanboy.co.nz` | Only if you turn the list on (the two cookie-banner lists follow **Hide cookie banners**) | A plain download request |
| Spelling dictionaries | `raw.githubusercontent.com` (the LibreOffice dictionaries project) | Once, the first time a text field gets the focus (usually when you click into one), if spell checking is on (the default) and no dictionary for your language is installed on your system or in your profile. A note names the server | A plain download request |
| Secure DNS | Your provider: `cloudflare-dns.com` (default provider), `dns.quad9.net`, `dns.mullvad.net`, `dns.nextdns.io` or your own server | Only while secure DNS is on, when a site's name is looked up. A new profile starts in Strict, which uses Cloudflare | The names of the sites you open |
| AI assistant | The provider you add | Only after you set up a provider | Your chats and what you share with them |
| Search | `html.duckduckgo.com` (default), or the engine you choose | When you search from the address bar | Your search terms |

"A plain download request" carries no cookies, no Referer and no identifier.
The server sees your IP address, the time, the file asked for, and a
User-Agent.

Not on this list, because Ombrine doesn't do them: update checks or any
other contact with a release server (you download new versions yourself:
[Updating Ombrine](updates.md)), certificate revocation
checks (OCSP or CRL), captive portal or connectivity checks, search
suggestions while you type, a location service, push messaging, preloading
of pages you might open, or fetching favicons from a third-party service.

## The first start

On a new profile the welcome page opens, and Ombrine connects nowhere until
you act: no list or dictionary download and no DNS lookup. One of these
counts as acting:

- choosing a starting point (Strict, Balanced or Chrome-like);
- pressing **Start browsing**, which keeps the settings shown (Strict);
- opening a site yourself: typing an address or a search, a bookmark, a
  link, or an address given on the command line. That opens the site and
  starts the list downloads for your current settings.

Each starting point says on the welcome page what it downloads, and from
where. If you close the browser without doing any of these, nothing was
downloaded, and the welcome page opens again at the next start. Profiles
that were already past the welcome page work as before.

This applies to the browser window. Text mode (`-text`, also used when no
display is available) shows no welcome page and downloads the lists when it
starts, as do sessions started with `-no-first-run` and the MCP server with
`-headed`. Headless runs and `-dump` download nothing.

## Each connection in detail

### Content blocker filter lists

Blocking is on by default with two lists, EasyList and EasyPrivacy, so
Ombrine downloads them from `easylist.to` when it starts (on a new profile,
once you've acted on the welcome page: [The first start](#the-first-start)). It refreshes each
list as often as the list asks, between every 6 hours and every 14 days
(every 4 days if the list doesn't say). After a failure it retries after an
hour, then less often, up to once a day.

The Strict and Balanced starting points (the welcome page; a new profile
starts in Strict) also turn on two uBlock Origin lists, which hold most of
the rules for sites that fight content blockers, such as YouTube's
in-player ads. They are refreshed the same way; Quick fixes asks for it
every few hours. The Chrome-like starting point turns blocking off and
leaves the lists as they are.

| List | Address |
|---|---|
| uBlock filters | `https://ublockorigin.github.io/uAssets/filters/filters.txt` |
| uBlock filters – Quick fixes | `https://ublockorigin.github.io/uAssets/filters/quick-fixes.txt` |

Other lists are downloaded only if you turn them on in **Settings › Content
blocking**:

| List | Address |
|---|---|
| Peter Lowe's ad and tracking server list | `https://pgl.yoyo.org/adservers/serverlist.php?...` |
| uBlock filters – Privacy | `https://ublockorigin.github.io/uAssets/filters/privacy.txt` |
| EasyList Cookie | `https://secure.fanboy.co.nz/fanboy-cookiemonster.txt` |
| uBlock filters – Annoyances: cookie notices | `https://ublockorigin.github.io/uAssets/filters/annoyances-cookies.txt` |

Requests use HTTPS only, without cookies or Referer. They carry the browser's
User-Agent (which ends in `Ombrine/x.y`) and your preferred languages
(Accept-Language). While content blocking is off and no phishing list is on,
nothing is downloaded. Private windows never download lists.

### Phishing and malware lists

These are off until a list is turned on. A new profile starts in the Strict
starting point, which turns on the three recommended lists:

| List | Address |
|---|---|
| uBlock Badware risks | `https://ublockorigin.github.io/uAssets/filters/badware.txt` |
| URLhaus malicious hosts | `https://malware-filter.gitlab.io/malware-filter/urlhaus-filter-agh-online.txt` |
| Phishing URL Blocklist | `https://malware-filter.gitlab.io/malware-filter/phishing-filter.txt` |
| Phishing.Database (large, opt-in only) | `https://phish.co.za/latest/phishing-domains-ACTIVE.txt` |

They are downloaded and refreshed like the filter lists. **The lookups are
local**: Ombrine compares the sites you open with the downloaded lists on
your computer. No address, hash or prefix of an address is ever sent to a
server. This differs from "safe browsing" services that query a server.

### Spelling dictionaries

Spell checking is on by default for one language: the first of your
system's languages that has a dictionary. Ombrine first looks for that
dictionary in your profile and in the system's folders (for example
`/usr/share/hunspell` on Linux, or `~/Library/Spelling` on macOS). Only if
it finds none does it download one from the LibreOffice dictionaries project
at `raw.githubusercontent.com`, at a fixed version, and check it against a
built-in SHA-256 checksum. The download happens once, the first time a text
field where spelling is checked gets the focus, usually when you click into
one (a note under the toolbar names the server; close it with its ×
button), and is kept in your profile.
Nothing is downloaded when a tab opens. Requests use HTTPS only, without
cookies or Referer.

Your text is checked on your computer and never sent anywhere. Turn spell
checking off in **Settings › Advanced › Spell check**.

### Secure DNS (DNS over HTTPS)

When secure DNS is on, Ombrine sends the names of the sites you open (and
of the resources they load) to the provider you chose, over HTTPS, instead
of to your network's DNS server. The queries carry no cookies and no
User-Agent and are padded to hide their length. Ombrine connects to the
built-in providers by their IP addresses:

| Provider | Address |
|---|---|
| Cloudflare | `https://cloudflare-dns.com/dns-query` (1.1.1.1, 1.0.0.1) |
| Quad9 | `https://dns.quad9.net/dns-query` (9.9.9.9, 149.112.112.112) |
| Mullvad | `https://dns.mullvad.net/dns-query` (194.242.2.2) |
| NextDNS | `https://dns.nextdns.io/<your configuration ID>` |

Secure DNS is off in the base settings, but a new profile starts in Strict,
which turns it on with Cloudflare in "secure DNS only" mode. Choose Balanced
or Chrome-like, or change it in **Settings › Privacy and security › Secure
DNS**, to use your network's DNS instead.

Some lookups always go to your network's DNS, even with secure DNS on:

- local names: single-label names and `.local`, `.lan`, `.home.arpa`,
  `.internal`, `.localhost`, `.localdomain`, `.home`, `.corp`, `.intranet`
  and `.private`, plus the domains you list in the settings (and, in
  fallback mode, your system's search domains);
- the secure DNS provider's own name, when a lookup fails in "secure DNS
  only" mode, to detect a Wi-Fi sign-in page (at most every 10 seconds);
- during the 5 minutes of **Use network DNS for 5 minutes**;
- with fallback, a single word typed in the address bar (such as
  `intranet`), which is looked up to decide between opening a local site
  and searching. In "secure DNS only" mode a single word is searched for
  without any lookup (as in Chrome), unless it is one of the domains you
  listed; other ambiguous names are looked up through secure DNS.

The browser's own connections follow the same rules as the pages you open:
filter and phishing list downloads, spelling dictionaries, the AI
assistant's requests and the STUN/TURN server names of calls all use
your secure DNS provider when it is on, never your network's DNS in "secure
DNS only" mode (apart from the local names above).

### No update checks

Ombrine has no updater. It never asks a release server whether a newer
version exists, never downloads updates and never refreshes the HSTS
preload list (the list of sites that must use HTTPS) from the network: the
list is built into each release. `about:version` links to the GitHub
Releases page, and only opens it when you click the link. When your build
is more than 180 days old, `about:version` says a newer version may be
available; it works that out from the build date, offline. See
[Updating Ombrine](updates.md).

### Search

The default search engine, "Built-in (about:search)", sends your search
terms to DuckDuckGo's HTML search page (`https://html.duckduckgo.com/html/`)
and shows the results in a page of Ombrine's own, without scripts. Cookies you
have for duckduckgo.com are sent with it, as with any visit to the site. If
you choose another engine (DuckDuckGo, Startpage, Google, Bing, Brave
Search, Qwant, Ecosia, Mojeek or your own), the search opens that engine's
page instead.

Nothing is sent while you type: address bar suggestions come only from your
history, bookmarks and open tabs.

### Favicons

Site icons come from the sites you visit (the page's own icon link, or
`/favicon.ico` on the same site), fetched as part of loading the page. The
new tab page shows stored icons and makes no request.

### AI assistant

The assistant is off until you add a model provider in **Settings › AI
assistant**. Nothing is sent before that. Built-in providers and their
servers:

| Provider | Server |
|---|---|
| Anthropic (Claude) | `api.anthropic.com` |
| OpenAI | `api.openai.com` |
| Google Gemini | `generativelanguage.googleapis.com` |
| Mistral | `api.mistral.ai` |
| xAI (Grok) | `api.grok.com` |
| OpenRouter | `openrouter.ai` |
| OpenCode Zen, OpenCode Go | `opencode.ai` |
| Ollama, LM Studio, llama.cpp, vLLM | your own computer (`localhost`) |
| Custom | the address you enter |

Once a provider is set up, Ombrine fetches its list of models right away.
When you use the assistant, it sends your messages, the page text or
selection you ask about, and the results of the actions it takes, with your
API key. The User-Agent is `ombrine-assistant/1.0`. Remote tool servers
(MCP) you add are contacted only when you use them. See [AI
assistant](assistant.md).

**Translating pages** sends the visible text of the page (and its image
descriptions, tooltips, placeholders and button labels; never form values
you typed, password fields, code blocks or text marked not to translate)
to the same provider, in batches, only after you press the translate
button or choose **Translate selection**, or on pages in a language you
chose to **Always translate** (never in private windows). The page itself
is not told.

### Video calls (WebRTC)

WebRTC is on by default; sites ask before they use your camera, microphone
or screen, and you can turn WebRTC off in Settings. Ombrine has no relay (STUN or TURN) servers of its
own: during a call, only the servers named by the site are contacted. See
[Video calls](calls.md).

### Your local network

- While the print dialog is open, Ombrine looks for network printers with
  multicast DNS on your local network (`_ipp._tcp`), and talks only to
  printers at local addresses.
- The AI agent control server (MCP), when you turn it on in **Settings ›
  Automation (MCP)**, listens on `127.0.0.1` only, so only programs on your
  computer can reach it.

### What sites see: the browser identity

Every site you visit sees a User-Agent: by default a Firefox-compatible
string that ends in `Ombrine/x.y` (major and minor version only), without
Chrome client hints (`Sec-CH-UA`, `navigator.userAgentData`), and your
preferred languages. In **Settings › Site settings › Site compatibility**,
or for one site from the site information button, you can make Ombrine
present itself as Chrome, Edge, Firefox, Safari, curl or wget on another
system, for sites that break with the default. This changes only what sites
are told, not how Ombrine works.
With the Chrome or Edge identities, HTTP/2 connections are also set up the
way Chrome sets them up (settings, header order, request priorities); the
default (Firefox), Firefox, Safari, curl and wget identities don't change
them, so a site that inspects connections can tell those apart from the
real programs.
Keep **Automatic** unless a site needs another identity: a rare
combination (Safari on iOS from a Linux computer, curl from a browser)
can make you easier to recognize across sites, because few people send
it.

## Hard-coded addresses in the code

Besides the servers above, the source code contains addresses that Ombrine
never contacts: XML namespace names (such as `http://www.w3.org/2000/svg`),
RTP extension identifiers (`http://www.webrtc.org/experiments/...`), links
inside error messages, examples in settings (`example.com`, `.example`,
`.test`, `.invalid`), the project's website `ombrine.org` shown as text, and
the publishers' web pages shown as links next to each filter list (opened
only if you click them). The developer tools in `cmd/` and `internal/` that
measure performance against real sites are not part of the browser.

## What Ombrine stores on your computer

Everything is kept in your profile folder, readable only by your user
account:

| System | Profile folder | Cache folder |
|---|---|---|
| Linux and BSD | `~/.local/share/ombrine/profile` | `~/.cache/ombrine/cache` |
| macOS | `~/Library/Application Support/Ombrine/profile` | `~/Library/Caches/Ombrine/cache` |
| Windows | `%LOCALAPPDATA%\Ombrine\User Data` | `%LOCALAPPDATA%\Ombrine\Cache` |

| File or folder | What it holds |
|---|---|
| `cookies.json` | Cookies that sites set to last (session cookies are never written) |
| `hsts.json` | Sites that asked to be opened only over HTTPS |
| `history.jsonl` | Your browsing history |
| `bookmarks.json` | Your bookmarks |
| `favicons.json` | Icons of the sites you visited |
| `prefs.json` | Settings, per-site settings and permission decisions |
| `session.json` | Your open tabs, to restore them |
| `downloads.json` | The list of downloads |
| `passwords.vault` | Saved passwords, addresses and passkeys, encrypted |
| `localstorage/`, `storage/` | Data that sites store (localStorage, IndexedDB, caches) |
| `containers.json`, `containers/` | Your containers and the data of each one |
| `contentblock/` | Downloaded filter lists, My filters and site styles |
| `Dictionaries/`, `Custom Dictionary.txt` | Spelling dictionaries and the words you added |
| `assistant-keys.bin` | AI assistant API keys, encrypted |
| `assistant-chats.json` | Saved assistant chats (only if you turn saving on) |
| `hwvideo-caps.json` | Which video formats this computer's hardware decodes and encodes, found at the previous start, so that answers to sites stay the same during a session; no browsing data |
| `HSTS Preload Update.json` | Left by older versions that refreshed the HSTS preload list; no longer read, safe to delete |
| The cache folder | Copies of pages and images, to load them faster |

Private windows and `-private` runs write none of this: their data stays in
memory and is gone when they close (files you download stay on disk).

To remove data, use **Clear browsing data**, the per-site **Delete** buttons
(**Settings › Privacy and security › Cookies and site data › See all site
data**) or **Delete cookies and site data when the browser closes**: see
[Privacy and security](privacy-security.md#clear-browsing-data). To remove everything,
close Ombrine and delete the profile and cache folders.
