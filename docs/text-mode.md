# Text mode

Ombrine can run in a terminal, like lynx or w3m, but on its real engine:
current CSS layout, forms and JavaScript all work. You can also print a
page as plain text, JSON or Markdown and exit, which is handy in scripts.

The examples use the release binary name, `ombrine`. If you built Ombrine
yourself with `go build ./cmd/browser`, the binary is called `browser`.

## Start text mode

Open a page in the terminal:

```sh
ombrine -text https://example.org/
```

Start without an address to get the help page, `about:help`: the keys by
group (the same list as the `?` overlay), links to your bookmarks,
history and downloads, and a pointer to `ombrine -help` for the flags.
Press `g` to type an address. A new tab opened with `t` and an empty
address shows the same page.

Ombrine also switches to text mode by itself on Linux and the BSDs when no
display server is available (neither `DISPLAY` nor `WAYLAND_DISPLAY` is
set) and both standard input and output are terminals. This happens, for
example, over SSH without X forwarding or on a server console.

If standard input or output is not a terminal, `-text` prints the page
the same way as `-dump` (see below) and exits.

Text mode uses your normal profile: bookmarks, history, cookies, site
settings and filter lists are shared with the graphical browser. If the
graphical browser already has the profile open, text mode uses a
temporary in-memory profile and saves nothing. `-private` always gives you
a private session, and so does the "Always open private windows" setting.

Useful flags:

| Flag | What it does |
|---|---|
| `-images` | load images and draw them where the terminal can (see below) |
| `-image-proto auto\|kitty\|iterm2\|sixel\|none` | skip image protocol detection |
| `-reader` | start in reader view |
| `-colors auto\|truecolor\|256\|16\|mono` | colour depth (default: detected) |
| `-page-colors` | start with the page's own colours on (`c` toggles) |
| `-text-bidi auto\|visual\|logical` | how right-to-left lines are sent |
| `-js=false` | turn JavaScript off for the whole run |
| `-block=false` | turn ad and tracker blocking off for this run |
| `-console-log FILE` | append the pages' console errors and warnings to FILE |
| `-profile DIR`, `-private` | use another profile, or a private session |

## An example session

This is what a short session on a small test page looks like in a
72-column terminal. The first line is the title bar (address and scroll
position); the last line is the status line.

```text
$ ombrine -text file:///home/me/sample.html

  file:///home/me/sample.html                                       Top

 Home News

 A sample article

 By A. Writer

 Text mode lays this page out with the real engine. Read the guide or
 the FAQ.

 ┌───┬──────────┐
 │Key│  Action  │
 ├───┼──────────┤
 │f  │link hints│
 └───┴──────────┘
 Search [words_______________] [Go]

New here? J cycles a site's JavaScript (blocked, first-party only, all…
```

Then:

1. Press `f`. Each link and field on the screen gets a short label from
   the home row (`a`, `s`, `d`, ...), drawn over its first letters. The
   status line says `Hints: type a label to follow (digits: by number),
   Esc cancels`.
2. Press `Esc` to cancel, then use the arrow keys to move to a link. The
   selected link is highlighted and the status line shows where it goes,
   for example `-> https://example.org/faq`.
3. Press `Enter` to follow it, and `Backspace` or `Alt+Left` to come
   back.
4. Press `?` to see the key list, and any key to close it.
5. Press `q`, then `y`, to quit.

## Keys

