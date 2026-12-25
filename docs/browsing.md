# Browsing

This chapter covers everyday browsing: the address bar, tabs and windows,
private windows, bookmarks, history, finding text, scrolling, zoom, dark
mode and reader view.

![Ombrine with four tabs and the bookmarks bar](images/browsing.png)

## Go to a site or search

Click the address bar, or press Ctrl+L (⌘L on macOS), and type:

- an address, such as `example.org`, to open the site;
- anything else to search for it.

As you type, a list of suggestions opens under the address bar. It shows
pages from your history and bookmarks, tabs you already have open ("Switch
to this tab") and a search row. All suggestions come from your computer:
nothing you type is sent anywhere before you press Enter.

- Press Down and Up to pick a suggestion, then Enter to open it.
- Press Alt+Enter to open the selected suggestion in a new tab.
- Press Shift+Delete to remove the selected page from your history. You can
  also click the × at the end of a history row.
- Press Esc to put back the page's address.

### Choose a search engine

The search engine is set in Settings › Search › **Search engine used in the
address bar**. The choices are:

- **Built-in (about:search)**, the default: a results page built from
  DuckDuckGo's results, which runs no script;
- **DuckDuckGo**, **Startpage**, **Google**, **Bing**, **Brave Search**,
  **Qwant**, **Ecosia** or **Mojeek**;
- a custom search URL that contains `%s` where the search words go.

The new tab page has a search box for the same engine, and tiles of the
sites you visit most.

## Work with tabs

- **Open a tab:** click **+** or press Ctrl+T.
- **Open a link in a new tab:** Ctrl+click it (⌘-click on macOS), or
  middle-click it.
- **Close a tab:** click its ×, middle-click it, or press Ctrl+W.
- **Reopen a closed tab:** press Ctrl+Shift+T. The ☰ menu's **Recently
  closed** lists more closed tabs and windows.
- **Switch tabs:** click a tab, press Ctrl+Tab and Ctrl+Shift+Tab, or press
  Ctrl+1 to Ctrl+8 for the first eight tabs and Ctrl+9 for the last one.
- **Find an open tab:** press Ctrl+Shift+A, or click **˅** at the right end
  of the tab strip, and type part of its title or address.
- **Move a tab:** drag it, or press Ctrl+Shift+Page Up or Page Down. Drag it
  down out of the strip, or choose **Move tab to new window**, to give it its
  own window.

Right-click a tab for more: **Reload**, **Duplicate**, **Pin** (a pinned tab
shrinks to its icon and stays at the left), **Mute site**, **Close**,
**Close other tabs**, **Reopen closed tab**, and the group commands below.

### Group tabs

Right-click a tab and choose **Add tab to new group**. Type a name in **Name
this group**, pick a color, and press Enter. To add more tabs, right-click
them and choose **Add tab to group**.

Click a group's name to collapse or expand it. Right-click it for **New tab
in group**, **Ungroup**, **Move group to new window** and **Close group**.

### Use vertical tabs

With many tabs open, a list on the left side is easier to read than the tab
strip. Right-click the tab strip and choose **Show tabs on the side**, or
turn on Settings › Appearance › Tabs › **Show tabs on the side**.

![Tabs on the side, with a pinned tab and a group](images/vtabs.png)

Pinned tabs sit at the top of the list and groups are indented under their
name. Drag the list's edge to make it wider or narrower. Click the button at
the top left to collapse the list to icons; it expands while the pointer
rests on it. To go back to the tab strip, right-click the list and choose
**Show tabs at the top**.

### Keep memory use down

Memory Saver frees the memory of tabs you haven't used for a while. They
keep their title and icon, and reload when you go back to them. Tabs playing
sound or holding text you typed into a form are kept. It's on by default,
after one hour. Change it in Settings › Advanced › Performance.

The pages you leave also stay in memory for a while, so that Back and
Forward show them at once. How much is kept follows your device's memory,
and less is kept for about ten minutes after memory ran short. To keep
less, set **Back/forward cache** in the same place to Smaller (at most two
pages per tab, in a quarter of that memory) or Off (Back and Forward then
load the page again).

### Background tabs save power

A tab you can't see (another tab is in front, it has just opened in the
background, or its window is minimized) slows down its page's timers, the
way Chrome does:

