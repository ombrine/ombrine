# Content blocker

Ombrine blocks ads and trackers out of the box, without an extension. Requests
to ad and tracking servers are never made, and the empty spaces ads leave
behind are hidden. Blocking is on by default.

It reads the same filter lists as uBlock Origin and Adblock Plus, but it
supports a subset of their syntax: see
[What isn't supported](#what-isnt-supported).

## Use the shield menu

![The shield menu](images/blocker-shield-menu.png)

The **shield** in the toolbar shows a badge with the number of requests
blocked on the page ("99+" above 99). A filled shield with a check mark means
blocking is on for this page; a gray, struck-through outline means it is off.

Click the shield to open its menu:

- **Block ads and trackers on this site.** Turn this off to allow ads on one
  site. The page reloads, and the choice is remembered. The line under it
  says the current state: "Ads and trackers are blocked", "Off for this
  site", "Off in settings" or "Paused everywhere".
- **The count**, such as "3 requests blocked, plus what they would have
  loaded". A blocked script never loads the requests it would have made, so
  those are not counted.
- **Block element…** starts the [element picker](#hide-an-element-for-good).
- **Zap elements…** starts the [zapper](#hide-elements-on-this-page-only).
- **Request log (details)** opens the [request log](#see-what-was-blocked).
- **Hide cookie banners.** Off by default. Turning it on enables both
  cookie-notice lists for every site.
- **Pause everywhere for 15 minutes** and **Pause everywhere until restart**:
  see [Pause blocking](#pause-blocking).
- **Content blocking settings** opens the settings section.

If the toolbar is too narrow, the shield moves into the ☰ menu as **Content
blocking…**.

The site information popup (the icon left of the address) also has a
**Content blocking** switch for the site.

## Choose filter lists

![Content blocking settings](images/blocker-settings.png)

Open **Settings › Content blocking**. The main switch, **Block ads and
trackers**, turns blocking off everywhere. Under **Filter lists**, tick the
lists you want:

| List | Default |
|---|---|
| Built-in starter list | Always on |
| EasyList | On |
| EasyPrivacy | On |
| Peter Lowe's ad and tracking server list | Off |
| uBlock filters | On in Strict and Balanced |
| uBlock filters – Quick fixes | On in Strict and Balanced |
| uBlock filters – Privacy | Off |
| EasyList Cookie (hides cookie banners) | Off |
| uBlock filters – Annoyances: cookie notices | Off |

"On in Strict and Balanced" means that choosing the Strict or Balanced
starting point on the welcome page turns the list on; a new profile starts
in Strict. These two lists carry most of the rules for sites that fight
content blockers, such as YouTube's in-player ads, and Quick fixes holds the
urgent ones (it is refreshed every few hours). A profile that already had
uBlock filters on gets Quick fixes added once; no other existing choice is
changed.

Each row has a **website** link to the list's publisher and a status, such
as "Up to date", "Downloading…", "Queued" or "Update failed".

The **built-in starter list** ships with Ombrine. It holds a few dozen
well-known ad and tracker servers, some hiding rules, stand-ins for common
analytics scripts, and the tracking parameters removed from links. It keeps
working before the other lists are downloaded and when every list is
unticked.

### How lists are downloaded

Lists are not bundled with the browser. Ombrine downloads a list from its
publisher when you turn it on, then refreshes it as often as the list asks
(between every 6 hours and every 14 days; every 4 days if the list doesn't
say). Press **Update now** to refresh them at once.

- Downloads use HTTPS only.
- An update that looks broken is refused and the stored copy is kept. This
  covers an error page served instead of the list, an empty list, and a list
  with fewer than half the rules of the stored copy.
- While content blocking is off, no ad lists are downloaded.
- Private windows use the lists of your regular profile and never download
  anything.

Only the lists in the catalog can be added: there is no field for the
address of another list. To use rules from elsewhere, paste them into My
filters.

The phishing and malware lists are separate: they have their own section,
**Phishing and malware protection**, and work even where ads are allowed. See
[Privacy and security](privacy-security.md#warnings-about-phishing-and-malware).

## Write your own rules in My filters

**Settings › Content blocking › My filters** takes your own rules, one per
line, in the filter list syntax:

```
! a comment
||ads.example^
example.com##.banner
@@||example.com^
```

- `||ads.example^` blocks a server.
- `example.com##.banner` hides elements on a site.
- `@@||example.com^` allows a site.
- `!` starts a comment.

Click **Apply changes**. Your rules apply at once, after the lists, in every
window. Lines that Ombrine can't use are listed below the box with the line
number and the reason ("Not supported: …" or "Error: …"); they are skipped,
and the other lines still work.

My filters can hold up to 20,000 lines (1 MiB). In a private window, changes
apply to that private session only and aren't saved.

## Hide an element for good

The **element picker** writes a hiding rule for you.

1. Start it in one of these ways:
   - choose **Block element…** in the shield menu;
   - right-click the element and choose **Block element…**.
2. Point at the element and click it.
3. The panel lists candidate rules, most specific first, and says how many
   elements each one hides ("Hides 2 elements on this page"). Pick one with
   the arrow keys or a click. **Parent** and **Child** (or Page Up and Page
   Down) select a larger or smaller element. **Preview** shows the result.
4. Click **Create** (or press Enter).

The rule, such as `example.com##div.ad-box`, is saved to My filters and
applies to every later visit to the site. If the element looks like a dialog
covering the page, the panel offers **Also restore scrolling**, which also
undoes the page's scroll lock.

Press Esc, right-click or click **Quit** to leave without saving. While the
picker is open, the page doesn't receive clicks.

The picker can't save rules in a private window.

## Hide elements on this page only

The **zapper** hides elements until you leave the page, without saving
anything.

1. Choose **Zap elements…** in the shield menu.
2. Click each element you want gone. The mode stays on after each click.
3. Press Backspace or Delete, or click **Undo**, to bring back the last one.
4. Press Esc or click **Done** to leave.

The picker's **Zap** button does the same for the element you picked.

## See what was blocked

**Request log (details)** in the shield menu opens the request log of the
page in a new tab (its address starts with `about:blocked`). It lists the
page's requests with their time, type, result and address. Results are
"blocked", "redirected", "allowed by exception", "parameters removed", "not
filtered" or "allowed". For each blocked request the log names the rule and
the list it came from.

Use **Show** to see all requests, only blocked and modified ones, or only
allowed ones. The log keeps the latest 500 requests of each page.

### Fix a site that breaks

Blocked and redirected rows have two buttons:

- **Allow this request on this site** adds an exception for that address,
  only on the site you are on, to My filters.
- **Disable this rule everywhere** adds the rule with `$badfilter` to My
  filters, which turns that list rule off on every site.

Reload the page to see the effect. Both buttons can only allow more, never
block more. You can remove the added lines from My filters at any time.

If the fix doesn't help, turn blocking off for the site in the shield menu.

### When a whole page is blocked

If a list blocks a page itself, you see "Page blocked" with the name of the
list. **Proceed anyway** allows that site for the rest of the session.

## Pause blocking

In the shield menu, choose **Pause everywhere for 15 minutes** or **Pause
everywhere until restart**. The current tab reloads. While paused, the menu
says "Blocking paused everywhere until …" and offers **Resume blocking**.

- Pages opened during the pause are not filtered. Tabs that were already
  open stay filtered until you reload them.
- The pause is never saved: blocking always resumes after a restart.
- Pausing doesn't turn off the phishing and malware lists.

To turn blocking off for one site for good, use **Block ads and trackers on
this site** in the shield menu. To turn it off everywhere, untick **Block
ads and trackers** in settings.

## Cosmetic filtering

Besides blocking requests, Ombrine hides page elements with the lists' hiding
rules:

- `##selector` rules, for all sites or for named sites, with `#@#`
  exceptions;
- the `$elemhide`, `$generichide` and `$specifichide` exceptions;
- procedural rules that name their sites, with `:has-text()`, `:upward()`,
  `:matches-css()`, `:min-text-length()`, `:has()`, `:not()`, `:remove()`
  and `:style()`.

Blocked images and frames collapse, so they leave no gap.

## Scriptlets

When JavaScript is on for a page and content blocking is active for the
site, Ombrine also applies the scriptlet rules of uBlock Origin lists
(`example.com##+js(...)`) and their exceptions (`#@#+js(...)`, and
`#@#+js()`, which turns off all scriptlets on a site). Scriptlets are what
remove YouTube's in-player ads and many anti-adblock walls. Ombrine runs
them natively, before any script of the page: no script text is injected
into the page. They include `set-constant`, `json-prune` and its fetch and
XHR variants, the `abort-*` family, timer, event, fetch, XHR, window-open
and eval guards, attribute, class and text helpers, and cookie and storage
setters.

`trusted-*` scriptlets are accepted only from the uBlock filters lists
(including Quick fixes) and from My filters; in other lists they are
dropped.

- When JavaScript is turned off for a document (or in a sandboxed frame
  without scripts), no scriptlets run.
- Each frame gets the scriptlets matching its own host.
- Turning blocking off for a site, pausing blocking, or matching a
  `$document` exception disables scriptlets on that page.
- Unsupported scriptlet names are skipped silently and counted in the
  page's request log (`about:blocked`).
- **Lists can't hand pages code-shaped text**, for trusted lists as
  well as untrusted ones. Every value or name a filter list puts into
  page JavaScript, storage, cookies, or the DOM (scriptlet values,
  storage item names, cookie names, attribute names, and property paths
  that create page-visible names) must be one of:
  - a word from Ombrine's fixed vocabulary (booleans, `null`,
    `undefined`, fixed no-op functions, `emptyObj`, `emptyArr`, and
    uBlock Origin's short cookie/attribute words; plus browser-generated
    timestamp tokens for trusted cookie/storage setters),
  - a single canonical integer in `[-1, 32767]`, or
  - a bounded identifier-like name matching
    `^[A-Za-z_$][A-Za-z0-9_$.-]{0,63}$` (no `=`, `(`, `)`, quotes,
    backticks, spaces, `;`, brackets, `+`, `/`, or `:`), allowed only
    for names (storage/cookie/attribute names and property paths), never
    as a value.
  JSON objects and arrays authored in filter lists are not accepted —
  only the fixed tokens `emptyObj` and `emptyArr`. Text-replacement
  scriptlets accept only deletion (`""`) or a fixed vocabulary word,
  with no regex backreferences (`$1`, `$&`). Non-trusted scriptlet
  variants follow the same name rule.
  Residual scope: a page that decodes stored data (for example base64 or
  character codes) and then evaluates it is out of scope, and a list can
  still delete page text or data. As defense in depth, Ombrine also
  refuses executable targets directly:
  - `replace-node-text` / `trusted-replace-node-text` never edits the text
    of executable scripts (classic scripts, modules, SVG scripts,
    importmaps, or speculationrules) and never injects executable CSS into
    `<style>`. Edits on non-executable data blocks (such as
    `type="application/json"`, `application/ld+json`, or `text/plain`) and
    ordinary text nodes stay allowed for deletions and vocabulary words.
  - `set-attr` / `trusted-set-attr` rejects `on*` event handler
    attributes, `srcdoc`, executable URL schemes (`javascript:`,
    `vbscript:`, `data:text/html`, `data:image/svg+xml`, etc.) on URL
    attributes, executable CSS (`expression()`, `url(javascript:)`), and
    attributes that load or activate scripts (`<script src>`, `<script type>`,
    `<link rel="import|modulepreload">`, `<base href>`).
  - `trusted-replace-fetch-response`, `trusted-replace-xhr-response`, and
    `trusted-prevent-fetch` do not rewrite or synthesize executable
    resources (JavaScript, HTML, SVG, or WebAssembly), and
    `trusted-replace-argument` refuses code-execution, HTML-parsing, and
    executable-attribute sinks.
  - Rules skipped because their target is executable or their value is
    disallowed are counted in the page's request log (`about:blocked`).

## Tracking parameters removed from links

Rules with `$removeparam` strip tracking parameters, such as `utm_source`,
`fbclid` or `gclid`, from addresses before the request is made. The starter
list removes 26 common ones.

To avoid breaking sign-ins, payments and downloads, some parameters are
never removed, whatever a list says:

- sign-in and single sign-on parameters (OAuth, OpenID Connect, SAML), such
  as `code`, `state`, `nonce`, `id_token` and `redirect_uri`;
- anti-forgery tokens (names containing `csrf` or `xsrf`);
- the parameters of signed links, such as `signature`, `expires` or
  `X-Amz-…`.

Addresses that carry a signature, a SAML message or an OAuth reply are left
untouched.

The request log shows these requests as "parameters removed".

## What isn't supported

- **Injected styles or scripts** (`#$#`, `#%#`): these rules are skipped on
  purpose. Unsupported scriptlet names in `##+js(...)` rules are skipped
  silently.
- **HTML filtering** (`##^`, `$$`) and uBlock Origin's dynamic filtering.
- **Some options**: `$csp`, `$header`, `$permissions`, `$replace`,
  `$urlskip`, `$method`, `$to`, `$denyallow`. A rule with one of them is
  skipped as a whole, never applied in a weaker form.
- **`$redirect`** works only to the built-in stand-ins (empty scripts,
  styles and images, and the analytics stand-ins).
- **Regular expressions** with lookaround or backreferences.
- **Procedural operators** such as `:xpath()`, `:matches-attr()` or
  `:remove-attr()`. A procedural rule that doesn't name its sites is
  skipped; My filters then reports it as "procedural cosmetic filters are
  not supported", although procedural rules with sites work.
- **Custom list addresses**: only the lists in the catalog can be turned on.
- There are no keyboard shortcuts for the picker or the zapper.
- Automation (MCP) and headless runs don't use the blocker. `-dump` and
  `-text` do, unless you add `-block=false`.
