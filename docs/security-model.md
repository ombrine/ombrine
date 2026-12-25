# Ombrine security model

This page explains what Ombrine protects you from, how it does it, and
what it does not protect you from. It is written for users who want to
decide whether Ombrine fits their needs, and for reviewers who want to
check our claims.

In short: Ombrine is written in memory-safe Go and puts hard limits on
what any page can do. But it runs every tab in **one process with no
operating-system sandbox**. In Chromium or Firefox, a single bug in the
engine usually gives an attacker control of one sandboxed process. In
Ombrine, it can give them every tab and your user account.

To report a vulnerability, see [.github/SECURITY.md](../.github/SECURITY.md).

## Who we defend against

Ombrine is designed to protect you from:

- **web pages and frames**, including ads and scripts from other sites
  embedded in a page you trust;
- **web servers** that send malformed or hostile responses;
- **the network**: Wi-Fi hotspots, on-path attackers and DNS that lies;
- **files you open**: saved web pages, PDFs, images and media;
- **hostile content read by AI tools**, when you use the built-in
  assistant or let an AI agent control the browser.

Ombrine does not try to protect you from:

- programs already running on your computer under your user account;
- someone with administrator rights, a compromised operating system or
  kernel, or a malicious driver;
- someone with physical access to an unlocked computer;
- yourself, if you paste code or ignore a warning on purpose.

## What Ombrine defends against, and how

### Memory safety: Go code parses web content