- At once, the page's `setTimeout` and `setInterval` callbacks run at most
  once a second, all together on the whole second.
- After 10 seconds, those callbacks may use about 1% of the processor. A
  page that does more waits longer between them.
- After 1 minute (5 minutes for a page that was still loading when you left
  it), chained timers (a timer that sets the next one, repeated more than
  five times) run at most once a minute.

When you go back to the tab, everything that was waiting runs right away.
Some tabs keep running normally:

- A tab that played sound in the last 30 seconds isn't slowed down at all.
- A tab in a call (a live WebRTC connection, or the camera, microphone or
  screen in use) is only slowed to once a second, so calls in Jitsi, Meet,
  Teams or Discord keep working in the background.
- Ombrine's own pages aren't slowed down.

Web workers and service workers aren't slowed down either.

A minimized window counts as hidden too: its current tab is treated like a
background tab until you bring the window back. This works on Windows,
macOS and Linux with X11. On Wayland it works when your desktop tells
apps that a window is hidden (its "suspended" state); not all desktops
do.

A hidden tab also stops drawing. Its animations (`requestAnimationFrame`)
pause until you go back to it, and it updates its layout at most once a
second. After 30 seconds in the background (10 seconds on a phone) it gives
back the memory of its pictures: they are kept in their compact downloaded
form and drawn again when you return, so pictures on a tab you left a while
ago may appear a moment after the text.

### When memory runs out

If the browser itself gets close to the memory your device can give it,
it frees memory in this order: its caches, the pages kept for the
Back button and what background tabs can work out again (their pictures and
their page layout: such a tab stays loaded, but a large page takes a moment
longer to appear when you go back to it), then background tabs (as Memory
Saver does, least recently used first), then
the background tab that uses the most memory, which is replaced by a page
saying "This page used too much memory". As a last resort, when nothing is
left in the background and the system is about to close the browser, the
tab you are looking at is stopped the same way. Reload it to try again.

## Open windows

- **New window:** Ctrl+N, or ☰ › **New window**.
- **New private window:** Ctrl+Shift+N, or ☰ › **New private window**.
- **Close the browser:** ☰ › **Exit**, or Ctrl+Q. This closes every window.

Ombrine remembers where your windows were. The next time it starts, a window
opens at the same size and place, and maximized again if it was maximized.
This works whether or not you reopen your previous tabs: without them, the
new window looks like the last one you closed. A window that was minimized
comes back as a normal window; one that was full screen comes back as it was
before you went full screen.

If the screen a window was on isn't connected any more, or the saved place
is off screen, the window opens on a screen you have, made smaller if it
doesn't fit. On Wayland the system chooses where a window goes, so only the
size and the maximized state come back. Private windows aren't remembered.
Starting Ombrine with a size on the command line (`-w` and `-h`) uses that
size instead.

## Browse in a private window

A private window keeps no history, cookies, site data, open tabs or download
list once you close it. Its new tab page is dark and explains this, and the
toolbar shows a **Private** label.

These things are kept, because you ask for them on purpose:

- bookmarks you add (they go to your normal bookmarks);
- passwords you save, which also fill in private windows;
- files you download;
- changes you make in Settings: a private window's Settings page shows your
  normal settings and saves changes there (a note at the top says so).
  Permissions you grant to a site and choices made from the site information
  button stay in the private window.

**Clear browsing data**, run from a private window, clears your normal
profile and the same kinds of data of the private session.

The private windows of one run share their cookies and logins with each
other. They're gone when you close the last private window.

On Android, Ombrine uses a single window, so private browsing opens as
**private tabs** alongside regular tabs: choose **New private tab** in the
☰ menu or the tab switcher. All open private tabs share one in-memory
private session that is dropped when the last private tab closes, and
Android blocks screenshots while a private tab is on screen.

### Always open private windows

To use private windows all the time, turn on Settings › Privacy and security
› Private browsing › **Always open private windows**. Ombrine then starts in
a private window, and new windows and links from other apps open private
too. ☰ › **New regular window** still opens your normal profile. The setting
applies from the next new window or start. It's off by default.

To start one private session from the command line, run
`ombrine -private`. Containers are another way to keep sites apart: see
[Profiles, containers and private windows](profiles-containers.md).

## Pick up where you left off

