# JavaScript

JavaScript runs on every site by default, as in other browsers. Ombrine lets
you limit it, for one site or for all of them, without an extension.

Each site can be at one of three levels:

| Level | What runs |
|---|---|
| **Allowed** | Every script on the page (the default). |
| **First-party only** | The site's own scripts: inline scripts, event handler attributes, `javascript:` links and scripts loaded from the same site. Scripts from other sites are blocked, and so are all the scripts of frames embedded from other sites. |
| **Blocked** | No script runs. `<noscript>` content is shown instead. |

"Site" here means the registrable domain, such as `example.com`. A choice
for `example.com` also covers `www.example.com`, `shop.example.com`, every
port, and both `http` and `https`.

The page you are on decides for everything inside it: its frames, including
frames from other sites, the scripts it loads, and its workers. Browser pages
such as `about:settings` never run web scripts.

## Change JavaScript for one site

![The JavaScript popup on a page with scripts blocked](images/js-popup-blocked.png)

1. Click the **JavaScript button** right of the address bar, next to the
   shield. You can also press **Ctrl+Shift+S** (**⇧⌘S** on macOS).
2. Choose **Blocked**, **First-party only** or **Allowed**.

The page reloads with the new level. The choice applies only to this site in
this tab, until you close the tab. It is never written to disk.

The popup's header reads "JavaScript on example.com", followed by the number
of scripts that did not run (for example "3 scripts blocked").

### Read the button

- **Struck tile:** scripts are blocked.
- **Half-filled tile:** only the site's own scripts run (First-party only).
- **Filled tile:** all scripts run.
- **Dashed outline:** the level is for this tab only and isn't remembered.
- **Badge:** the number of scripts that did not run.

## Remember a choice

To keep a site's level, click the **pin** next to the JavaScript button, or
turn on **Remember for example.com** in the popup. The site then keeps that
level in every tab and after a restart.

Click a pressed pin to forget the choice. The page keeps its current level in
this tab only.

The pin, the site information popup (the icon left of the address) and
**Settings › Site settings** all write the same per-site choice, so they
always agree.

Private windows never remember a choice: the pin is disabled there, and the
popup says "Not remembered in private windows". Choices for local files
(`file:`) are never remembered either.

## Allow scripts on a page that needs them

![The bar that offers to allow JavaScript](images/js-infobar.png)

When scripts are blocked and a page shows almost nothing without them (an
app that builds its page with JavaScript, or a "please enable JavaScript"
notice), a bar appears under the toolbar: "This page needs JavaScript". It
names the site and offers two buttons:

- **Allow for this site** allows scripts on the site and remembers it, then
  reloads. In private windows and for local files the button is **Allow in
  this tab** instead, because nothing is saved there.
- **Just this time** allows scripts on the site in this tab only, then
  reloads.

The **×** closes the bar for this page. The browser draws the bar itself, so
the page can't hide it, restyle it or click it. Its buttons ignore clicks for
a moment after the bar appears, so a click meant for the page can't land on
**Allow** by accident.

To stop the bar from appearing, turn off **Offer to allow JavaScript on empty
pages** in **Settings › Privacy and security › Pages with JavaScript
blocked**.

The first time a page has scripts off, a small hint appears next to the
button: "JavaScript is off. Click to choose what runs on a site; pin to
remember."

## Block JavaScript by default

![The JavaScript setting in Settings](images/privacy-settings-js-cookies.png)

1. Open the menu (☰) and choose **Settings**.
2. Go to **Privacy and security › JavaScript, images and cookies**.
3. In **JavaScript**, choose one of:
   - **Allowed on all sites (default)**
   - **First-party only on all sites**
   - **Blocked on all sites (allow per site)**

The change applies to new page loads. Sites you have pinned keep their own
level. They are listed under **Remembered JavaScript choices** in the same
section, each with a **Forget** button.

The starting points offered on the welcome page (Strict, Balanced and
Chrome-like) never change JavaScript. See [Privacy and
security](privacy-security.md).

### Pages with scripts blocked

**Settings › Privacy and security › Pages with JavaScript blocked** has two
options, both on by default:

- **Show lazy-loaded images.** Many pages load their images with a script.
  With scripts blocked, Ombrine uses the image addresses those scripts
  would have used. Only HTTP and HTTPS images are loaded, and the content
  blocker still applies.
- **Offer to allow JavaScript on empty pages.** This is the bar described
  above.

## Manage sites in Site settings

**Settings › Site settings** lists every site with its own settings. For
each one, the **JavaScript** column offers **Default**, **Allow**,
**First-party only** and **Block**. You can also add a site there before you
visit it.

## Turn JavaScript off for a whole run

Start Ombrine with `-js=false` to turn JavaScript off for every page of that
run, whatever the settings say. The site information popup then shows
"Disabled for this browser (command line)".

In text mode (`-text`), press **J** to cycle the current site through
Blocked, First-party only and Allowed. See [Text mode](text-mode.md).

## Limits

- The level is per site, not per script. To block one script everywhere,
  use the content blocker instead: see [Content blocker](content-blocker.md).
- First-party only blocks frames from other sites entirely. Embedded videos,
  maps and sign-in buttons from other sites may stop working on that site.
