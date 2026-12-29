# Privacy and security

This chapter explains the privacy settings, what each one changes, and how
to manage what sites may do. Most settings live in **Settings › Privacy and
security** (menu ☰ › **Settings**).

Ombrine sends no telemetry and no crash reports. For every connection the
browser makes on its own, see [Privacy statement](privacy.md).

## Know the limits first

- **Web pages aren't sandboxed.** All web pages run in one browser
  process, without an operating system sandbox around them. On desktop, system video
  codecs and GPU WebGL run in separate, sandboxed helper processes. A
  bug in the browser could give a malicious page the same access to your
  files as the browser has. Ombrine is written in memory-safe Go, which
  rules out many classic exploits, but not all of them.
- **No extensions or sync in the desktop and mobile apps.** Blocking, passwords and passkeys are built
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

Until you choose a starting point, press **Start browsing** or open a site
yourself, a new profile makes no connection at all: no list or dictionary
download, no secure DNS lookup. Each card says what its starting point
downloads, and from where (see [Privacy statement](privacy.md#the-first-start)).
Closing the browser before that leaves nothing downloaded, and the welcome
page opens again at the next start.

Strict is also where you start in text mode (`-text`) with a new profile,
and in a `-private` run when no regular profile has been set up yet. A
private window opened from a profile, or a `-private` run next to an
existing profile, uses that profile's settings instead. Automation keeps
the plain defaults, so scripts see the same browser every time: headless
runs (`-headless`, `-dump`, `-dump-dom`), the MCP server (`-mcp`) and
sessions started with `-no-first-run`.

A starting point is only a preset. Every part of it stays adjustable in
Settings. Here is exactly what each one sets:

| Setting | Strict | Balanced | Permissive |
|---|---|---|---|
| Ad and tracker blocking | On | On | Off |
| Third-party cookies | Blocked | Kept separate per site | Allowed |
| Global Privacy Control | Sent | Sent | Not sent |
| HTTPS-Only mode | On | Off | Off |
| Secure DNS | On, secure DNS only (Cloudflare) | Off | Off |
| Phishing and malware lists | The three recommended lists on | The three recommended lists on | The three recommended lists on |
| uBlock filters and its Quick fixes | On | On | Unchanged |

- Permissive gives the fewest protections for the most compatibility. It
  differs from Balanced in three ways: the content blocker is off,
  third-party cookies are allowed and no Global Privacy Control signal is
  sent.
- Every starting point turns on the phishing and malware lists (like
  Chrome's Safe Browsing), so every new profile has them. You can turn them
  off in Settings; the welcome page still shows your starting point.
- Permissive (previously Chrome-like) replaces the earlier "Compatible"
  starting point. A profile set up with Compatible keeps its settings, and
  the welcome page shows them as custom.
- If you already set up secure DNS with another provider, Strict keeps your
  provider and only switches it to "secure DNS only".
- Strict and Balanced add uBlock filters and uBlock filters – Quick fixes
  to your ad lists: they hold most of the rules against YouTube ads and
  anti-adblock walls ([Content blocker](content-blocker.md)).
- No starting point changes JavaScript or clear on exit, or turns off an ad
  or tracker list you chose. For JavaScript, see [JavaScript](javascript.md).
- A profile that was already in use when it first showed the welcome page
  (it has history, bookmarks or a JavaScript choice) keeps its settings.

The welcome page's own descriptions are:

- **Strict** (Recommended): "Most private. A few sites may need an
  exception, such as cross-site sign-ins or plain HTTP pages."
- **Balanced:** "Nearly every site works. Ads and trackers stay off."
- **Permissive:** "Fewest protections, most compatible: ads, trackers and
  third-party cookies allowed, no privacy signal sent. Phishing and malware
  warnings stay on."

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
HSTS preload list) and learns more as you browse. The built-in list is
Chromium's HSTS preload list (about 98,000 sites, the same list Chrome,
Edge and Firefox start from) plus a few hundred sites Ombrine adds itself.
It is compiled into the browser and changes with each release:
**about:version** shows how many sites it holds. A site on the list is
always opened over HTTPS, whatever it later sends, and Ombrine never asks
anyone whether a site is on it.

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
| NetAPI compromised domains | phishing and scams | No |

Every starting point (Strict, Balanced and Permissive) turns on the three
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

- **Keep separate per site** (Balanced): an embedded site gets a
  separate cookie jar for each site you visit, so it can't follow you across
  sites. Embedded sign-ins and players still work inside each site.
- **Allow** (Permissive): embedded sites use their usual cookies, as in most
  other browsers.
- **Block** (Strict, the default for new profiles): embedded sites get no cookies.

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

**Send a Global Privacy Control signal** (on by default, in Strict and
Balanced; off in Permissive) tells sites that you don't want your data
sold or shared. Ombrine sends the `Sec-GPC: 1` header and sets
`navigator.globalPrivacyControl`. In some places, such as California, sites
must honor it; elsewhere it is a request. Change it in **Settings › Privacy
and security › JavaScript, images and cookies**.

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
| Automatic downloads (a download the site starts without your click; the question is in the downloads bubble) | **Block**, **Allow** | Per site | **Settings › Site settings › Automatic downloads** |
| Cookies of an embedded site (Storage Access) | **Block**, **Allow** | 30 days | **Settings › Privacy and security › Cookies and site data** |
| Use GPU for 3D graphics | Never asked by sites; see [3D graphics and the GPU](#3d-graphics-and-the-gpu) | Per site | **Settings › Site settings › 3D graphics (GPU)** |
| Hardware video | Never asked by sites; see [Hardware video](#hardware-video) | Per site | **Settings › Site settings › Hardware video** |
| Autoplay | Never asked by sites; see [Autoplay](#autoplay) | Per site | **Settings › Site settings › Autoplay** |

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

On Android, iPhone, iPad and Linux with a supported location service,
**Location** starts at Ask, including in Strict mode. A secure site can
ask for your position while its tab is visible. The prompt names the site
in the address bar. Your decision applies to the top-level origin.
Embedded sites from other origins are refused location access, even
when the page delegates it.

Choose **Approximate** (the default) to share a position rounded to a
grid about two kilometers across. The grid stays fixed for that site so
repeating the request at the same spot gives the same rounded fix.
This can still reveal your neighborhood. **Precise** lets the site
receive the accuracy your operating system allows, including altitude,
heading and speed when available. Choose **Allow this time**, **Allow
always** or **Block**. Private windows do not save a location grant.

The address bar indicates active use. Open site information to block the
site or reset its permission. In Settings, **Block all location requests**
overrides saved grants. Text mode denies requests. The operating system
may also ask for access after you allow a site. Location is unavailable
when there is no supported system service.

For the camera, microphone and screen sharing in calls, see [Video
calls](calls.md). To stop a camera, microphone or screen share in use,
click the red icon in the address bar and choose **Stop**.

### Per-site settings

![The site information popup](images/privacy-site-info.png)

Click the icon left of the address to open the **site information popup**.
It shows whether the connection is secure and has switches for the site:
**JavaScript**, **Images**, **Content blocking**,
[**Protect right-click, copy and paste**](browsing.md#when-a-site-blocks-the-menu-or-clipboard)
and **Cookies of embedded
sites**, plus the site's [Autoplay](#autoplay) setting and **Browser
identity for this site**. **Site settings** opens the full list in
**Settings › Site settings**, where you can also add a site before you
visit it.

### Autoplay

By default Ombrine blocks autoplay: a site can't start a video or sound by
itself. A video that would have started shows its first image (or its
poster) with a play button; click it to play. A site's own play button
works as usual, because the click starts the video.

The four settings, as in Firefox:

| Setting | Muted video | Sound |
|---|---|---|
| **Allow audio and video** | Plays by itself | Plays by itself |
| **Limit sound until you interact with the page** (what Chrome does) | Plays by itself | After you click or type anywhere on the page |
| **Block audio** | Plays by itself | Only when you start it: a click on the video or its controls, or the site's play button |
| **Block audio and video** (the default) | Only when you start it | Only when you start it |

The same rules apply to sound made with Web Audio (games, music apps).

To change it for one site, click the icon left of the address, choose
**Autoplay**, and pick a setting or **Use the default**; the page reloads.
To change the default, or to see and reset the sites with their own
setting, open **Settings › Site settings › Autoplay**, where you can also
add a site. A change applies when a page loads or reloads.

Details:

- Frames embedded in a page follow the setting of the site in the address
  bar. A frame from another site also needs the page's permission
  (`allow="autoplay"`) to play sound by itself, as in Chrome.
- Video calls keep working: under both block settings, a call's video and
  sound play by themselves on a site that may use your camera or
  microphone (allowed always, or this time), or while it uses them.
- Private windows start with your settings. A site setting changed in a
  private window lasts until the private windows close.
- Headless runs (`-headless`, `-dump`, `-o`) and `-mcp` behave as Chrome
  does, whatever the setting (see [Command line](command-line.md)).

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
site's permission reloads the tabs it affects when they have no unsaved
state; tabs with user-typed form text, an active `beforeunload` handler, or
a `POST` result stay open and show a bar with a **Reload** button instead.

The permission belongs to the site in the address bar and covers its own
frames. A frame from another site embedded in the page stays in software.
In a private window, the permission lasts only until the private windows
close.

**The slow 3D graphics bar.** When a page's 3D graphics are clearly too slow
in software (fewer than about 20 frames per second for several seconds in
the tab you're looking at), a bar under the toolbar asks: "This page's 3D
graphics are slow. Use the GPU for *site*?" **Allow** turns the GPU on for
the site (reloading clean tabs, or showing a **Reload** bar if the page has
unsaved state). **Don't ask again for this site** remembers the refusal. The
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
subdomains (m.youtube.com, app.zoom.us). The section shows how many sites
are on the list and how many you allowed or blocked. **Manage sites**
opens a page of its own (`about:settings?page=hwvideo`) where you can
untick any built-in site (**Restore the built-in list** puts them back),
change or reset the sites you allowed or blocked, and allow another site.
The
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

The same error appears when a site's certificate — or an authority that
issued it — has been **revoked**, as far as Ombrine can tell without
asking anyone:

- Ombrine ships a built-in revocation list, refreshed with each release
  from the Certificate Revocation Lists that public authorities disclose
  in the Common CA Database (CCADB). It covers revoked intermediate
  authorities and end-entity certificates revoked for key compromise.
  **about:version** shows the list's build date and entry count.
- Many servers also attach a recent, signed status from their authority
  (a stapled OCSP response), and Ombrine refuses the connection when that
  status says "revoked". A certificate that promises such a status
  (OCSP Must-Staple) is refused when the site doesn't attach a valid one.

Ombrine never contacts certificate authorities itself to check a
certificate: that would tell the authority which sites you visit, and slow
every first visit down.

Ombrine has no button to continue past a certificate error. This is on
purpose: these errors are what you would see if someone intercepted the
connection. HTTPS-Only mode's **Continue to HTTP site** never applies to
them either.

### Manage root certificates

Root certificates are the authorities Ombrine trusts to vouch for sites.
Open **Settings › Privacy and security › Certificates › Manage root
certificates** (or type `about:certificates`) to search them by name,
organization or fingerprint, see the details of each one, and turn some or
all of them off in this profile. A site that depends on a turned-off root
then shows a certificate error, as does every HTTPS site if you turn them
all off. **Turn all on** undoes it. To see the chain of the site you are
on, open the site controls (the icon left of the address) and choose
**Certificate chain**.

### Certificate Transparency

Public logs let people detect certificates issued without their knowledge.
Ombrine can require signed promises from independent log operators on new
connections to public sites. This check is off in every starting point.

1. Open **Settings › Privacy and security › Certificate Transparency** and
   turn on the switch. Enter the direct HTTPS address of a JSON log
   list from a source you trust. Check its terms before downloading.
   Ombrine detects the format from the document. It reads v3 operator
   groups and lists with an operator on each log, including tiled logs.
   It does not contact the logs themselves.
2. For a signed list, enter the HTTPS address of the detached signature
   and paste the public key in PEM format (PUBLIC KEY). Obtain the key
   independently. Ombrine supports binary SHA-256 signatures using RSA
   PKCS#1 v1.5 or P-256 ECDSA (DER). Without both fields, HTTPS is the
   only authentication.
3. Choose **Continue**, check the addresses, and confirm **Download**.
   Redirects are refused. Select **Keep the list up to date** for daily
   background refreshes. Otherwise use **Refresh** yourself. Choose
   **Edit** to change the source and confirm again.

Use **Check status** while a download is in progress. A failed download
or signature check leaves the previous verified list in place. If you see
**Certificate Transparency list is out of date**, checks have paused.
A bar offers **Settings** once per session. The site information panel
also shows the pause. Choose **Refresh** in Settings.

Settings shows which date starts the ten weeks. For v3 lists it is the
publication date, even after another download. For versioned lists
without a publication date it is the last successful download and
verification, including a successful check of the same version and
content. This confirms availability, not how recently the publisher
updated the list. Reopening the browser never resets the date.

A certificate error about missing log signatures means the site did
not present enough valid evidence for your list. Check the list and
contact the site operator. Localhost, direct private network connections
and private trust anchors are exempt. Checks cover public roots in
Ombrine’s built-in fingerprint list. A newly trusted public root may
remain outside that list until a browser update. Existing certificate checks still
apply when this option is off or paused.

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
replaces them. When a page's connection was verified only by an authority
you added, the padlock at the left of the address bar turns blue and gets a
small dot at its top right, and its tooltip says "Secure connection,
verified by a certificate you added"; the site information popup shows
"Verified by a certificate you added" with the same icon. Sites with a
public certificate keep the usual green padlock, and error pages never
show either. Remove a certificate with **Remove**. You can add up to 16.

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

**Settings › Privacy and security › Cookies and site data** shows how
many sites keep cookies or storage and how much space they use. **See all
site data** opens a page of its own (`about:settings?page=sitedata`) that
lists each site with its cookies, storage and size and a **Delete**
button. Type part of a site's name in **Search sites** to find it, and
sort by **Size (largest first)** to find the biggest. Long lists show 100
sites at a time: **Show more** adds 100, up to 1,000; search to find the
others. **Delete all** clears everything. Deleting a site's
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

- **The User-Agent names Ombrine.** It is the same string as Firefox for
  your operating system plus a product token:

  ```
  Mozilla/5.0 (X11; Linux x86_64; rv:162.0) Gecko/20100101 Firefox/162.0 Ombrine/0.3
  ```

  Like Firefox, the default identity sends no `Sec-CH-UA` client hints and
  does not expose `navigator.userAgentData`. The token gives only the major
  and minor version, the same for every user of a release. Still, few people
  use Ombrine, so the token makes you stand out among Firefox users. For
  sites that mishandle extra tokens or require another browser (such as
  Chrome), you can change the identity for one site from **Browser identity
  for this site** in the site information popup, or for all sites in
  **Settings › Site settings › Site compatibility** (Chrome, Edge, Firefox,
  Safari, curl or wget; see
  [Troubleshooting](troubleshooting.md#a-page-doesnt-work)). Keep
  **Automatic** unless a site needs another identity: a rare combination can
  make you easier to recognize across sites.
- **Own TLS profile.** Ombrine uses its own TLS 1.2+ ClientHello profile
  rather than imitating Chrome or Firefox or using Go's default settings:
  forward-secret AEAD cipher suites only (AES-GCM and ChaCha20-Poly1305,
  with no CBC or static-RSA suites), post-quantum hybrid `X25519MLKEM768`
  key exchange alongside `X25519`, `P-256`, `P-384` and `P-521`, and the
  same extensions across page loads, WebSocket, DNS over HTTPS and private
  windows (private windows never store or resume sessions).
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
