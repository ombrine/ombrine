# Files, printing and PDF

This chapter covers downloads, saving pages, printing, making PDF files, and
reading and filling in PDF files in the built-in viewer.

## Download files

Click a download link as usual. Ombrine saves the file in your Downloads
folder, and a **Downloads** button appears in the toolbar, with a ring that
shows the progress.

Click the button to open the downloads bubble. It lists recent downloads
with buttons to **Pause**, **Resume**, **Cancel** or **Retry** them, and to
open a finished file or **Show in folder**. **Show all downloads** opens the
full list, about:downloads (Ctrl+J).

Other ways to download:

- right-click a link or an image and choose **Save link as…** or **Save
  image as…**;
- Alt+click a link (⌥-click on macOS).

### Choose where files go

In Settings › Downloads:

- **Location** is the folder for downloaded files. Leave it empty to use
  your Downloads folder.
- Turn on **Ask where to save each file before downloading** to choose a
  folder and a name each time.

Ombrine uses your system's save dialog. Where there is none, it shows its
own: type a full path, or pick a folder from the list.

### Downloads that need a decision

Some downloads wait for you before they finish. The Downloads button shows a
warning badge, and the bubble offers **Keep** or **Discard**:

- **This type of file can harm your computer**: programs, scripts and other
  types that can run code.
- An insecure (`http:`) download started from a secure page.

Automatic downloads are off by default. A download you start yourself works
at once: a link or button you click (one download per click), an address
you type or a bookmark that turns out to be a file, and anything you save
from the browser (**Save page as…**, **Save image as…**, the context menu).
When a site starts a download on its own (a script, or a redirect or
refresh to a file, without a click), the downloads bubble asks whether
*site* may download files automatically: **Allow** or **Block**. A tab in
the background waits until you show it before it asks.

Ombrine remembers your answer for that site. Change it in **Settings › Site
settings › Automatic downloads** (**Ask**, **Allow** or **Block**, and
**Reset**): **Allow** lets the site download files without asking, and
**Block** refuses its downloads, even after a click. Private windows forget
their answers when they close. To restore the behaviour of Chrome, which
lets each tab start one download without asking, turn on **Allow a site to
start one download on its own** in the same section; a site's own setting
still wins.

Ombrine never opens a downloaded file by itself. When you open one, it goes
to the program your system uses for that type. Programs (executables) are
never opened from the browser, and other risky types ask first (**Open
anyway?**). Downloaded files carry your system's "downloaded from the
internet" mark, so your OS can warn you too.

## Save a page

Press Ctrl+S or choose ☰ › **Save page as…**, then pick a format. In your
system's save dialog the formats are in the file type list; in Ombrine's own
dialog they're the row at the top.

| Format | What you get |
|---|---|
| **Webpage, complete** | An `.html` file plus a folder of its images, styles and other files. |
| **Single file (.mhtml)** | One `.mhtml` file with everything inside. Ombrine, Chrome and Edge can open it again. |
| **HTML only** | The page's original HTML, without images or styles. |
| **Text only** | The page's text in a `.txt` file. |

Ombrine remembers your last choice for the session. You can open a saved
`.mhtml` file in Ombrine like any page: its scripts don't run.

From the command line, `ombrine -save-page page.mhtml URL` does the same
without a window. See [Command line](command-line.md).

## Print a page

Press Ctrl+P or choose ☰ › **Print…**. The print preview opens next to the
page.

![The print preview](images/print.png)

| Setting | Choices |
|---|---|
| **Destination** | **Save as PDF**, or one of your printers |
| **Copies** | For a printer |
| **Pages** | **All**, **Odd pages only**, **Even pages only**, or **Custom** (for example `1-3, 5`) |
| **Layout** | **Portrait** or **Landscape** |
| **Color** | **Color** or **Black and white**, when the printer can do both |
| **Paper size** | The sizes your printer offers (Letter or A4 and others for PDF) |
| **Margins** | **Default**, **None**, **Minimum** or **Custom** |
| **Scale** | **Default** or **Custom** |
| **Options** | **Headers and footers** (date, title, address and page numbers), **Background graphics** |

For printers, **More settings** shows the rest of what the printer offers:
**Two-sided** printing and how to flip, pages per sheet, quality and paper
source. Click **Print** (or **Save**, for a PDF), or press Enter. Press Esc to
close the preview.

Ombrine finds printers in three places:

- the system's print server (CUPS on Linux and macOS);
- the Windows printers;
- printers on your local network that need no driver (IPP Everywhere,
  AirPrint or Mopria). Ombrine looks for these only while the preview is
  open, and only on your local network.

If it finds none, the preview offers **Save as PDF** only.

## Save a page as PDF

- In the print preview, choose **Save as PDF** as the destination, then
  **Save**.
- Or choose ☰ › **Save as PDF…** to skip the preview and use your last print
  settings.

The PDF keeps the page's text as real text, with the fonts embedded, so you
can select it, search it and copy it. Links still work, and the page's
headings become the PDF's bookmarks (its table of contents).

From the command line: `ombrine -print-to-pdf page.pdf URL`.

## Read PDF files

Ombrine opens PDF files in its own viewer, both links on the web and files
on your computer.

![The PDF viewer, with a form](images/pdf.png)

The toolbar at the top has:

- **☰** to show the sidebar, with page thumbnails and the document's
  outline when it has one. Drag the edge of the sidebar to resize it
  (double-click the edge to reset to the default width, or focus the
  divider and use the Left/Right arrow keys, Home/End, or Enter); Ombrine
  remembers the chosen width for your profile;
- the page number box: type a number to go to that page;
- zoom out, the zoom level and zoom in;
- fit to the window, and rotate;
- download (saves the PDF) and print.

You can select and copy the text, and Ctrl+F finds text in the whole
document. Links to web pages and to other pages of the document work.
If the PDF is protected with a password, the viewer asks for it.

The browser zoom controls zoom the PDF pages: Ctrl+plus, Ctrl+minus and
Ctrl+0, Ctrl with the mouse wheel, the zoom buttons in the menu, and
pinching on a touch screen. The viewer's toolbar and sidebar keep their
normal size, and the zoom is not remembered for the site.

The viewer never runs scripts in a PDF. It ignores every PDF action except
links and jumps to a page.

## Fill in PDF forms

When a PDF has a form, click a field and type, or tick the boxes and choose
from the lists. Tab moves to the next field.

To keep what you typed, click the viewer's download button, or press Ctrl+S.
The saved PDF holds your answers, and other PDF readers show them. Printing
prints them too.

Some limits:

- Scripts in forms don't run, so fields that calculate, format or check
  values do nothing. Buttons can still reset the form, open a web link, go
  to a page or print.
- Forms made only with XFA (an old Adobe format) can't be filled. The viewer
  shows a notice for those. Forms that also have a normal version are
  filled through it.