Most browser exploits start with a memory bug in C or C++ code that
parses web content. Ombrine has no C or C++ code of its own, and is built
with cgo turned off. Every parser that reads web content is written in
Go: HTML, CSS, JavaScript, XML and SVG, images, fonts (WOFF, WOFF2 and
OpenType, with our own shaping), PDF, WebAssembly, compression (gzip,
Brotli, Zstandard), text encodings, HTTP, TLS (Go's `crypto/tls`) and
DNS over HTTPS. Go checks array bounds and manages memory for us, so a
whole class of bugs (buffer overflows, use-after-free) mostly
disappears. `unsafe` is not used in parsers. It appears in the platform
backends and in a few audited places in the JavaScript engine: memory
accounting, string storage (`js/jsstring.go` shares bytes between strings
and never mutates them), the property cache, and SharedArrayBuffer atomics
over bounds- and alignment-checked shared memory (`internal/sharedmem`).

Ombrine still calls native code in a few places, which is where this
guarantee stops:

| Platform | Native code Ombrine calls | What reaches it |
|---|---|---|
| All | The operating system's video codecs and GPU drivers, for H.264 and HEVC video (and VP9/AV1 on Windows when the OS provides them). On Linux, macOS and Windows they run only in the sandboxed media helper, not in the browser process (see "Native drivers and codecs") | Compressed video, after a Go pre-parser has checked its structure |
| Linux | VA-API (`libva`, loaded through `purego`) and the GPU's VA-API driver; V4L2 kernel drivers (media helper only). For sites you allow to use the GPU, `libEGL`/`libGLESv2` and the GPU driver (GPU helper only) | Same as above; shader code Ombrine writes itself |
| macOS | AppKit, Foundation, CoreGraphics and CoreFoundation through `purego`; VideoToolbox for video (media helper only) | Window events, text input, clipboard; decoded pixels to draw; video as above |
| macOS | Security framework (certificate checks) and the system resolver, called by Go's standard library | Servers' certificates; host names when secure DNS is off |
| Windows | `user32`, `gdi32`, `imm32`, `ole32` and other system DLLs through `syscall`; Media Foundation and Direct3D 11 for video (media helper only) | Window events, text input, clipboard; decoded pixels to draw; video as above |
| Windows | CryptoAPI (certificate checks) and `GetAddrInfoW`, called by Go's standard library | Servers' certificates; host names when secure DNS is off |
| Android | None for video: MediaCodec runs in the app's separate `:media` process (Java), and the codecs themselves in Android's media codec processes | Compressed video, after the Go pre-parser, over a socket |
| All | The OS keyring (Secret Service over D-Bus on Linux, DPAPI, Keychain) | Keys that Ombrine stores, never web content |

Some things this table means in practice:

- Images and fonts are always decoded by Ombrine's Go code. The OS only
  ever receives decoded pixels to put on screen, never compressed image
  or font files from the web.
- On Linux, Ombrine talks to X11 and Wayland over their wire protocols in
  Go, with no libX11, XCB or libwayland. Certificates are checked by Go,
  and the system resolver is Go's own.
- On macOS and Windows, the operating system checks server certificates,
  so certificate bytes from the network reach native OS code, as they do
  in other browsers that use the OS verifier.
- The display server, compositor, kernel and drivers are outside
  Ombrine, but a bug in them can still be reached through what Ombrine
  sends them.
- When Ombrine hands native code the address of its own memory, that
  memory is pinned or kept alive for the call, so Go's garbage collector
  and stack moves cannot leave the OS working on stale memory (fixed
  across the Windows, macOS and Linux bindings on 2026-12-24).

On Linux, `purego` also means the binary links against the system's C
library. If you'd rather not run OS video codecs, set the environment
variable `BROWSER_HWCODEC=off`: VP9 and AV1 then use Ombrine's Go
decoders, and H.264/HEVC video doesn't play. On Linux, building with
`go build -tags novaapi` leaves out VA-API completely (V4L2 codecs still
run in the media helper); a static binary needs `-tags "novaapi nogpu"`,
and builds without the helpers (`-tags nogpu`, or other architectures)
use no hardware codec.
Details: [engine/SECURITY.md](../engine/SECURITY.md), "Hardware
and OS video codecs".

### No crashes, no hangs: every page has a budget

Ombrine's rule is that untrusted input must never crash or hang the
browser. Because all tabs share one process, this matters more than in a
multi-process browser: a crash takes down every tab.

- Parsers bound their recursion, loops and allocations, and return
  errors instead of panicking. Over 450 fuzz targets exercise them.
- A Go panic in one task is caught, logged and the page carries on.
- Each page has budgets: a JavaScript heap limit (1 GiB per window or
  frame, 4 GiB for the process), a 30-second script time limit, network budgets
  (requests in flight, buffered bytes, WebSockets), decoded image and
  web font budgets per page and for the whole process, a DOM size
  budget per page and for the whole process, and separate caps for
  WebAssembly memory, WebGL, canvas, WebCodecs, Media Source buffers
  (per page and for the process), PDF rendering, audio and storage.
- Long work in style, layout, the DOM, canvas and WebAssembly checks for
  Stop, so the Stop button, closing a tab and the "page unresponsive"
  action work even while a page is busy.

Limits: a few Go runtime errors (running out of memory, some
concurrency bugs) cannot be caught and end the process. Some budgets
(the DOM, network buffers, decoded images, fonts, Media Source buffers,
the JavaScript heap) also have a ceiling for the whole browser, and under
memory pressure Ombrine stops the heaviest background tab with a "This
page used too much memory" page. But there is no single hard ceiling
over all of Ombrine's memory, so many heavy tabs can still exhaust it.
Some allocations are not charged to any budget yet (for example some
WebCodecs buffers;
[security-status.md](security-status.md) lists them).

### Origins and site isolation inside one process

Ombrine keeps sites apart in its own code instead of in separate
processes:

- Origins are typed values. Opaque origins (sandboxed frames, `data:`
  URLs) compare by identity, and every local `file:` document gets its
  own opaque origin, so a saved page cannot read your other files.
- Each window and frame gets its own JavaScript runtime with its own
  heap. Access to another window goes through a wrapper that checks the
  origin on every use. Popups opened with `window.open` are separate
  pages that only exchange messages, even when they are same-origin, and
  `document.domain` cannot be changed.
- Storage is partitioned by top-level site: localStorage, IndexedDB, the
  Cache API, the HTTP cache and third-party cookies. A frame embedded on
  two sites sees two separate jars.
- Requests from frames with a cross-site ancestor never carry SameSite
  cookies, HTTP sign-ins or first-party cache entries.
- Web pages can never load the profile folder, `/proc`, `/sys` or
  `/dev`, and never read `file:` URLs with fetch or XMLHttpRequest.

This isolation is only as strong as our code. It is not enforced by the
operating system or the hardware (see "What Ombrine does not defend
against").

### GPU WebGL: only where you allow it, only in a sandboxed helper

WebGL runs on Ombrine's own software renderer by default: no GPU driver
and no shader compiler from the system ever see a page's graphics. You
can let a site use the GPU instead (Settings › Site settings › 3D
graphics, or the site-info panel; off for every site until you allow
it). On Linux, Ombrine then starts a separate GPU helper process, a copy
of itself, and only that process loads the GPU driver (`libEGL` and
`libGLESv2`). The browser process never does.

The helper is locked down before it handles any page data:

- its own user, mount, PID, network, IPC and UTS namespaces, with a
  root file system that contains only the system libraries (read-only),
  the GPU's render node and a few device files: no home folder, no
  profile, no other programs' sockets, no network interfaces;
- Landlock rules, no new privileges, no capabilities;
- a seccomp filter on all its threads: it cannot open sockets, start
  programs, create processes or namespaces, or debug other processes;
  trying to is fatal.

Where the system does not allow these namespaces (some distributions
disable them for unprivileged users), the GPU is not used unless you
explicitly allow a reduced sandbox in Settings.

Pages never talk to the helper. Ombrine validates every WebGL call
itself, exactly as in software mode, translates page shaders into its
own form and writes fresh shader code from that, so page shader text
never reaches the driver's compiler. Loops in that code have fixed
iteration caps and every array index is clamped. Ombrine also keeps the
memory budgets itself and treats the helper as untrusted: replies it did
not ask for are dropped, and pixels it returns are copied out before
use. If the helper crashes, hangs (a draw that takes more than 4
seconds) or the GPU is reset, the page's WebGL context is lost and comes
back in software. A site that hangs the GPU is not given it again in
that session, and repeated failures turn the GPU off.

Sites without your permission see only the software renderer, whose
output and reported strings are identical on every computer. Sites with
it still see the software renderer's strings and limits, but their
pixels and timing can reveal your GPU (see below).

### Web security policies

Ombrine enforces the standard policies sites use to protect themselves
and their users:

- **Content Security Policy Level 3**: fetch, script, style, form-action,
  base-uri, sandbox, upgrade-insecure-requests and frame-ancestors (plus
  X-Frame-Options). Violation reports are not sent to servers yet.
- **iframe sandboxing**, with all common tokens, including allow-forms.
- **CORS** for fetch, XMLHttpRequest, module scripts, fonts and
  `crossorigin` elements; **Fetch Metadata** request headers
  (`Sec-Fetch-Site`, `Sec-Fetch-Mode`); strict MIME checks for style
  sheets and scripts, and `nosniff`.
- **Transport security**: certificate checks that you cannot override,
  HSTS with a preload list, mixed content blocking and HTTPS-Only mode.
- **Local network protection**: public pages cannot reach your router,
  `localhost` or private addresses, nor cloud metadata endpoints. This
  is decided on the IP address actually connected to, so DNS rebinding
  doesn't get around it.
- **Opener protection**: Cross-Origin-Opener-Policy is enforced by
  cutting the link between the pages.
- **Subresource Integrity** for scripts, module scripts, style sheets,
  preloads and `fetch()`, and **Trusted Types**.
- **Cross-origin isolation**: Cross-Origin-Resource-Policy on responses
  from other sites, and Cross-Origin-Embedder-Policy.

Not supported: Opaque Response Blocking. See
[security-status.md](security-status.md) for the full list.

### Privacy defaults

- **New profiles start in Strict mode** (the welcome page shows it, and
  you can switch to Balanced or Chrome-like there or later): DNS over
  HTTPS in "only" mode, HTTPS-Only mode, threat-protection block lists,
  third-party cookies blocked, Global Privacy Control and the content
  blocker on.
- Profiles that never went through the welcome page (for example
  automation and headless runs) still partition third-party cookies and
  send Global Privacy Control.
- **JavaScript is on by default.** You can block it, or allow only the
  site's own scripts, globally or per site from the toolbar.
- **Calls through a proxy.** With a proxy configured, WebRTC calls use
  only relay servers reached through the proxy, so the other side and
  the relay don't learn your address; if that fails, the call fails
  rather than connecting directly. A setting allows direct calls.
- **Private windows** keep nothing on disk. **Containers** give a tab
  its own cookies, storage, cache and permissions.
- The User-Agent is Chrome's, plus an `Ombrine/x.y` token. That token
  makes you stand out a little among Chrome users.

### Updates are manual

Ombrine has **no updater**: it never contacts a release server, never
downloads or installs updates and never refreshes its HSTS preload list
from the network (the list is built into each release). You download new
versions from GitHub Releases yourself and check them by hand against the
release's `SHA256SUMS` file. That file is not signed: it catches
downloads corrupted or altered by a mirror, proxy or cache, but not a
compromised GitHub account or release page, which could replace the file
too. The cost of having no updater is that nothing tells you about a
security fix: you have to watch the releases (GitHub's **Watch › Custom ›
Releases**, or the releases feed). `about:version` notes, offline, when a build is more than
180 days old. See [Updating Ombrine](updates.md) and
[releasing.md](releasing.md).

### Browser interface that pages cannot imitate

- The address bar always shows the committed page, or a navigation you
  started that is still loading. Pages cannot leave your typed address
  showing over their own content.
- Going full screen always shows the site's name and "Press Esc to exit
  full screen", and Esc always works.
- **Sign-in and credential prompts** (HTTP sign-in, passkeys, unlocking
  the password vault) are drawn by the browser and start above the
  page's edge, over the toolbar, where a page can never draw. They show
  the requesting origin and ignore clicks for a moment after they appear,
  so a page can't trick you into clicking them.
- JavaScript dialogs, permission prompts and the screen picker are
  browser-drawn, name the site, and are limited so a page can't flood you.
- Internal pages (`about:settings`, `about:passwords` and others) run no
  scripts, and their actions need a real click on the page itself.

### AI agents and the assistant

Both features are **off until you set them up**, and both treat page
content as untrusted.

- **Agent control (MCP).** With `-mcp`, the agent talks to a new
  browser over standard input and output, with a fresh in-memory
  profile; no network port is opened. To let an agent drive your own
  browser, you must turn it on in about:settings ("AI agent control
  (MCP)", under Advanced). The server then listens on 127.0.0.1 only,
  requires a secret token, refuses requests from web pages, and asks you
  to approve each new session. Agents never see internal pages, local
  files, private windows or saved passwords. A bar shows while an agent
  is in control, with a Stop button, and every action is logged.
- **AI assistant.** It contacts only the provider you configure, and only
  when you send a message or ask about a page. It asks before it clicks,
  types or navigates (unless you turn that off), and always asks before
  submitting forms, downloading, buying or running scripts. It cannot
  read saved passwords or change browser settings.

Be aware that **prompt injection is not solved**. A page can contain
text that tries to steer the model. Ombrine marks page content as
untrusted, but the real protection is the confirmation prompts. The
assistant's YOLO mode turns those prompts off; only use it on sites you
trust.

## What Ombrine does not defend against

### No operating-system sandbox

Chromium and Firefox run web content in sandboxed processes that cannot
open your files or talk to other programs. Ombrine doesn't. If an
attacker finds a bug that lets them run code in Ombrine, that code runs
with all your user's rights: it can read your files, your profile and
every open tab. Go's memory safety makes such bugs rarer, but logic bugs
in Ombrine's own checks are still possible.
The exceptions are the optional GPU helper for WebGL and the media
helper for hardware video (below), which are sandboxed.

### One address space for all sites

Every site's data lives in the same process memory: page contents,
cookies, unlocked passwords. Any bug that discloses memory, or a mistake
in an origin check, can expose data from any site you have open, not
just the attacking one.

### Spectre-style side channels are not fully mitigated

Speculative-execution attacks read memory through timing. Multi-process
browsers defend against them mainly by keeping each site in its own
process; Ombrine cannot do that. What Ombrine does:

- Shared memory is gated exactly as in Chromium. `SharedArrayBuffer`,
  sending shared memory to workers and the finer timers below exist only
  on cross-origin isolated pages (`crossOriginIsolated` is true): a
  secure top-level page served with `Cross-Origin-Opener-Policy:
  same-origin` and `Cross-Origin-Embedder-Policy: require-corp` or
  `credentialless`, and only in its frames and dedicated workers that the
  `cross-origin-isolated` Permissions-Policy allows. Everywhere else the
  `SharedArrayBuffer` constructor is absent and shared memory cannot be
  posted (a shared `WebAssembly.Memory` can still be created and used
  inside one thread, as in Chromium).
- JavaScript and WebAssembly are interpreted, never compiled to machine
  code, which makes attack code much harder to shape.
- WebGL timer queries are not offered.
- High-resolution timestamps are coarsened as in Chromium for pages
  that are not cross-origin isolated: `performance.now()`, event
  `timeStamp`, performance entries (navigation, resource, mark, measure,
  long tasks), the `requestAnimationFrame` argument,
  `requestIdleCallback`'s `timeRemaining()` and
  `AudioContext.getOutputTimestamp()` have a resolution of 100 µs, with
  a jitter that is fixed per page (and per worker) so that the
  rounding edge cannot be located; `performance.timeOrigin` is rounded
  down to 100 µs and `Date.now()` has 1 ms resolution. Cross-origin
  isolated pages and their workers get 5 µs, as in Chromium.

Coarse timers slow attacks down; they do not stop them, since a page can
amplify a timing difference by repeating it. Without process isolation
we assume a determined attacker could use Spectre-style techniques to
read cross-site data in Ombrine's memory, and we make no claim
otherwise.

**What cross-origin isolation means here.** In Chromium, a cross-origin
isolated page gets its own process: the only data in it are the page's
own origin and the cross-origin resources that agreed to be embedded
(CORP or CORS headers, which COEP requires). High-resolution timers are
then acceptable, because a Spectre gadget can only read what the page
could already have. Ombrine has one process, so isolation is a
capability gate, not a process boundary. A `SharedArrayBuffer` shared
with a worker is a high-resolution timer by construction (one thread
counts in a loop while another reads the counter), and Ombrine hands it
out on exactly the pages where Chromium does, because sites such as
video-conferencing clients, ffmpeg.wasm and design tools need threads.
COEP and CORP still do their part: an isolated page cannot pull
non-consenting cross-origin data into its documents, and CORP is
enforced on every page. But the memory such a page could probe through
a timing side channel also holds every other tab's data. Accepting
isolation therefore raises the risk to the sites open in other tabs,
not to the isolated page's own embeds. A frame that the
`cross-origin-isolated` Permissions-Policy denies does not get
`SharedArrayBuffer`, but it shares the page's process like everything
else. Private windows and other profiles live in the same process too,
so the only way around this is not to keep sensitive sites open next to
an untrusted cross-origin isolated page.

### Native drivers and codecs

On Linux, hardware video decoding and encoding (VA-API, V4L2) run in a
separate media helper process with the same kind of sandbox as the GPU
helper: it sees only the video devices, the codec libraries and drivers
(read-only), and no network, files, profile or display. A bug in the
video driver then reaches the helper, not your data. If the helper
crashes or stops answering, Ombrine restarts it; VP9 and AV1 continue in
Ombrine's own decoders, H.264 and HEVC resume at the next key frame, and
after three failures in two minutes hardware video stays off for the
session. Without unprivileged user namespaces the helper is not started
and hardware video is off (unless you allowed the reduced sandbox).

On macOS, VideoToolbox runs in the same kind of media helper, under a
macOS sandbox profile that denies file access, network and process
creation; it may only reach Apple's own video decoding services.

On Android, video decoding uses the system's MediaCodec, never code
loaded into the Go browser. MediaCodec runs in a separate process of
the app (`:media`, Java), which receives checked, compressed frames over
a socket and returns pictures; the codecs themselves run in Android's
own media codec processes, which Android sandboxes. That process is a
crash boundary, not a sandbox: it has the same app user and the same
SELinux domain as the browser, because Android's isolated processes may
not reach the codec services. A bug exploited in that process could
read your profile, as one in the browser could. If it crashes or stops
answering, Ombrine kills and restarts it, and after three failures in
two minutes hardware video stays off for the session (VP9 and AV1
continue in Ombrine's own decoders). Video encoding for WebRTC does not
use MediaCodec yet.

On Windows, Media Foundation runs in the media helper as well, inside a
Windows AppContainer with no network and no access to your files or
registry. Hardware (GPU) decoding there is on by default. It needs more
than the software decoders: the helper may use the desktop (Direct3D
needs it), and when the graphics card can decode video, the card's
driver runs in the helper with fewer of Windows' exploit mitigations
(the same set Chromium leaves to its GPU process: no lock on Windows'
graphics system calls, on code generated at run time or on non-Microsoft
modules; low rather than untrusted integrity). When the card cannot
decode video, the helper still applies the full set after start-up.
`BROWSER_MEDIA_HELPER_DXVA=0` turns hardware decoding off: then only the
software decoders run, with no desktop access and every mitigation.
(GPU drivers used for WebGL run only in the sandboxed GPU helper, and
only for sites you allowed; see "What the GPU helper does not remove".)
Ombrine checks video streams before passing them on, but cannot fix
bugs in the driver. Use `BROWSER_HWCODEC=off` to avoid OS codecs.
`BROWSER_MEDIA_HELPER=0` puts hardware and OS codecs back in Ombrine's
process; it exists for troubleshooting and is unsafe.

### What the GPU helper does not remove

- **The kernel driver.** The helper must talk to the GPU's kernel driver
  (its `ioctl` interface), as Chromium's GPU process does. A bug there
  is a bug in your kernel, and the sandbox cannot stop it.
- **The driver's own code.** The helper runs the driver's shader
  compiler and, on NVIDIA, executable code the driver generates. A
  hostile site could still try to exploit them with the (validated)
  shaders Ombrine writes. A compromised helper holds the WebGL data of
  every GPU site you have open (it is one helper, not one per site), but
  not your files, profile, cookies or network.
- **Freezing the GPU.** A page can make the GPU busy for seconds. Ombrine
  gives up after 4 seconds, but the driver only resets the GPU after
  about 7 seconds (NVIDIA) or 10 seconds (AMD), and until then the whole
  GPU, including your desktop, can stall. Each site gets one chance per
  session.
- **Fingerprinting.** With GPU mode on, rendered pixels and frame timing
  differ between GPUs and drivers and can help identify your computer,
  even though the reported strings and limits are the software ones.
- **Other systems.** The GPU helper exists only on Linux for now. On
  Windows and macOS, WebGL always uses the software renderer.

### Your computer and your account

- Programs running as your user can read your profile folder. Files are
  created readable by you only, but cookies, history and site data are
  not encrypted. Saved passwords and passkeys are encrypted with a key
  kept in the OS keyring, which other programs in your session can
  usually read; set a primary password to protect them from those too.
- A compromised operating system, kernel, administrator account or
  driver can do anything. So can someone with physical access to your
  unlocked computer.

### Other limits

- **Extensions.** Ombrine has no extension system, so there are no
  extension risks, but also no extension-based protections. Filter lists
  for the content blocker run natively in Go, including built-in
  scriptlet rules. Lists cannot hand pages code-shaped text in either
  values or names: every value or name a scriptlet puts into page
  JavaScript, storage, cookies, or the DOM must be a word from Ombrine's
  fixed vocabulary, a single integer in `[-1, 32767]`, or (for names
  only, never values) a bounded identifier-like name
  (`^[A-Za-z_$][A-Za-z0-9_$.-]{0,63}$`). List-supplied JSON objects and
  arrays are not accepted (only `emptyObj` and `emptyArr`), free-form
  text and regex backreferences are refused, non-trusted variants follow
  the same name rule, and executable sinks stay blocked. Residual scope:
  a page that decodes stored data (for example base64 or character
  codes) and then evaluates it is out of scope, and a list can still
  delete page text (see [content-blocker.md](content-blocker.md)).
- **Certificate revocation and Certificate Transparency** are not
  checked (Go's standard library doesn't do them).
- **Resource abuse within budgets.** A page can still use a lot of CPU
  and memory up to its budgets, and many such tabs add up.
- **Features under development.** Some protections are partial today;
  [security-status.md](security-status.md) lists every known gap.

## How this compares with Chromium and Firefox

| | Ombrine | Chromium, Firefox |
|---|---|---|
| Language of web-content parsers | Go (memory-safe) | Mostly C++, some Rust |
| Processes | One process for web content; a sandboxed GPU helper for sites you allow to use the GPU (Linux) and a sandboxed media helper for hardware video (Linux, macOS, Windows; on Android a separate, unsandboxed app process for MediaCodec) | Browser process, sandboxed content processes, GPU and network processes |
| OS sandbox for web content | None | Yes |
| Site isolation | In Ombrine's code: separate JavaScript runtimes, origin checks | Separate processes per site (Firefox: per site on desktop since Fission) |
| A single code-execution bug gives | Every tab and the user account | Usually one sandboxed process; a second bug is needed to escape |
| Spectre defences | No JIT; timers coarsened to 100 µs with jitter; shared memory and 5 µs timers only on cross-origin isolated pages (a capability gate, not a process) | Process isolation, coarsened timers, cross-origin isolation gating |
| JIT compiler | None (smaller attack surface, slower scripts) | Yes |
| Native code on untrusted input | OS video codecs and drivers only, in a sandboxed helper (on Android, in a separate but unsandboxed app process); on macOS and Windows also the OS certificate verifier | Large C++ code base, plus the same OS codecs and drivers |

Neither approach is safe from every bug. Ombrine removes most memory
bugs by construction, while Chromium and Firefox assume memory bugs will
happen and contain them. If you face targeted attacks, a mature
multi-process browser with a sandbox is the safer choice today.

## Learn more

- [security-status.md](security-status.md): our status against each
  item of the external security guidelines, with evidence and open gaps.
- [engine/SECURITY.md](../engine/SECURITY.md): the detailed security policy
  the engine enforces, topic by topic.
- [ARCHITECTURE.md](../ARCHITECTURE.md): how the code is organized.
- [.github/SECURITY.md](../.github/SECURITY.md): how to report a
  vulnerability.
