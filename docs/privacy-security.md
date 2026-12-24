# Privacy and security

This chapter explains the privacy settings, what each one changes, and how
to manage what sites may do. Most settings live in **Settings › Privacy and
security** (menu ☰ › **Settings**).

Ombrine sends no telemetry and no crash reports. For every connection the
browser makes on its own, see [Privacy statement](privacy.md).

## Know the limits first

- **No sandbox.** Ombrine runs as a single process, without an operating
  system sandbox around web content. A bug in the browser could give a
  malicious page the same access to your files as the browser has. It is
  written in memory-safe Go, which rules out many classic exploits, but
  not all of them.
- **No extensions and no sync.** Blocking, passwords and passkeys are built
  in. To move your data, use
  [an encrypted backup](profiles-containers.md#back-up-and-restore-a-profile).
- **Fingerprinting.** Ombrine is a rare browser, so sites can tell it apart.
  See [Fingerprinting](#fingerprinting).

For the details, see the [security model](security-model.md), the
[security status](security-status.md) and the
[security guidelines](security-guidelines.md) we follow.

## Choose a starting point

![The welcome page with the three starting points](images/privacy-welcome.png)

The first time you open Ombrine with a new profile, the welcome page
(`about:welcome`) offers three starting points. A new profile starts in
**Strict**: if you close the page without choosing, Strict stays on. Reopen
the page at any time from the menu: **Welcome and tour**.

Strict is also where you start in text mode (`-text`) with a new profile,
and in a `-private` run when no regular profile has been set up yet. A
private window opened from a profile, or a `-private` run next to an
existing profile, uses that profile's settings instead. Automation keeps
the plain defaults, so scripts see the same browser every time: headless
runs (`-headless`, `-dump`, `-dump-dom`), the MCP server (`-mcp`) and
sessions started with `-no-first-run`.

A starting point is only a preset. Every part of it stays adjustable in
Settings. Here is exactly what each one sets:

| Setting | Strict | Balanced | Chrome-like |
|---|---|---|---|
| Ad and tracker blocking | On | On | Off |
| Third-party cookies | Blocked | Kept separate per site | Allowed |
| Global Privacy Control | Sent | Sent | Not sent |
| HTTPS-Only mode | On | Off | Off |
| Secure DNS | On, secure DNS only (Cloudflare) | Off | Off |
| Phishing and malware lists | The three recommended lists on | The three recommended lists on | The three recommended lists on |

- Chrome-like behaves like a default Chrome. It differs from Balanced in
  three ways: the content blocker is off, third-party cookies are allowed
  and no Global Privacy Control signal is sent.
- Every starting point turns on the phishing and malware lists (like
  Chrome's Safe Browsing), so every new profile has them. You can turn them
  off in Settings; the welcome page still shows your starting point.
- Chrome-like replaces the earlier "Compatible" starting point. A profile
  set up with Compatible keeps its settings, and the welcome page shows
  them as custom.
- If you already set up secure DNS with another provider, Strict keeps your
  provider and only switches it to "secure DNS only".
- No starting point changes JavaScript, the ad and tracker lists you chose,
  or clear on exit. For JavaScript, see [JavaScript](javascript.md).
- A profile that was already in use when it first showed the welcome page
  (it has history, bookmarks or a JavaScript choice) keeps its settings.

The welcome page's own descriptions are:

- **Strict** (Recommended): "Most private. A few sites may need an
  exception, such as cross-site sign-ins or plain HTTP pages."
- **Balanced:** "Nearly every site works. Ads and trackers stay off."
- **Chrome-like:** "Like a default Chrome: ads, trackers and third-party
  cookies allowed, no privacy signal sent. Phishing and malware warnings
  stay on. Least private."

Below the cards, **Privacy settings now** lists the settings in effect, each
with a **Change** link.

## Use secure DNS (DNS over HTTPS)

![Secure DNS settings](images/privacy-settings-secure-dns.png)

Every time you open a site, the browser looks up its name. Without secure
DNS, your network's DNS server (usually your internet provider's or the
Wi-Fi's) sees, and can change, every name you look up. Secure DNS sends the
lookups over an encrypted connection to a provider you choose.

Open **Settings › Privacy and security › Secure DNS**.

**Use secure DNS** has three modes:

- **Off: use your network's DNS.** The default for a profile that isn't in
  Strict.
- **On, with your network's DNS when it fails.** Ombrine uses secure DNS
  and falls back to your network's DNS for 30 seconds when the provider
  can't be reached. A provider's "no such site" answer is final, so a
  filtering provider's blocks still hold.
- **On, secure DNS only.** Lookups never fall back to your network: if the
  provider can't be reached, the page shows an error. This is what Strict
  uses. A single word typed in the address bar is then searched for
  without a lookup.

The browser's own connections (filter and phishing lists, dictionaries,
the AI assistant) follow the same mode as your pages.

**Provider** offers:

| Provider | Description in settings |
|---|---|
| Cloudflare | No filtering. |
| Quad9 | Non-profit (Switzerland); blocks known malicious domains. |
| Mullvad | No filtering; no logs (Sweden). |
| NextDNS | Uses your NextDNS configuration (its filtering and logging settings). Enter your **NextDNS configuration ID**. |
| Custom | A DNS over HTTPS server of your choice. Enter its **Server address** (`https://…`) and, optionally, its IP addresses. |

Ombrine connects to the built-in providers by their IP addresses, so their
own names never need a lookup. Queries carry no cookies and no User-Agent.

The other options:

- **Encrypted Client Hello** (on by default, needs secure DNS) hides the name
  of the site you connect to from the network, for sites that support it.
- **Always use your network's DNS for** takes company or home network
  domains, such as `corp.example.com`. Single-label names (`printer`),
  `.local`, `.lan`, `.home.arpa` and `.internal` always use your network's
  DNS. So do `.localhost`, `.localdomain`, `.home`, `.corp`, `.intranet` and
  `.private`. In fallback mode, your system's search domains do too.
- **Status** says whether secure DNS is working and when the last answer
  came.

Private windows use the same secure DNS settings as your regular profile.

### Sign in to hotel or airport Wi-Fi

Public Wi-Fi often blocks everything until you sign in on its page, and that
page can't be found with secure DNS only. When Ombrine detects this, the page
reads "This network may need you to sign in".

1. On that page, click **Use network DNS for 5 minutes** (or open
   **Settings › Privacy and security › Secure DNS** and, under **Sign in to a
   network**, click the same button). The page you wanted loads again.
2. Open any `http://` page. The network's sign-in page appears.

The page also has **Try again** and **Secure DNS settings**, where you can
choose another provider. In text mode, press `f` to follow them.

When one of the provider's addresses doesn't answer, Ombrine tries its other
addresses after a second and keeps using the one that works.

Secure DNS resumes by itself after 5 minutes, or click **Resume secure DNS
now**. If a network blocks secure DNS for good, choose **On, with your
network's DNS when it fails** while you use it.

To detect a sign-in page, Ombrine looks up the secure DNS provider's own name
with your network's DNS. The name of the site you wanted is never sent there.
Ombrine has no "connectivity check" address that it contacts.

## Use HTTPS-Only mode

With HTTPS-Only mode on, Ombrine opens every site over a secure connection.
If a site doesn't support HTTPS, you see "Secure site not available" before
anything is sent over plain HTTP.

Turn it on in **Settings › Privacy and security › HTTPS-Only mode** with
**Use HTTPS-Only mode**. It is on in Strict and off otherwise.

- **Continue to HTTP site** loads the page over HTTP and remembers the choice
  for that site. Remembered sites are listed under **Sites allowed over
  HTTP**, each with a **Remove** button. Private windows keep this choice in
  memory only.
- Local addresses are not affected: `localhost`, addresses on your own
  network, single-label names and `.local`, `.internal`, `.lan`,
  `.home.arpa` and `.test` names.
- Frames inside a page are not upgraded. An HTTP frame in an HTTPS page is
  treated as mixed content.

Independently of this mode, Ombrine always upgrades sites that asked to be
opened only over HTTPS (HSTS). It knows a built-in list of such sites (the
HSTS preload list) and learns more as you browse.

## Warnings about phishing and malware

Ombrine can warn you before you open a site that public lists report for
phishing, scams or malware. It also refuses downloads from those sites.

Open **Settings › Privacy and security › Phishing and malware protection**
and tick the lists you want, or click **Turn on the recommended lists**:

| List | Kind | Recommended |
|---|---|---|
| uBlock Badware risks | phishing and scams | Yes |
| URLhaus malicious hosts | malware | Yes |
| Phishing URL Blocklist | phishing and scams | Yes |
| Phishing.Database (large) | phishing and scams | No |

Every starting point (Strict, Balanced and Chrome-like) turns on the three
recommended lists, so a new profile has them, in text mode and in a
`-private` run too. Turn them off here if you don't want them. Automation
(headless runs, `-dump`, the MCP server and `-no-first-run` sessions) keeps
the plain defaults, with the lists off.

**How lookups work.** The lists are downloaded from their publishers and
checked on your computer. The addresses you visit are never sent to anyone:
not to the list publishers, not to the Ombrine project, not as hashes or
prefixes. Nothing is downloaded until you turn a list on. The lists then
refresh on their own schedule, like the ad lists. They apply even on sites
where ads are allowed and while blocking is paused.

**What you see.** Opening a listed site shows a full-page red warning:
"Deceptive site ahead" or "The site ahead contains malware", naming the
list. **Go back** leaves. To go on anyway, open **Details** and choose
**Continue to the site (unsafe)**. This lets the site through for the rest of
the session, but downloads from it stay blocked.

Even without a list, the site information popup (the icon left of the
address) warns when an internationalized address imitates a popular site
with lookalike letters.

## Control cookies

![Cookies and site data settings](images/privacy-settings-site-data.png)

A **third-party cookie** belongs to another site embedded in the page you
visit, such as an ad, a "like" button or a video player. Trackers use them
to follow you from site to site.

Set the mode in **Settings › Privacy and security › JavaScript, images and
cookies › Third-party cookies**:

- **Keep separate per site** (the default, Balanced): an embedded site gets a
  separate cookie jar for each site you visit, so it can't follow you across
  sites. Embedded sign-ins and players still work inside each site.
- **Allow** (Chrome-like): embedded sites use their usual cookies, as in most
  other browsers.
- **Block** (Strict): embedded sites get no cookies.

Cookies that a site marks `Partitioned` (CHIPS) always go to the jar of the
site you are on, whatever the mode. Site storage (localStorage and
IndexedDB) is always kept separate per site.

### Fix a cross-site sign-in

Some sign-ins and embedded logins need their usual cookies. To allow them on
one site:

- open the site information popup and turn on **Cookies of embedded sites**;
  or
- in **Settings › Privacy and security › Cookies and site data**, under
  **Third-party cookie exceptions**, add the site with **Allow**.

While you are on that site, embedded sites get their usual cookies (Allow)
or none (Block). Remove an exception with **Remove**.

### Storage Access prompts

An embedded site can ask for its usual cookies (with the Storage Access
API), for example to show you as signed in. Ombrine asks you in a bubble
under the address bar: "Use its cookies on this site (e.g. to sign you in)",
with **Block** and **Allow**.

- The site must ask after a click or key press. One prompt shows at a time.
- Your answer is remembered for 30 days. Closing the bubble remembers
  nothing.
- Only cookies are shared. The embedded site's other storage stays separate.

Decisions are listed under **Storage access** in **Cookies and site data**,
each with a **Remove** button. Clearing cookies and site data removes them
too.

## Send Global Privacy Control

**Send a Global Privacy Control signal** (on by default, in every starting
point) tells sites that you don't want your data sold or shared. Ombrine
sends the `Sec-GPC: 1` header and sets `navigator.globalPrivacyControl`.
In some places, such as California, sites must honour it; elsewhere it is a
request. Change it in **Settings › Privacy and security › JavaScript,
images and cookies**.

## Manage site permissions

Sites must ask before they use your camera, microphone or screen, show
notifications or read your clipboard. The question is always a bubble that
the browser draws under the address bar, never inside the page. It names
the site that asks. Its buttons ignore clicks for half a second after it
appears, so a click meant for the page can't answer it.

| Permission | Answers | Remembered | Where to manage it |
|---|---|---|---|
| Camera and microphone | **Block**, **Allow this time**, **Allow always** | Per site (Allow always and Block) | **Settings › Site settings › Camera, microphone and WebRTC** |
| Screen sharing | Pick a source, or **Cancel** | Never: asked every time | Nothing to manage |
| Notifications | **Block**, **Allow** | Per site | **Settings › Site settings › Notifications** |
| Clipboard reading | **Block**, **Allow** | Per site | **Settings › Site settings › Clipboard** |
| Cookies of an embedded site (Storage Access) | **Block**, **Allow** | 30 days | **Settings › Privacy and security › Cookies and site data** |
| Use GPU for 3D graphics | Never asked by sites; see [3D graphics and the GPU](#3d-graphics-and-the-gpu) | Per site | **Settings › Site settings › 3D graphics (GPU)** |
| Hardware video | Never asked by sites; see [Hardware video](#hardware-video) | Per site | **Settings › Site settings › Hardware video** |

Each settings list offers **Ask**, **Allow** or **Block** per site, and a
**Reset** button.

Common rules:

- Permissions belong to the site in the address bar. Frames from other sites
  can't ask for notifications or the clipboard. For the camera and
  microphone, the bubble says when an embedded site asks.
- Sites must use HTTPS (or run on your own computer) to ask.
- A tab in the background never shows a prompt: its request waits until you
  open the tab.
- If you close a site's prompt three times, the site can't ask again for 7
  days. The settings list shows "Blocked from asking until …".
- Private windows never ask for notifications (the site is told "denied")
  and forget every decision when they close.
- [Containers](profiles-containers.md) keep their own permission decisions.

**Location:** Ombrine doesn't support the Geolocation API, so sites can't
ask for your location.

For the camera, microphone and screen sharing in calls, see [Video
calls](calls.md). To stop a camera, microphone or screen share in use,
click the red icon in the address bar and choose **Stop**.

### Per-site settings

![The site information popup](images/privacy-site-info.png)

Click the icon left of the address to open the **site information popup**.
It shows whether the connection is secure and has switches for the site:
**JavaScript**, **Images**, **Content blocking** and **Cookies of embedded
sites**. **Site settings** opens the full list in **Settings › Site
settings**, where you can also add a site before you visit it.

### 3D graphics and the GPU

Ombrine draws 3D graphics on web pages (WebGL) in software by default, for
every site. Software drawing is slower, but it reveals nothing about your
graphics card and keeps graphics drivers out of reach of web pages. You can
let a site use the GPU (your graphics card) instead. The GPU then runs in
a separate, sandboxed helper process, never in the browser itself. Linux
only for now; on other systems 3D graphics stay in software.

**Settings › Site settings › 3D graphics (GPU)** has three choices:

- **Off**: never use the GPU.
- **Ask per site** (the default): only the sites you allow use the GPU.
- **All sites**: every site uses it.

To allow a site, use the **Use GPU for 3D graphics** switch in the site
information popup. It shows up there when the page uses 3D graphics or the
site has a saved choice. The same settings section lists the sites you
allowed or refused, each with a **Reset** button. Changing the setting or a
site's permission reloads the tabs it affects.

The permission belongs to the site in the address bar and covers its own
frames. A frame from another site embedded in the page stays in software.
In a private window, the permission lasts only until the private windows
close.

**The slow 3D graphics bar.** When a page's 3D graphics are clearly too slow
in software (fewer than about 20 frames per second for several seconds in
the tab you're looking at), a bar under the toolbar asks: "This page's 3D
graphics are slow. Use the GPU for *site*?" **Allow** turns the GPU on for
the site. **Don't ask again for this site** remembers the refusal. The
close button just hides the bar. The bar never shows while a page loads,
appears at most once per site until you restart Ombrine, and never shows
in text mode. It also stays away when the setting is **Off** or **All
sites**.

The GPU reveals more about your computer than software drawing, so think of
it as a fingerprinting choice: a site that doesn't have the permission only
ever sees the software renderer's names and output.

### Hardware video

Videos and calls can be decoded and encoded by your graphics hardware or by
your operating system's codecs. That's fast and saves battery, but the
graphics driver or system codec then reads video a website sent you. Those
are large programs written in C, so a bug in them is a way in for an attack.
That's why Ombrine uses hardware video only where it matters most, and its
own decoders (VP8, VP9, AV1, written in Go) everywhere else.

**Settings › Site settings › Hardware video** has three choices:

- **Off**: never use hardware or system video codecs.
- **Allowed sites** (the default): the built-in list below, plus the sites
  you allow.
- **All sites**: every site uses them.

The built-in list covers the big video sites and the call services:
youtube.com, youtube-nocookie.com, instagram.com, facebook.com, tiktok.com,
twitch.tv, vimeo.com, dailymotion.com, x.com, twitter.com, reddit.com,
meet.google.com, teams.microsoft.com, teams.live.com, webex.com, zoom.us,
discord.com, meet.jit.si and whereby.com. Each entry also covers its
subdomains (m.youtube.com, app.zoom.us). You can untick any of them, and
**Restore the built-in list** puts them back. The same section lists the
sites you allowed or blocked and has a field to allow another site. The
**Hardware video** switch in the site information popup does the same for
the site you're on.

What counts is the site that plays the video, not the page around it. A
YouTube video embedded in a blog uses hardware video, because the player
comes from youtube.com. The blog's own videos don't, unless you allow the
blog.

On a site without hardware video:

- VP8, VP9 and AV1 videos play with Ombrine's own decoders. Sites that offer
  several formats, like YouTube, pick one of these by themselves.
- A video that exists only in H.264 (or HEVC) can't play without hardware or
  system decoding. Ombrine then asks once, with a bar under the toolbar:
  "This site's video needs hardware decoding. Allow it for *site*?"
  **Allow** reloads the tab with hardware video on. **Don't ask again for
  this site** remembers the refusal. The bar only shows when you started the
  video yourself or it plays with sound, so muted autoplay ads never ask.
- Video calls use VP8 (calls on the built-in list keep H.264).
- What the site can learn about your computer from the codec answers
  (`canPlayType`, `MediaSource.isTypeSupported`, Media Capabilities,
  WebCodecs, WebRTC) is the same on every computer: it doesn't depend on
  your graphics hardware.

Changes apply to videos and calls that start afterwards. A video already
playing keeps its decoder until you reload the tab. In a private window,
sites you allow are allowed only until the private windows close.

The `BROWSER_HWCODEC` environment variable overrides all of this (see
[Command line](command-line.md)).

## Understand certificate errors

A site proves its identity with a certificate. If the certificate is not
valid for the site, has expired, or comes from an authority your computer
doesn't trust, the page reads **Secure connection failed** and shows the
error.

Ombrine has no button to continue past a certificate error. This is on
purpose: these errors are what you would see if someone intercepted the
connection. HTTPS-Only mode's **Continue to HTTP site** never applies to
them either.

### Trust your own certificate authority

![Trusted certificates settings](images/privacy-settings-trusted-certs.png)

If you run a home lab or your company uses its own certificate authority,
add it:

1. Open **Settings › Advanced › Trusted certificates**.
2. Under **Add a certificate authority**, paste the certificate in PEM form
   (`-----BEGIN CERTIFICATE-----…`), or type the path of a `.pem` or `.crt`
   file.
3. Click **Trust this certificate authority**, then reload the pages that
   failed.

The certificate is added to your system's trusted authorities; it never
replaces them. Sites verified this way show "Verified by a certificate you
added" in the site information popup. Remove a certificate with **Remove**.
You can add up to 16.

Only add an authority you run or fully trust: it can vouch for any website,
including your bank's.

To trust an authority for a single run without saving it, start Ombrine with
`-extra-ca ca.pem`.

## Clear browsing data

![The Clear browsing data dialog](images/privacy-clear-data-dialog.png)

Press **Ctrl+Shift+Delete**, or open **Settings › Privacy and security ›
Clear browsing data** and click **Clear browsing data…**.

1. Choose a **Time range**: Last hour, Last 24 hours, Last 7 days, Last 4
   weeks or All time.
2. Tick what to clear:
   - **Browsing history** (also the stored site icons)
   - **Download history** (the downloaded files stay on disk)
   - **Cookies and other site data** (signs you out of most sites; also the
     Storage Access decisions, the camera and microphone identifiers
     sites see, and the sites' service workers, which let them work
     offline)
   - **Cached images and files**
   - **Learned HTTPS-only (HSTS) sites** (off by default; always cleared
     for all time)
3. Click **Clear data**.

Bookmarks are never cleared. Saved passwords and addresses are managed on
the Passwords page, not here (see [Passwords](passwords.md)). Clearing cookies
also clears every container's cookies.

### Delete one site's data

**Settings › Privacy and security › Cookies and site data › Site data**
lists each site that keeps cookies or storage, with its size and a
**Delete** button. **Delete all** clears everything. Deleting a site's
data also removes its service workers; `about:serviceworkers` lists
them with an **Unregister** button. Private windows keep service
workers in memory only.

### Clear cookies when you close Ombrine

Tick **Delete cookies and site data when the browser closes** in **Cookies
and site data**. Every site then starts fresh at the next start. Cookies,
site storage, the cache and the Storage Access decisions are deleted when
the profile closes, and again when it opens, in case the browser crashed.
History, bookmarks and passwords are kept.

For browsing that leaves nothing behind, use a private window (Ctrl+Shift+N):
see
[Profiles and containers](profiles-containers.md#private-windows-or-containers).

## Fingerprinting

Sites can recognize a browser by the details it reveals. Here is what
Ombrine does and doesn't do:

- **The User-Agent names Ombrine.** It is the same string as desktop Chrome
  plus a product token, as Edge, Opera and Vivaldi do:

  ```
  Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/156.0.0.0 Safari/537.36 Ombrine/0.1
  ```

  The client hints (`Sec-CH-UA`, `navigator.userAgentData`) list an
  "Ombrine" brand next to "Chromium". Ombrine never claims to be Google
  Chrome. The token gives only the major and minor version, the same for
  every user of a release. Still, few people use Ombrine, so the token makes
  you stand out among Chrome users. Some sites also mishandle extra tokens;
  there is no per-site User-Agent override yet.
- **Generic strings elsewhere.** WebGL reports the same vendor and renderer
  strings as Chrome with its software renderer. A site you allowed to use
  the GPU ([3D graphics and the GPU](#3d-graphics-and-the-gpu)) may still
  tell graphics cards apart from how fast they draw and from small
  differences in the images they produce. Form uploads use Chrome's
  boundary format. No other browser property names the product.
- **Per-site device identifiers.** Camera and microphone identifiers differ
  for each site and change when you clear cookies and site data.
- **Hidden local addresses.** In calls, your local network address is
  replaced by a random name unless you allowed the camera or microphone,
  as in Chrome. Calls (WebRTC) are on by default; to turn them off, see
  [Video calls](calls.md#turn-calls-off).
- **No randomization.** Ombrine doesn't add noise to canvas, audio or font
  measurements, and doesn't pretend to have a standard screen size. If
  fingerprinting resistance is your main goal, use a browser built for it.