| Keys | Action |
|---|---|
| Left, Right | previous or next link or field on the same row |
| Up, Down | nearest link or field on the closest row above or below (scrolls one line when none is on screen) |
| Tab, Shift+Tab | next or previous link or field, in document order |
| Enter | follow a link, press a button, toggle a checkbox, edit a field |
| Space | toggle the selected checkbox or radio button, otherwise page down |
| i | edit the selected text field |
| Backspace, Alt+Left, h, H | back |
| Alt+Right, l, L | forward |
| Space, PgDn, Ctrl+F | page down |
| -, PgUp, Ctrl+B | page up |
| j, k (or Ctrl+N, Ctrl+P) | one line down or up |
| Ctrl+D, Ctrl+U | half a page down or up |
| Home, End | top or bottom of the page |
| < > | scroll sideways (wide tables and preformatted text) |
| f | link hints: follow a link or use a field by typing its label |
| F | link hints that open the link in a new background tab |
| t | new tab (asks for an address) |
| T | open the selected link in a new background tab |
| { }, Ctrl+PgUp, Ctrl+PgDn | previous or next tab |
| Alt+1 ... Alt+8, Alt+9 | tab 1 to 8, last tab |
| W, Ctrl+W | close the tab |
| Alt+t | list of tabs (Enter switches, W or Delete closes) |
| g, o | go to an address |
| G, O | edit the current address |
| /, n, N | find, next match, previous match |
| a | bookmark the page |
| b, B, D | bookmarks, history, downloads |
| d | download the selected link |
| J | JavaScript for this site: blocked, first-party only, allowed |
| I | inline images on or off |
| v | reader view on or off |
| c | the page's own colours on or off |
| = | page information (title, address, link and field counts) |
| r, Ctrl+R | reload |
| x | stop loading |
| Ctrl+L | redraw the screen |
| Ctrl+Z | suspend (see "Job control") |
| q, Ctrl+C, Ctrl+Q | quit (asks first) |
| Q | quit now |
| ?, F1 | help |
| Esc | clear the status line and search highlights |

Letters are always commands, even when a text field is selected. A page
that puts the focus in a search box cannot swallow your `g` or `Q`. Press
`Enter` or `i` to start typing in the field.

`J` changes the site's JavaScript for this session only and reloads. To
remember a choice, use the site settings in `about:settings`. On pages
without a site (such as `about:` pages or local files), or with
`-js=false`, `J` turns JavaScript on or off as a whole.

### Edit fields

In a one-line field:

- `Enter` presses Enter in the field, as in the graphical browser: the
  page sees the key, and the form is submitted unless the page handles
  the key itself (search boxes of many sites do).
- `Tab`, `Up` and `Down` leave the field (`Left` and `Right` move the cursor).
- `Esc`, `Ctrl+C` or `Ctrl+G` cancel and put the old value back.
- `Ctrl+Q` leaves the field and asks whether to quit.

Pasting into a selected text field starts editing it with the pasted text.

A text area opens in a box. `Enter` adds a line break. `Ctrl+S`, `Ctrl+D`
or `Ctrl+X` save the text into the page. `Esc`, `Ctrl+C` or `Ctrl+G`
cancel. `Ctrl+A` and `Ctrl+E` go to the start and end of the line, and
`Ctrl+K` deletes to the end of the line.

Lists (`<select>`) open as a pop-up list. File upload fields are not
supported in text mode.

When a site asks for a user name and password (HTTP authentication), a
box shows the site's origin and its message, with a warning if the
connection is not encrypted. `Tab` or `Enter` moves to the password, and
`Enter` there signs in. `Esc` cancels.

### Mouse

- A click follows a link or uses a field.
- A middle click opens a link in a new tab.
- The wheel scrolls; with Shift it scrolls sideways.
- On the tab bar, a click switches tabs and a middle click closes one.

## Use link hints

Press `f` to label every link and field on the screen with letters from
the home row. Type a label to follow that link, press that button, toggle
that checkbox or edit that field. `Backspace` takes back a letter and
`Esc` cancels.

If you would rather use numbers, type a digit first. Links are then
numbered in reading order. A number follows its link as soon as no other
number starts with it; otherwise press `Enter`.

`F` does the same for links only, and opens the link in a new background
tab.

Only what is on the screen gets a label; scroll sideways with `<` and `>`
to label links to the right. If the page changes while the labels are
shown, each label stays on its link, and new links (a cookie banner that
appears) get labels nobody had. Once you have typed part of a label, the
labels no longer change; a link that went away cannot be followed.

## Work with tabs

Each tab has its own page, history and scripts (at most 64 tabs). When
there is more than one tab, a tab bar appears under the title bar, with
each tab's number and title. While downloads run, the right end of the
status line shows their progress.

`Alt+t` opens a list of tabs: `Enter` switches to the selected tab, and
`W` or `Delete` closes it.

## Show images (kitty, iTerm2 and sixel)

By default, images show as `[alt]` text, on one row (a long text is cut
short with `…`). Small icons, 24 pixels or less, show as a blank cell.
Start with `-images`, or press `I`, to load them and draw them in the
terminal. Ombrine supports three graphics protocols:

- kitty (kitty, Ghostty, WezTerm, Konsole);
- iTerm2 (iTerm2, WezTerm);
- sixel (xterm with sixel enabled, foot, mlterm, Windows Terminal,
  Contour).

