# Reporting a security vulnerability in Ombrine

Thank you for helping keep Ombrine and its users safe. This page explains
how to report a vulnerability privately and what happens after you do.

Before you report, you may want to read
[docs/security-model.md](../docs/security-model.md). It describes what Ombrine
defends against and the limits it accepts on purpose, such as running in
a single process with no OS sandbox.

## Supported versions

Ombrine is in its 0.x series. Only the latest release gets security
fixes. Please check that the problem still happens with the latest
release, or with the current development branch, before you report it.

| Version | Security fixes |
|---|---|
| Latest 0.x release | Yes |
| Older 0.x releases | No: please upgrade |
| Development builds | Best effort |

## How to report privately

Please don't open a public issue, pull request or discussion for a
security problem.

Report it through GitHub's private vulnerability reporting instead:
[report a vulnerability](https://github.com/ombrine/ombrine/security/advisories/new),
or open the repository on GitHub, go to the **Security** tab and choose
**Report a vulnerability**. It needs a GitHub account. Only you and the
maintainers can see the report.

<!--
TODO (owner): add a security contact email address here once the
mailbox exists, and say whether reports can be encrypted (and with which
key). Until then, GitHub private vulnerability reporting (enabled
2026-12-26) is the only channel. When the address exists, also add it to
website/pages/security.html and the security.txt written by cmd/mksite.
-->

## What to include

A good report lets us reproduce the problem quickly. Please include:

- the Ombrine version (shown on `about:version`) and your operating
  system, including the display server on Linux (X11 or Wayland);
- what an attacker can do, and what they need first (for example: "a
  page the user visits can read files from the user's home folder");
- step-by-step instructions, ideally with a minimal test page or a small
  script that serves one;
- whether the problem needs a non-default setting (for example the AI
  assistant, agent control or WebRTC);
- any crash output or console messages.

Please use test accounts and synthetic data only. Don't send real
passwords, cookies, browsing history or other people's data.

## What happens next

Ombrine is a small project, so these are targets, not guarantees:

- **Within 7 days:** we confirm that we received your report.
- **Within 30 days:** we tell you whether we can reproduce it, how severe
  we think it is, and what we plan to do.
- **Until it's fixed:** we keep you updated, at least every 30 days, and
  ask you to check the fix if you like.

If you don't hear back within 7 days, please add a comment to your
report to remind us.

## Coordinated disclosure

We ask you to keep the details private until a fix is released, or for
**90 days** after your report, whichever comes first. If a fix needs more
time, we'll explain why and agree on a new date with you. If the problem
is already being exploited, we'll aim to release a fix sooner and may
publish an advisory early.

After the fix is released, we publish a GitHub security advisory that
describes the problem and the affected versions.

## Scope

### In scope

Bugs in the code in this repository, for example:

- a web page, frame, script, image, font, PDF, media file or server
  response that can break the same-origin policy, read local files, read
  another site's data, run code outside the page, or spoof the browser's
  own interface (address bar, prompts, dialogs);
- a page or server response that crashes, hangs or exhausts the whole
  browser (not only its own tab), because our policy is that untrusted
  input must never panic or hang the process;
- bypasses of a security feature, such as Content Security Policy,
  iframe sandboxing, CORS, HTTPS-Only mode, mixed content blocking,
  certificate checks, the local network protection or the content
  blocker's threat lists;
- leaks between private windows, containers and the regular profile;
- problems in the password vault, passkeys, HTTP authentication, the
  release files (wrong or mismatched entries in `SHA256SUMS`, or an APK
  not signed with the published certificate), the agent control (MCP)
  server or the AI assistant's confirmation gates;
- problems in how Ombrine passes data to operating system components
  (video codecs, the keyring, the display server), even when the bug
  that is triggered lies in the OS component.

### Out of scope

- Vulnerabilities in third-party websites, including sites you visit
  with Ombrine. Please report those to the site.
- Bugs inside the operating system, its drivers or its codecs that
  Ombrine merely triggers with valid input. Please report those to the
  vendor (tell us too if Ombrine makes them easy to reach).
- Social engineering, for example convincing a user to install
  something, change a setting or ignore a warning.
- Attacks that need the user to paste or type something into the
  browser themselves, such as a `javascript:` URL in the address bar
  ("self-XSS").
- Denial of service that needs local access to the computer, such as
  filling the disk or editing the profile folder. A program running as
  the same user can already read the profile (see
  [docs/security-model.md](../docs/security-model.md)).
- A tab that only slows down or hangs itself, if Stop, closing the tab
  and the rest of the browser still work.
- The known limits listed in [docs/security-model.md](../docs/security-model.md),
  such as the lack of an OS process sandbox. These are not
  vulnerabilities by themselves, but a bug that exploits them is.

If you aren't sure whether something is in scope, report it anyway.

## Credit

We're happy to credit you by name or handle in the security advisory and
the release notes, unless you'd rather stay anonymous. Ombrine has no bug
bounty program.