By default, Ombrine opens the home page you set, or a new tab. To get your
tabs back each time, choose Settings › You and your data › On startup ›
**Continue where you left off (reopen the previous tabs)**. Every window
comes back with its size, place on the screen, maximized state, groups and
pinned tabs. Only the tab you were
looking at loads; the others load when you click them.

If Ombrine didn't shut down correctly, a bar says so at the next start:

- with **Continue where you left off**, your tabs come back without loading,
  and **Show last tab** loads the one you were on;
- otherwise, **Restore tabs** brings back the tabs of the last session.

Recently closed tabs and windows come back in every case, in ☰ › **Recently
closed**.

## Save bookmarks

- **Bookmark a page:** click the star in the address bar or press Ctrl+D. A
  bubble lets you change the name and the folder, or **Remove** the
  bookmark.
- **Show the bookmarks bar:** press Ctrl+Shift+B, or turn on Settings ›
  Appearance › **Show bookmarks bar**. Right-click it to add a page or a
  folder. Middle-click a bookmark to open it in a new tab.
- **Manage bookmarks:** press Ctrl+Shift+O, or choose ☰ › **Bookmarks**.
  The Bookmarks page (about:bookmarks) lets you search, edit, move and
  delete bookmarks and folders.
- **Import or export:** on the Bookmarks page, under **Import and export**,
  import an HTML file exported by Chrome, Firefox, Safari or Edge, or export
  all your bookmarks to an HTML file in your Downloads folder.

## Look through your history

Press Ctrl+H (⌘Y on macOS) or choose ☰ › **History** to open about:history.
Search it with the box at the top, and delete single pages or a selection.

To delete history together with cookies, cache and other data, click
**Clear browsing data…** next to the search box, or press
Ctrl+Shift+Delete (⇧⌘Delete on macOS). See
[Clear browsing data](privacy-security.md#clear-browsing-data).

## Find text on a page

Press Ctrl+F and type. Every match is highlighted, the current one in
orange, and marks on the scroll bar show where the others are. The box
shows the match count.

![The find bar, with the matches highlighted](images/find.png)

Press Enter or F3 for the next match, and Shift+Enter or Shift+F3 for the
previous one. Press Esc to close the find bar. Find also searches PDF files
open in the viewer.

## Scroll pages

By default, each notch of the mouse wheel scrolls the page right away,
without animation, so pages feel faster to move through. The keyboard
(arrows, Page Up, Page Down, Space) scrolls without animation too.
Touchpads and high-resolution wheels always track directly without
animation.

To animate mouse-wheel scrolling instead, turn on Settings › Appearance ›
**Smooth scrolling**. The change takes effect right away in open tabs. It
stays off while your system's reduced-motion accessibility setting is on,
and never turns off smooth scrolling requested by a page itself.

## Zoom in and out

- Press Ctrl+Plus, Ctrl+Minus and Ctrl+0, or hold Ctrl and turn the mouse
  wheel (⌘ on macOS; a trackpad pinch works too).
- Or use the **Zoom** row in the ☰ menu.

Ombrine remembers the zoom for each site. Set the zoom for all sites in
Settings › Appearance › **Page zoom**, and change or forget one site's zoom
in Settings › Site settings.

## Use dark mode

Click the theme button in the toolbar to choose:

- **Use system setting**, the default, which follows your OS;
- **Light** or **Dark**;
- **Force dark on pages** (Ctrl+Shift+D), which darkens pages that have no
  dark design of their own.

The theme changes the browser's colors and what sites see as your
preference: sites with a dark design switch to it at once, without a reload.
The same choices are in Settings › Appearance.

![Dark theme, on a site with its own dark design](images/dark.png)

## Read in reader view

When a page holds an article, a page icon appears at the right end of the
address bar. Click it, or press F9 or Ctrl+Alt+R (⌥⌘R on macOS), to show only
the article: no menus, ads or comments.

![Reader view, with its settings bar](images/reader.png)

The bar at the top changes the text size (**A−**, **A+**), the line length,
the font (serif or sans-serif) and the colors (**Auto**, **Light**, **Dark**
or **Sepia**). Click **×**, or press F9 again, to go back to the page.

## Read more

- [Keyboard shortcuts](shortcuts.md)
- [Files, printing and PDF](files-and-printing.md)
- [Text mode](text-mode.md), to browse in a terminal