The protocol is detected when text mode starts. Ombrine reads the
environment, then asks the terminal (the kitty graphics query, XTVERSION,
XTGETTCAP, the cell size and DA1). It sends no query and no image inside
tmux or GNU screen, on the Linux console, on dumb terminals, inside Emacs
and in the VS Code terminal (unless VS Code's image support is on). Images
then stay as `[alt]` text, as on terminals that support none of the
protocols.

`-image-proto kitty`, `iterm2`, `sixel` or `none` skips the detection.

Images are decoded by Ombrine's own decoders, scaled to the cells they
cover and bounded in size. Text always wins: an image under text, under a
dialog or smaller than two cells is not drawn.

## Read right-to-left text (Arabic, Hebrew)

Ombrine lays out right-to-left text itself and sends each line in the
order it is shown (visual order). It asks the terminal not to reorder
lines (the ECMA-48 BDSM mode). VTE terminals such as GNOME Terminal, and
mintty, honour that.

Terminal.app and Konsole reorder every line and can't be told not to. For
them, lines with right-to-left text are sent in logical order, which their
own reordering turns back into the right picture. They are detected from
the `TERM_PROGRAM` and `KONSOLE_VERSION` variables. Inside tmux or screen,
visual order is used, because the multiplexer draws the screen.

`-text-bidi visual` or `-text-bidi logical` overrides the detection, for
example for iTerm2 with its bidi option on, or for mlterm.

`-dump` writes right-to-left text in logical order (the order of the
text, which editors, `grep` and other programs expect) when its output
goes to a file or a pipe, and in the JSON output. To a terminal it
follows the same detection as text mode.

## Print a page as text (-dump)

`-dump` loads a page, prints it and exits. It is meant for scripts, pipes
and quick reads:

```sh
ombrine -dump -cols 72 https://example.org/
```

### Output formats

| Command | Output |
|---|---|
| `-dump URL` | the page laid out as text, links marked `[n]`, then a numbered `References` list |
| `-dump -nonumbers URL` | the same without link markers and without the list |
| `-dump -format=json URL` | one JSON object: `url`, `title`, `status`, `text`, `links`, `controls` |
| `-dump -reader URL` | only the page's article (reader view), as text |
| `-dump -reader -markdown URL` | the article as Markdown, with absolute links |
| `-dump -format=html URL` | the page's original HTML source |
| `-dump -format=mhtml URL` | the page as one MHTML archive |
| `-dump -format=pdf URL` | the page printed to PDF |

The text output is laid out `-cols` cells wide. The default is the
terminal's width, or 80 when the output is not a terminal. Content wider
than that, such as wide tables and preformatted blocks, makes longer lines
rather than being cut. Tables are drawn with box characters and form
fields look like `[words_______________] [Go]`.

Here is the start and end of the text output for the same test page:

```text
$ ombrine -dump -cols 60 sample.html
 Home[1] News[2]

 A sample article

 By A. Writer

 Text mode lays this page out with the real engine. Read
 the guide[3] or the FAQ[4].
...
 Search [words_______________] [Go]

References

   1. file:///
   2. file:///news
   3. https://example.org/guide
   4. https://example.org/faq
```

In the JSON output, `text` keeps the `[n]` markers but has no reference
list. Each entry of `links` has `n`, `text` and `url` (and `hidden` for a
link that takes no space on the page). Each entry of `controls` has a
`kind` (`text`, `textarea`, `checkbox`, `radio`, `select`, `button`,
`file` or `other`) and, where they apply, `type`, `name`, `label`,
`value`, `placeholder`, `checked`, `disabled`, `options` and `selected`.

Other flags for `-dump`:

- `-dump-wait 2s` waits a little longer after the page has loaded (at
  most a minute), for pages that fill in content late.
- `-timeout 30s` is the longest wait for the whole run (default 30
  seconds), `-reader` included. If the page is still busy then, Ombrine
  prints what it has, after at most 5 more seconds to lay it out.

Without `-dump-wait`, `-dump` already waits a little for what scripts do
right after the page has loaded. It follows a navigation that a script
starts (a redirect, a reload after a check page). It waits while content
keeps arriving, until the text has stopped changing and the network is
quiet (at most about 3 seconds). An empty page waits longer for its
scripts: up to 15 seconds while it has timers set, 5 seconds otherwise.
- `-q` hides the pages' console messages, which otherwise go to standard
  error.
- `-js=false` turns JavaScript off.

`-dump` does not use your profile's cookies or history, and it saves
nothing.

### When the output is safe for a terminal

A web page can contain control characters that a terminal would obey,
such as escape sequences that change the title or rewrite the screen.
Ombrine protects you when the output goes straight to a terminal:

- Text and Markdown output has its control characters escaped. Console
  messages on standard error are escaped too.
- JSON output escapes DEL, C1 control characters and invisible format
  characters (bidi overrides, zero-width characters, line and paragraph
  separators) as `\uXXXX`. In a terminal whose locale is not UTF-8, every
  non-ASCII character is escaped. The JSON value stays the same.
- HTML and MHTML output is escaped the same way when it is valid UTF-8.
  Binary output (PDF, or an archive that is not UTF-8) is never written to
  a terminal: Ombrine prints an error and exits with status 1. Redirect it
  to a file instead, or use `-save-page FILE.pdf`.

When the output goes to a pipe or a file, you get the bytes unchanged,
because the receiving program is responsible for them.

## Block ads and trackers

Text mode and `-dump` block ads and trackers like the graphical browser.
Blocking follows the profile's "Block ads and trackers" setting.

- `-text` uses the profile's filter lists and My filters, kept up to date
  the same way as in the graphical browser.
- `-dump` reads the stored lists without downloading any. If there are
  none yet, it uses a small built-in starter list.
- `-block=false` turns blocking off for the run.

## How pages differ from the graphical browser

- Text mode ignores the scroll locks that pages put on `html` and `body`
  (consent walls, open menus): the whole document flows.
- Scroll boxes (`overflow: auto`) show all of their content.
- A box fixed to the screen (`position: fixed`) that is taller than the
  screen, such as a consent dialog whose text scrolls, scrolls with the
  page instead, from where it appeared: you can reach its top and its
  buttons. An app frame one screen tall that cuts off its content
  (`height: 100vh; overflow: hidden`) grows with it.
- With `-dump`, a bar fixed to the bottom of the screen (a cookie bar, a
  tab bar) is printed where it is in the page, not over its middle.
- With images off, boxes kept for pictures (an empty ad slot, a box with
  an `aspect-ratio`) shrink to their text, and content that a page shows
  only once a picture has loaded is shown anyway.
- Text painted with its background (`background-clip: text`, gradient
  headings) is shown in the gradient's first colour.
- An inline SVG drawing with text labels (a chart) is drawn; other inline
  SVG drawings (icons) take one blank cell.
- Ruby annotations follow their base in parentheses: 漢字(かんじ).
- Filters, masks and blend modes are ignored.
- There is no developer console. Use `-console-log FILE` to collect the
  pages' errors and warnings in a file.

## Job control

On Linux, macOS and the BSDs, `Ctrl+Z` suspends Ombrine like any other
terminal program. It leaves the full-screen view, gives the terminal its
normal settings back and stops. Type `fg` to bring it back: the screen is
redrawn and images are sent again. A `SIGTSTP` sent from elsewhere (for
example `kill -TSTP`) does the same.

A hang-up, interrupt, quit or termination signal (`SIGHUP`, `SIGINT`,
`SIGQUIT`, `SIGTERM`) ends the session cleanly: the terminal is restored
and the profile is saved.

The Windows console has no job control, so `Ctrl+Z` only shows a message
there.

## Exit codes

| Code | Meaning |
|---|---|
| 0 | success. For `-dump`, this includes HTTP error responses (404, 500 ...): they are pages the server sent |
| 1 | an error: with `-dump`, the page failed to load (DNS, connection or TLS failure, blocked, a warning page); its error page (for example "Server not found") is still printed. Also: the page timed out with nothing to print, text rendering failed, `-reader` found no article or its view did not open in time, saving failed, binary output refused on a terminal, the console log file could not be opened, or text mode stopped on an error |
| 2 | a usage error: no address given to `-dump`, an unknown `-format`, an unreadable `-extra-ca` file |
| 128 + N | text mode was ended by signal N: 129 for `SIGHUP`, 130 for `SIGINT`, 131 for `SIGQUIT`, 143 for `SIGTERM` |

## See also

- [The AI assistant](assistant.md)
- [Driving Ombrine from AI agents (MCP)](mcp.md)
